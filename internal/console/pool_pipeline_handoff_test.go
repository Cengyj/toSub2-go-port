package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

// Before not_sent was explicit, a successful preparation could close at
// gap_rechecked with no delivery outcome. Its parent might already have
// checkpointed settlement. A new coordinator cannot assume a send was
// impossible, but must still let the operator end that exact inactive wait.
func TestPoolPipelinePreUpgradeGapRecheckedResolution(t *testing.T) {
	f := newPoolV3Fixture(t, "sub2api")
	s, ctx := f.server, t.Context()
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
	p := s.poolPipeline
	cfg, err := s.pipelineConfiguration(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := poolWaitingRun(t, s, "auto-maintain", false)
	j, err := s.jobs.Submit(jobs.Spec{ID: "original-job", Email: "original@example.invalid"})
	if err != nil || !s.jobs.Cancel(j.ID) {
		t.Fatal("could not create inactive preparation", err)
	}
	a := &r.AccountAttempts[0]
	a.ExecutionDone, a.PersistenceConfirmed, a.Settled, a.NeedsReview, a.AuthorizationSaved = true, true, true, false, true
	a.Status, a.Code = "succeeded", ""
	r.Code, r.ReplenishStage.Code = "automatic_complete", "gap_rechecked"
	r.Planned, r.Remaining, r.ReplenishStage.Planned, r.ReplenishStage.Remaining = 1, 1, 1, 1
	r.PolicySnapshot = &replenish.RunPolicy{IntervalMinutes: cfg.Policy.IntervalMinutes}
	r.FinishedAt = time.Now().UTC()
	base := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", r.Target)
	path := filepath.Join(base, "runs", r.OperationID+".json")
	if err := os.Remove(filepath.Join(base, "waiting-accounts", r.OperationID+".json")); err != nil {
		t.Fatal(err)
	}
	writeSafetyDocument(t, path, r)
	c := p.newCycle(cfg)
	c.StartedAt, c.Phase, c.RepairsDone = r.At, "maintenance_wait", true
	c.Maintenance = poolMaintenanceProjection(r)
	if c.Maintenance.Settled || !c.Maintenance.NeedsReview {
		t.Fatal("empty outcome was taken as evidence that no request was sent")
	}
	c.Maintenance.Settled, c.Maintenance.NeedsReview = true, false
	d := poolPipelineDocument{SchemaVersion: 1, Revision: 8, Next: map[string]time.Time{}, Current: c}
	if err := p.saveDocument(ctx, &d); err != nil {
		t.Fatal(err)
	}
	if err := p.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	st := p.Status()
	if !st.SaveBlocked || !st.NeedsReview || st.CycleID != c.ID {
		t.Fatal("old checkpoint authorized new work")
	}
	for _, field := range []string{"code", "finishedAt"} {
		changed := r
		if field == "code" {
			changed.Code = "inspection_failed"
		} else {
			changed.FinishedAt = r.FinishedAt.Add(time.Second)
		}
		writeSafetyDocument(t, path, changed)
		if err := p.Resolve(ctx, st.CycleID, st.Revision); !errors.Is(err, errPoolPipelineStorage) {
			t.Fatal("accepted a different finished result", field, err)
		}
	}
	writeSafetyDocument(t, path, r)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Resolve(ctx, st.CycleID, st.Revision); err != nil {
		t.Fatal("the original inactive wait could not be ended", err)
	}
	doc, err := p.readDocument(ctx)
	if err != nil || doc.Current != nil || doc.Last == nil || doc.Last.ID != c.ID || doc.Last.Maintenance != c.Maintenance ||
		!doc.Last.NeedsReview || doc.Last.Resolution != "finish-waiting" || doc.Last.ResolvedAt.IsZero() || p.Status().SaveBlocked {
		t.Fatal("resolution lost the original parent receipt or cleared the conflict", err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) || f.remoteRequests.Load() != 0 {
		t.Fatal("resolution replaced evidence or contacted the target", err)
	}
}

func TestPoolPipelineHandoffRechecksOriginalReceipts(t *testing.T) {
	for _, step := range []string{"before-maintenance-phase", "before-maintenance-id", "before-repair-phase", "before-repair-plan", "before-repair-dispatch"} {
		t.Run(step, func(t *testing.T) {
			repairsFirst := step == "before-maintenance-phase" || step == "before-maintenance-id"
			f := newPipelineFixture(t, repairsFirst)
			if repairsFirst {
				if err := f.p.Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
				child := f.child(t)
				child.Status, child.FinishedAt = jobs.StatusFailed, f.clock
				child.Settled, child.ExecutionDone = true, true
				f.states[child.Ref.ChildID] = child
			}
			write := f.p.persist
			stopped := false
			f.p.persist = func(ctx context.Context, path string, data []byte) error {
				var d poolPipelineDocument
				if filepath.Base(path) == "state.json" && json.Unmarshal(data, &d) == nil && d.Current != nil {
					c := d.Current
					switch step {
					case "before-maintenance-phase":
						stopped = c.Phase == "maintenance_intent"
					case "before-maintenance-id":
						stopped = c.Phase == "maintenance_intent" && c.Maintenance.OperationID != ""
					case "before-repair-phase":
						stopped = c.Phase == "repair_plan"
					case "before-repair-plan":
						stopped = c.Phase == "repair_wait"
					case "before-repair-dispatch":
						stopped = c.Phase == "repair_wait" && c.Children[0].Admission == "intent"
					}
					if stopped {
						return errors.New("stop between checkpoints")
					}
				}
				return write(ctx, path, data)
			}
			if err := f.p.Tick(t.Context()); !stopped || !errors.Is(err, errPoolPipelineStorage) {
				t.Fatal("missed failpoint", err)
			}
			f.p.persist = write
			originalChildren, originalRuns := f.states, f.runs
			f.states, f.runs = nil, nil
			f.p.deps.DispatchRepair = func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
				t.Fatal("repair dispatched without prior receipt")
				return jobs.AutomaticChildState{}, nil
			}
			start := f.p.deps.StartMaintenance
			f.p.deps.StartMaintenance = func(context.Context, poolPipelineConfiguration, string) (poolPipelineMaintenance, error) {
				t.Fatal("maintenance started without prior receipt")
				return poolPipelineMaintenance{}, nil
			}
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			st := f.p.Status()
			if !st.NeedsReview || !st.Available || !st.SaveBlocked {
				t.Fatal("missing receipt must stay visible and unresolved", st.State, st.Reason)
			}
			if err := f.p.Tick(t.Context()); err != nil || f.p.Status().Revision != st.Revision {
				t.Fatal("unchanged review churn", err)
			}
			f.states, f.runs = originalChildren, originalRuns
			f.p.deps.StartMaintenance = start
			// Restoring the original evidence may proceed to the next stage.
			dispatched := 0
			f.p.deps.DispatchRepair = func(_ context.Context, _ poolPipelineConfiguration, c poolRepairCandidate, ref jobs.AutomationRef) (jobs.AutomaticChildState, error) {
				dispatched++
				return jobs.AutomaticChildState{JobID: c.JobID, Ref: ref, Admitted: true, Status: jobs.StatusQueued, PersistenceConfirmed: true}, nil
			}
			if err := f.p.Tick(t.Context()); err != nil || f.p.Status().NeedsReview {
				t.Fatal("original evidence did not recover", err)
			}
			if repairsFirst && (!slices.Contains(f.order, "maintain") || dispatched != 0) || !repairsFirst && dispatched != 1 {
				t.Fatal("wrong resumed work", f.order, dispatched)
			}
		})
	}
}

func TestPoolPipelineRecoveryBusyNeverUsesCachedSuccess(t *testing.T) {
	f := newPipelineFixture(t, false)
	c := f.p.newCycle(f.cfg)
	c.Phase = "maintenance_wait"
	c.Maintenance = poolPipelineMaintenance{Found: true, Settled: true, Code: "completed", OperationID: "original", ConfigRevision: f.cfg.ConfigRevision, PolicyRevision: f.cfg.Policy.Revision, FinishedAt: f.clock}
	d := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}, Current: c}
	if err := f.p.saveDocument(t.Context(), &d); err != nil {
		t.Fatal(err)
	}
	f.p.deps.ResumeMaintenance = func(context.Context, poolPipelineConfiguration, poolPipelineMaintenance) (poolPipelineMaintenance, error) {
		return poolPipelineMaintenance{}, replenish.ErrBusy
	}
	if err := f.p.Tick(t.Context()); err != nil || len(f.order) != 0 || f.p.Status().Revision != d.Revision {
		t.Fatal("temporary conflict advanced cached checkpoint", err, f.order)
	}
}

