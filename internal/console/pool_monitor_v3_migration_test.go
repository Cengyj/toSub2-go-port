package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

type poolV3EditorFixture struct {
	Version            int                             `json:"version"`
	EditorVersion      int                             `json:"editorVersion"`
	Revision           int64                           `json:"revision"`
	Target             string                          `json:"target"`
	Enabled            bool                            `json:"enabled"`
	MigrationRequired  bool                            `json:"migrationRequired"`
	EditorError        string                          `json:"editorError"`
	AutomationPolicies map[string]poolAutomationPolicy `json:"automationPolicies"`
	InventoryPolicies  map[string]replenish.Policy     `json:"inventoryPolicies"`
}

func readPoolV3Editor(t *testing.T, s *Server) poolV3EditorFixture {
	t.Helper()
	w := frontendRequest(s, http.MethodGet, "/api/pool-monitor", nil, s.token)
	var view poolV3EditorFixture
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.EditorVersion != 3 || view.EditorError != "" ||
		len(view.AutomationPolicies) != 2 || len(view.InventoryPolicies) != 2 {
		t.Fatalf("complete v3 editor unavailable: HTTP %d %s", w.Code, w.Body)
	}
	return view
}

func applyPoolV3(t *testing.T, s *Server, body map[string]any) poolV3EditorFixture {
	t.Helper()
	if body["version"] != 3 {
		t.Fatal("v3 fixture attempted to use a legacy write contract")
	}
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	var view poolV3EditorFixture
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.Version != 3 || view.MigrationRequired {
		t.Fatalf("v3 save failed: HTTP %d %s", w.Code, w.Body)
	}
	return view
}

func poolV3FileBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type poolV3LegacyFixture struct {
	server         *Server
	files          map[string][]byte
	policies       map[string]replenish.Policy
	remoteRequests *atomic.Int32
}

// The historical policies deliberately omit sourcePreference, retain disabled
// condition values, use zero cooldown, and differ in both independent switches
// and limits. Inventory policy schema 7 predates monitor schema 3 and is required
// for enabled pre-upload review; schema 2 cannot represent this fixture's project
// scope, advance condition, CPA upstream cleanup, or enabled review. The authority
// has formatting that cannot survive a JSON re-marshal byte-for-byte, so its
// archive must preserve the actual file content.
func newPoolV3LegacyFixture(t *testing.T, version int, mode, selected string) poolV3LegacyFixture {
	t.Helper()
	s, _ := sharedMonitorFixture(t)
	requests := new(atomic.Int32)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(remote.Close)
	connectSharedMonitors(t, s, remote.URL, remote.URL)
	f := poolV3LegacyFixture{server: s, files: map[string][]byte{}, policies: map[string]replenish.Policy{}, remoteRequests: requests}
	for index, target := range []string{"sub2api", "cpa"} {
		policy := replenish.DefaultPolicy()
		policy.SourcePreference = "" // A real pre-v3 document has no source selector.
		policy.Revision, policy.ConfigRevision = int64(13+index*4), s.inventoryConnection(target).Revision
		policy.SourceScope = replenish.SourceProject
		policy.Enabled, policy.CleanupEnabled, policy.RefreshEnabled = index == 0, index == 1, index == 0
		policy.CountEnabled, policy.QuotaEnabled, policy.AdvanceEnabled = index == 1, index == 1, index == 0
		policy.LifetimeMinutes, policy.LeadMinutes, policy.AdvancePercent = 120+index, 20+index, 35+index
		policy.TargetCount, policy.ThresholdPercent = 37+index, 71+index
		policy.IntervalMinutes, policy.CooldownMinutes = 11+index*2, 0
		policy.RoundLimit, policy.TotalLimit, policy.CleanupLimit = 3+index, 200+index, 7+index
		policy.PreUploadReview = replenish.PreUploadReview{Enabled: true, Count: 2, IntervalSeconds: 3}
		if target == "cpa" {
			policy.CPACleanupMode = replenish.CPACleanupUpstream
		}
		f.policies[target] = policy
		path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", target, "policy.json")
		f.files[path] = writeSafetyDocument(t, path, map[string]any{"Schema": 7, "Policy": policy})
	}
	other := "sub2api"
	if selected == "sub2api" {
		other = "cpa"
	}
	legacy := s.poolMonitor.clone()
	legacy.Version, legacy.Revision, legacy.Mode = version, 27, mode
	legacy.Target, legacy.Enabled = selected, mode == "accounts"
	legacy.ExcludedPlanTypes, legacy.IntervalMinutes, legacy.CooldownMinutes = []string{"free", "plus"}, 19, 0
	legacy.AutomationPolicies, legacy.LegacyConfiguration = nil, nil
	legacy.InventoryTarget, legacy.InventoryTargetRevision, legacy.InventoryPolicies = other, 9, f.policies
	if mode == "inventory" {
		legacy.Target, legacy.InventoryTarget = other, selected
	}
	selection := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "automatic-target.json")
	f.files[selection] = writeSafetyDocument(t, selection, map[string]any{"schema": 1, "target": legacy.InventoryTarget, "revision": 9})
	data, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(append([]byte("\n  "), data...), '\n', '\n')
	if err := privatefile.Write(t.Context(), s.poolMonitorFile(), data); err != nil {
		t.Fatal(err)
	}
	f.files[s.poolMonitorFile()] = bytes.Clone(data)
	s.initializePoolMonitor()
	if !s.poolMonitorSchemaKnown || s.poolMonitorError != "" || s.poolMonitor.Version != version || s.poolMonitor.Mode != mode {
		t.Fatalf("invalid historical fixture: version=%d mode=%s error=%s", s.poolMonitor.Version, s.poolMonitor.Mode, s.poolMonitorError)
	}
	for _, target := range []string{"sub2api", "cpa"} {
		policy, err := s.replenish.ExportPolicy(target)
		if err != nil {
			t.Fatal("historical policy could not be read", target, err)
		}
		f.policies[target] = policy
	}
	return f
}

