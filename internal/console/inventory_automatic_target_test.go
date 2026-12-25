package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/replenish"
)

const inventoryAutomaticTargetPath = "/api/inventory/automatic-target"

func TestInventoryRetiredTargetAndPolicyRoutesCannotChangeV3(t *testing.T) {
	s := newManualInventoryTestServer(t)
	before := poolV3FileBytes(t, s.poolMonitorFile())
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, inventoryAutomaticTargetPath, nil},
		{http.MethodPut, inventoryAutomaticTargetPath, map[string]any{"target": "cpa", "revision": 0}},
		{http.MethodPut, "/api/inventory/targets/sub2api/policy", replenish.DefaultPolicyForTarget("sub2api")},
		{http.MethodPut, "/api/inventory/targets/cpa/policy", replenish.DefaultPolicyForTarget("cpa")},
	} {
		if reply := frontendRequest(s, tc.method, tc.path, tc.body, s.token); reply.Code != http.StatusNotFound {
			t.Errorf("retired %s %s returned HTTP %d", tc.method, tc.path, reply.Code)
		}
	}
	if !bytes.Equal(before, poolV3FileBytes(t, s.poolMonitorFile())) {
		t.Fatal("retired route rewrote the v3 policy")
	}
	for _, name := range []string{"automatic-target.json", "sub2api/policy.json", "cpa/policy.json"} {
		if _, err := os.Lstat(filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("retired route created a standalone file %s: %v", name, err)
		}
	}
}

func TestInventoryAutomaticTargetHTTP(t *testing.T) {
	s := newManualInventoryTestServer(t)
	const path = "/api/pool-monitor"
	check := func(target string, revision int64) {
		t.Helper()
		reply := frontendRequest(s, http.MethodGet, path, nil, s.token)
		var view struct {
			Version                 int
			Target, InventoryTarget string
			InventoryTargetRevision *int64
		}
		selection, err := s.replenish.AutomaticTarget()
		if reply.Code != http.StatusOK || !strings.Contains(reply.Header().Get("Cache-Control"), "no-store") || json.Unmarshal(reply.Body.Bytes(), &view) != nil ||
			view.Version != 3 || view.Target != target || view.InventoryTarget != target || view.InventoryTargetRevision == nil || *view.InventoryTargetRevision != revision ||
			err != nil || selection.Target != target || selection.Revision != revision {
			t.Fatalf("expected v3 target %q revision %d, got HTTP %d and selection %+v, %v", target, revision, reply.Code, selection, err)
		}
	}
	check("sub2api", 0)
	change := pipelinePoolPolicyBody(t, s, "cpa", false)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		reply := frontendRequest(s, method, path, change, "wrong-token")
		if reply.Code != http.StatusForbidden || !strings.Contains(reply.Body.String(), "console_unauthorized") {
			t.Fatalf("unauthenticated %s: HTTP %d", method, reply.Code)
		}
	}
	data, err := json.Marshal(change)
	if err != nil {
		t.Fatal(err)
	}
	foreign := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
	foreign.Host = "127.0.0.1"
	foreign.Header.Set("X-Console-Token", s.token)
	foreign.Header.Set("Origin", "https://foreign.example.invalid")
	blocked := httptest.NewRecorder()
	s.Handler().ServeHTTP(blocked, foreign)
	if blocked.Code != http.StatusForbidden || !strings.Contains(blocked.Body.String(), "console_origin_denied") {
		t.Fatal("cross-origin target change reached admission", blocked.Code)
	}
	for _, invalid := range []any{"", "all", nil} {
		body := pipelinePoolPolicyBody(t, s, "sub2api", false)
		body["target"] = invalid
		if reply := frontendRequest(s, http.MethodPost, path, body, s.token); reply.Code != http.StatusBadRequest {
			t.Fatal("invalid automatic target selection accepted", reply.Code)
		}
	}
	check("sub2api", 0)
	applyPoolV3(t, s, change)
	check("cpa", 1)
	if stale := frontendRequest(s, http.MethodPost, path, change, s.token); stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "conflict") {
		t.Fatal("replayed draft did not report conflict", stale.Code)
	}
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
	check("cpa", 1)
	maintenance := func(enabled bool, revision int) {
		t.Helper()
		reply := frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": enabled, "revision": revision}, s.token)
		if reply.Code != http.StatusOK {
			t.Fatal("maintenance change failed", reply.Code)
		}
	}
	change = pipelinePoolPolicyBody(t, s, "sub2api", false)
	maintenance(true, 0)
	if reply := frontendRequest(s, http.MethodPost, path, change, s.token); reply.Code != http.StatusServiceUnavailable ||
		!strings.Contains(reply.Body.String(), "MAINTENANCE_ACTIVE") || !strings.Contains(reply.Body.String(), "not_accepted") {
		t.Fatal("target switch crossed maintenance", reply.Code)
	}
	check("cpa", 1)
	maintenance(false, 1)
	applyPoolV3(t, s, change)
	check("sub2api", 2)
	s.initializePoolMonitor()
	check("sub2api", 2)
}

