package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/replenish"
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

// Twenty target changes in production React must leave settings untouched.
func TestFrontendUnifiedMonitorBrowseInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "monitor-unified-browse.jsx")
	s := newManualInventoryTestServer(t)
	s.cfg.Host = "127.0.0.1"
	var remoteCalls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		remoteCalls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer remote.Close()
	configureInventorySub2(t, s, remote.URL, fixtureScopedKey, 7)
	saveCPAFixture(t, s, remote.URL)
	for _, target := range []string{"sub2api", "cpa"} {
		p := replenish.DefaultPolicyForTarget(target)
		p.ConfigRevision = s.inventoryConnection(target).Revision
		p.TargetCount = map[string]int{"cpa": 11, "sub2api": 22}[target]
		saveInventoryPolicyV3(t, s, target, false, p)
	}
	savedPolicy, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	profile := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	meterCtx, stopMeter := context.WithCancel(ctx)
	defer stopMeter()
	done := make(chan struct{})
	var mu sync.Mutex
	var result struct {
		Failed         int
		Error          string
		DOMUS, FrameUS []int
	}
	type requestCounts struct {
		GET, POST, PUT, TargetGET, MonitorGET, SelectorGET int
	}
	var total, initial requestCounts
	allHTTP := make(map[string]int)
	var initialHTTP map[string]int
	var meter func() (map[string]float64, error)
	var before, after map[string]float64
	var fixtureErr error
	handler := s.Handler()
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
		key := r.Method + " " + r.URL.Path
		allHTTP[key]++
		if strings.HasPrefix(r.URL.Path, "/api/") {
			switch r.Method {
			case http.MethodGet:
				total.GET++
			case http.MethodPost:
				total.POST++
			case http.MethodPut:
				total.PUT++
			default:
				fixtureErr = errors.New("unexpected API method during browsing")
			}
			switch r.URL.Path {
			case "/api/pool-monitor":
				total.MonitorGET++
			case "/api/inventory/automatic-target":
				total.SelectorGET++
			case "/api/inventory/targets/cpa", "/api/inventory/targets/sub2api":
				total.TargetGET++
			}
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			handler.ServeHTTP(w, r)
			return
		}
		switch key {
		case "GET /":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><iframe width="1280" height="850" title="Synthetic viewport" src="/fixture#monitor"></iframe>`)
		case "GET /fixture":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="/app.css"><div id="root"></div><script src="/app.js"></script>`)
		case "GET /app.js", "GET /app.css":
			name := r.URL.Path[1:]
			w.Header().Set("Content-Type", map[string]string{"app.js": "application/javascript", "app.css": "text/css"}[name])
			_, _ = w.Write(assets[name])
		case "GET /favicon.ico":
			w.WriteHeader(http.StatusNoContent)
		case "POST /begin":
			if meter != nil {
				fixtureErr = errors.New("duplicate measurement")
			} else {
				initial = total
				initialHTTP = make(map[string]int, len(allHTTP))
				for k, n := range allHTTP {
					initialHTTP[k] = n
				}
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
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			d.DisallowUnknownFields()
			if d.Decode(&result) != nil || d.Decode(new(any)) != io.EOF || meter == nil {
				fixtureErr = errors.New("missing or malformed timing capture")
			} else {
				after, fixtureErr = meter()
			}
			stopMeter()
			w.WriteHeader(http.StatusNoContent)
			close(done)
			return
		default:
			fixtureErr = errors.New("unexpected fixture request")
		}
		if fixtureErr != nil {
			w.WriteHeader(http.StatusBadRequest)
			close(done)
		}
	})
	browser, err := runFrontendBrowserPaced(ctx, frontendBrowserPacedOptions{
		Executable: *uploadBrowser, Profile: profile, URL: server.URL + "/", Terminal: done,
		RealTime: true, Stdout: &protectedBrowserOutput{}, Stderr: &protectedBrowserOutput{},
	})
	mu.Lock()
	defer mu.Unlock()
	if err != nil || fixtureErr != nil || result.Failed != 0 || browser.GrantedMS != 0 || browser.ExpiredMS != 0 {
		t.Fatalf("unified browse phase=%d issue=%s browser=%v fixture=%v counts=%+v", result.Failed, result.Error, err, fixtureErr, total)
	}
	if total.POST != 0 || total.PUT != 0 || remoteCalls.Load() != 0 || len(result.DOMUS) != 20 || len(result.FrameUS) != 20 {
		t.Fatalf("unexpected writes/upstream calls or incomplete browsing initial=%+v total=%+v upstream=%d", initial, total, remoteCalls.Load())
	}
	if total.TargetGET-initial.TargetGET != 20 || total.SelectorGET != 0 || total.GET-initial.GET != 20 || total.MonitorGET-initial.MonitorGET != 0 {
		t.Fatalf("unexpected reads during target browsing initial=%+v total=%+v", initial, total)
	}
	currentPolicy, err := os.ReadFile(s.poolMonitorFile())
	if err != nil || !bytes.Equal(savedPolicy, currentPolicy) {
		t.Fatal("browsing changed the saved destination or policies", err)
	}
	for i, dom := range result.DOMUS {
		if dom < 0 || result.FrameUS[i] < dom || result.FrameUS[i] > 5_000_000 {
			t.Fatal("invalid timing pair")
		}
	}
	// Identical nearest-rank definitions to the historical meter. Frame is the
	// next animation callback, not a physical display timestamp. Heap includes
	// uncollected objects; its difference is not an allocation measurement.
	ranks := func(values []int) []int {
		sorted := slices.Sorted(slices.Values(values))
		return []int{sorted[9], sorted[18]}
	}
	browseHTTP := make(map[string]int)
	for key, n := range allHTTP {
		if n > initialHTTP[key] {
			browseHTTP[key] = n - initialHTTP[key]
		}
	}
	out := map[string]any{
		"samples": result, "domP50P95US": ranks(result.DOMUS), "frameP50P95US": ranks(result.FrameUS),
		"initial": initial, "total": total, "browseGET": total.GET - initial.GET,
		"httpTotal": allHTTP, "httpDuringBrowse": browseHTTP, "upstreamCalls": remoteCalls.Load(),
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
	t.Logf("monitor-unified-browse %s", raw)
}
