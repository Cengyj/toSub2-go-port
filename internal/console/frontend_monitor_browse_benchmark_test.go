package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"
)

// Only connect to this test's fresh Chrome profile and exact loopback page.
// The browser runner retains its own session for navigation and teardown.
func monitorBrowseMeter(ctx context.Context, profile, page string) (func() (map[string]float64, error), error) {
	client, err := connectFrontendBrowserCDP(ctx, profile)
	if err != nil {
		return nil, err
	}
	var list struct {
		TargetInfos []struct{ TargetID, Type, URL string }
	}
	if err := client.call(ctx, "", "Target.getTargets", struct{}{}, &list); err != nil {
		return nil, err
	}
	var id string
	for _, item := range list.TargetInfos {
		if item.Type == "page" && item.URL == page {
			if id != "" {
				return nil, errFrontendBrowserCDPIdentity
			}
			id = item.TargetID
		}
	}
	if id == "" {
		return nil, errFrontendBrowserCDPIdentity
	}
	var session struct{ SessionID string }
	if err := client.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": id, "flatten": true}, &session); err != nil {
		return nil, err
	}
	if session.SessionID == "" {
		return nil, errFrontendBrowserCDPIdentity
	}
	if err := client.call(ctx, session.SessionID, "Performance.enable", struct{}{}, nil); err != nil {
		return nil, err
	}
	return func() (map[string]float64, error) {
		var data struct {
			Metrics []struct {
				Name  string
				Value float64
			}
		}
		if err := client.call(ctx, session.SessionID, "Performance.getMetrics", struct{}{}, &data); err != nil {
			return nil, err
		}
		values := make(map[string]float64)
		for _, m := range data.Metrics {
			values[m.Name] = m.Value
		}
		if values["JSHeapUsedSize"] <= 0 {
			return nil, errors.New("missing renderer heap sample")
		}
		return values, nil
	}, nil
}