func TestInventoryAutomaticTargetUnreadablePreservesLocalAccess(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "unreadable-target")
	file := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "automatic-target.json")
	if err := os.WriteFile(file, []byte(`{"schema":1,"target":"cpa","revision":8}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := s.replenish.AutomaticTarget(); err != nil || got.Target != "sub2api" || got.Revision != 0 {
		t.Fatal("standalone file overrode v3 selection", got, err)
	}
	change := pipelinePoolPolicyBody(t, s, "cpa", false)
	const damaged = `{"version":3,"target":"cpa",`
	if err := os.WriteFile(s.poolMonitorFile(), []byte(damaged), 0600); err != nil {
		t.Fatal(err)
	}
	s.initializePoolMonitor()
	if _, err := s.replenish.AutomaticTarget(); !errors.Is(err, replenish.ErrAutomaticTargetUnreadable) {
		t.Fatal("damaged v3 document fell back to the standalone target", err)
	}
	if reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", change, s.token); reply.Code != http.StatusConflict {
		t.Fatal("damaged policy accepted a target change", reply.Code)
	}
	if data := poolV3FileBytes(t, s.poolMonitorFile()); string(data) != damaged {
		t.Fatal("reading or saving replaced the damaged selection")
	}
	if download := frontendRequest(s, http.MethodGet, "/api/inventory/items/"+item.ID+"/download", nil, s.token); download.Code != http.StatusOK {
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
	saveCPAFixture(t, s, cpa.URL)
	configureInventorySub2(t, s, sub.URL, fixtureScopedKey)
	activate := func(target string) replenish.Policy {
		t.Helper()
		p := replenish.DefaultPolicyForTarget(target)
		p.CleanupEnabled, p.ConfigRevision = true, s.inventoryConnection(target).Revision
		return saveInventoryPolicyV3(t, s, target, true, p)
	}
	oldPolicy := activate("cpa")
	original, err := s.replenish.Act(ctx, "cpa", "auto-maintain", "old-target-before-switch", oldPolicy.Revision, oldPolicy.ConfigRevision)
	if err != nil || original.Code != "automatic_complete" || cpaReads.Load() == 0 || subReads.Load() != 0 {
		t.Fatal("initial target inspection", original.Code, err)
	}
	before := cpaReads.Load()
	activate("sub2api")
	s.initializePoolMonitor()
	if !s.poolMonitor.InventoryPolicies["cpa"].CleanupEnabled || s.inventoryAutomaticAllowed("cpa") {
		t.Fatal("switch must retain the inactive policy without admitting its scheduled work")
	}
	s.StartInventory(ctx)
	select {
	case <-subEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("new target scheduler did not reach the target")
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.replenish.Activity() > 0 || s.poolPipeline.Activity() > 0 {
		if time.Now().After(deadline) {
			t.Fatal("new target scheduler did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := s.poolPipeline.Stop(ctx); err != nil {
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