func assertPoolV3HistoricalFiles(t *testing.T, f poolV3LegacyFixture, includeAuthority bool) {
	t.Helper()
	for path, before := range f.files {
		if !includeAuthority && path == f.server.poolMonitorFile() {
			continue
		}
		if after := poolV3FileBytes(t, path); !bytes.Equal(before, after) {
			t.Fatal("historical file was rewritten", filepath.Base(path))
		}
	}
}

func TestPoolMonitorV3LegacyProjectionAndExplicitMigration(t *testing.T) {
	for _, version := range []int{1, 2} {
		for _, mode := range []string{"accounts", "inventory"} {
			for _, target := range []string{"sub2api", "cpa"} {
				t.Run(fmt.Sprintf("v%d/%s/%s", version, mode, target), func(t *testing.T) {
					f := newPoolV3LegacyFixture(t, version, mode, target)
					s := f.server
					prior := s.poolMonitor.clone()
					view := readPoolV3Editor(t, s)
					if view.Version != version || !view.MigrationRequired || view.Revision != prior.Revision || view.Target != target {
						t.Fatal("GET migrated authority or selected the dormant target", view)
					}
					wantEnabled := prior.Enabled
					if mode == "inventory" {
						p := f.policies[target]
						wantEnabled = p.Enabled || p.CleanupEnabled
					}
					if view.Enabled != wantEnabled {
						t.Fatal("projection inferred a new overall switch")
					}
					for _, candidate := range []string{"sub2api", "cpa"} {
						want := f.policies[candidate]
						want.SourcePreference = replenish.CredentialsFirst
						if mode == "accounts" {
							want.Enabled, want.CleanupEnabled, want.IntervalMinutes = false, false, prior.IntervalMinutes
						}
						if view.InventoryPolicies[candidate] != want {
							t.Fatalf("projection lost independent %s inventory fields: got %+v want %+v", candidate, view.InventoryPolicies[candidate], want)
						}
						wantAutomation := poolAutomationPolicy{AutoReloginEnabled: mode == "accounts" && prior.Enabled && candidate == "cpa",
							ReloginFirst: true, ExcludedPlanTypes: []string{"free", "plus"}, CooldownMinutes: 0}
						if !reflect.DeepEqual(view.AutomationPolicies[candidate], wantAutomation) {
							t.Fatal("projection enabled login or lost prior login rules", candidate)
						}
					}
					assertPoolV3HistoricalFiles(t, f, true)
					if !reflect.DeepEqual(prior, s.poolMonitor) || f.remoteRequests.Load() != 0 {
						t.Fatal("reading the editor applied a policy or contacted the remote")
					}

					body := pipelinePoolPolicyBody(t, s, target, view.Enabled)
					applyPoolV3(t, s, body)
					if s.poolMonitor.Version != 3 || s.poolMonitor.Mode != "" || s.poolMonitor.Revision != prior.Revision+1 ||
						s.poolMonitor.Target != target || s.poolMonitor.InventoryTarget != target || s.poolMonitor.Enabled != wantEnabled {
						t.Fatal("explicit save did not publish one complete v3 authority")
					}
					for _, candidate := range []string{"sub2api", "cpa"} {
						want := view.InventoryPolicies[candidate]
						if candidate == target {
							want.Revision++
							want.ConfigRevision = s.inventoryConnection(target).Revision
						}
						if s.poolMonitor.InventoryPolicies[candidate] != want || !reflect.DeepEqual(s.poolMonitor.AutomationPolicies[candidate], view.AutomationPolicies[candidate]) {
							t.Fatal("save lost a target policy or forced an independent switch", candidate)
						}
					}
					if !bytes.Equal(s.poolMonitor.LegacyConfiguration, f.files[s.poolMonitorFile()]) {
						t.Fatal("migration did not archive the exact historical authority bytes")
					}
					assertPoolV3HistoricalFiles(t, f, false)
					beforeRestart := s.poolMonitor.clone()
					restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
					defer restored.Close()
					if !reflect.DeepEqual(beforeRestart, restored.poolMonitor) || !bytes.Equal(restored.poolMonitor.LegacyConfiguration, f.files[s.poolMonitorFile()]) {
						t.Fatal("restart changed v3 policies or the exact historical archive")
					}
					if got := readPoolV3Editor(t, restored); got.MigrationRequired || got.Target != target || got.Enabled != wantEnabled {
						t.Fatal("restart reverted to a legacy editor")
					}
					if f.remoteRequests.Load() != 0 {
						t.Fatal("migration or read-only restart issued a remote request")
					}
				})
			}
		}
	}
}

