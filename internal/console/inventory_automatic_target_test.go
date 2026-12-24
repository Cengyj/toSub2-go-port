package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

const inventoryAutomaticTargetPath = "/api/inventory/automatic-target"

func TestInventoryAutomaticTargetHTTP(t *testing.T) {
	s := newManualInventoryTestServer(t)
	const path = inventoryAutomaticTargetPath
	request := func(method string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return frontendRequest(s, method, path, body, "test")
	}
	check := func(reply *httptest.ResponseRecorder, target string, revision int64) {
		t.Helper()
		var value struct {
			Target   *string `json:"target"`
			Revision *int64  `json:"revision"`
		}
		if reply.Code != http.StatusOK || !strings.Contains(reply.Header().Get("Cache-Control"), "no-store") || json.Unmarshal(reply.Body.Bytes(), &value) != nil ||
			value.Target == nil || *value.Target != target || value.Revision == nil || *value.Revision != revision {
			t.Fatalf("expected target %q revision %d; got HTTP %d %s", target, revision, reply.Code, reply.Body)
		}
	}
	change := func(target string, revision int64) map[string]any {
		return map[string]any{"target": target, "revision": revision}
	}
	check(request(http.MethodGet, nil), "", 0)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		reply := frontendRequest(s, method, path, change("cpa", 0), "wrong-token")
		if reply.Code != http.StatusForbidden || !strings.Contains(reply.Body.String(), "console_unauthorized") {
			t.Fatalf("unauthenticated %s: HTTP %d", method, reply.Code)
		}
	}
	foreign := httptest.NewRequest(http.MethodPut, path, strings.NewReader(`{"target":"cpa","revision":0}`))
	foreign.Host = "127.0.0.1"
	foreign.Header.Set("X-Console-Token", "test")
	foreign.Header.Set("Origin", "https://foreign.example.invalid")
	blocked := httptest.NewRecorder()
	s.Handler().ServeHTTP(blocked, foreign)
	if blocked.Code != http.StatusForbidden || !strings.Contains(blocked.Body.String(), "console_origin_denied") {
		t.Fatal("cross-origin target change reached admission", blocked.Code)
	}
	for _, invalid := range []any{map[string]any{"target": "cpa"}, map[string]any{"revision": 0},
		map[string]any{"target": "sub2api", "revision": nil}, change("sub2api", -1), change("", 0), change("all", 0)} {
		if reply := request(http.MethodPut, invalid); reply.Code != http.StatusBadRequest {
			t.Fatal("invalid automatic target selection accepted", reply.Code)
		}
	}
	check(request(http.MethodGet, nil), "", 0)
	check(request(http.MethodPut, change("cpa", 0)), "cpa", 1)
	check(request(http.MethodPut, change("cpa", 0)), "cpa", 1) // Replay after a lost acknowledgement.
	check(request(http.MethodPut, change("cpa", 1)), "cpa", 1)
	if stale := request(http.MethodPut, change("sub2api", 0)); stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "revision_changed") {
		t.Fatal("stale switch did not report conflict", stale.Code, stale.Body)
	}
	maintenance := func(enabled bool, revision int) {
		t.Helper()
		reply := frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": enabled, "revision": revision}, "test")
		if reply.Code != http.StatusOK {
			t.Fatal("maintenance change failed", reply.Code)
		}
	}
	maintenance(true, 0)
	if reply := request(http.MethodPut, change("sub2api", 1)); reply.Code != http.StatusServiceUnavailable ||
		!strings.Contains(reply.Body.String(), "MAINTENANCE_ACTIVE") || !strings.Contains(reply.Body.String(), "not_accepted") {
		t.Fatal("target switch crossed maintenance", reply.Code, reply.Body)
	}
	check(request(http.MethodGet, nil), "cpa", 1)
	maintenance(false, 1)
	check(request(http.MethodPut, change("sub2api", 1)), "sub2api", 2)
	if err := s.replenish.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.initializeInventory()
	check(request(http.MethodGet, nil), "sub2api", 2)
}

func TestInventoryAutomaticTargetUnreadablePreservesLocalAccess(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "unreadable-target")
	file := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "automatic-target.json")
	const damaged = `{"target":"cpa",`
	if err := os.WriteFile(file, []byte(damaged), 0600); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		reply := frontendRequest(s, method, inventoryAutomaticTargetPath, map[string]any{"target": "sub2api", "revision": 0}, "test")
		var issue struct{ Code, Error, Outcome string }
		if reply.Code != http.StatusServiceUnavailable || json.Unmarshal(reply.Body.Bytes(), &issue) != nil ||
			issue.Code != "automatic_target_unreadable" || !strings.Contains(issue.Error, "inventory-control-v1/automatic-target.json") ||
			method == http.MethodPut && issue.Outcome != "not_accepted" {
			t.Fatal("automatic target failure lost its diagnostic or admission outcome", method, reply.Code, issue)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != damaged {
		t.Fatal("reading or saving replaced the damaged selection", err)
	}
	if download := frontendRequest(s, http.MethodGet, "/api/inventory/items/"+item.ID+"/download", nil, "test"); download.Code != http.StatusOK {
		t.Fatal("unreadable target blocked local material", download.Code)
	}
}