func TestPoolPipelineLegacyUnconfirmedRefusalRemainsResolvable(t *testing.T) {
	f := newPipelineFixture(t, false)
	c := f.p.newCycle(f.cfg)
	c.Phase, c.NeedsReview = "maintenance_wait", true
	// A prior coordinator could retain the local refusal's Settled bit
	// after a second lookup found no operation file. Preserve uncertainty.
	c.Maintenance = poolPipelineMaintenance{Found: true, Settled: true, NeedsReview: true, Code: "operation_unconfirmed", OperationID: "original", ConfigRevision: f.cfg.ConfigRevision, PolicyRevision: f.cfg.Policy.Revision}
	d := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}, Current: c}
	if err := f.p.saveJSON(t.Context(), filepath.Join(f.p.root, "state.json"), d); err != nil {
		t.Fatal(err)
	}
	got, err := f.p.readDocument(t.Context())
	if err != nil || got.Current == nil || got.Current.Maintenance.Settled || !got.Current.NeedsReview {
		t.Fatal("legacy refusal lost review", err)
	}
	if err := f.p.Resolve(t.Context(), c.ID, d.Revision); err != nil || !f.p.Status().NeedsReview || f.p.Status().ResolvedAt.IsZero() {
		t.Fatal("unable to end legacy wait", err)
	}
}