func TestPoolMonitorV3TargetEditsRetainOtherPolicyAndOriginalArchive(t *testing.T) {
	f := newPoolV3LegacyFixture(t, 2, "inventory", "cpa")
	s := f.server
	for _, target := range []string{"cpa", "sub2api", "cpa"} {
		body := pipelinePoolPolicyBody(t, s, target, target == "sub2api")
		automation := body["automationPolicy"].(poolAutomationPolicy)
		policy := body["inventoryPolicy"].(replenish.Policy)
		automation.AutoReloginEnabled, automation.ReloginFirst = target == "cpa", target != "cpa"
		automation.ExcludedPlanTypes = []string{"team"}
		automation.CooldownMinutes = 0
		policy.Enabled, policy.CleanupEnabled = target == "sub2api", target == "cpa"
		policy.SourcePreference = replenish.AccountsFirst
		body["automationPolicy"], body["inventoryPolicy"] = automation, policy
		other := "sub2api"
		if target == "sub2api" {
			other = "cpa"
		}
		prior := readPoolV3Editor(t, s)
		priorTargetRevision := s.poolMonitor.InventoryTargetRevision
		priorTarget := s.poolMonitor.InventoryTarget
		applyPoolV3(t, s, body)
		if s.poolMonitor.InventoryPolicies[other] != prior.InventoryPolicies[other] || !reflect.DeepEqual(s.poolMonitor.AutomationPolicies[other], prior.AutomationPolicies[other]) {
			t.Fatal("editing the selected target changed the other target", target)
		}
		policy.Revision++
		if s.poolMonitor.InventoryPolicies[target] != policy || !reflect.DeepEqual(s.poolMonitor.AutomationPolicies[target], automation) {
			t.Fatal("overall disabled switch forced an independent saved switch", target)
		}
		wantTargetRevision := priorTargetRevision
		if priorTarget != target {
			wantTargetRevision++
		}
		if s.poolMonitor.InventoryTargetRevision != wantTargetRevision || !bytes.Equal(s.poolMonitor.LegacyConfiguration, f.files[s.poolMonitorFile()]) {
			t.Fatal("target selection changed the original archive or advanced the wrong epoch")
		}
	}
	assertPoolV3HistoricalFiles(t, f, false)
}

