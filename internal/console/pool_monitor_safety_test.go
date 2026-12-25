package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

func writeSafetyDocument(t *testing.T, path string, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Write(t.Context(), path, data); err != nil {
		t.Fatal(err)
	}
	return data
}

func safetyInventoryPolicy(t *testing.T, s *Server, target string, enabled, cleanup bool) (string, []byte) {
	t.Helper()
	p := replenish.DefaultPolicyForTarget(target)
	p.Enabled, p.CleanupEnabled, p.Revision, p.RefreshEnabled = enabled, cleanup, 18, true
	p.ConfigRevision = "private-synthetic-config"
	path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", target, "policy.json")
	data := writeSafetyDocument(t, path, map[string]any{"Schema": 7, "Policy": p})
	// A malformed file would not prove that a valid independent policy
	// cannot grant permission when the unified authority is missing.
	standalone, err := replenish.New(s.cfg.OutputRoot, nil, replenish.Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
	defer standalone.Close(context.Background())
	if got, err := standalone.ExportPolicy(target); err != nil || got != p {
		t.Fatal("standalone control fixture was not readable", target, err)
	}
	return path, data
}

func readMonitorSafety(t *testing.T, s *Server) monitorSafety {
	t.Helper()
	reply := frontendRequest(s, http.MethodGet, "/api/pool-monitor", nil, s.token)
	var state struct{ Safety *monitorSafety }
	if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &state) != nil || state.Safety == nil || bytesContainSecret(reply.Body.Bytes()) || strings.Contains(reply.Body.String(), "private-synthetic-config") {
		t.Fatal("missing or unredacted safety projection", reply.Code)
	}
	return *state.Safety
}

func retiredMonitorDocument(t *testing.T, s *Server, version int, target string) []byte {
	t.Helper()
	legacy := map[string]any{
		"version": version, "revision": 2, "target": target, "enabled": true,
		"excludedPlanTypes": []string{}, "cooldownMinutes": 5, "intervalMinutes": 5,
	}
	if version == 2 {
		policies := s.poolMonitor.clone().InventoryPolicies
		p := policies[target]
		p.Enabled, p.CleanupEnabled, p.Revision = true, true, 18
		policies[target] = p
		legacy["mode"], legacy["inventoryTarget"], legacy["inventoryTargetRevision"] = "inventory", target, 2
		legacy["inventoryPolicies"] = policies
	}
	return writeSafetyDocument(t, s.poolMonitorFile(), legacy)
}

func TestMonitorInterlockRejectsRetiredPoliciesBeforeAndAfterRestart(t *testing.T) {
	for _, version := range []int{1, 2} {
		for _, target := range []string{"cpa", "sub2api"} {
			t.Run(fmt.Sprintf("v%d/%s", version, target), func(t *testing.T) {
				s, _ := sharedMonitorFixture(t)
				var calls atomic.Int32
				remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(http.StatusForbidden) }))
				defer remote.Close()
				connectSharedMonitors(t, s, remote.URL, remote.URL)
				stale := pipelinePoolPolicyBody(t, s, target, true)
				path, original := safetyInventoryPolicy(t, s, target, true, true)
				file := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "automatic-target.json")
				selected := writeSafetyDocument(t, file, map[string]any{"schema": 1, "target": target, "revision": 11})
				before := retiredMonitorDocument(t, s, version, target)
				s.initializePoolMonitor()
				verify := func(s *Server) {
					t.Helper()
					if safety := readMonitorSafety(t, s); safety.Reason != "account_unconfirmed" || !safety.SaveBlocked {
						t.Fatal("retired settings did not block automation and publication", safety)
					}
					if w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", stale, s.token); w.Code != http.StatusConflict {
						t.Fatal("replaced unreadable settings from a stale editor", w.Code)
					}
					if w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", map[string]any{"revision": 2}, s.token); w.Code != http.StatusConflict {
						t.Fatal("old check escaped interlock", w.Code)
					}
					for _, endpoint := range []string{"/api/inventory/automatic-target", "/api/" + target + "/monitor/check"} {
						method := http.MethodPost
						if endpoint == "/api/inventory/automatic-target" {
							method = http.MethodGet
						}
						if w := frontendRequest(s, method, endpoint, nil, s.token); w.Code != http.StatusNotFound {
							t.Fatal("retired endpoint reachable", endpoint, w.Code)
						}
					}
					if err := s.poolPipeline.Tick(t.Context()); !errors.Is(err, errMonitorInterlock) {
						t.Fatal("scheduler did not report the unconfirmed authority", err)
					}
					if _, err := s.replenish.Act(t.Context(), target, "auto-maintain", "blocked-auto-0001", 18, "private-synthetic-config"); !errors.Is(err, replenish.ErrPaused) {
						t.Fatal("retired inventory request was not stopped", err)
					}
					if _, n, err := s.replenish.Runs(target, "", 1, 15); err != nil || n != 0 || calls.Load() != 0 {
						t.Fatal("rejected work produced a receipt or network traffic", n, err, calls.Load())
					}
				}
				verify(s)
				restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
				defer restored.Close()
				verify(restored)
				for name, expected := range map[string][]byte{file: selected, path: original, s.poolMonitorFile(): before} {
					data, err := os.ReadFile(name)
					if err != nil || !bytes.Equal(data, expected) {
						t.Fatal("refusal or restart changed saved state", filepath.Base(name))
					}
				}
			})
		}
	}
}

