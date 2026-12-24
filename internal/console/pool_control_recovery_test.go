package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

func savePoolRecoveryParent(t *testing.T, s *Server, r replenish.Run) poolPipelineDocument {
	t.Helper()
	p := s.poolPipeline
	cfg, err := s.pipelineConfiguration(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c := p.newCycle(cfg)
	c.Phase, c.RepairsDone = "maintenance_wait", true
	c.Maintenance = poolMaintenanceProjection(r)
	c.NeedsReview = c.Maintenance.NeedsReview
	d, err := p.readDocument(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d.Current = c
	if err := p.saveDocument(t.Context(), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestPoolPipelineNeverOrphansIndexedRecovery(t *testing.T) {
	for _, stage := range []string{"before-first-attempt", "after-preparation", "missing-run", "unreadable-index"} {
		t.Run(stage, func(t *testing.T) {
			f := newPoolV3LegacyFixture(t, 2, "inventory", "sub2api")
			s := f.server
			applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
			r := poolWaitingRun(t, s, "auto-maintain", false)
			d := savePoolRecoveryParent(t, s, r)
			base := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", r.Target)
			path := filepath.Join(base, "runs", r.OperationID+".json")
			r.Code, r.ReplenishStage.Code = "started", "started"
			r.PolicySnapshot = &replenish.RunPolicy{IntervalMinutes: d.Current.Configuration.Policy.IntervalMinutes}
			switch stage {
			case "before-first-attempt":
				r.AccountAttempts = nil
				writeSafetyDocument(t, path, r)
			case "after-preparation":
				j, err := s.jobs.Submit(jobs.Spec{ID: "original-job", Email: "original@example.invalid"})
				if err != nil || !s.jobs.Cancel(j.ID) {
					t.Fatal(err)
				}
				a := &r.AccountAttempts[0]
				a.ExecutionDone, a.PersistenceConfirmed, a.Settled, a.NeedsReview = true, true, true, false
				a.Status, a.Code = "succeeded", ""
				writeSafetyDocument(t, path, r)
			case "missing-run", "unreadable-index":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if stage == "unreadable-index" {
					writeSafetyDocument(t, filepath.Join(base, "waiting-accounts", r.OperationID+".json"), map[string]any{"schema": 1, "operationId": "wrong-owner"})
				}
			}
			if err := s.poolPipeline.Resolve(t.Context(), d.Current.ID, d.Revision); err == nil {
				t.Fatal("explicit end orphaned an indexed recovery")
			}
			after, err := s.poolPipeline.readDocument(t.Context())
			if err != nil || after.Current == nil || after.Current.ID != d.Current.ID || after.Revision != d.Revision || f.remoteRequests.Load() != 0 {
				t.Fatal("rejected local end changed the parent", err)
			}
			if stage == "before-first-attempt" || stage == "after-preparation" {
				if err := s.poolPipeline.Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
				final, err := s.replenish.RunReceipt(t.Context(), r.Target, r.OperationID)
				if err != nil || final.FinishedAt.IsZero() || final.Dispatched != 0 || f.remoteRequests.Load() != 0 {
					t.Fatal("original recovery did not close the interrupted checkpoint", err, final.Code)
				}
			}
		})
	}
}

func TestPoolAccountWorkerRequiresOriginalWaitIndex(t *testing.T) {
	for _, action := range []string{"execute", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			f := newPoolV3LegacyFixture(t, 2, "inventory", "sub2api")
			s := f.server
			applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", action == "auto-maintain"))
			r := poolWaitingRun(t, s, action, false)
			if action == "auto-maintain" {
				savePoolRecoveryParent(t, s, r)
			}
			if err := os.Remove(filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", r.Target, "waiting-accounts", r.OperationID+".json")); err != nil {
				t.Fatal(err)
			}
			ref := jobs.AutomationRef{CycleID: r.OperationID, ChildID: r.AccountAttempts[0].ChildID, Target: r.Target, PolicyRevision: r.PolicyRevision, ConfigRevision: r.ConfigRevision, Purpose: jobs.AutomaticPurposeReplenishAccount}
			release, err := s.guardPoolPipelineChild(t.Context(), ref)
			if release != nil {
				release()
			}
			if release != nil || !errors.Is(err, jobs.ErrAutomaticChildChanged) {
				t.Fatal("missing durable index authorized a child", err)
			}
			if _, err := s.replenish.Continue(t.Context(), r.Target, r.OperationID); !errors.Is(err, replenish.ErrStorage) {
				t.Fatal("missing index allowed continuation", err)
			}
			if f.remoteRequests.Load() != 0 {
				t.Fatal("missing reference reached remote")
			}
		})
	}
}

func TestPoolTransferEndHTTPKeepsIndependentAccountFence(t *testing.T) {
	for _, owner := range []string{"manual", "legacy", "pipeline"} {
		t.Run(owner, func(t *testing.T) {
			f := newPoolV3LegacyFixture(t, 2, "inventory", "sub2api")
			s := f.server
			if owner != "legacy" {
				applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", owner == "pipeline"))
			}
			action := "auto-maintain"
			if owner == "manual" {
				action = "execute"
			}
			r := poolWaitingRun(t, s, action, owner == "legacy")
			r.Code = "started"
			r.PolicySnapshot = &replenish.RunPolicy{IntervalMinutes: 5}
			if r.ReplenishStage != nil {
				r.ReplenishStage.Code = "started"
			}
			r.Dispatched, r.Accepted, r.Planned = 1, 1, 1
			a := &r.AccountAttempts[0]
			a.Status, a.Code, a.OperationAt, a.AuthorizationID = "succeeded", "", r.At, "synthetic-assignment"
			a.Settled, a.ExecutionDone, a.PersistenceConfirmed, a.AuthorizationSaved, a.NeedsReview, a.TransferPending = true, true, true, true, false, true
			a.Delivery.Digest, a.Delivery.Email, a.Delivery.UserID, a.Delivery.WorkspaceID = strings.Repeat("b", 64), a.Candidate.Email, "synthetic-user", "synthetic-workspace"
			a.Delivery.Outcome, a.Delivery.Code, a.Delivery.RemoteID, a.Delivery.UploadedAt = "saved", "remote_accepted", "74", time.Now().UTC()
			base := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", r.Target)
			writeSafetyDocument(t, filepath.Join(base, "runs", r.OperationID+".json"), r)
			writeSafetyDocument(t, filepath.Join(base, "account-deliveries", a.ChildID+".json"), map[string]any{"schema": 1, "delivery": a.Delivery})
			path := "/api/inventory/targets/" + r.Target + "/finish-waiting"
			body := map[string]any{"operationId": r.OperationID, "configRevision": r.ConfigRevision, "policyRevision": r.PolicyRevision}
			if owner != "manual" {
				body["expectedAction"] = action
			}
			if owner == "pipeline" {
				d := savePoolRecoveryParent(t, s, r)
				if w := frontendRequest(s, http.MethodPost, path, body, s.token); w.Code != http.StatusConflict {
					t.Fatal("automatic parent bypassed", w.Code)
				}
				path = "/api/pool-monitor/resolve"
				body = map[string]any{"cycleId": d.Current.ID, "revision": d.Revision, "action": "finish-waiting"}
			} else if owner == "legacy" && !poolLegacyWaitVisible(t, s, r) {
				t.Fatal("missing legacy transfer hint")
			}
			if w := frontendRequest(s, http.MethodPost, path, body, s.token); w.Code < 400 {
				t.Fatal("no worker exit proof", w.Code)
			}
			j, err := s.jobs.Submit(jobs.Spec{ID: a.JobID, Email: a.Candidate.Email})
			if err != nil || !s.jobs.Cancel(j.ID) {
				t.Fatal(err)
			}
			w := frontendRequest(s, http.MethodPost, path, body, s.token)
			if w.Code != http.StatusOK {
				t.Fatal("local release failed", w.Code)
			}
			if owner == "pipeline" {
				var response struct{ Pipeline poolPipelineStatus }
				if json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Pipeline.SaveBlocked || !response.Pipeline.NeedsReview || response.Pipeline.ResolvedAt.IsZero() {
					t.Fatal("missing parent review")
				}
			}
			got, err := s.replenish.RunReceipt(t.Context(), r.Target, r.OperationID)
			if err != nil || got.Code != "account_wait_ended_review" || got.Settled() || got.AccountAttempts[0] != *a || got.FinishedAt.IsZero() {
				t.Fatal("original facts changed", err, got.Code)
			}
			if blocked, err := s.replenish.AccountSourceBlocked(t.Context(), a.Candidate.SourceID, a.JobID); err != nil || !blocked {
				t.Fatal("account no longer fenced", err)
			}
			applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, r.Target, false))
			if f.remoteRequests.Load() != 0 {
				t.Fatal("local release made remote requests")
			}
		})
	}
}

