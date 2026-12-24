package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

func unifiedPoolPolicyBody(t *testing.T, s *Server, mode, target string) map[string]any {
	t.Helper()
	if mode == "accounts" {
		p := s.poolMonitor
		return map[string]any{"mode": mode, "revision": p.Revision, "target": target, "enabled": p.Enabled,
			"excludedPlanTypes": p.ExcludedPlanTypes, "intervalMinutes": p.IntervalMinutes, "cooldownMinutes": p.CooldownMinutes}
	}
	p, err := s.replenish.ExportPolicy(target)
	if err != nil {
		t.Fatal(err)
	}
	p.ConfigRevision = s.inventoryConnection(target).Revision
	return map[string]any{"mode": mode, "revision": s.poolMonitor.Revision, "target": target, "inventoryPolicy": p}
}

func applyUnifiedPool(t *testing.T, s *Server, body map[string]any) map[string]any {
	t.Helper()
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	var state map[string]any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &state) != nil {
		t.Fatalf("unified apply: HTTP %d %s", w.Code, w.Body)
	}
	return state
}

func TestUnifiedPoolFourCombinationsRetainIndependentPoliciesAndRestart(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	body := unifiedPoolPolicyBody(t, s, "accounts", "cpa")
	body["enabled"], body["cooldownMinutes"], body["intervalMinutes"] = true, 0, 19
	body["excludedPlanTypes"] = []string{"free"}
	applyUnifiedPool(t, s, body)
	for i, target := range []string{"cpa", "sub2api"} {
		body := unifiedPoolPolicyBody(t, s, "inventory", target)
		p := body["inventoryPolicy"].(replenish.Policy)
		p.Enabled, p.RefreshEnabled, p.CleanupEnabled = false, i == 0, true
		p.IntervalMinutes, p.TargetCount, p.SourceScope = 7+i, 31+i, replenish.SourceProject
		body["inventoryPolicy"] = p
		state := applyUnifiedPool(t, s, body)
		if state["inventoryPolicyTarget"] != target || state["inventoryPolicy"] == nil || s.poolMonitor.Mode != "inventory" ||
			!s.poolMonitor.Enabled || s.poolMonitor.Target != "cpa" || s.monitor.Configuration().Enabled || s.cpa.MonitorEnabled {
			t.Fatal("mode switch lost the retained account policy or enabled both engines")
		}
		if s.poolMonitor.CooldownMinutes != 0 || s.poolMonitor.IntervalMinutes != 19 || !reflect.DeepEqual(s.poolMonitor.ExcludedPlanTypes, []string{"free"}) {
			t.Fatal("inventory save changed account rules")
		}
		if end, err := s.guardAccountMonitor(t.Context(), "cpa"); err == nil {
			end()
			t.Fatal("inactive account mode admitted work")
		}
		end, err := s.guardInventoryMonitor(t.Context(), target)
		if err != nil {
			t.Fatal("independent cleanup switch was not retained", err)
		}
		end()
		retained, revision := s.poolMonitor.clone().InventoryPolicies, s.poolMonitor.InventoryTargetRevision
		body = unifiedPoolPolicyBody(t, s, "accounts", target)
		applyUnifiedPool(t, s, body)
		if s.poolMonitor.Mode != "accounts" || !s.poolMonitorAllows(target) ||
			!reflect.DeepEqual(retained, s.poolMonitor.InventoryPolicies) || revision != s.poolMonitor.InventoryTargetRevision {
			t.Fatal("account save changed dormant inventory policies or selection epoch")
		}
		if end, err := s.guardInventoryMonitor(t.Context(), target); err == nil {
			end()
			t.Fatal("inactive inventory mode admitted work")
		}
	}
	before := s.poolMonitor.clone()
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	defer restored.Close()
	if !reflect.DeepEqual(before, restored.poolMonitor) || !restored.poolMonitorAllows(before.Target) {
		t.Fatal("restart lost unified policies or selection")
	}
	for _, target := range []string{"sub2api", "cpa"} {
		p, err := restored.replenish.ExportPolicy(target)
		if err != nil || p != before.InventoryPolicies[target] {
			t.Fatal("restart fell back to a legacy inventory policy", target, err)
		}
	}
	response := frontendRequest(restored, http.MethodGet, "/api/pool-monitor", nil, restored.token)
	var editor struct {
		EditorVersion      int                             `json:"editorVersion"`
		AutomationPolicies map[string]poolAutomationPolicy `json:"automationPolicies"`
		InventoryPolicies  map[string]replenish.Policy     `json:"inventoryPolicies"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &editor) != nil || editor.EditorVersion != 3 || len(editor.AutomationPolicies) != 2 || len(editor.InventoryPolicies) != 2 || bytesContainSecret(response.Body.Bytes()) {
		t.Fatal("legacy authority did not expose complete, redacted unified editor drafts")
	}
	if !reflect.DeepEqual(before, restored.poolMonitor) {
		t.Fatal("reading the new editor changed the saved legacy authority")
	}
}

func TestUnifiedPoolLegacyMigrationPreservesFilesAndBlocksAmbiguity(t *testing.T) {
	for _, scenario := range []string{"sole-inventory", "both-modes", "both-inventory-targets", "broken-inactive-policy"} {
		t.Run(scenario, func(t *testing.T) {
			s, _ := sharedMonitorFixture(t)
			connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
			path, prior := safetyInventoryPolicy(t, s, "cpa", true, false)
			if scenario == "both-inventory-targets" {
				safetyInventoryPolicy(t, s, "sub2api", false, true)
			}
			legacy := s.poolMonitor.clone()
			legacy.Version, legacy.Enabled = 1, scenario == "both-modes"
			writeSafetyDocument(t, s.poolMonitorFile(), legacy)
			s.initializePoolMonitor()
			before, _ := os.ReadFile(s.poolMonitorFile())
			if scenario == "sole-inventory" && (s.poolMonitor.Mode != "inventory" || s.poolMonitor.InventoryTarget != "cpa") {
				t.Fatal("sole legacy inventory mode was not restored")
			}
			if scenario == "both-modes" || scenario == "both-inventory-targets" {
				if readMonitorSafety(t, s).Reason != "mode_conflict" {
					t.Fatal("ambiguous old intents were silently selected")
				}
				for _, inventory := range []bool{false, true} {
					if end, err := s.guardMonitor(t.Context(), "cpa", inventory); err == nil {
						end()
						t.Fatal("legacy conflict admitted automatic work")
					}
				}
			}
			if scenario == "broken-inactive-policy" {
				bad := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "policy.json")
				if err := privatefile.Write(t.Context(), bad, []byte("null")); err != nil {
					t.Fatal(err)
				}
				reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", unifiedPoolPolicyBody(t, s, "accounts", "cpa"), s.token)
				after, _ := os.ReadFile(s.poolMonitorFile())
				if reply.Code != http.StatusConflict || !bytes.Equal(before, after) {
					t.Fatal("migration overwrote an unreadable dormant policy")
				}
				return
			}
			applyUnifiedPool(t, s, unifiedPoolPolicyBody(t, s, "inventory", "cpa"))
			if s.poolMonitor.Version != 2 || s.poolMonitor.Mode != "inventory" || readMonitorSafety(t, s).Reason != "" {
				t.Fatal("explicit apply did not resolve old conflict")
			}
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(prior, after) {
				t.Fatal("migration rewrote the legacy backup policy")
			}
			// Once published, dormant legacy files cannot alter the chosen rules.
			if err := privatefile.Write(t.Context(), path, []byte("null")); err != nil {
				t.Fatal(err)
			}
			if p, err := s.replenish.ExportPolicy("cpa"); err != nil || !p.Enabled {
				t.Fatal("v2 read fell back to damaged legacy policy", err)
			}
		})
	}
}

func TestUnifiedPoolSaveFailuresConflictAndUnknownCanBeRepaired(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	applyUnifiedPool(t, s, unifiedPoolPolicyBody(t, s, "accounts", "cpa"))
	before, _ := os.ReadFile(s.poolMonitorFile())
	body := unifiedPoolPolicyBody(t, s, "inventory", "cpa")
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.CleanupEnabled = true
	body["inventoryPolicy"] = policy
	s.poolMonitorWrite = func(context.Context, string, []byte) error { return errors.New("synthetic pre-replacement failure") }
	reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	after, _ := os.ReadFile(s.poolMonitorFile())
	if reply.Code != http.StatusInternalServerError || !bytes.Equal(before, after) || s.poolMonitor.Mode != "accounts" {
		t.Fatal("failed save published part of the edit")
	}
	s.poolMonitorWrite = func(ctx context.Context, path string, b []byte) error {
		if err := privatefile.Write(ctx, path, b); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	reply = frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	if reply.Code != http.StatusServiceUnavailable || !s.poolMonitorUncertain || s.inventoryAutomaticAllowed("cpa") {
		t.Fatal("uncertain save allowed new automatic work")
	}
	if _, err := s.replenish.ExportPolicy("cpa"); err != nil {
		t.Fatal("uncertain known bytes cannot be read back for explicit repair", err)
	}
	s.poolMonitorWrite = nil
	applyUnifiedPool(t, s, unifiedPoolPolicyBody(t, s, "inventory", "cpa"))
	if s.poolMonitorUncertain || s.poolMonitorError != "" || !s.inventoryAutomaticAllowed("cpa") {
		t.Fatal("confirmed save did not repair the unknown result")
	}
	// Identical stale revisions cannot both commit, including different modes.
	a := unifiedPoolPolicyBody(t, s, "accounts", "sub2api")
	b := unifiedPoolPolicyBody(t, s, "inventory", "sub2api")
	var wg sync.WaitGroup
	var successes atomic.Int32
	for _, request := range []map[string]any{a, b} {
		wg.Go(func() {
			r := frontendRequest(s, http.MethodPost, "/api/pool-monitor", request, s.token)
			if r.Code == http.StatusOK {
				successes.Add(1)
			} else if r.Code != http.StatusConflict {
				t.Errorf("unexpected concurrent outcome %d", r.Code)
			}
		})
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatal("concurrent requests did not produce exactly one commit", successes.Load())
	}
}

func TestUnifiedPoolLegacyWriteEntrypointsBlockedAndManualInventoryKept(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "unified-preserve")
	s.poolMonitorGate.Store(&poolMonitorGate{})
	s.initializePoolMonitor()
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	applyUnifiedPool(t, s, unifiedPoolPolicyBody(t, s, "accounts", "cpa"))
	for path, body := range map[string]any{
		"/api/inventory/automatic-target":   map[string]any{"target": "cpa", "revision": 0},
		"/api/inventory/targets/cpa/policy": replenish.DefaultPolicy(),
	} {
		if r := frontendRequest(s, http.MethodPut, path, body, s.token); r.Code != http.StatusConflict {
			t.Fatal("legacy editor bypassed unified authority", path, r.Code)
		}
	}
	for _, path := range []string{"/api/inventory/items?page=1&pageSize=15", "/api/inventory/items/" + item.ID + "/download", "/api/inventory/runs?target=sub2api&page=1&pageSize=15"} {
		if r := frontendRequest(s, http.MethodGet, path, nil, s.token); r.Code != http.StatusOK {
			t.Fatal("inactive inventory mode lost independent local access", path, r.Code)
		}
	}
}

func TestUnifiedPoolInventoryAutomaticUsesOnlySelectedTarget(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			s := newManualInventoryTestServer(t)
			s.poolMonitorGate.Store(&poolMonitorGate{})
			s.initializePoolMonitor()
			var reads atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				if r.Method != http.MethodGet {
					t.Error("empty fixture attempted a remote mutation", r.Method)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if target == "cpa" {
					_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "page_size": 100, "total": 0, "has_more": false,
						"observed_at": time.Now().UTC().Format(time.RFC3339Nano), "files": []any{}})
				} else {
					writeScopedList(w)
				}
			}))
			defer remote.Close()
			connectSharedMonitors(t, s, remote.URL, remote.URL)
			body := unifiedPoolPolicyBody(t, s, "inventory", target)
			p := body["inventoryPolicy"].(replenish.Policy)
			p.CleanupEnabled = true
			body["inventoryPolicy"] = p
			applyUnifiedPool(t, s, body)
			p = s.poolMonitor.InventoryPolicies[target]
			run, err := s.replenish.Act(t.Context(), target, "auto-maintain", "unified-selected-automatic", p.Revision, s.inventoryConnection(target).Revision)
			if err != nil || reads.Load() == 0 || run.FinishedAt.IsZero() {
				t.Fatal("selected inventory did not execute its existing cleanup path", err, run.Code, reads.Load())
			}
			before := reads.Load()
			other := "cpa"
			if target == other {
				other = "sub2api"
			}
			_, err = s.replenish.Act(t.Context(), other, "auto-maintain", "unified-unselected-automatic", 0, s.inventoryConnection(other).Revision)
			if !errors.Is(err, replenish.ErrPaused) || reads.Load() != before {
				t.Fatal("inactive target executed a remote request", err)
			}
			applyUnifiedPool(t, s, unifiedPoolPolicyBody(t, s, "accounts", "cpa"))
			_, err = s.replenish.Act(t.Context(), target, "auto-maintain", "unified-inactive-automatic", p.Revision, s.inventoryConnection(target).Revision)
			if !errors.Is(err, replenish.ErrPaused) || reads.Load() != before {
				t.Fatal("inactive mode executed a remote request", err)
			}
		})
	}
}

func TestUnifiedPoolPublicationPreservesQueuedWorkUnlessNewModeVetoesIt(t *testing.T) {
	for _, outcome := range []string{"failed-save", "same-mode", "other-mode"} {
		t.Run(outcome, func(t *testing.T) {
			s, manager := sharedMonitorFixture(t)
			connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
			body := unifiedPoolPolicyBody(t, s, "accounts", "cpa")
			body["enabled"] = true
			applyUnifiedPool(t, s, body)
			job, err := manager.Submit(jobs.Spec{ID: "unified-queued", Email: "unified-queued@example.invalid", ImportOnly: true,
				Input: map[string]any{"authorizationMethod": jobs.AuthorizationMethodChatGPT}})
			if err != nil {
				t.Fatal(err)
			}
			s.cpaMu.Lock()
			cfg := s.cpaConfigLocked()
			s.cpaMu.Unlock()
			if _, err := manager.QueueCPAAutoRepair(job.ID, cpaAutoRepairBackend(cfg), map[string]any{
				"cpaRepairAccountId": "synthetic-account", "cpaConfig": map[string]any{"baseUrl": cfg.BaseURL, "adminApiKey": cfg.APIKey},
			}); err != nil {
				t.Fatal(err)
			}
			entered, finish := make(chan struct{}), make(chan struct{})
			var once sync.Once
			end := func() { once.Do(func() { close(finish) }) }
			defer end()
			s.poolMonitorWrite = func(ctx context.Context, path string, raw []byte) error {
				close(entered)
				<-finish
				if outcome == "failed-save" {
					return errors.New("synthetic pre-replacement failure")
				}
				return privatefile.Write(ctx, path, raw)
			}
			var ran atomic.Int32
			manager.SetRunner(func(context.Context, *jobs.Job, func(jobs.JobEvent)) error { ran.Add(1); return nil })
			body = unifiedPoolPolicyBody(t, s, "accounts", "cpa")
			if outcome == "other-mode" {
				body = unifiedPoolPolicyBody(t, s, "inventory", "cpa")
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token) }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("save never reached its isolated publication boundary")
			}
			manager.Start()
			defer manager.Shutdown(context.Background())
			// The scheduler is now awake while the save is blocked. Its queue
			// remains meaningful, without temporarily disabling the policy.
			time.Sleep(30 * time.Millisecond)
			if current, _ := manager.Get(job.ID); current.Status != jobs.StatusQueued || ran.Load() != 0 {
				t.Fatal("publication consumed or executed queued work")
			}
			end()
			reply := <-done
			want := http.StatusOK
			if outcome == "failed-save" {
				want = http.StatusInternalServerError
			}
			if reply.Code != want {
				t.Fatal("unexpected publication outcome", reply.Code)
			}
			deadline := time.After(5 * time.Second)
			for {
				current, _ := manager.Get(job.ID)
				if outcome == "other-mode" && current.OperationStatus == "skipped" {
					if ran.Load() != 0 {
						t.Fatal("mode-vetoed queued operation executed")
					}
					break
				}
				if outcome != "other-mode" && ran.Load() == 1 {
					break
				}
				select {
				case <-deadline:
					t.Fatal("queue did not resume under the final policy", current.Status, current.OperationStatus, ran.Load())
				case <-time.After(time.Millisecond):
				}
			}
		})
	}
}

func TestUnifiedPoolManualExecutionIsNotCanceledByModeChanges(t *testing.T) {
	s := newManualInventoryTestServer(t)
	s.poolMonitorGate.Store(&poolMonitorGate{})
	s.initializePoolMonitor()
	entered, proceed := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	var once sync.Once
	end := func() { once.Do(func() { close(proceed) }) }
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reads.Add(1) == 1 {
			close(entered)
			select {
			case <-proceed:
			case <-r.Context().Done():
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "page_size": 100, "total": 0, "has_more": false,
			"observed_at": time.Now().UTC().Format(time.RFC3339Nano), "files": []any{}})
	}))
	defer remote.Close()
	defer end()
	connectSharedMonitors(t, s, remote.URL, remote.URL)
	body := unifiedPoolPolicyBody(t, s, "inventory", "cpa")
	p := body["inventoryPolicy"].(replenish.Policy)
	p.Enabled = true
	body["inventoryPolicy"] = p
	applyUnifiedPool(t, s, body)
	p = s.poolMonitor.InventoryPolicies["cpa"]
	connection := s.inventoryConnection("cpa")
	type result struct {
		run replenish.Run
		err error
	}
	done := make(chan result, 1)
	go func() {
		run, err := s.replenish.Act(t.Context(), "cpa", "execute", "unified-manual-in-progress", p.Revision, connection.Revision)
		done <- result{run, err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("manual operation did not enter its original remote read")
	}
	before, _ := os.ReadFile(s.poolMonitorFile())
	reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", unifiedPoolPolicyBody(t, s, "inventory", "sub2api"), s.token)
	after, _ := os.ReadFile(s.poolMonitorFile())
	if reply.Code != http.StatusConflict || !bytes.Contains(reply.Body.Bytes(), []byte(`"code":"busy"`)) || !bytes.Equal(before, after) {
		t.Fatal("inventory save invalidated an in-progress manual operation", reply.Code)
	}
	// This switch changes no inventory policy or selection revision. The
	// independent manual operation therefore retains its original authority.
	selectionRevision := s.poolMonitor.InventoryTargetRevision
	applyUnifiedPool(t, s, unifiedPoolPolicyBody(t, s, "accounts", "cpa"))
	if s.poolMonitor.InventoryTargetRevision != selectionRevision || s.poolMonitor.InventoryPolicies["cpa"] != p {
		t.Fatal("account-only save changed manual inventory authority")
	}
	select {
	case <-done:
		t.Fatal("account mode switch canceled the manual remote read")
	default:
	}
	end()
	select {
	case result := <-done:
		if result.err != nil || result.run.FinishedAt.IsZero() || result.run.Code == "automatic_target_changed" || result.run.Code == "revision_changed" {
			t.Fatal("manual operation failed after a non-interfering mode change", result.err, result.run.Code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("manual operation failed to finish")
	}
	applyUnifiedPool(t, s, unifiedPoolPolicyBody(t, s, "inventory", "sub2api"))
}

func TestUnifiedPoolPendingReceiptSurvivesSwitchesAndRestartWithoutReplay(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "unified-pending")
	s.poolMonitorGate.Store(&poolMonitorGate{})
	s.initializePoolMonitor()
	var writes atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
			t.Error("switch or restart attempted an unrelated remote request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writes.Add(1)
		// An update acknowledgement cannot settle a create-only upload. Keep
		// the real delivery journal and protected item in an unresolved state.
		writeScopedReceipt(w, "updated", 51)
	}))
	defer remote.Close()
	connectSharedMonitors(t, s, remote.URL, remote.URL)
	applyUnifiedPool(t, s, unifiedPoolPolicyBody(t, s, "inventory", "sub2api"))
	const operation = "unified-preserve-pending-receipt"
	p := s.poolMonitor.InventoryPolicies["sub2api"]
	request := map[string]any{"operationId": operation, "policyRevision": p.Revision,
		"configRevision": s.inventoryConnection("sub2api").Revision,
		"ids":            []inventory.Selection{{ID: item.ID, Revision: item.Revision}}}
	reply := frontendRequest(s, http.MethodPost, "/api/inventory/targets/sub2api/manual-upload", request, s.token)
	var run replenish.Run
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &run) != nil || run.Pending != 1 || run.Code != "upload_result_unknown" || writes.Load() != 1 {
		t.Fatal("fixture did not create an unresolved remote receipt", reply.Code, run.Code)
	}
	path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", operation+".json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	previousItem, err := s.inventory.Get(t.Context(), item.ID)
	if err != nil || previousItem.State != "upload_unknown" {
		t.Fatal("pending item missing", err)
	}
	verify := func(server *Server) {
		t.Helper()
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("switch changed the original operation journal", err)
		}
		rows, count, err := server.replenish.RunsContext(t.Context(), "sub2api", operation, 1, 15)
		if err != nil || count != 1 || len(rows) != 1 || rows[0].Pending != 1 || rows[0].Code != "upload_result_unknown" || writes.Load() != 1 {
			t.Fatal("switch/restart deleted, settled or replayed a pending receipt", err, count, writes.Load())
		}
		current, err := server.inventory.Get(t.Context(), item.ID)
		if err != nil || !reflect.DeepEqual(current, previousItem) {
			t.Fatal("pending protected inventory record changed", err)
		}
	}
	for _, selection := range [][2]string{{"accounts", "cpa"}, {"inventory", "cpa"}, {"accounts", "sub2api"}, {"inventory", "sub2api"}} {
		applyUnifiedPool(t, s, unifiedPoolPolicyBody(t, s, selection[0], selection[1]))
		verify(s)
	}
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	defer restored.Close()
	restored.StartInventory(t.Context())
	restored.StartMonitor(t.Context())
	verify(restored)
}