func TestPoolPipelineResolveReturnsOriginalTargetReceipt(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.p.deps.DispatchRepair = func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
		return jobs.AutomaticChildState{}, errors.New("lost response")
	}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.cfg.Revision++
	f.cfg.Target = "sub2api"
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := f.p.Status()
	s := localReadConsole(t, 0, 0)
	original := s.poolPipeline
	s.poolPipeline = f.p
	defer func() { s.poolPipeline = original }()
	response := frontendRequest(s, http.MethodPost, "/api/pool-monitor/resolve", map[string]any{"action": "finish-waiting", "cycleId": before.CycleID, "revision": before.Revision}, s.token)
	var result struct{ Pipeline poolPipelineStatus }
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil {
		t.Fatal("unexpected response", response.Code)
	}
	receipt := result.Pipeline
	if receipt.Target != before.Target || receipt.CycleID != before.CycleID || receipt.ResolvedAt.IsZero() || receipt.Revision <= before.Revision || receipt.SaveBlocked {
		t.Fatal("resolution reply lost the original target", receipt.Target, receipt.State)
	}
	if current := f.p.Status(); current.Target != f.cfg.Target || current.CycleID != "" {
		t.Fatal("old result leaked into current target", current.Target, current.State)
	}
}
func TestPoolPipelineRuntimeEpochChangeAfterObservationFailure(t *testing.T) {
	f := newPipelineFixture(t, false)
	f.cfg.RepairOnly = true
	f.cfg.Policy.Enabled = false
	f.cfg.Policy.CleanupEnabled = false
	f.p.deps.ObserveRepairOnly = func(context.Context, poolPipelineConfiguration) (cpaMonitorSummary, error) {
		return cpaMonitorSummary{}, errors.New("synthetic read failure")
	}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.cfg.ConfigRevision = "synthetic-new-runtime-epoch"
	err := f.p.Tick(t.Context())
	s := f.p.Status()
	if err != nil || !s.Available || s.CycleID == "" || !s.NeedsReview || !s.SaveBlocked {
		t.Fatalf("configuration conflict after failed repair-only observation cannot be resolved: status=%q reason=%q available=%v err=%v", s.State, s.Reason, s.Available, err)
	}
}

func TestPoolPipelinePlannedWithUnknownIntent(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.p.deps.DispatchRepair = func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
		return jobs.AutomaticChildState{}, errors.New("lost response")
	}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	d, err := f.p.readDocument(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d.Current.Children[0].Admission = "planned"
	if err := f.p.saveJSON(t.Context(), filepath.Join(f.p.root, "state.json"), d); err != nil {
		t.Fatal(err)
	}
	f.p.deps.DispatchRepair = func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
		t.Fatal("redispatched a planned child despite prior child_unconfirmed")
		return jobs.AutomaticChildState{}, nil
	}
	_ = f.p.Tick(t.Context())
}