func TestMonitorInterlockDrainAndReadFailures(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	// Refresh alone is not an independent automatic task. Preserve it in the
	// unified snapshot before holding the two independent account leases.
	path, _ := safetyInventoryPolicy(t, s, "sub2api", false, false)
	start := repairAdmissionBody(t, s, "cpa")
	policy := start["inventoryPolicy"].(replenish.Policy)
	policy.RefreshEnabled = true
	start["inventoryPolicy"] = policy
	applyPoolV3(t, s, start)
	ctx := t.Context()
	if active, known := readMonitorSafety(t, s).Inventory.AutomaticIntent(); !known || active {
		t.Fatal("independent refresh switch scheduled work")
	}
	account, err := s.guardAccountMonitor(ctx, "cpa")
	if err != nil {
		t.Fatal(err)
	}
	defer account()
	worker, err := s.guardAccountMonitor(ctx, "cpa")
	if err != nil {
		t.Fatal(err)
	}
	defer worker()
	inventoryBody := pipelinePoolPolicyBody(t, s, "sub2api", true)
	p := inventoryBody["inventoryPolicy"].(replenish.Policy)
	p.CleanupEnabled = true
	inventoryBody["inventoryPolicy"] = p
	before, _ := os.ReadFile(s.poolMonitorFile())
	expectBusy := func(body map[string]any) {
		t.Helper()
		w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
		after, _ := os.ReadFile(s.poolMonitorFile())
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"busy"`) || !bytes.Equal(before, after) {
			t.Fatal("switch canceled a lease holder or changed saved state", w.Code)
		}
	}
	expectBusy(inventoryBody)
	account()
	// Ending the inspection must not drop its independent worker's lease.
	expectBusy(inventoryBody)
	worker()
	applyUnifiedPool(t, s, inventoryBody)
	inventoryLease, err := s.guardInventoryMonitor(ctx, "sub2api")
	if err != nil {
		t.Fatal(err)
	}
	defer inventoryLease()
	before, _ = os.ReadFile(s.poolMonitorFile())
	accountBody := repairAdmissionBody(t, s, "sub2api")
	expectBusy(accountBody)
	inventoryLease()
	applyUnifiedPool(t, s, accountBody)
	release, err := s.guardAccountMonitor(ctx, "sub2api")
	if err != nil {
		t.Fatal(err)
	}
	release()
	// Changing an independent policy file must have no effect on v3.
	if err := privatefile.Write(ctx, path, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if readMonitorSafety(t, s).Reason != "" {
		t.Fatal("legacy document still controls unified policy")
	}
	if err := privatefile.Write(ctx, s.poolMonitorFile(), []byte("{")); err != nil {
		t.Fatal(err)
	}
	if readMonitorSafety(t, s).Reason != "account_unconfirmed" {
		t.Fatal("damaged authority did not stop admission")
	}
	for _, inventory := range []bool{false, true} {
		if end, err := s.guardMonitor(ctx, "sub2api", inventory); err == nil {
			end()
			t.Fatal("damaged authority admitted work", inventory)
		}
	}
}

func TestMonitorInterlockRejectsUnconfirmedFileAndAmbiguousJSON(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	applyPoolV3(t, s, repairAdmissionBody(t, s, "sub2api"))
	raw, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{
		[]byte("{"), append(bytes.Clone(raw), []byte("{}")...),
		bytes.Replace(raw, []byte(`"enabled": true`), []byte(`"enabled": false, "Enabled": true`), 1),
		bytes.Replace(raw, []byte(`"revision": 1`), []byte(`"revision": 2`), 1),
	} {
		if err := privatefile.Write(t.Context(), s.poolMonitorFile(), data); err != nil {
			t.Fatal(err)
		}
		if readMonitorSafety(t, s).Reason != "account_unconfirmed" {
			t.Fatal("changed disk state was trusted")
		}
		if end, err := s.guardAccountMonitor(t.Context(), "sub2api"); err == nil {
			end()
			t.Fatal("changed file passed guard")
		}
	}
	if err := privatefile.Write(t.Context(), s.poolMonitorFile(), raw); err != nil {
		t.Fatal(err)
	}
	if readMonitorSafety(t, s).Reason != "" {
		t.Fatal("valid document not recognized")
	}
	body, err := json.Marshal(pipelinePoolPolicyBody(t, s, "sub2api", false))
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{`"Enabled":true,`, `"enabled":true,`, `"revision":1,`} {
		r := httptest.NewRequest(http.MethodPost, "/api/pool-monitor", strings.NewReader("{"+extra+string(body[1:])))
		r.Host = "127.0.0.1"
		r.Header.Set("X-Console-Token", s.token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatal("ambiguous request accepted", w.Code)
		}
	}
	after, err := os.ReadFile(s.poolMonitorFile())
	if err != nil || !bytes.Equal(raw, after) {
		t.Fatal("ambiguous input overwrote the policy")
	}
}

func TestMonitorInterlockConcurrentSaveAndUnknownCommit(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	body := pipelinePoolPolicyBody(t, s, "cpa", false)
	var wg sync.WaitGroup
	var ok, conflicts atomic.Int32
	for range 16 {
		wg.Go(func() {
			w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
			switch w.Code {
			case http.StatusOK:
				ok.Add(1)
			case http.StatusConflict:
				conflicts.Add(1)
			default:
				t.Error("unexpected status", w.Code)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 1 || conflicts.Load() != 15 || s.poolMonitor.Revision != 1 {
		t.Fatal(ok.Load(), conflicts.Load(), s.poolMonitor.Revision)
	}
	safetyInventoryPolicy(t, s, "sub2api", true, false)
	s.poolMonitorWrite = func(ctx context.Context, path string, data []byte) error {
		if err := privatefile.Write(ctx, path, data); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "sub2api", false), s.token)
	if w.Code != 503 || readMonitorSafety(t, s).Reason != "account_unconfirmed" {
		t.Fatal("uncertain commit lost its pause", w.Code)
	}
	if end, err := s.guardInventoryMonitor(t.Context(), "sub2api"); err == nil {
		end()
		t.Fatal("uncertain replacement opened inventory admission")
	}
	for _, id := range []string{"unconfirmed-account", observationCredentialFixture} {
		if end, err := s.guardAutomaticObservation(t.Context(), id); err == nil || end != nil {
			if end != nil {
				end()
			}
			t.Fatal("uncertain replacement admitted an independent observation", id)
		}
	}
	s.poolMonitorWrite = nil
	applyUnifiedPool(t, s, pipelinePoolPolicyBody(t, s, "sub2api", false))
	if readMonitorSafety(t, s).Reason != "" {
		t.Fatal("manual confirmation not recognized")
	}
}

func TestMonitorHistoryIsAuthenticatedLocalAndRedacted(t *testing.T) {
	s := localReadConsole(t, 17, 0)
	const endpoint = "/api/inventory/run-summary?target=sub2api&page=1&pageSize=15"
	request := func(method, path, token, validator string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Host = "127.0.0.1"
		r.Header.Set("X-Console-Token", token)
		r.Header.Set("X-Inventory-Validate", "1")
		if validator != "" {
			r.Header.Set("If-None-Match", validator)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	w := request("GET", endpoint, s.token, "")
	var page struct {
		Items  []monitorHistoryRow
		Target string
		Total  int
	}
	etag := w.Header().Get("ETag")
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || etag == "" || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 15 || page.Target != "sub2api" || page.Total != 17 || page.Items[0].Kind != "inspection" || page.Items[0].FinishedAt.IsZero() || !page.Items[0].At.Equal(time.Unix(1700000016, 0)) {
		t.Fatal("inconsistent overview", w.Code)
	}
	for _, forbidden := range []string{"local-0", "operationId", "email", "credentials", "configRevision", "policySnapshot", "observation", "plan_ready"} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Fatal("private detail in summary", forbidden)
		}
	}
	if r := request("GET", endpoint, s.token, etag); r.Code != 304 || r.Body.Len() != 0 {
		t.Fatal("unvalidated response", r.Code)
	}
	if r := request("GET", endpoint, "untrusted", etag); r.Code != 403 {
		t.Fatal("validator bypassed authentication", r.Code)
	}
	if r := request("POST", endpoint, s.token, ""); r.Code != 405 {
		t.Fatal("summary accepted write", r.Code)
	}
	for _, path := range []string{endpoint + "&target=cpa", endpoint + "&operationId=local-00000000", strings.Replace(endpoint, "sub2api", "all", 1), strings.Replace(endpoint, "page=1", "page=0", 1)} {
		if r := request("GET", path, s.token, ""); r.Code != 400 {
			t.Fatal("invalid scope", path, r.Code)
		}
	}
}

func TestMonitorInterlockRefusesStaleDiskAndUnverifiedCommit(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	body := pipelinePoolPolicyBody(t, s, "cpa", false)
	send := func() *httptest.ResponseRecorder {
		return frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	}
	original, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{
		"same revision":   bytes.Replace(original, []byte(`"intervalMinutes": 5`), []byte(`"intervalMinutes": 9`), 1),
		"higher revision": bytes.Replace(original, []byte(`"revision": 0`), []byte(`"revision": 1`), 1),
		"partial":         []byte(`{"enabled":false}`),
		"oversize":        bytes.Repeat([]byte(" "), (256<<10)+1),
		"gone":            nil,
	} {
		t.Run(name, func(t *testing.T) {
			if content == nil {
				if err := os.Remove(s.poolMonitorFile()); err != nil {
					t.Fatal(err)
				}
			} else if err := privatefile.Write(t.Context(), s.poolMonitorFile(), content); err != nil {
				t.Fatal(err)
			}
			if !readMonitorSafety(t, s).SaveBlocked || send().Code != http.StatusConflict || s.poolMonitor.Revision != 0 {
				t.Fatal("external replacement did not block a stale save")
			}
			after, err := os.ReadFile(s.poolMonitorFile())
			if content == nil && !errors.Is(err, os.ErrNotExist) || content != nil && (err != nil || !bytes.Equal(after, content)) {
				t.Fatal("attempt to save changed an unconfirmed file")
			}
			if err := privatefile.Write(t.Context(), s.poolMonitorFile(), original); err != nil {
				t.Fatal(err)
			}
		})
	}
	// A mock successful return without durable replacement is not a commit.
	s.poolMonitorWrite = func(context.Context, string, []byte) error { return nil }
	w := send()
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"outcome":"unknown"`) || !readMonitorSafety(t, s).SaveBlocked {
		t.Fatal("unconfirmed readback was reported as success", w.Code)
	}
	if current, err := os.ReadFile(s.poolMonitorFile()); err != nil || !bytes.Equal(current, original) {
		t.Fatal("failed confirmation retried the write or modified the file")
	}
}

