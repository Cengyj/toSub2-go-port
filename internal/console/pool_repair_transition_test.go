package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
)

// A new diagnostic after repair must not let the original 401 escape
// same-cycle protection. An independent 429 still owns the one cleanup slot.
func TestPoolSub2RepairChangedDiagnosticKeepsOriginalAccount(t *testing.T) {
	for _, tc := range []struct {
		name, diagnostic  string
		rejected, skipped bool
	}{
		{"ordinary failure", "Custom error code 429: synthetic", false, false},
		{"explicit rejection", "Access forbidden (403): synthetic", true, false},
		{"excluded plan", "Payment required (402): synthetic", false, true},
		{"moved into group", "Custom error code 429: synthetic", false, true},
		{"temporary OAuth 401", "Custom error code 429: synthetic", false, true},
		{"temporary account rule", "Custom error code 429: synthetic", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, manager := sharedMonitorFixture(t)
			job, original := poolSub2RepairFixture(t, s, manager, "original401", 61)
			changed := maps.Clone(original)
			changed["error_message"], changed["updated_at"] = tc.diagnostic, "2026-12-02T00:00:00Z"
			if tc.name == "moved into group" {
				original["group_ids"] = []int{9}
			}
			if tc.name == "temporary OAuth 401" || tc.name == "temporary account rule" {
				original["error_message"] = "generic"
				original["temp_unschedulable_until"] = time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)
				original["temp_unschedulable_reason"] = "OAuth 401: synthetic"
				if tc.name == "temporary account rule" {
					original["temp_unschedulable_reason"] = `{"scope":"account","status_code":401}`
				}
			}
			limited := scopedErrorAccount(62, "independent")
			setExhaustedSub2Window(limited)
			if tc.diagnostic == "Custom error code 429: synthetic" {
				setExhaustedSub2Window(changed)
			}
			var attempts, wrongDeletes, allowedDeletes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					switch {
					case r.URL.Query().Get("status") == "error":
						writeScopedList(w, original, limited)
					case allowedDeletes.Load() > 0:
						writeScopedList(w, changed)
					case wrongDeletes.Load() > 0:
						writeScopedList(w, limited)
					default:
						writeScopedList(w, changed, limited)
					}
				case "GET /api/v1/admin/accounts/61":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": original})
				case "DELETE /api/v1/admin/accounts/61":
					wrongDeletes.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 61, "status": "error"}})
				case "DELETE /api/v1/admin/accounts/62":
					allowedDeletes.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 62, "status": "error"}})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			connectSharedMonitors(t, s, server.URL, server.URL)
			body := pipelinePoolPolicyBody(t, s, "sub2api", true)
			a := body["automationPolicy"].(poolAutomationPolicy)
			a.AutoReloginEnabled, a.ReloginFirst, a.ExcludedPlanTypes = true, false, []string{}
			if tc.name == "excluded plan" {
				a.ExcludedPlanTypes = []string{"plus"}
			}
			policy := body["inventoryPolicy"].(replenish.Policy)
			policy.Enabled, policy.CleanupEnabled, policy.CleanupLimit = false, true, 1
			body["automationPolicy"], body["inventoryPolicy"] = a, policy
			applyUnifiedPool(t, s, body)
			manager.SetRunner(application.ReloginUploadRunner(manager, func(_ context.Context, j *jobs.Job, _ func(jobs.JobEvent)) error {
				attempts.Add(1)
				if tc.rejected {
					manager.UpdateAutoRepair(j.ID, j.AutoRepairPendingAccountIDs, j.AutoRepairBackend, "account_deactivated", true)
					return &protocol.HTTPError{StatusCode: 403, Code: "account_deactivated", LoginRejected: true}
				}
				return errors.New("synthetic preflight failure")
			}, func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
				t.Error("failed login reached upload")
				return errors.New("unexpected upload")
			}))
			if err := s.poolPipeline.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			wantAttempts := int32(0)
			if !tc.skipped {
				wantAttempts = 1
				manager.Start()
				waitConsoleState(t, manager, job.ID, func(j *jobs.Job) bool {
					return attempts.Load() > 0 && j.FinishedAt != nil && !manager.ActiveAccountOperation(j.ID)
				})
				if err := s.poolPipeline.Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if attempts.Load() != wantAttempts || wrongDeletes.Load() != 0 || allowedDeletes.Load() != 1 {
				t.Fatalf("login attempts=%d, changed account deletes=%d, independent 429 deletes=%d", attempts.Load(), wrongDeletes.Load(), allowedDeletes.Load())
			}
			doc, err := s.poolPipeline.readDocument(t.Context())
			if err != nil || doc.Last == nil || doc.Current != nil {
				t.Fatal("cycle did not settle", err)
			}
			var wantIDs []int64
			if tc.skipped {
				wantIDs = []int64{61}
			}
			if !slices.Equal(doc.Last.Skipped401IDs, wantIDs) {
				t.Fatal("private list must contain only skipped 401s", doc.Last.Skipped401IDs)
			}
			run, err := s.replenish.RunReceipt(t.Context(), "sub2api", doc.Last.Maintenance.OperationID)
			if err != nil || len(run.CleanupResults) != 2 || run.CleanupResults[0].RemoteID != "61" ||
				run.CleanupResults[0].Outcome != "retained" || run.CleanupResults[0].Code != "cleanup_relogin_not_failed" ||
				run.CleanupResults[1].RemoteID != "62" || run.CleanupResults[1].Outcome != "deleted" {
				t.Fatal("cleanup receipt lost the protected account or independent deletion", err)
			}
			history, err := s.projectPoolCycleHistory(t.Context(), *doc.Last)
			if err != nil {
				t.Fatal(err)
			}
			public, err := json.Marshal([]any{s.poolPipeline.Status(), history})
			if err != nil || bytes.Contains(public, []byte("skipped401Ids")) || bytes.Contains(public, []byte("rejectedRepairRevision")) {
				t.Fatal("private guard exposed by public history or status", err)
			}
		})
	}
}