func TestPoolPipelineResolutionReturnsConflictOnControlContention(t *testing.T) {
	f := newPoolV3LegacyFixture(t, 2, "inventory", "sub2api")
	s := f.server
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
	d := savePoolRecoveryParent(t, s, poolWaitingRun(t, s, "auto-maintain", false))
	release, err := s.replenish.TryHoldControlResolution(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/resolve", map[string]any{"action": "finish-waiting", "cycleId": d.Current.ID, "revision": d.Revision}, s.token)
	var result struct{ Code string }
	after, err := s.poolPipeline.readDocument(t.Context())
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Code != "busy" ||
		err != nil || after.Current == nil || after.Revision != d.Revision || f.remoteRequests.Load() != 0 {
		t.Fatal("busy resolution did not retain the current revision", w.Code, err)
	}
}

func TestPoolLegacyScheduleBindingBeforeScheduledMarker(t *testing.T) {
	for _, ref := range []string{"absent", "original", "other", "unreadable"} {
		t.Run(ref, func(t *testing.T) {
			f := newPoolV3LegacyFixture(t, 2, "inventory", "sub2api")
			s := f.server
			r := poolWaitingRun(t, s, "auto-maintain", false)
			base := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", r.Target)
			if ref != "absent" {
				id := r.OperationID
				if ref != "original" {
					id = "different-operation"
				}
				if ref == "other" {
					other := r
					other.OperationID, other.Code, other.FinishedAt = id, "satisfied", time.Now().UTC()
					other.AccountAttempts = nil
					writeSafetyDocument(t, filepath.Join(base, "runs", id+".json"), other)
				}
				writeSafetyDocument(t, filepath.Join(base, "scheduled-operation.json"), map[string]any{"operationId": id, "intervalMinutes": 11})
			}
			j, err := s.jobs.Submit(jobs.Spec{ID: "original-job", Email: "original@example.invalid"})
			if err != nil || !s.jobs.Cancel(j.ID) {
				t.Fatal(err)
			}
			want := ref == "absent" || ref == "original"
			visible := s.legacyPoolWait(t.Context(), &r)
			end, err := s.finishIndependentPoolWait(t.Context(), r.Target, r.OperationID, r.PolicyRevision, r.ConfigRevision, r.Action)
			indexed, indexErr := s.replenish.HasAccountWait(r.Target, r.OperationID)
			if visible != want || (err == nil) != want || !end.FinishedAt.IsZero() != want || indexed == want || indexErr != nil || f.remoteRequests.Load() != 0 {
				t.Fatal("legacy pointer ownership mismatch", visible, indexed, err, indexErr)
			}
		})
	}
}

func pipelineCPACleanupFixture(t *testing.T) (*pipelineFixture, *Server, replenish.Run, func()) {
	t.Helper()
	f := newPipelineFixture(t, true)
	f.cfg.ConfigRevision = "abc002"
	f.cfg.Policy.CleanupEnabled = true
	s := newManualInventoryTestServer(t)
	stock := importManualSub2Credential(t, s, "synthetic-cleanup")
	const op = "scheduled-cleanup"
	const upload = "original-upload"
	version := replenish.Version(f.cfg.ConfigRevision)
	remote := stock.Email + ".json"
	ctx := t.Context()
	_, err := s.inventory.ClaimSelected(ctx, "cpa", "https://example.invalid", version, f.cfg.Policy.Revision, upload, inventory.Selection{ID: stock.ID, Revision: stock.Revision})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []inventory.Update{
		{State: "dispatching", Code: "upload_intent", Binding: upload, Digest: strings.Repeat("a", 64), RemoteID: remote},
		{State: "accepted", Code: "remote_accepted", RemoteID: remote},
		{State: "deleting", Code: "delete_intent", CleanupOperationID: op, CleanupConfigVersion: version, CleanupPolicyVersion: f.cfg.Policy.Revision},
		{State: "delete_unknown", Code: "delete_result_unknown"},
	} {
		if _, err := s.inventory.Transition(ctx, stock.ID, upload, event); err != nil {
			t.Fatal("fixture", event.State, err)
		}
	}
	run := replenish.Run{
		Schema: 1, Target: "cpa", OperationID: op, At: f.clock.Add(-time.Minute), FinishedAt: f.clock, Scheduled: true,
		Action: "auto-maintain", Code: "automatic_attention", ConfigRevision: f.cfg.ConfigRevision, PolicyRevision: f.cfg.Policy.Revision,
		CleanupDispatched: 1, Pending: 1, NextInspectionAt: f.clock.Add(5 * time.Minute),
		CleanupResults: []replenish.CleanupResult{{InventoryID: stock.ID, OperationID: op, RemoteID: remote, Code: "delete_result_unknown", Outcome: "unknown"}},
		CleanupStage:   &replenish.RunStage{Code: "delete_result_unknown", Pending: 1},
		ReplenishStage: &replenish.RunStage{Code: "automatic_disabled"},
	}
	root := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "cpa")
	writeSafetyDocument(t, filepath.Join(root, "runs", op+".json"), run)
	writeSafetyDocument(t, filepath.Join(root, "scheduled-operation.json"), map[string]any{"operationId": op, "intervalMinutes": 5})
	f.p.deps.Schedule, f.p.deps.ResumeMaintenance = s.poolPipelineSchedule, s.resumePoolPipelineMaintenance
	return f, s, run, func() {
		t.Helper()
		if _, err := s.inventory.Transition(ctx, stock.ID, upload, inventory.Update{State: "deleted", Code: "absence_confirmed"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPoolPipelineConfirmedCPAScheduleKeepsOriginalDeadline(t *testing.T) {
	f, s, run, confirm := pipelineCPACleanupFixture(t)
	confirm()
	ctx := t.Context()
	current, err := s.replenish.RunReceipt(ctx, "cpa", run.OperationID)
	if err != nil || !current.Settled() || current.CleanupResults[0].VerificationCode != "absence_confirmed" || run.Settled() {
		t.Fatal("fixture did not establish later local confirmation", err)
	}
	for range 3 {
		if err := f.p.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	archives, err := f.p.historyNames()
	if err != nil || len(archives) != 0 || f.p.Status().SaveBlocked || len(f.order) != 0 || !f.p.Status().NextInspectionAt.Equal(run.NextInspectionAt) || f.writes.Load() != 0 {
		t.Fatalf("same confirmed scheduled operation repeatedly adopted: archives=%d revision=%d order=%v err=%v", len(archives), f.p.Status().Revision, f.order, err)
	}
}

func TestPoolPipelineArchivedScheduleKeepsOneOwner(t *testing.T) {
	for _, scenario := range []string{"same-parent", "restart", "other-target", "same-target"} {
		t.Run(scenario, func(t *testing.T) {
			f, s, run, confirm := pipelineCPACleanupFixture(t)
			f.cfg.AutoReloginEnabled = false
			ctx, op := t.Context(), run.OperationID
			if err := f.p.Tick(ctx); err != nil || !f.p.Status().NeedsReview || !f.p.Status().SaveBlocked {
				t.Fatal("old unresolved operation must first be adopted", err)
			}
			owner := f.p.Status().CycleID
			confirm()
			if err := f.p.Tick(ctx); err != nil || f.p.Status().SaveBlocked || f.p.Status().CycleID != owner || f.p.Status().State != "settled" {
				t.Fatal("original parent must settle on local proof", err)
			}
			switch scenario {
			case "other-target":
				f.cfg.Target = "sub2api"
				f.cfg.Revision++
				if err := f.p.Tick(ctx); err != nil || f.p.Status().CycleID == owner {
					t.Fatal("fixture did not replace Last on another target", err)
				}
				f.cfg.Target = "cpa"
				f.cfg.Revision++
			case "same-target":
				if err := f.p.CheckNow(ctx, f.checkSnapshot()); err != nil || f.p.Status().CycleID == owner {
					t.Fatal("fixture did not replace Last on same target", err)
				}
			}
			d, err := f.p.readDocument(ctx)
			if err != nil || d.Current != nil {
				t.Fatal("expected an idle journal", err)
			}
			if scenario != "same-parent" {
				original := f.p
				if err := original.Close(ctx); err != nil {
					t.Fatal(err)
				}
				f.p, err = newPoolPipeline(original.dataRoot, original.deps)
				if err != nil {
					t.Fatal(err)
				}
				f.p.now = original.now
			}
			before, err := f.p.historyNames()
			if err != nil {
				t.Fatal(err)
			}
			item := filepath.Join(s.cfg.OutputRoot, "credential-inventory", "v1", "items", run.CleanupResults[0].InventoryID+".json")
			if err := os.Rename(item, item+".hidden"); err != nil {
				t.Fatal(err)
			}
			if again, err := s.poolPipelineSchedule(ctx, "cpa"); err != nil || !again.Found || again.Settled {
				t.Fatal("fixture did not lose only the separate cleanup proof", err)
			}
			resumes := 0
			resume := f.p.deps.ResumeMaintenance
			f.p.deps.ResumeMaintenance = func(ctx context.Context, cfg poolPipelineConfiguration, receipt poolPipelineMaintenance) (poolPipelineMaintenance, error) {
				resumes++
				return resume(ctx, cfg, receipt)
			}
			for range 2 {
				if err := f.p.Tick(ctx); !errors.Is(err, errPoolRecovery) || !f.p.Status().SaveBlocked {
					t.Fatal(err)
				}
			}
			if !errors.Is(f.p.SaveBarrier(ctx), errPoolPipelineBusy) {
				t.Fatal("recovery veto and save barrier disagree")
			}
			mid, err := f.p.readDocument(ctx)
			if err != nil || mid.Current != nil || mid.Revision != d.Revision || resumes != 0 || !mid.Next["cpa"].Equal(d.Next["cpa"]) {
				t.Errorf("archived operation acquired a second live parent: active=%v resumes=%d err=%v", mid.Current != nil, resumes, err)
			}
			if err := os.Rename(item+".hidden", item); err != nil {
				t.Fatal(err)
			}
			if err := f.p.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			if err := f.p.SaveBarrier(ctx); err != nil {
				t.Fatal("restored proof did not release save barrier", err)
			}
			after, err := f.p.historyNames()
			if err != nil || len(after) != len(before) {
				t.Errorf("restored proof added archives: before=%d after=%d err=%v", len(before), len(after), err)
			}
			oldPipeline := s.poolPipeline
			s.poolPipeline = f.p
			defer func() { s.poolPipeline = oldPipeline }()
			rows, total, err := s.readPoolHistory(ctx, "cpa", op, 1, 25)
			if err != nil || total != 1 || len(rows) != 1 || rows[0].(map[string]any)["operationId"] != owner {
				t.Fatalf("original operation history lost unique ownership: total=%d err=%v", total, err)
			}
		})
	}
}

func TestPoolPipelineLegacyOwnershipIsPerTarget(t *testing.T) {
	f := newPipelineFixture(t, true)
	ctx := t.Context()
	for _, target := range []string{"cpa", "sub2api"} {
		f.cfg.Target = target
		f.cfg.Revision++
		f.legacy = poolPipelineMaintenance{Found: true, NeedsReview: true, OperationID: "same-operation", Code: "automatic_attention",
			FinishedAt: f.clock, NextAt: f.clock.Add(5 * time.Minute), PolicyRevision: f.cfg.Policy.Revision, ConfigRevision: f.cfg.ConfigRevision}
		f.runs[f.legacy.OperationID] = f.legacy
		if err := f.p.Tick(ctx); err != nil {
			t.Fatal("each target has its own recovery scope", err)
		}
		st := f.p.Status()
		if st.Target != target || st.CycleID == "" || !st.SaveBlocked || !st.NeedsReview || st.MaintenanceOperationID != f.legacy.OperationID {
			t.Fatal("target inherited another target's release", target)
		}
		if err := f.p.Resolve(ctx, st.CycleID, st.Revision); err != nil {
			t.Fatal("local release failed", err)
		}
	}
	d, err := f.p.readDocument(ctx)
	if err != nil || len(d.ReleasedOperations) != 2 || d.ReleasedOperations["cpa"] != f.legacy.OperationID || d.ReleasedOperations["sub2api"] != f.legacy.OperationID {
		t.Fatal("target release was lost", err)
	}
}

func TestPoolPipelineFinishedReceiptCannotRegressWhileAwaitingProof(t *testing.T) {
	for _, scenario := range []string{"code", "time", "missing", "rollback", "resolve", "deadline"} {
		t.Run(scenario, func(t *testing.T) {
			f, s, original, confirm := pipelineCPACleanupFixture(t)
			ctx := t.Context()
			if err := f.p.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			before, err := f.p.readDocument(ctx)
			if err != nil || before.Current == nil || !before.Current.NeedsReview || before.Current.Maintenance.FinishedAt.IsZero() || before.Current.Maintenance.Settled {
				t.Fatal("expected a finished operation with unresolved secondary evidence", err)
			}
			path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", original.Target, "runs", original.OperationID+".json")
			changed := original
			switch scenario {
			case "code", "resolve":
				changed.Code = "automatic_complete"
				confirm()
			case "deadline":
				changed.NextInspectionAt = changed.NextInspectionAt.Add(time.Minute)
				confirm()
			case "time":
				changed.FinishedAt = changed.FinishedAt.Add(time.Second)
				confirm()
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "rollback":
				changed.Code, changed.FinishedAt, changed.NextInspectionAt = "waiting_account", time.Time{}, time.Time{}
			}
			if scenario != "missing" {
				writeSafetyDocument(t, path, changed)
			}
			if scenario == "resolve" {
				f.p.deps.ResolveMaintenance = s.holdPoolPipelineResolution
				if err := f.p.Resolve(ctx, before.Current.ID, before.Revision); !errors.Is(err, errPoolPipelineStorage) {
					t.Fatal("explicit resolution accepted a different finished result", err)
				}
			} else {
				for range 2 {
					if err := f.p.Tick(ctx); err != nil && !errors.Is(err, errPoolRecovery) && !errors.Is(err, errPoolPipelineStorage) {
						t.Fatal(err)
					}
				}
			}
			after, err := f.p.readDocument(ctx)
			if err != nil {
				t.Fatal(err)
			}
			c := after.Current
			if c == nil || c.Maintenance != before.Current.Maintenance || !c.NeedsReview || after.Revision != before.Revision {
				t.Fatalf("changed or missing evidence replaced original unresolved result: phase=%v active=%v review=%v", f.p.Status().Phase, after.Current != nil, f.p.Status().NeedsReview)
			}
			writeSafetyDocument(t, path, original)
			if scenario == "missing" || scenario == "rollback" {
				confirm()
			}
			if err := f.p.Tick(ctx); err != nil || f.p.Status().SaveBlocked || f.p.Status().CycleID != before.Current.ID || f.p.Status().State != "settled" {
				t.Fatal("identical operation plus its own later verification did not recover", err)
			}
		})
	}
}

func TestPoolPipelineRefusesPreexistingSecondParentAfterRestart(t *testing.T) {
	for _, kind := range []string{"last", "older"} {
		t.Run(kind, func(t *testing.T) {
			f, _, run, confirm := pipelineCPACleanupFixture(t)
			ctx := t.Context()
			f.cfg.AutoReloginEnabled = false
			if err := f.p.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			confirm()
			if err := f.p.Tick(ctx); err != nil || f.p.Status().SaveBlocked {
				t.Fatal("fixture could not settle", err)
			}
			if kind == "older" {
				if err := f.p.CheckNow(ctx, f.checkSnapshot()); err != nil || f.p.Status().SaveBlocked {
					t.Fatal("intervening checkpoint", err)
				}
			}
			d, err := f.p.readDocument(ctx)
			if err != nil || d.Current != nil {
				t.Fatal(err)
			}
			// Simulate an older process which adopted an already archived
			// operation again before its inventory proof became available.
			c := f.p.newCycle(f.cfg)
			c.Phase, c.RepairsDone, c.Maintenance, c.NeedsReview = "maintenance_wait", true, poolMaintenanceProjection(run), true
			d.Current = c
			d.Revision++
			if err := f.p.saveJSON(ctx, filepath.Join(f.p.root, "state.json"), d); err != nil {
				t.Fatal(err)
			}
			old := f.p
			if err := old.Close(ctx); err != nil {
				t.Fatal(err)
			}
			f.p, err = newPoolPipeline(old.dataRoot, old.deps)
			if err != nil {
				t.Fatal(err)
			}
			f.p.now = old.now
			before, err := f.p.historyNames()
			if err != nil {
				t.Fatal(err)
			}
			tickErr := f.p.Tick(ctx)
			if !errors.Is(tickErr, errPoolPipelineStorage) || !errors.Is(f.p.Resolve(ctx, c.ID, d.Revision), errPoolPipelineStorage) {
				t.Fatal("duplicate ownership permitted recovery or explicit resolution", tickErr)
			}
			after, err := f.p.historyNames()
			if err != nil || len(before) != len(after) || !f.p.Status().SaveBlocked {
				t.Errorf("pre-upgrade duplicate parent progressed, archives=%d -> %d, blocked=%v, tick=%v, read=%v", len(before), len(after), f.p.Status().SaveBlocked, tickErr, err)
			}
		})
	}
}

func TestPoolPipelineLegacyInventoryFailureIsVisible(t *testing.T) {
	f := newPoolV3LegacyFixture(t, 2, "inventory", "sub2api")
	s := f.server
	path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "scheduled-operation.json")
	writeSafetyDocument(t, path, map[string]any{"operationId": "invalid operation id", "intervalMinutes": 10})
	if _, err := s.replenish.ScheduledStep(t.Context(), "sub2api"); !errors.Is(err, replenish.ErrStorage) {
		t.Fatal("fixture must reject pointer", err)
	}
	if err := s.poolPipeline.Tick(t.Context()); !errors.Is(err, replenish.ErrStorage) || s.poolPipeline.Status().Reason != "legacy_check_failed" || f.remoteRequests.Load() != 0 {
		t.Errorf("legacy scheduler discarded a durable failure, requests=%d, err=%v", f.remoteRequests.Load(), err)
	}
}

func TestPoolPipelineRestartsSameOwnerAfterArchiveBeforeState(t *testing.T) {
	for _, kind := range []string{"settled", "resolved", "conflict"} {
		t.Run(kind, func(t *testing.T) {
			f, s, run, confirm := pipelineCPACleanupFixture(t)
			ctx := t.Context()
			f.cfg.AutoReloginEnabled = false
			f.p.deps.ResolveMaintenance = s.holdPoolPipelineResolution
			if err := f.p.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			first := f.p.Status()
			if !first.NeedsReview || !first.SaveBlocked || first.MaintenanceOperationID != run.OperationID {
				t.Fatal("missing initial adoption")
			}
			old := f.p
			write := old.persist
			archived, failed := false, false
			old.persist = func(ctx context.Context, path string, body []byte) error {
				if filepath.Base(path) == "state.json" && archived {
					failed = true
					return errors.New("stop after publishing archive")
				}
				err := write(ctx, path, body)
				if filepath.Base(filepath.Dir(path)) == "cycles" && err == nil {
					archived = true
				}
				return err
			}
			var err error
			if kind != "resolved" {
				confirm()
				err = old.Tick(ctx)
			} else {
				err = old.Resolve(ctx, first.CycleID, first.Revision)
			}
			if !archived || !failed || !errors.Is(err, errPoolPipelineStorage) {
				t.Fatal("missed failpoint", err)
			}
			if kind == "conflict" {
				// A coincident cycle ID must never hide an archive owned by
				// another maintenance operation. Keep both records intact.
				path := filepath.Join(old.root, "cycles", first.CycleID+".json")
				other := historyPoolCycle(first.CycleID, first.Target, first.StartedAt)
				if err := old.saveJSON(ctx, path, other); err != nil {
					t.Fatal(err)
				}
			}
			if err := old.Close(ctx); err != nil {
				t.Fatal(err)
			}
			f.p, err = newPoolPipeline(old.dataRoot, old.deps)
			if err != nil {
				t.Fatal(err)
			}
			f.p.now = old.now
			before := f.p.Status()
			if kind == "conflict" {
				if before.Available || !before.SaveBlocked || !errors.Is(f.p.Tick(ctx), errPoolPipelineStorage) {
					t.Error("an archive with different maintenance ownership was accepted")
				}
				return
			}
			if !before.Available || !before.SaveBlocked || before.CycleID != first.CycleID || before.MaintenanceOperationID != run.OperationID {
				t.Fatal("same-owner archive displaced live state or blocked legitimate recovery")
			}
			loads := f.p.history.cycleLoads
			for range 3 {
				f.p.history.cycles = nil // force a cold page cache, even on versioned filesystems
				if d, err := f.p.readDocument(ctx); err != nil || d.Current == nil || d.Current.ID != first.CycleID {
					t.Fatal("same owner lost", err)
				}
			}
			if err := f.p.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			if kind == "resolved" {
				current := f.p.Status()
				if !current.SaveBlocked || !current.ResolvedAt.IsZero() {
					t.Fatal("an archive alone ended the wait")
				}
				if err := f.p.Resolve(ctx, current.CycleID, current.Revision); err != nil {
					t.Fatal(err)
				}
			}
			d, err := f.p.readDocument(ctx)
			if err != nil || d.Current != nil || d.Last == nil || d.Last.ID != first.CycleID || d.Last.Phase != kind || d.Last.Maintenance.OperationID != run.OperationID {
				t.Fatal("same-owner retry did not close the original cycle", err)
			}
			if f.p.history.cycleLoads != loads {
				t.Error("repeated cold scans", loads, f.p.history.cycleLoads)
			}
			names, err := f.p.historyNames()
			if err != nil || len(names) != 1 || names[0] != first.CycleID || len(f.order) != 0 {
				t.Fatal("duplicate archive or operation", names, err)
			}
		})
	}
}