func TestMonitorInterlockMultipleInstancesDoNotOverwrite(t *testing.T) {
	first := localReadConsole(t, 0, 0)
	second := NewServer(first.cfg, first.jobs, embed.FS{}, nil, first.monitorVault)
	defer second.Close()
	if second.poolMonitorError != "" || first.poolMonitorError != "" {
		t.Fatal("invalid fixture")
	}
	entered, finish := make(chan struct{}), make(chan struct{})
	first.poolMonitorWrite = func(ctx context.Context, path string, data []byte) error {
		close(entered)
		select {
		case <-finish:
			return privatefile.Write(ctx, path, data)
		case <-time.After(5 * time.Second):
			return context.DeadlineExceeded
		}
	}
	// Both editors read before either process begins its transaction. Reading
	// a new editor draft after another process commits would mask stale-client
	// protection, and a stale process must not synthesize a repaired snapshot.
	bodies := map[*Server]map[string]any{
		first:  pipelinePoolPolicyBody(t, first, "cpa", false),
		second: pipelinePoolPolicyBody(t, second, "cpa", false),
	}
	send := func(s *Server) int {
		return frontendRequest(s, http.MethodPost, "/api/pool-monitor", bodies[s], s.token).Code
	}
	result := make(chan int, 1)
	go func() { result <- send(first) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("writer never entered")
	}
	during := send(second)
	close(finish)
	if status := <-result; status != 200 || during != 409 || send(second) != 409 || !readMonitorSafety(t, second).SaveBlocked {
		t.Fatal("writers overrode another instance", status, during)
	}
}

