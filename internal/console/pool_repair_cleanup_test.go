package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
)

type repairProbeBlocked struct{}

func (repairProbeBlocked) Error() string                { return "synthetic upload check blocked" }
func (repairProbeBlocked) UploadOutcomeUncertain() bool { return false }

func TestPoolSub2RepairPrecedesAutomaticCleanup(t *testing.T) {
	for _, scenario := range []string{"rejected", "success", "probe-blocked", "preflight", "inferred", "multiple-errors", "provider-limit", "timeout", "new401", "changed", "changed-at-delete", "excluded", "cleanup-only", "priority-on"} {
		t.Run(scenario, func(t *testing.T) {
			s, manager := sharedMonitorFixture(t)
			job, row := poolSub2RepairFixture(t, s, manager, "cleanup-priority", 61)
			var deletes, observations atomic.Int32
			var done atomic.Bool
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodDelete:
					if r.URL.Path != "/api/v1/admin/accounts/61" {
						t.Error("wrong cleanup target")
					}
					deletes.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 61, "status": "error"}})
				case r.Method != http.MethodGet:
					t.Error("unexpected mutation")
					w.WriteHeader(400)
				case r.URL.Path == "/api/v1/admin/accounts":
					if r.URL.Query().Get("status") == "error" {
						if scenario == "new401" {
							writeScopedList(w)
							return
						}
					} else {
						n := observations.Add(1)
						if deletes.Load() > 0 {
							writeScopedList(w)
							return
						}
						if scenario == "changed" || scenario == "changed-at-delete" && n > 1 {
							changed := make(map[string]any)
							for k, v := range row {
								changed[k] = v
							}
							changed["updated_at"] = "2026-12-02T00:00:00Z"
							writeScopedList(w, changed)
							return
						}
					}
					writeScopedList(w, row)
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": row})
				}
			}))
			defer remote.Close()
			connectSharedMonitors(t, s, remote.URL, remote.URL)
			body := pipelinePoolPolicyBody(t, s, "sub2api", true)
			a := body["automationPolicy"].(poolAutomationPolicy)
			a.AutoReloginEnabled, a.ReloginFirst = scenario != "cleanup-only", scenario == "priority-on"
			a.ExcludedPlanTypes = []string{}
			if scenario == "excluded" {
				a.ExcludedPlanTypes = []string{"plus"}
			}
			policy := body["inventoryPolicy"].(replenish.Policy)
			policy.Enabled, policy.CleanupEnabled = false, true
			body["automationPolicy"], body["inventoryPolicy"] = a, policy
			applyUnifiedPool(t, s, body)
			manager.SetRunner(application.ReloginUploadRunner(manager, func(ctx context.Context, j *jobs.Job, _ func(jobs.JobEvent)) error {
				defer done.Store(true)
				switch scenario {
				case "success", "probe-blocked":
					manager.UpdateResult(j.ID, true, "synthetic")
					return nil
				case "preflight":
					return errors.New("preflight failed")
				case "multiple-errors":
					return errors.Join(&protocol.HTTPError{StatusCode: 403, Code: "account_disabled", LoginRejected: true}, errors.New("commit failed"))
				case "inferred":
					return &protocol.HTTPError{StatusCode: 403, Code: "account_disabled"}
				case "provider-limit":
					return &protocol.HTTPError{StatusCode: 429}
				case "timeout":
					return context.DeadlineExceeded
				default:
					manager.UpdateAutoRepair(j.ID, j.AutoRepairPendingAccountIDs, j.AutoRepairBackend, "account_deactivated", true)
					return &protocol.HTTPError{StatusCode: 403, Code: "account_deactivated", LoginRejected: true}
				}
			}, func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
				if scenario == "probe-blocked" {
					return repairProbeBlocked{}
				}
				return nil
			}))
			if err := s.poolPipeline.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			attempt := scenario != "excluded" && scenario != "new401" && scenario != "cleanup-only"
			if attempt {
				if observations.Load() != 0 || deletes.Load() != 0 || s.poolPipeline.Status().Phase != "repair" {
					t.Fatal("maintenance ran before repair settled", observations.Load(), deletes.Load())
				}
				manager.Start()
				waitConsoleState(t, manager, job.ID, func(j *jobs.Job) bool {
					return done.Load() && j.FinishedAt != nil && !manager.ActiveAccountOperation(j.ID)
				})
				if err := s.poolPipeline.Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			want := int32(0)
			if scenario == "rejected" || scenario == "priority-on" || scenario == "cleanup-only" {
				want = 1
			}
			if deletes.Load() != want || observations.Load() == 0 || done.Load() != attempt {
				t.Fatal("unexpected cleanup decision", deletes.Load(), observations.Load(), done.Load())
			}
			cfg, err := s.pipelineConfiguration(t.Context())
			if err != nil || cfg.ReloginFirst != a.ReloginFirst || cfg.AutoReloginEnabled != a.AutoReloginEnabled {
				t.Fatal("effective priority rewrote the saved policy", err)
			}
			if s.poolPipeline.Status().SaveBlocked {
				t.Fatal("repair or cleanup did not settle")
			}
			if scenario == "probe-blocked" {
				status := s.poolPipeline.Status()
				if len(status.Children) != 1 || !status.Children[0].SyncFailed || status.Children[0].LoginFailed {
					t.Fatal("delivery refusal mistaken for successful upload or failed login")
				}
			}
		})
	}
}