func TestPoolPipelineIdleClockMissing(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.cfg.AutoReloginEnabled = false
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := len(f.order)
	d, err := f.p.readDocument(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d.Next = map[string]time.Time{}
	if err := f.p.saveJSON(t.Context(), filepath.Join(f.p.root, "state.json"), d); err != nil {
		t.Fatal(err)
	}
	_ = f.p.Tick(t.Context())
	if len(f.order) > before {
		t.Fatalf("lost next timestamp bypassed Last interval, order=%v", f.order)
	}
}

func TestPoolPipelineAdoptedPauseOffersReview(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	f := newPipelineFixture(t, true)
	f.cfg.Target = "sub2api"
	f.cfg.Policy.Enabled = false
	f.cfg.Policy.CleanupEnabled = false
	f.cfg.AutoReloginEnabled = false
	old := replenish.Run{Schema: 1, Target: "sub2api", OperationID: "scheduled-started", Action: "auto-maintain", Code: "started", Scheduled: true, At: f.clock, ConfigRevision: f.cfg.ConfigRevision, PolicyRevision: f.cfg.Policy.Revision - 1,
		PolicySnapshot: &replenish.RunPolicy{IntervalMinutes: 5},
		CleanupStage:   &replenish.RunStage{Code: "automatic_disabled"}, ReplenishStage: &replenish.RunStage{Code: "started"}}
	root := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", old.Target)
	if err := s.poolPipeline.saveJSON(t.Context(), filepath.Join(root, "runs", old.OperationID+".json"), old); err != nil {
		t.Fatal(err)
	}
	if err := s.poolPipeline.saveJSON(t.Context(), filepath.Join(root, "scheduled-operation.json"), map[string]any{"operationId": old.OperationID, "intervalMinutes": 5}); err != nil {
		t.Fatal(err)
	}
	f.p.deps.Schedule = s.poolPipelineSchedule
	f.p.deps.ResumeMaintenance = func(ctx context.Context, cfg poolPipelineConfiguration, m poolPipelineMaintenance) (poolPipelineMaintenance, error) {
		got, err := s.resumePoolPipelineMaintenance(ctx, cfg, m)
		if !errors.Is(err, replenish.ErrPaused) {
			t.Fatalf("expected paused automatic admission, got %v", err)
		}
		return got, err
	}
	for range 3 {
		if err := f.p.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	st := f.p.Status()
	if st.SaveBlocked && !st.NeedsReview {
		t.Fatalf("paused adopted operation blocks policy repair and offers no explicit resolution: phase=%v state=%v code=%v", st.Phase, st.State, st.MaintenanceCode)
	}
}

func TestPoolPipelineRefusalRequiresConfirmedReceipt(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.p.deps.DispatchRepair = func(_ context.Context, _ poolPipelineConfiguration, c poolRepairCandidate, ref jobs.AutomationRef) (jobs.AutomaticChildState, error) {
		f.states[ref.ChildID] = jobs.AutomaticChildState{Ref: ref, JobID: c.JobID, Status: "admission_unknown", NeedsReview: true}
		return jobs.AutomaticChildState{Ref: ref, JobID: c.JobID, Status: "not_admitted", Code: "admission_rejected", ExecutionDone: true, Settled: true, PersistenceConfirmed: true, FinishedAt: f.clock}, errors.Join(errPoolRepairNotAdmitted, jobs.ErrAutomaticChildNotAdmitted, jobs.ErrAutomaticChildStorage)
	}
	err := f.p.Tick(t.Context())
	if slices.Contains(f.order, "maintain") {
		t.Fatalf("unconfirmed refusal authorizes maintain, order=%v err=%v", f.order, err)
	}
}

func TestPoolPipelinePreservesTerminalBeforeHandoff(t *testing.T) {
	for _, initial := range []string{"changed", "missing"} {
		t.Run(initial, func(t *testing.T) {
			f := newPipelineFixture(t, false)
			c := f.p.newCycle(f.cfg)
			c.Phase = "maintenance_wait"
			receipt := poolPipelineMaintenance{Found: true, Settled: true, Code: "completed", OperationID: "original", ConfigRevision: f.cfg.ConfigRevision, PolicyRevision: f.cfg.Policy.Revision, FinishedAt: f.clock}
			c.Maintenance = receipt
			d := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}, Current: c}
			if err := f.p.saveDocument(t.Context(), &d); err != nil {
				t.Fatal(err)
			}
			other := receipt
			other.Code = "observation_failed"
			if initial == "changed" {
				f.runs[receipt.OperationID] = other
			}
			if err := f.p.Tick(t.Context()); err != nil || !f.p.Status().NeedsReview {
				t.Fatal("first conflict not shown", err)
			}
			before := f.p.Status().Revision
			f.runs[receipt.OperationID] = other
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			st := f.p.Status()
			if !st.NeedsReview || !st.SaveBlocked || st.Revision != before || slices.Contains(f.order, "plan") || slices.Contains(f.order, "dispatch") {
				t.Fatalf("changed terminal receipt authorized work: status=%q reason=%q order=%v", st.State, st.Reason, f.order)
			}
			doc, err := f.p.readDocument(t.Context())
			if err != nil || doc.Current == nil || doc.Current.Maintenance != receipt {
				t.Fatal("lost original receipt", err)
			}
			f.runs[receipt.OperationID] = receipt
			if err := f.p.Tick(t.Context()); err != nil || !slices.Contains(f.order, "dispatch") {
				t.Fatal("original evidence did not recover", err, f.order)
			}
		})
	}
}