func TestMonitorInterlockRefusesNonPrivateFilesAndLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions and symlink fixture")
	}
	s := localReadConsole(t, 0, 0)
	path := s.poolMonitorFile()
	body := pipelinePoolPolicyBody(t, s, "cpa", false)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	blocked := func() {
		t.Helper()
		view := readMonitorSafety(t, s)
		r := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
		if !view.SaveBlocked || view.Reason != "account_unconfirmed" || r.Code != http.StatusConflict {
			t.Fatal("insecure file accepted", view.Reason, r.Code)
		}
		if data, err := os.ReadFile(path); err != nil || !bytes.Equal(before, data) {
			t.Fatal("insecure file replaced or modified", err)
		}
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	blocked()
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".original", path); err != nil {
		t.Fatal(err)
	}
	blocked()
	if dest, err := os.Readlink(path); err != nil || dest != path+".original" {
		t.Fatal("save replaced a link", err)
	}
}

func TestMonitorHistoryRejectsBrokenProjection(t *testing.T) {
	const path = "/api/inventory/run-summary?target=sub2api&page=1&pageSize=15"
	s := localReadConsole(t, 1, 0)
	for _, field := range []string{"page=1", "pageSize=15"} {
		url := strings.Replace(path, field, strings.Split(field, "=")[0]+"=", 1)
		if w := frontendRequest(s, http.MethodGet, url, nil, s.token); w.Code != 400 {
			t.Fatal("empty explicit page field accepted", field, w.Code)
		}
	}
	at := time.Unix(1700000000, 0).UTC()
	file := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", "local-00000000.json")
	for _, row := range []replenish.Run{{At: at, Pending: -1}, {At: time.Time{}}, {At: at, FinishedAt: at.Add(-time.Hour)}} {
		row.Schema, row.OperationID, row.Target, row.Action = 1, "local-00000000", "sub2api", "private-synthetic"
		writeSafetyDocument(t, file, row)
		w := frontendRequest(s, http.MethodGet, path, nil, s.token)
		if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "private-synthetic") || strings.Contains(w.Body.String(), "local-0000") {
			t.Fatal("unverified history exposed or projected as valid", w.Code)
		}
	}
}