func TestPoolSub2RepairPrecedesAutomaticCleanupTimeoutRechecksDemand(t *testing.T) {
	s := newMissingSub2Pool(t)
	manager := s.jobs
	job, row := poolSub2RepairFixture(t, s, manager, "timeout-recheck", 61)
	healthy := maps.Clone(row)
	healthy["status"], healthy["error_message"], healthy["schedulable"] = "active", "", true
	healthy["updated_at"] = "2026-12-02T00:00:00Z"
	var plans, observations, attempts, writes atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			if r.URL.Query().Get("status") == "error" {
				plans.Add(1)
			} else if observations.Add(1) == 4 {
				// Only the next cycle's replenishment observation sees recovery.
				writeScopedList(w, healthy)
				return
			}
			writeScopedList(w, row)
		case "GET /api/v1/admin/accounts/61":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": row})
		default:
			writes.Add(1)
			t.Error("unexpected management request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer remote.Close()
	connectSharedMonitors(t, s, remote.URL, remote.URL)
	body := pipelinePoolPolicyBody(t, s, "sub2api", true)
	a := body["automationPolicy"].(poolAutomationPolicy)
	a.AutoReloginEnabled, a.ReloginFirst, a.ExcludedPlanTypes = true, true, []string{}
	p := body["inventoryPolicy"].(replenish.Policy)
	p.Enabled, p.CleanupEnabled, p.CountEnabled, p.QuotaEnabled, p.AdvanceEnabled = true, true, true, false, false
	p.TargetCount, p.RoundLimit, p.TotalLimit, p.CooldownMinutes = 1, 1, 1, 0
	body["automationPolicy"], body["inventoryPolicy"] = a, p
	applyUnifiedPool(t, s, body)
	manager.SetRunner(application.ReloginUploadRunner(manager, func(_ context.Context, j *jobs.Job, _ func(jobs.JobEvent)) error {
		if j.ID != job.ID || j.Automation.Purpose != jobs.AutomaticPurposeRepair401 || attempts.Add(1) != 1 {
			t.Error("replayed or unrelated child")
		}
		return context.DeadlineExceeded
	}, func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
		t.Error("timeout before authorization reached upload")
		return errors.New("unexpected upload")
	}))
	if err := s.poolPipeline.Tick(t.Context()); err != nil || observations.Load() != 0 || writes.Load() != 0 {
		t.Fatal("maintenance ran before repair settled", err)
	}
	manager.Start()
	waitConsoleState(t, manager, job.ID, func(j *jobs.Job) bool {
		return attempts.Load() > 0 && j.FinishedAt != nil && !manager.ActiveAccountOperation(j.ID)
	})
	if err := s.poolPipeline.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	doc, err := s.poolPipeline.readDocument(t.Context())
	status := s.poolPipeline.Status()
	if err != nil || doc.Current != nil || doc.Last == nil || len(doc.Last.Children) != 1 || status.SaveBlocked || status.NeedsReview ||
		len(status.Children) != 1 || !status.Children[0].Settled || !status.Children[0].LoginFailed || status.Children[0].SyncFailed {
		t.Fatal("timeout kept the parent waiting", err)
	}
	child := doc.Last.Children[0].State
	paused, ok := manager.Get(job.ID)
	if !child.ExecutionDone || !child.PersistenceConfirmed || !child.NeedsReview || child.Code != "recovery_pending" ||
		child.Status != jobs.StatusFailed || child.AuthorizationSaved || child.UploadStatus != "skipped" ||
		child.RejectedRepairRevision != "" || !ok || !paused.AutoRepairSyncPaused {
		t.Fatal("timeout lost its local hold or became a confirmed rejection", child.Status, child.UploadStatus)
	}
	run, err := s.replenish.RunReceipt(t.Context(), "sub2api", doc.Last.Maintenance.OperationID)
	if err != nil || !run.Settled() || len(run.CleanupResults) != 1 || run.CleanupDispatched != 0 || run.Cleaned != 0 ||
		run.ReplenishStage == nil || run.ReplenishStage.Code != "total_limit" || run.Trigger != "count_low" ||
		run.Dispatched != 0 || run.Accepted != 0 || plans.Load() != 1 || observations.Load() != 2 || writes.Load() != 0 {
		t.Fatal("timeout did not recheck demand against the retained row", err, run.Code, run.Trigger, run.ReplenishStage, plans.Load(), observations.Load())
	}
	if kept := run.CleanupResults[0]; kept.RemoteID != "61" || kept.Outcome != "retained" || kept.Code != "cleanup_relogin_not_failed" {
		t.Fatal("unconfirmed 401 lost deletion protection", kept.Code)
	}

	check, confirm := poolCheckFromPage(t, s)
	reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", check, s.token)
	next := s.poolPipeline.Status()
	if reply.Code != http.StatusOK || next.SaveBlocked || next.CycleID == doc.Last.ID || next.MaintenanceOperationID == run.OperationID {
		t.Fatal("new user check did not complete independently", reply.Code, next.Phase)
	}
	confirm(reply)
	fresh, err := s.replenish.RunReceipt(t.Context(), "sub2api", next.MaintenanceOperationID)
	if err != nil || !fresh.Settled() || fresh.ReplenishStage == nil || fresh.ReplenishStage.Code != "satisfied" ||
		fresh.CleanupDispatched != 0 || fresh.Dispatched != 0 || plans.Load() != 2 || observations.Load() != 4 || attempts.Load() != 1 || writes.Load() != 0 {
		t.Fatal("new cycle replayed repair or reused stale demand", err, fresh.Code, fresh.ReplenishStage, plans.Load(), observations.Load(), attempts.Load())
	}
}