// TOSUB2_BROWSE_BASELINE=1 is only for running this identical fixture against
// the old UI. It requires exactly twenty inadvertent PUTs instead of zero.
// No console, scheduler, credentials, or remote integration is instantiated.
func TestFrontendMonitorBrowseInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "monitor-browse.jsx")
	profile := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	meterCtx, stopMeter := context.WithCancel(ctx)
	defer stopMeter()
	done := make(chan struct{})
	var mu sync.Mutex
	var result struct {
		Failed         int
		DOMUS, FrameUS []int
	}
	var total, initial struct{ GET, PUT, TargetGET, SelectorGET int }
	var meter func() (map[string]float64, error)
	var before, after map[string]float64
	var fixtureErr error
	type targetChoice struct {
		Target   string `json:"target"`
		Revision int    `json:"revision"`
	}
	selection := targetChoice{"cpa", 1}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; object-src 'none'")
		w.Header().Set("Cache-Control", "no-store")
		select {
		case <-done:
			w.WriteHeader(http.StatusGone)
			return
		default:
		}
		decode := func(out any) bool {
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
			d.DisallowUnknownFields()
			return d.Decode(out) == nil && d.Decode(new(any)) == io.EOF
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><iframe width="1280" height="850" title="Synthetic viewport" src="/fixture#inventory"></iframe>`)
			return
		case "GET /fixture":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="/app.css"><div id="root"></div><script src="/app.js"></script>`)
			return
		case "GET /app.js", "GET /app.css":
			name := r.URL.Path[1:]
			w.Header().Set("Content-Type", map[string]string{"app.js": "application/javascript", "app.css": "text/css"}[name])
			_, _ = w.Write(assets[name])
			return
		case "GET /favicon.ico":
			w.WriteHeader(http.StatusNoContent)
			return
		case "POST /begin":
			if meter != nil {
				fixtureErr = errors.New("duplicate measurement")
			} else {
				initial = total
				meter, fixtureErr = monitorBrowseMeter(meterCtx, profile, server.URL+"/")
				if fixtureErr == nil {
					before, fixtureErr = meter()
				}
			}
			if fixtureErr == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		case "POST /capture":
			if !decode(&result) || meter == nil {
				fixtureErr = errors.New("missing or malformed timing capture")
			} else {
				after, fixtureErr = meter()
			}
			stopMeter()
			w.WriteHeader(http.StatusNoContent)
			close(done)
			return
		case "GET /api/bootstrap":
			io.WriteString(w, `{"token":"synthetic","features":{"credentialInventory":true,"accountSummary":true,"protectedIntegrationSettings":true}}`)
		case "GET /api/integration-settings/proxy", "GET /api/integration-settings/sub2api", "GET /api/integration-settings/mail", "GET /api/integration-settings/sms":
			fmt.Fprintf(w, `{"version":1,"scope":%q,"revision":0,"config":null,"credentialPersistence":"plaintext","verified":true,"applied":false}`, r.URL.Path[len("/api/integration-settings/"):])
		case "GET /api/account-summary":
			io.WriteString(w, `{"total":0}`)
		case "GET /api/account-insights/settings":
			io.WriteString(w, `{"schemaVersion":1,"revision":1,"enabled":false,"automatic":false,"intervalMinutes":5,"includeResetCredits":false,"excludedAccountIds":[]}`)
		case "GET /api/inventory/items":
			io.WriteString(w, `{"items":[],"total":0,"counts":{},"page":1,"pageSize":25}`)
		case "GET /api/inventory/automatic-target":
			total.SelectorGET++
			_ = json.NewEncoder(w).Encode(selection)
		case "GET /api/inventory/targets/cpa", "GET /api/inventory/targets/sub2api":
			total.TargetGET++
			n := map[string]int{"/api/inventory/targets/cpa": 11, "/api/inventory/targets/sub2api": 22}[r.URL.Path]
			fmt.Fprintf(w, `{"policy":{"revision":1,"enabled":false,"countEnabled":true,"targetCount":%d,"intervalMinutes":5,"roundLimit":5,"totalLimit":100,"thresholdPercent":30,"cleanupLimit":5},"connection":{"configured":false,"revision":"synthetic"}}`, n)
		case "PUT /api/inventory/automatic-target":
			total.PUT++
			var next targetChoice
			if decode(&next) && next.Revision == selection.Revision && next.Target != selection.Target && (next.Target == "cpa" || next.Target == "sub2api") {
				next.Revision++
				selection = next
				_ = json.NewEncoder(w).Encode(selection)
				return
			}
			fixtureErr = errors.New("invalid synthetic selector write")
		default:
			fixtureErr = errors.New("unapproved fixture request")
		}
		if fixtureErr != nil {
			w.WriteHeader(http.StatusBadRequest)
			close(done)
			return
		}
		total.GET++
	})
	browser, err := runFrontendBrowserPaced(ctx, frontendBrowserPacedOptions{
		Executable: *uploadBrowser, Profile: profile, URL: server.URL + "/", Terminal: done,
		RealTime: true, Stdout: &protectedBrowserOutput{}, Stderr: &protectedBrowserOutput{},
	})
	mu.Lock()
	defer mu.Unlock()
	if err != nil || fixtureErr != nil || result.Failed != 0 || browser.GrantedMS != 0 || browser.ExpiredMS != 0 {
		t.Fatalf("isolated browse phase=%d browser=%v fixture=%v counts=%+v", result.Failed, err, fixtureErr, total)
	}
	wantPUT := 0
	if os.Getenv("TOSUB2_BROWSE_BASELINE") == "1" {
		wantPUT = 20
	}
	if initial.PUT != 0 || total.PUT != wantPUT || selection.Target != "cpa" || len(result.DOMUS) != 20 || len(result.FrameUS) != 20 {
		t.Fatalf("unexpected writes or incomplete browse initial=%+v total=%+v", initial, total)
	}
	if total.TargetGET-initial.TargetGET != 20 || total.SelectorGET-initial.SelectorGET != wantPUT || total.GET-initial.GET != 20+wantPUT {
		t.Fatalf("unexpected reads during target browsing initial=%+v total=%+v", initial, total)
	}
	for i, dom := range result.DOMUS {
		if dom < 0 || result.FrameUS[i] < dom || result.FrameUS[i] > 5_000_000 {
			t.Fatal("invalid timing pair")
		}
	}
	// Nearest-rank percentiles. Frame is the next animation-frame callback
	// after DOM readiness, not a physical display timestamp. Heap samples
	// include uncollected objects, so the difference is not an allocation rate.
	// Chrome reports CPU and duration counters in seconds for the renderer.
	ranks := func(values []int) []int {
		sorted := slices.Sorted(slices.Values(values))
		return []int{sorted[9], sorted[18]}
	}
	out := map[string]any{
		"samples": result, "domP50P95US": ranks(result.DOMUS), "frameP50P95US": ranks(result.FrameUS),
		"initial": initial, "total": total, "browseGET": total.GET - initial.GET,
		"heapBytes": []float64{before["JSHeapUsedSize"], after["JSHeapUsedSize"]},
	}
	for _, name := range []string{"LayoutCount", "RecalcStyleCount", "ThreadTime", "ProcessTime", "TaskDuration", "ScriptDuration", "Timestamp"} {
		if v, ok := before[name]; ok && after[name] >= v {
			out[name] = after[name] - v
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("monitor-browse %s", raw)
}
