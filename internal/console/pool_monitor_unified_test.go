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

func repairAdmissionBody(t *testing.T, s *Server, target string) map[string]any {
	t.Helper()
	body := pipelinePoolPolicyBody(t, s, target, true)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.AutoReloginEnabled = true
	body["automationPolicy"] = automation
	return body
}

func applyUnifiedPool(t *testing.T, s *Server, body map[string]any) map[string]any {
	t.Helper()
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	var state map[string]any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &state) != nil || state["version"] != float64(3) {
		t.Fatalf("unified apply: HTTP %d %s", w.Code, w.Body)
	}
	return state
}

func TestUnifiedPoolFourCombinationsRetainIndependentPoliciesAndRestart(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	for i, target := range []string{"cpa", "sub2api"} {
		other := []string{"sub2api", "cpa"}[i]
		for _, repair := range []bool{false, true} {
			for _, cleanup := range []bool{false, true} {
				before := s.poolMonitor.clone()
				body := pipelinePoolPolicyBody(t, s, target, true)
				a := body["automationPolicy"].(poolAutomationPolicy)
				a.AutoReloginEnabled, a.CooldownMinutes, a.ExcludedPlanTypes = repair, i, []string{"free"}
				p := body["inventoryPolicy"].(replenish.Policy)
				p.Enabled, p.RefreshEnabled, p.CleanupEnabled = false, i == 0, cleanup
				p.IntervalMinutes, p.TargetCount, p.SourceScope = 7+i, 31+i, replenish.SourceProject
				body["automationPolicy"], body["inventoryPolicy"] = a, p
				state := applyUnifiedPool(t, s, body)
				current := s.poolMonitor
				p.Revision++
				if state["inventoryPolicyTarget"] != target || state["inventoryPolicy"] == nil || !current.Enabled ||
					current.Target != target || current.InventoryTarget != target ||
					!reflect.DeepEqual(current.AutomationPolicies[target], a) || current.InventoryPolicies[target] != p {
					t.Fatal("save changed the submitted target, intent or switches")
				}
				if !reflect.DeepEqual(current.AutomationPolicies[other], before.AutomationPolicies[other]) ||
					current.InventoryPolicies[other] != before.InventoryPolicies[other] {
					t.Fatal("editing one target changed the other target's saved policy")
				}
				revision := before.InventoryTargetRevision
				if before.Target != target {
					revision++
				}
				if current.InventoryTargetRevision != revision || current.Revision != before.Revision+1 {
					t.Fatal("selection and policy revisions did not advance independently")
				}
				for _, service := range []string{target, other} {
					for _, inventory := range []bool{false, true} {
						want := service == target && (inventory && cleanup || !inventory && repair)
						release, err := s.guardMonitor(t.Context(), service, inventory)
						if release != nil {
							release()
						}
						if (err == nil) != want || (release != nil) != want {
							t.Fatalf("wrong admission for %s inventory=%t repair=%t cleanup=%t: %v", service, inventory, repair, cleanup, err)
						}
					}
				}
			}
		}
	}
	before := s.poolMonitor.clone()
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	defer restored.Close()
	if !reflect.DeepEqual(before, restored.poolMonitor) || !restored.inventoryAutomaticAllowed(before.Target) {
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
		t.Fatal("authority did not expose complete, redacted unified editor drafts")
	}
	if !reflect.DeepEqual(before, restored.poolMonitor) {
		t.Fatal("reading the editor changed the saved authority")
	}
}

func TestUnifiedPoolDoesNotImportIndependentPolicyOnFirstUse(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	if err := os.Remove(s.poolMonitorFile()); err != nil {
		t.Fatal(err)
	}
	// Both standalone policies were enabled, and their target differs from
	// the default. Neither may influence initialization or the first save.
	cp, cpa := safetyInventoryPolicy(t, s, "cpa", true, false)
	sp, sub2 := safetyInventoryPolicy(t, s, "sub2api", false, true)
	path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "automatic-target.json")
	selection := writeSafetyDocument(t, path, map[string]any{"schema": 1, "target": "cpa", "revision": 9})
	s.initializePoolMonitor()
	if s.poolMonitor.Version != 3 || s.poolMonitor.Enabled || s.poolMonitor.Target != "sub2api" || s.poolMonitor.Revision != 0 ||
		s.poolMonitor.InventoryTargetRevision != 0 || readMonitorSafety(t, s).Reason != "" {
		t.Fatal("standalone selection affected a new monitor")
	}
	for _, target := range []string{"cpa", "sub2api"} {
		p, err := s.replenish.ExportPolicy(target)
		if err != nil || p != replenish.DefaultPolicyForTarget(target) || s.poolMonitor.AutomationPolicies[target].AutoReloginEnabled {
			t.Fatal("standalone switches imported into a new monitor", target, err)
		}
	}
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
	for name, prior := range map[string][]byte{cp: cpa, sp: sub2, path: selection} {
		if after, err := os.ReadFile(name); err != nil || !bytes.Equal(prior, after) {
			t.Fatal("unrelated standalone file changed", err)
		}
	}
	if err := privatefile.Write(t.Context(), cp, []byte("null")); err != nil {
		t.Fatal(err)
	}
	if p, err := s.replenish.ExportPolicy("cpa"); err != nil || p.Enabled || p.Revision != 1 {
		t.Fatal("saved policy fell back to stale local settings", err)
	}
}