func TestPoolSub2RepairAndRateLimitAreIndependent(t *testing.T) {
	t.Run("provider-limit", func(t *testing.T) { checkIndependentRepair(t, false) })
	t.Run("timeout-clean-and-replenish", func(t *testing.T) { checkIndependentRepair(t, true) })
}

func checkIndependentRepair(t *testing.T, replenishAfterTimeout bool) {
	s := newMissingSub2Pool(t)
	manager := s.jobs
	job, unauthorized := poolSub2RepairFixture(t, s, manager, "blocked401", 61)
	_, limited := poolSub2RepairFixture(t, s, manager, "limited429", 62)
	setExhaustedSub2Window(limited)
	transient := scopedErrorAccount(64, "temporary")
	transient["error_message"] = "Custom error code 429: synthetic"
	_, cooling := poolSub2RepairFixture(t, s, manager, "cooling401", 63)
	cooling["status"], cooling["error_message"] = "active", ""
	cooling["temp_unschedulable_reason"] = "OAuth 401: synthetic"
	cooling["temp_unschedulable_until"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	var deletes, attempts, uploads atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case replenishAfterTimeout && r.Method == http.MethodPost && r.URL.Path == scopedImportEndpoint:
			if deletes.Load() != 1 || uploads.Add(1) != 1 {
				t.Error("replenishment repeated or preceded cleanup")
			}
			writeScopedReceipt(w, "created", 65)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/admin/accounts/62":
			deletes.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 62, "status": "error"}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts":
			if r.URL.Query().Get("status") == "error" {
				writeScopedList(w, unauthorized, limited)
			} else if deletes.Load() == 0 {
				writeScopedList(w, unauthorized, cooling, transient, limited)
			} else {
				writeScopedList(w, unauthorized, cooling)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts/61":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": unauthorized})
		default:
			t.Error("unexpected remote operation", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer remote.Close()
	connectSharedMonitors(t, s, remote.URL, remote.URL)
	body := pipelinePoolPolicyBody(t, s, "sub2api", true)
	a := body["automationPolicy"].(poolAutomationPolicy)
	a.AutoReloginEnabled, a.ReloginFirst, a.ExcludedPlanTypes = true, false, []string{}
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.Enabled, policy.CleanupEnabled, policy.CleanupLimit = false, true, 1
	var fallbackID string
	if replenishAfterTimeout {
		fallbackID = importManualSub2Credential(t, s, "independent").ID
		policy.Enabled, policy.CountEnabled, policy.AdvanceEnabled, policy.QuotaEnabled = true, true, false, false
		policy.TotalLimit, policy.RoundLimit, policy.TargetCount = 5, 1, 2
		policy.SourceScope, policy.SourcePreference = replenish.SourceAll, replenish.CredentialsFirst
	}
	body["automationPolicy"], body["inventoryPolicy"] = a, policy
	applyUnifiedPool(t, s, body)
	manager.SetRunner(application.ReloginUploadRunner(manager, func(ctx context.Context, j *jobs.Job, _ func(jobs.JobEvent)) error {
		if j.ID != job.ID {
			t.Error("attempted login for rate limit or temporary cooldown")
		}
		attempts.Add(1)
		if replenishAfterTimeout {
			return context.DeadlineExceeded
		}
		return &protocol.HTTPError{StatusCode: 429}
	}, func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
		t.Error("rate limit reached upload")
		return errors.New("unexpected upload")
	}))
	if err := s.poolPipeline.Tick(t.Context()); err != nil || deletes.Load() != 0 {
		t.Fatal("early cleanup or planning failure", err)
	}
	manager.Start()
	waitConsoleState(t, manager, job.ID, func(j *jobs.Job) bool {
		return attempts.Load() > 0 && j.FinishedAt != nil && !manager.ActiveAccountOperation(j.ID)
	})
	if err := s.poolPipeline.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	doc, err := s.poolPipeline.readDocument(t.Context())
	if err != nil || doc.Current != nil || doc.Last == nil || !doc.Last.RepairBeforeCleanup ||
		doc.Last.Configuration.ReloginFirst || len(doc.Last.Children) != 1 || attempts.Load() != 1 || deletes.Load() != 1 {
		t.Fatal("unexpected cycle", err, attempts.Load(), deletes.Load())
	}
	run, err := s.replenish.RunReceipt(t.Context(), "sub2api", doc.Last.Maintenance.OperationID)
	if err != nil || run.Pending != 0 || len(run.CleanupResults) != 4 {
		t.Fatal("missing settled cleanup receipt", err, run.Code, len(run.CleanupResults))
	}
	if replenishAfterTimeout && (uploads.Load() != 1 || run.Dispatched != 1 || run.Accepted != 1 ||
		len(run.Claims) != 1 || run.Claims[0].ID != fallbackID || run.Cleaned != 1 || !run.Settled()) {
		t.Fatal("independent cleanup and replenishment did not settle once", run.Code, run.Trigger, run.Cleaned, run.Accepted, uploads.Load())
	}
	for _, row := range run.CleanupResults {
		switch row.RemoteID {
		case "61", "63":
			if row.UpstreamStatus != 401 || row.Outcome != "retained" || row.Code != "cleanup_relogin_not_failed" {
				t.Fatal("401 not protected", row.Code)
			}
		case "64":
			if row.UpstreamStatus != 429 || row.Outcome != "retained" || row.Code != "cleanup_quota_unconfirmed" {
				t.Fatal("ordinary 429 not retained", row.Code)
			}
		case "62":
			if row.UpstreamStatus != 429 || row.Outcome != "deleted" {
				t.Fatal("429 did not receive the sole cleanup slot", row.Code)
			}
		default:
			t.Fatal("unrecognized cleanup record")
		}
	}
}