func TestPoolMonitorV3MigrationRejectsUnreadableLegacyButNeverRevivesIt(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			f := newPoolV3LegacyFixture(t, version, "accounts", "cpa")
			s := f.server
			body := pipelinePoolPolicyBody(t, s, "cpa", false)
			path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "policy.json")
			if err := privatefile.Write(t.Context(), path, []byte("null\n")); err != nil {
				t.Fatal(err)
			}
			if version == 1 {
				w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
				if w.Code != http.StatusConflict || !bytes.Equal(poolV3FileBytes(t, s.poolMonitorFile()), f.files[s.poolMonitorFile()]) {
					t.Fatal("migration replaced an unreadable dormant legacy policy", w.Code)
				}
				if err := privatefile.Write(t.Context(), path, f.files[path]); err != nil {
					t.Fatal(err)
				}
			}
			applyPoolV3(t, s, body)
			expected := s.poolMonitor.InventoryPolicies["sub2api"]
			if err := privatefile.Write(t.Context(), path, []byte("null\n")); err != nil {
				t.Fatal(err)
			}
			restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
			defer restored.Close()
			policy, err := restored.replenish.ExportPolicy("sub2api")
			if err != nil || policy != expected || !bytes.Equal(poolV3FileBytes(t, path), []byte("null\n")) {
				t.Fatal("v3 fell back to, repaired, or rewrote an obsolete policy", err)
			}
		})
	}
}