func TestUnifiedPoolSaveFailuresConflictAndUnknownCanBeRepaired(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
	before, _ := os.ReadFile(s.poolMonitorFile())
	body := pipelinePoolPolicyBody(t, s, "cpa", true)
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.CleanupEnabled = true
	body["inventoryPolicy"] = policy
	s.poolMonitorWrite = func(context.Context, string, []byte) error { return errors.New("synthetic pre-replacement failure") }
	reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	after, _ := os.ReadFile(s.poolMonitorFile())
	if reply.Code != http.StatusInternalServerError || !bytes.Equal(before, after) || s.poolMonitor.Enabled || s.poolMonitor.InventoryPolicies["cpa"].CleanupEnabled {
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
	applyUnifiedPool(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
	if s.poolMonitorUncertain || s.poolMonitorError != "" || !s.inventoryAutomaticAllowed("cpa") {
		t.Fatal("confirmed save did not repair the unknown result")
	}
	// Identical stale revisions cannot both commit, including different targets.
	a := pipelinePoolPolicyBody(t, s, "cpa", false)
	b := pipelinePoolPolicyBody(t, s, "sub2api", true)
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
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
	for path, body := range map[string]any{
		"/api/inventory/automatic-target":   map[string]any{"target": "cpa", "revision": 0},
		"/api/inventory/targets/cpa/policy": replenish.DefaultPolicy(),
	} {
		if r := frontendRequest(s, http.MethodPut, path, body, s.token); r.Code != http.StatusNotFound {
			t.Fatal("legacy editor bypassed unified authority", path, r.Code)
		}
	}
	for _, path := range []string{"/api/inventory/items?page=1&pageSize=15", "/api/inventory/items/" + item.ID + "/download", "/api/inventory/runs?target=sub2api&page=1&pageSize=15"} {
		if r := frontendRequest(s, http.MethodGet, path, nil, s.token); r.Code != http.StatusOK {
			t.Fatal("paused monitor lost independent local access", path, r.Code)
		}
	}
}

func TestUnifiedPoolInventoryAutomaticUsesOnlySelectedTarget(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			s := newManualInventoryTestServer(t)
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
			body := pipelinePoolPolicyBody(t, s, target, true)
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
			paused := applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, target, false))
			_, err = s.replenish.Act(t.Context(), target, "auto-maintain", "unified-inactive-automatic", paused.InventoryPolicies[target].Revision, s.inventoryConnection(target).Revision)
			if !errors.Is(err, replenish.ErrPaused) || reads.Load() != before {
				t.Fatal("paused master executed a remote request", err)
			}
		})
	}
}

// Isolate the publication lock from the parent state machine. Use a
// synthetic parent and retain the real account policy lease for the child.
func queuePublicationChild(t *testing.T, s *Server, manager *jobs.Manager, job *jobs.Job) jobs.AutomationRef {
	t.Helper()
	policy, err := s.pipelineConfiguration(t.Context())
	if err != nil || policy.Target != "cpa" || !policy.AutoReloginEnabled {
		t.Fatal("missing CPA policy", err)
	}
	ref := jobs.AutomationRef{CycleID: "publication", ChildID: job.ID, Purpose: jobs.AutomaticPurposeRepair401, Target: policy.Target, PolicyRevision: policy.Revision, ConfigRevision: policy.ConfigRevision}
	manager.SetAutomaticChildGuard(func(ctx context.Context, got jobs.AutomationRef) (func(), error) {
		if got != ref {
			return nil, jobs.ErrAutomaticChildChanged
		}
		return s.guardAccountMonitor(ctx, got.Target)
	})
	s.cpaMu.Lock()
	cfg := s.cpaConfigLocked()
	s.cpaMu.Unlock()
	child, err := manager.QueueAutomaticChild(t.Context(), jobs.AutomaticChildRequest{
		Ref: ref, JobID: job.ID, Backend: cpaAutoRepairBackend(cfg),
		ExpectedOperationAt: job.LastOperationAt, ExpectedOAuthResultID: job.OAuthResultID,
		Values: map[string]any{
			"cpaRepairAccountId": "synthetic-account", "cpaRepairFilename": job.Email + ".json", "cpaConfig": map[string]any{"baseUrl": cfg.BaseURL, "adminApiKey": cfg.APIKey},
		},
	})
	if err != nil || !child.Admitted || !child.PersistenceConfirmed || child.Ref != ref {
		t.Fatal("publication fixture lost its child", err)
	}
	return ref
}