func TestPoolPipelineWaitEndedBeforeArchive(t *testing.T) {
	for _, fault := range []string{"archive", "run-index"} {
		t.Run(fault, func(t *testing.T) {
			f := newPipelineFixture(t, false)
			f.cfg.Policy.Enabled = true
			f.p.deps.StartMaintenance = func(_ context.Context, cfg poolPipelineConfiguration, id string) (poolPipelineMaintenance, error) {
				st := poolPipelineMaintenance{OperationID: id, Found: true, Waiting: true, Code: "waiting_account", NeedsReview: true, PolicyRevision: cfg.Policy.Revision, ConfigRevision: cfg.ConfigRevision}
				f.runs[id] = st
				return st, nil
			}
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			published := false
			f.p.deps.ResolveMaintenance = func(_ context.Context, cfg poolPipelineConfiguration, prior poolPipelineMaintenance) (poolPipelineMaintenance, func(), error) {
				candidate := replenish.AccountCandidate{AccountID: "original-job", SourceID: "account:original-job", JobID: "original-job"}
				ended := poolMaintenanceProjection(replenish.Run{
					Schema: 1, At: f.clock.Add(-time.Minute), FinishedAt: f.clock, Action: "auto-maintain", Code: "account_wait_ended",
					OperationID: prior.OperationID, Target: cfg.Target, PolicyRevision: cfg.Policy.Revision, ConfigRevision: cfg.ConfigRevision,
					PolicySnapshot: &replenish.RunPolicy{IntervalMinutes: cfg.Policy.IntervalMinutes},
					CleanupStage:   &replenish.RunStage{Code: "automatic_disabled"},
					ReplenishStage: &replenish.RunStage{Code: "account_wait_ended"},
					AccountAttempts: []replenish.AccountAttempt{{
						AccountPreparation: replenish.AccountPreparation{Candidate: candidate, JobID: candidate.JobID, ChildID: "original-child",
							Status: "failed", ExecutionDone: true, PersistenceConfirmed: true, Settled: true},
						Delivery: replenish.AccountDelivery{ParentOperationID: prior.OperationID, OperationID: "original-child",
							Target: cfg.Target, Instance: "https://fixture.invalid", PolicyRevision: cfg.Policy.Revision, ConfigRevision: cfg.ConfigRevision,
							JobID: candidate.JobID, SourceID: candidate.SourceID, AccountID: candidate.AccountID, Marker: "tosub2-upload-v1-" + strings.Repeat("a", 64),
							Outcome: "not_sent", Code: "account_wait_ended"},
					}},
				})
				if !ended.Settled {
					t.Fatal("fixture should give a terminal account wait receipt")
				}
				published = true
				f.runs[prior.OperationID] = ended
				if fault == "run-index" && !prior.waitEnded() {
					return prior, nil, replenish.ErrRunIndex
				}
				return ended, func() {}, nil
			}
			write := f.p.persist
			f.p.persist = func(ctx context.Context, path string, data []byte) error {
				if fault == "archive" && filepath.Base(filepath.Dir(path)) == "cycles" {
					return errors.New("stop before archive")
				}
				return write(ctx, path, data)
			}
			st := f.p.Status()
			err := f.p.Resolve(t.Context(), st.CycleID, st.Revision)
			if !published || err == nil {
				t.Fatal("missed failpoint", err)
			}
			f.p.persist = write
			for range 2 {
				if err := f.p.Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			doc, err := f.p.readDocument(t.Context())
			if err != nil || slices.Contains(f.order, "plan") || slices.Contains(f.order, "dispatch") || doc.Last != nil && doc.Last.Phase != "resolved" {
				t.Fatalf("explicit resolution incorrectly continued after %s: order=%v err=%v", fault, f.order, err)
			}
			if doc.Current == nil || !f.p.Status().NeedsReview || !doc.Current.Maintenance.waitEnded() {
				t.Fatal("unfinished resolution lost review")
			}
			if err := f.p.Resolve(t.Context(), st.CycleID, doc.Revision); err != nil || f.p.Status().SaveBlocked || f.p.Status().ResolvedAt.IsZero() {
				t.Fatal("explicit resolution could not finish the original archive", err)
			}
		})
	}
}

func TestPoolPipelineRefusalHandoff(t *testing.T) {
	for _, variant := range []string{"local", "missing", "rollback"} {
		t.Run(variant, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			c := f.p.newCycle(f.cfg)
			c.Phase = "repair_wait"
			child := historyPoolChild(*c, "original-child", "not_admitted")
			child.Code = "not_admitted"
			if variant != "local" {
				child.Code = "admission_rejected"
				child.State = jobs.AutomaticChildState{Ref: child.Ref, JobID: child.Candidate.JobID, Status: "not_admitted", Code: child.Code, Settled: true, ExecutionDone: true, PersistenceConfirmed: true, FinishedAt: f.clock}
				if variant == "rollback" {
					f.states[child.Ref.ChildID] = jobs.AutomaticChildState{Ref: child.Ref, JobID: child.Candidate.JobID, Status: "admission_unknown", Code: "admission_not_confirmed", NeedsReview: true}
				}
			}
			c.Children = []poolPipelineChild{child}
			c.updateRepairCounts()
			d := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}, Current: c}
			if err := f.p.saveDocument(t.Context(), &d); err != nil {
				t.Fatal(err)
			}
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			if variant != "local" {
				if !f.p.Status().NeedsReview || slices.Contains(f.order, "maintain") {
					t.Fatal("lost formal refusal authorized maintenance", f.order)
				}
				f.states[child.Ref.ChildID] = child.State
				if err := f.p.Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Equal(f.order, []string{"maintain"}) || f.p.Status().SaveBlocked {
				t.Fatal("confirmed refusal did not allow maintenance", f.order)
			}
		})
	}
}