func TestInventoryAutomaticTargetSwitchKeepsOldSchedulerOff(t *testing.T) {
	s := newManualInventoryTestServer(t)
	ctx := t.Context()
	stock := importManualSub2Credential(t, s, "switch-target")
	var cpaReads, subReads atomic.Int32
	subEntered := make(chan struct{})
	cpa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v8/management/credentials" {
			t.Error("unexpected CPA request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		cpaReads.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "page_size": 100, "total": 0, "has_more": false,
			"observed_at": time.Now().UTC().Format(time.RFC3339Nano), "files": []any{}})
	}))
	defer cpa.Close()
	sub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" {
			t.Error("unexpected Sub2API request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if subReads.Add(1) == 1 {
			close(subEntered)
		}
		writeScopedList(w)
	}))
	defer sub.Close()
	configureCPAMonitorFixture(t, s, cpa.URL, false, nil)
	if err := s.configureMonitor(sub2api.Config{BaseURL: sub.URL, APIKey: fixtureScopedKey}, false, true); err != nil {
		t.Fatal(err)
	}
	selectTarget := func(target string, revision int64) {
		t.Helper()
		reply := frontendRequest(s, http.MethodPut, inventoryAutomaticTargetPath, map[string]any{"target": target, "revision": revision}, "test")
		if reply.Code != http.StatusOK {
			t.Fatal("automatic target change failed", target, reply.Code, reply.Body)
		}
	}
	selectTarget("cpa", 0)
	var oldPolicy replenish.Policy
	for _, target := range []string{"cpa", "sub2api"} {
		p := replenish.DefaultPolicy()
		p.CleanupEnabled, p.ConfigRevision = true, s.inventoryConnection(target).Revision
		reply := frontendRequest(s, http.MethodPut, "/api/inventory/targets/"+target+"/policy", p, "test")
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &p) != nil {
			t.Fatal("could not enable isolated inspection", target, reply.Code, reply.Body)
		}
		if target == "cpa" {
			oldPolicy = p
		}
	}
	original, err := s.replenish.Act(ctx, "cpa", "auto-maintain", "old-target-before-switch", oldPolicy.Revision, oldPolicy.ConfigRevision)
	if err != nil || original.Code != "automatic_complete" || cpaReads.Load() == 0 || subReads.Load() != 0 {
		t.Fatal("initial target inspection", original.Code, err)
	}
	before := cpaReads.Load()
	selectTarget("sub2api", 1)
	s.initializePoolMonitor()
	s.StartInventory(ctx) // Both policies are enabled and both scheduler clocks are due.
	select {
	case <-subEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("new target scheduler did not reach the target")
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.replenish.Activity() > 0 {
		if time.Now().After(deadline) {
			t.Fatal("new target scheduler did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := s.replenish.Close(ctx); err != nil {
		t.Fatal(err)
	}
	runs, _, err := s.replenish.Runs("sub2api", "", 1, 1)
	if err != nil || len(runs) != 1 || runs[0].FinishedAt.IsZero() || runs[0].Action != "auto-maintain" || runs[0].Code != "automatic_complete" {
		t.Fatal("new target's completed inspection missing", runs, err)
	}
	_, total, err := s.replenish.Runs("cpa", "", 1, 10)
	if err != nil || total != 1 || cpaReads.Load() != before || subReads.Load() == 0 {
		t.Fatalf("old target ran after switch: runs=%d reads=%d next target reads=%d err=%v", total, cpaReads.Load()-before, subReads.Load(), err)
	}
	for _, resource := range []struct{ path, expected string }{
		{"/api/inventory/items/" + stock.ID + "/download", "synthetic-refresh-switch-target"},
		{"/api/inventory/imports/" + stock.BatchID, stock.ID},
		{"/api/inventory/runs?target=cpa&operationId=" + original.OperationID, original.OperationID},
	} {
		if reply := frontendRequest(s, http.MethodGet, resource.path, nil, "test"); reply.Code != http.StatusOK || !strings.Contains(reply.Body.String(), resource.expected) {
			t.Fatal("local inventory or old operation unavailable after switch", reply.Code)
		}
	}
	if cpaReads.Load() != before {
		t.Fatal("reading local history contacted the previous target")
	}
}