func TestPoolMonitorV3LegacyQueuedRepairBlocksMigrationUntilTerminal(t *testing.T) {
	s, manager := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	legacy := unifiedPoolPolicyBody(t, s, "accounts", "cpa")
	legacy["enabled"], legacy["excludedPlanTypes"], legacy["cooldownMinutes"] = true, []string{}, 0
	applyUnifiedPool(t, s, legacy)
	job, remote := cpaRepairFixture(t, s, manager, "v3-legacy-queued-repair")
	resume := manager.PauseAutomaticRepairs()
	finish := make(chan struct{})
	end := sync.OnceFunc(func() { close(finish) })
	t.Cleanup(func() {
		end()
		resume()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := manager.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	s.cpaMu.Lock()
	cfg := s.cpaConfigLocked()
	s.cpaMu.Unlock()
	queued, err := manager.QueueCPAAutoRepair(job.ID, cpaAutoRepairBackend(cfg), map[string]any{
		"cpaRepairAccountId": remote["id_token"].(map[string]any)["chatgpt_account_id"],
		"cpaRepairFilename":  remote["name"],
		"cpaConfig":          map[string]any{"baseUrl": cfg.BaseURL, "adminApiKey": cfg.APIKey},
	}, "plus")
	if err != nil || queued.Status != jobs.StatusQueued || queued.Automation != (jobs.AutomationRef{}) || !manager.HasLegacyAutomaticWork() {
		t.Fatal("real legacy repair did not enter the pending queue", err)
	}
	queuedInput, inputOK := manager.InputCopy(job.ID)
	if !inputOK {
		t.Fatal("queued legacy task lost its frozen input")
	}
	started := make(chan context.Context, 1)
	var runs, writes atomic.Int32
	manager.SetRunner(func(ctx context.Context, current *jobs.Job, _ func(jobs.JobEvent)) error {
		if current.ID != job.ID {
			t.Error("an unrelated runner was dispatched")
		}
		runs.Add(1)
		started <- ctx
		select {
		case <-finish:
			return ctx.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	manager.Start()
	before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
	body := pipelinePoolPolicyBody(t, s, "sub2api", false)
	s.poolMonitorWrite = func(ctx context.Context, path string, content []byte) error {
		writes.Add(1)
		return privatefile.Write(ctx, path, content)
	}
	assertBusy := func() {
		t.Helper()
		w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
		var receipt struct {
			Code      string `json:"code"`
			Outcome   string `json:"outcome"`
			Uncertain bool   `json:"uncertain"`
		}
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.Code != "busy" || receipt.Outcome != "failed" || receipt.Uncertain {
			t.Fatalf("legacy work did not refuse migration before writing: HTTP %d %s", w.Code, w.Body)
		}
		assertPoolV3Unchanged(t, s, before, data)
		if writes.Load() != 0 {
			t.Fatal("refused migration reached the configuration writer")
		}
	}
	assertBusy()
	current, exists := manager.Get(job.ID)
	input, inputOK := manager.InputCopy(job.ID)
	if !exists || !inputOK || !reflect.DeepEqual(current, queued) || !reflect.DeepEqual(input, queuedInput) || runs.Load() != 0 || !manager.HasLegacyAutomaticWork() {
		t.Fatal("refused migration canceled, consumed, or rewrote the old queued task")
	}
	resume()
	var runnerContext context.Context
	select {
	case runnerContext = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("preserved legacy task did not execute after publication pause ended")
	}
	assertBusy()
	if runnerContext.Err() != nil || runs.Load() != 1 || !manager.HasLegacyAutomaticWork() {
		t.Fatal("running migration refusal canceled or duplicated the admitted repair")
	}
	end()
	// A returned runner or FinishedAt alone does not settle execution ownership:
	// wait for the real manager to publish the terminal result and drain cleanup.
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for manager.HasLegacyAutomaticWork() {
		select {
		case <-deadline.C:
			t.Fatal("legacy task did not release terminal cleanup ownership")
		case <-tick.C:
		}
	}
	finished, exists := manager.Get(job.ID)
	if !exists || finished.FinishedAt == nil || finished.Status != jobs.StatusSucceeded || finished.OperationStatus != "succeeded" || runs.Load() != 1 {
		t.Fatal("legacy task was canceled or skipped instead of completing once")
	}
	applyPoolV3(t, s, body)
	if writes.Load() != 1 || !bytes.Equal(s.poolMonitor.LegacyConfiguration, data) || manager.HasLegacyAutomaticWork() {
		t.Fatal("migration did not wait for the old task's actual terminal result")
	}
	if after, exists := manager.Get(job.ID); !exists || !reflect.DeepEqual(after, finished) {
		t.Fatal("successful migration rewrote a completed legacy task")
	}
}

func TestPoolMonitorV3UnrelatedManualQueueDoesNotBlockMigration(t *testing.T) {
	s, manager := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	job, err := manager.Submit(jobs.Spec{ID: "v3-unrelated-manual", Email: "v3-unrelated-manual@example.invalid",
		Input: map[string]any{"authorizationMethod": jobs.AuthorizationMethodChatGPT}})
	if err != nil || job.Status != jobs.StatusQueued || manager.HasLegacyAutomaticWork() {
		t.Fatal("manual queued task was classified as legacy automatic work", err)
	}
	input, inputOK := manager.InputCopy(job.ID)
	if !inputOK {
		t.Fatal("manual queued task lost its input")
	}
	before := poolV3FileBytes(t, s.poolMonitorFile())
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
	current, exists := manager.Get(job.ID)
	afterInput, inputOK := manager.InputCopy(job.ID)
	if !exists || !inputOK || !reflect.DeepEqual(current, job) || !reflect.DeepEqual(afterInput, input) || manager.HasLegacyAutomaticWork() ||
		!bytes.Equal(s.poolMonitor.LegacyConfiguration, before) {
		t.Fatal("migration consumed, canceled, or reclassified an unrelated manual queue")
	}
}