func TestPoolSub2RepairCleanupOrderSurvivesRestart(t *testing.T) {
	for _, scenario := range []string{"missing-order", "missing-order-after-repairs", "missing-order-wait", "repair-wait"} {
		t.Run(scenario, func(t *testing.T) {
			f := newPipelineFixture(t, false)
			f.cfg.Target, f.cfg.Policy.CleanupEnabled = "sub2api", true
			start := f.p.deps.StartMaintenance
			f.p.deps.StartMaintenance = func(ctx context.Context, cfg poolPipelineConfiguration, id string) (poolPipelineMaintenance, error) {
				if inventoryremote.Sub2CleanupAfterRepair(ctx, inventoryremote.Record{UpstreamStatus: 401}) {
					t.Fatal("missing failure receipt allowed automatic cleanup")
				}
				return start(ctx, cfg, id)
			}
			path := filepath.Join(f.p.root, "state.json")
			var original []byte
			if scenario != "repair-wait" {
				cycle := f.p.newCycle(f.cfg)
				cycle.RepairBeforeCleanup, cycle.Phase = false, "maintenance_intent"
				switch scenario {
				case "missing-order-after-repairs":
					cycle.RepairsDone = true
				case "missing-order-wait":
					cycle.Phase = "maintenance_wait"
					cycle.Maintenance = poolPipelineMaintenance{OperationID: "old-operation", Found: true, Code: "started", PolicyRevision: f.cfg.Policy.Revision, ConfigRevision: f.cfg.ConfigRevision}
				}
				doc := poolPipelineDocument{SchemaVersion: 1, Revision: 1, Next: map[string]time.Time{}, Current: cycle}
				if err := f.p.saveJSON(t.Context(), path, doc); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				original = data
			} else if err := f.p.Tick(t.Context()); err != nil || len(f.order) != 2 || f.order[0] != "plan" {
				t.Fatal("maintenance bypassed new cycle ordering", err, f.order)
			}
			restarted, err := newPoolPipeline(f.p.dataRoot, f.p.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close(context.Background())
			restarted.now = f.p.now
			if scenario != "repair-wait" {
				if err := restarted.Tick(t.Context()); !errors.Is(err, errPoolPipelineStorage) || restarted.Status().Available || len(f.order) != 0 || f.manuals.Load() != 0 {
					t.Fatal("orderless maintenance was resumed", err, f.order)
				}
				if data, err := os.ReadFile(path); err != nil || !bytes.Equal(original, data) {
					t.Fatal("invalid order rewritten", err)
				}
				return
			}
			if err := restarted.Tick(t.Context()); err != nil || restarted.Status().Phase != "repair" {
				t.Fatal("lost original repair wait", err)
			}
			if len(f.order) != 2 {
				t.Fatal("restart repeated dispatch or ran maintenance early", f.order)
			}
			state := f.child(t)
			state.ExecutionDone, state.Settled, state.Status, state.FinishedAt = true, true, jobs.StatusFailed, f.clock
			f.states[state.Ref.ChildID] = state
			if err := restarted.Tick(t.Context()); err != nil || len(f.order) != 3 || f.order[2] != "maintain" || restarted.Status().SaveBlocked {
				t.Fatal("failed to settle after restart", err, f.order)
			}
		})
	}
}

func TestPoolSub2RepairCleanupAdoptsOnlyIndependentReceipt(t *testing.T) {
	for _, missing := range []bool{false, true} {
		name := "confirmed"
		if missing {
			name = "lost-receipt"
		}
		t.Run(name, func(t *testing.T) {
			f := newPipelineFixture(t, false)
			f.cfg.Target, f.cfg.Policy.CleanupEnabled = "sub2api", true
			f.legacy = poolPipelineMaintenance{OperationID: "pending-independent", Found: true, Code: "started", PolicyRevision: f.cfg.Policy.Revision, ConfigRevision: f.cfg.ConfigRevision}
			if !missing {
				f.runs[f.legacy.OperationID] = f.legacy
			}
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			restarted, err := newPoolPipeline(f.p.dataRoot, f.p.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close(context.Background())
			restarted.now = f.p.now
			if err := restarted.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			doc, err := restarted.readDocument(t.Context())
			if err != nil || doc.Current == nil || !doc.Current.RepairsDone || doc.Current.RepairBeforeCleanup || doc.Current.Phase != "maintenance_wait" ||
				doc.Current.Maintenance.OperationID != f.legacy.OperationID || doc.Current.Maintenance.NeedsReview != missing || !restarted.Status().SaveBlocked {
				t.Fatal("lost independent operation or review barrier", err)
			}
			if len(f.order) == 0 {
				t.Fatal("original receipt was not checked")
			}
			for _, step := range f.order {
				if step != "recover" {
					t.Fatal("independent recovery started other work", f.order)
				}
			}
		})
	}
}

func setExhaustedSub2Window(row map[string]any) {
	now := time.Now().UTC()
	stamp, reset := now.Add(-time.Minute).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)
	if row["status"] == "error" {
		// The error list supplies a diagnostic, so repair discovery need not
		// request missing details. Only the matching window authorizes cleanup.
		row["error_message"] = "synthetic non-login failure"
	}
	row["rate_limited_at"], row["rate_limit_reset_at"] = stamp, reset
	version := now.Add(-time.Minute).Truncate(time.Second).UnixNano()
	row["extra"] = map[string]any{"codex_usage_field_versions": map[string]any{"codex_7d_used_percent": version, "codex_7d_reset_at": version}, "codex_usage_updated_at": stamp, "codex_7d_used_percent": 100, "codex_7d_reset_at": reset}
}