func TestPoolSub2RepairProtectionSurvivesRestart(t *testing.T) {
	f := newPipelineFixture(t, false)
	f.cfg.Target, f.cfg.Policy.CleanupEnabled = "sub2api", true
	f.p.deps.PlanRepairs = func(context.Context, poolPipelineConfiguration) (poolRepairPlan, error) {
		f.order = append(f.order, "plan")
		return poolRepairPlan{Skipped401IDs: []int64{62, 64}, Candidates: []poolRepairCandidate{{JobID: "fixture-job", RemoteID: "61"}}}, nil
	}
	start := f.p.deps.StartMaintenance
	f.p.deps.StartMaintenance = func(ctx context.Context, cfg poolPipelineConfiguration, id string) (poolPipelineMaintenance, error) {
		for _, remoteID := range []string{"61", "62", "64", "65"} {
			row := inventoryremote.Record{RemoteID: remoteID, UpstreamStatus: 429}
			if inventoryremote.Sub2CleanupAfterRepair(ctx, row) != (remoteID == "65") {
				t.Fatal("restored protection mismatch", remoteID)
			}
		}
		return start(ctx, cfg, id)
	}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	state := f.child(t)
	state.ExecutionDone, state.Settled, state.Status, state.FinishedAt = true, true, jobs.StatusFailed, f.clock
	f.states[state.Ref.ChildID] = state
	restarted, err := newPoolPipeline(f.p.dataRoot, f.p.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close(context.Background())
	restarted.now = f.p.now
	if err = restarted.Tick(t.Context()); err != nil || !slices.Equal(f.order, []string{"plan", "dispatch", "maintain"}) {
		t.Fatal("restart did not resume the original cycle exactly once", err, f.order)
	}
}

func TestPoolSub2RepairProtectionJournal(t *testing.T) {
	cycle := historyPoolCycle("test-repair-protection", "sub2api", time.Unix(1800000000, 0).UTC())
	cycle.Configuration.Policy.CleanupEnabled = true
	cycle.Children = []poolPipelineChild{historyPoolChild(cycle, "test-protection-child", "not_admitted")}
	cycle.Children[0].Candidate.RemoteID, cycle.Children[0].Code = "61", "not_admitted"
	if cycle.valid() {
		t.Fatal("cleanup with repair children accepted without its execution order")
	}
	cycle.RepairBeforeCleanup = true
	original, err := json.Marshal(cycle)
	var saved poolPipelineCycle
	if err != nil || decodePoolJournal(original, &saved) != nil || !saved.valid() ||
		inventoryremote.Sub2CleanupAfterRepair(saved.cleanupContext(t.Context()), inventoryremote.Record{RemoteID: "61", UpstreamStatus: 429}) {
		t.Fatal("reopened cycle lost the 401 IDs carried by its children")
	}
	for _, ids := range [][]int64{{0}, {-1}, {1 << 53}, {62, 62}, {63, 62}, make([]int64, 100001)} {
		cycle.Skipped401IDs = ids
		if cycle.valid() {
			t.Fatal("invalid private 401 ID list accepted")
		}
	}
	nulled := append(slices.Clone(original[:len(original)-1]), `,"skipped401Ids":null}`...)
	if decodePoolJournal(nulled, &poolPipelineCycle{}) == nil {
		t.Fatal("an explicit null cannot replace the private 401 list")
	}
}