func TestPoolPipelineOriginalReceiptOnResolution(t *testing.T) {
	f := newPipelineFixture(t, false)
	c := f.p.newCycle(f.cfg)
	c.Phase, c.MaintenanceDone = "repair_plan", true
	original := poolPipelineMaintenance{Found: true, Settled: true, Code: "completed", OperationID: "original", ConfigRevision: f.cfg.ConfigRevision, PolicyRevision: f.cfg.Policy.Revision, FinishedAt: f.clock}
	c.Maintenance = original
	d := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}, Current: c}
	if err := f.p.saveDocument(t.Context(), &d); err != nil {
		t.Fatal(err)
	}
	other := original
	other.Code = "observation_failed"
	f.runs[original.OperationID] = other
	if err := f.p.Tick(t.Context()); err != nil || !f.p.Status().NeedsReview {
		t.Fatal("changed terminal evidence not observed", err)
	}
	f.p.deps.ResolveMaintenance = func(context.Context, poolPipelineConfiguration, poolPipelineMaintenance) (poolPipelineMaintenance, func(), error) {
		return other, func() {}, nil
	}
	st := f.p.Status()
	err := f.p.Resolve(t.Context(), st.CycleID, st.Revision)
	doc, readErr := f.p.readDocument(t.Context())
	if readErr != nil {
		t.Fatal(readErr)
	}
	left := doc.Last
	if err != nil {
		left = doc.Current
	}
	if left == nil || left.Maintenance != original || !left.NeedsReview {
		t.Fatal("local resolution lost confirmed receipt or cleared conflict", err)
	}
}