func TestUnifiedPoolPublicationPreservesQueuedWorkUnlessNewPolicyVetoesIt(t *testing.T) {
	for _, outcome := range []string{"failed-save", "same-policy", "disable-repair"} {
		t.Run(outcome, func(t *testing.T) {
			s, manager := sharedMonitorFixture(t)
			connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
			body := repairAdmissionBody(t, s, "cpa")
			applyUnifiedPool(t, s, body)
			job, err := manager.Submit(jobs.Spec{ID: "unified-queued", Email: "unified-queued@example.invalid", ImportOnly: true,
				Input: map[string]any{"authorizationMethod": jobs.AuthorizationMethodChatGPT}})
			if err != nil {
				t.Fatal(err)
			}
			queuePublicationChild(t, s, manager, job)
			entered, finish := make(chan struct{}), make(chan struct{})
			var once sync.Once
			end := func() { once.Do(func() { close(finish) }) }
			defer manager.Shutdown(context.Background())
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
			body = pipelinePoolPolicyBody(t, s, "cpa", true)
			if outcome == "disable-repair" {
				a := body["automationPolicy"].(poolAutomationPolicy)
				a.AutoReloginEnabled = false
				body["automationPolicy"] = a
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token) }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("save never reached its isolated publication boundary")
			}
			manager.Start()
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
				if outcome == "disable-repair" && current.OperationStatus == "skipped" {
					if ran.Load() != 0 {
						t.Fatal("queued operation ran after automatic repair was disabled")
					}
					break
				}
				if outcome != "disable-repair" && ran.Load() == 1 {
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

func TestUnifiedPoolManualExecutionBlocksPolicyEditsUntilCompletion(t *testing.T) {
	s := newManualInventoryTestServer(t)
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
	body := pipelinePoolPolicyBody(t, s, "cpa", true)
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
	reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "sub2api", true), s.token)
	after, _ := os.ReadFile(s.poolMonitorFile())
	if reply.Code != http.StatusConflict || !bytes.Contains(reply.Body.Bytes(), []byte(`"code":"busy"`)) || !bytes.Equal(before, after) {
		t.Fatal("inventory save invalidated an in-progress manual operation", reply.Code)
	}
	// Even a relogin-only edit must pass the same publication barrier, as
	// v3 advances the selected inventory revision on every complete save.
	selectionRevision := s.poolMonitor.InventoryTargetRevision
	sameTarget := repairAdmissionBody(t, s, "cpa")
	reply = frontendRequest(s, http.MethodPost, "/api/pool-monitor", sameTarget, s.token)
	after, err := os.ReadFile(s.poolMonitorFile())
	if reply.Code != http.StatusConflict || !bytes.Contains(reply.Body.Bytes(), []byte(`"code":"busy"`)) || err != nil || !bytes.Equal(before, after) ||
		s.poolMonitor.InventoryTargetRevision != selectionRevision || s.poolMonitor.InventoryPolicies["cpa"] != p {
		t.Fatal("relogin-only edit changed manual inventory authority", reply.Code, err)
	}
	select {
	case <-done:
		t.Fatal("rejected edit canceled the manual remote read")
	default:
	}
	end()
	select {
	case result := <-done:
		if result.err != nil || result.run.FinishedAt.IsZero() || result.run.Code == "automatic_target_changed" || result.run.Code == "revision_changed" {
			t.Fatal("manual operation failed after a refused edit", result.err, result.run.Code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("manual operation failed to finish")
	}
	applyUnifiedPool(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
}

func TestUnifiedPoolPendingReceiptSurvivesSwitchesAndRestartWithoutReplay(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "unified-pending")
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
	applyUnifiedPool(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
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
	for _, target := range []string{"cpa", "sub2api"} {
		for _, enabled := range []bool{true, false} {
			applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, target, enabled))
			verify(s)
		}
	}
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	defer restored.Close()
	if err := restored.poolPipeline.Tick(t.Context()); err != nil {
		t.Fatal("paused scheduler could not reconcile after restart", err)
	}
	verify(restored)
	restored.StartInventory(t.Context())
	restored.StartMonitor(t.Context())
	verify(restored)
}
