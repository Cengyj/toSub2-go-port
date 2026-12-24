package console

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

type pipelineFixture struct {
	p       *poolPipeline
	cfg     poolPipelineConfiguration
	states  map[string]jobs.AutomaticChildState
	runs    map[string]poolPipelineMaintenance
	legacy  poolPipelineMaintenance
	order   []string
	clock   time.Time
	writes  atomic.Int32
	manuals atomic.Int32
}

func newPipelineFixture(t *testing.T, reloginFirst bool) *pipelineFixture {
	t.Helper()
	f := &pipelineFixture{cfg: poolPipelineConfiguration{Version: 3, Revision: 1, Enabled: true, Target: "cpa", ConfigRevision: "synthetic-connection", Policy: replenish.DefaultPolicy(), AutoReloginEnabled: true, ReloginFirst: reloginFirst}, states: map[string]jobs.AutomaticChildState{}, runs: map[string]poolPipelineMaintenance{}, clock: time.Now().UTC()}
	f.cfg.Policy.Revision = 1
	deps := poolPipelineDependencies{
		Configuration: func(context.Context) (poolPipelineConfiguration, error) { return f.cfg, nil },
		Guard:         func(context.Context, poolPipelineConfiguration) (func(), error) { return func() {}, nil },
		PlanRepairs: func(context.Context, poolPipelineConfiguration) (poolRepairPlan, error) {
			f.order = append(f.order, "plan")
			return poolRepairPlan{Capability: "supported", Candidates: []poolRepairCandidate{{JobID: "fixture-job", CandidateRevision: "fixture-revision", Identity: "fixture-identity", RemoteID: "fixture-remote"}}}, nil
		},
		DispatchRepair: func(_ context.Context, _ poolPipelineConfiguration, candidate poolRepairCandidate, ref jobs.AutomationRef) (jobs.AutomaticChildState, error) {
			f.order = append(f.order, "dispatch")
			document, err := f.p.readDocument(context.Background())
			if err != nil || document.Current == nil || len(document.Current.Children) != 1 || document.Current.Children[0].Ref != ref || document.Current.Children[0].Admission != "intent" {
				t.Fatal("child dispatch preceded durable parent intent", err)
			}
			state := jobs.AutomaticChildState{Ref: ref, JobID: candidate.JobID, Admitted: true, PersistenceConfirmed: true, Status: jobs.StatusQueued}
			f.states[ref.ChildID] = state
			return state, nil
		},
		ChildState: func(_ context.Context, ref jobs.AutomationRef) (jobs.AutomaticChildState, error) {
			state, found := f.states[ref.ChildID]
			if !found {
				return state, jobs.ErrAutomaticChildNotFound
			}
			return state, nil
		},
		ChildInactive: func(_ context.Context, ref jobs.AutomationRef) (bool, error) {
			state, exists := f.states[ref.ChildID]
			return !exists || state.ExecutionDone, nil
		},
		Schedule: func(context.Context, string) (poolPipelineMaintenance, error) { return f.legacy, nil },
		ResumeMaintenance: func(_ context.Context, _ poolPipelineConfiguration, prior poolPipelineMaintenance) (poolPipelineMaintenance, error) {
			f.order = append(f.order, "recover")
			return f.runs[prior.OperationID], nil
		},
		StartMaintenance: func(_ context.Context, cfg poolPipelineConfiguration, id string) (poolPipelineMaintenance, error) {
			f.order = append(f.order, "maintain")
			document, err := f.p.readDocument(context.Background())
			if err != nil || document.Current == nil || document.Current.Maintenance.OperationID != id {
				t.Fatal("maintenance dispatch preceded durable phase intent", err)
			}
			state := poolPipelineMaintenance{OperationID: id, Found: true, Settled: true, Code: "completed", FinishedAt: f.clock, PolicyRevision: cfg.Policy.Revision, ConfigRevision: cfg.ConfigRevision}
			f.runs[id] = state
			return state, nil
		},
		ResolveMaintenance: func(_ context.Context, _ poolPipelineConfiguration, prior poolPipelineMaintenance) (poolPipelineMaintenance, func(), error) {
			return prior, func() {}, nil
		},
		ContinuePendingManual: func(context.Context) error { f.manuals.Add(1); return nil },
	}
	var err error
	f.p, err = newPoolPipeline(t.TempDir(), deps)
	if err != nil {
		t.Fatal(err)
	}
	f.p.now = func() time.Time { return f.clock }
	write := f.p.persist
	f.p.persist = func(ctx context.Context, path string, data []byte) error {
		f.writes.Add(1)
		return write(ctx, path, data)
	}
	t.Cleanup(func() { _ = f.p.Close(context.Background()) })
	return f
}

func (f *pipelineFixture) child(t *testing.T) jobs.AutomaticChildState {
	t.Helper()
	for _, state := range f.states {
		return state
	}
	t.Fatal("no child admitted")
	return jobs.AutomaticChildState{}
}

func TestPoolPipelineWaitsForSettlementAndKeepsOneClock(t *testing.T) {
	f := newPipelineFixture(t, true)
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.order, []string{"plan", "dispatch"}) || f.p.Status().State != "queued" || !errors.Is(f.p.SaveBarrier(t.Context()), errPoolPipelineBusy) {
		t.Fatal("repair did not retain exclusive phase ownership", f.order)
	}
	for _, stateName := range []string{jobs.StatusWaitingInput, "finalizing", jobs.StatusFailed, jobs.StatusCanceled} {
		state := f.child(t)
		state.Status = stateName
		state.ExecutionDone, state.Settled = false, false
		f.states[state.Ref.ChildID] = state
		if err := f.p.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(f.order) != 2 || f.p.Status().Phase != "repair" {
			t.Fatal("job status was mistaken for worker settlement", stateName, f.order)
		}
		writes := f.writes.Load()
		if err := f.p.Tick(t.Context()); err != nil || f.writes.Load() != writes {
			t.Fatal("unchanged waiting state wrote a new revision", err)
		}
	}
	state := f.child(t)
	state.ExecutionDone, state.Settled, state.PersistenceConfirmed = true, true, true
	state.FinishedAt = f.clock
	f.states[state.Ref.ChildID] = state
	if err := f.p.Tick(t.Context()); err != nil || !reflect.DeepEqual(f.order, []string{"plan", "dispatch", "maintain"}) || f.p.Status().SaveBlocked {
		t.Fatal("settled failed/cancelled repair did not fresh-maintain and finish", err, f.order)
	}
	if err := f.p.Tick(t.Context()); err != nil || len(f.order) != 3 {
		t.Fatal("normal tick bypassed the persisted interval", err)
	}
	restarted, err := newPoolPipeline(f.p.dataRoot, f.p.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close(context.Background())
	restarted.now = f.p.now
	if err := restarted.Tick(t.Context()); err != nil || len(f.order) != 3 {
		t.Fatal("restart replayed a completed cycle", err)
	}
}

func TestPoolPipelineDisabledPriorityMaintainsBeforeRepair(t *testing.T) {
	f := newPipelineFixture(t, false)
	if err := f.p.Tick(t.Context()); err != nil || !reflect.DeepEqual(f.order, []string{"maintain", "plan", "dispatch"}) {
		t.Fatal("non-priority phase order changed", err, f.order)
	}
	if f.p.Status().Phase != "repair" {
		t.Fatal("parent finished before real repair child")
	}
}

func TestPoolPipelineRespectsLegacyDueAndManualContinuesWhenDisabled(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.legacy = poolPipelineMaintenance{OperationID: "legacy-scheduled", Found: true, Settled: true, NextAt: f.clock.Add(time.Hour)}
	if err := f.p.Tick(t.Context()); err != nil || len(f.order) != 0 || !f.p.Status().NextInspectionAt.Equal(f.legacy.NextAt) {
		t.Fatal("legacy scheduled completion lost its due time", err)
	}
	f.cfg.Enabled = false
	manuals := f.manuals.Load()
	if err := f.p.Tick(t.Context()); err != nil || f.manuals.Load() != manuals+1 || len(f.order) != 0 {
		t.Fatal("master auto switch stopped accepted manual lifecycle", err)
	}
}

func TestPoolPipelineMaintenancePreventsEvenLocalReconciliationWrites(t *testing.T) {
	f := newPipelineFixture(t, true)
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	state := f.child(t)
	state.ExecutionDone, state.Settled = true, true
	state.Status, state.FinishedAt = jobs.StatusFailed, f.clock
	f.states[state.Ref.ChildID] = state
	f.p.deps.ConfirmChild = func(context.Context, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
		t.Fatal("drained maintenance allowed local child receipt publication")
		return jobs.AutomaticChildState{}, nil
	}
	coordinator := maintenance.New(f.p.dataRoot)
	before := coordinator.Status()
	if err := coordinator.Change(t.Context(), true, before.Revision); err != nil {
		t.Fatal(err)
	}
	writes := f.writes.Load()
	if err := f.p.Tick(t.Context()); err != nil || f.writes.Load() != writes || len(f.order) != 2 {
		t.Fatal("maintenance allowed parent writes or phase handoff", err)
	}
}

func TestPoolPipelineCrashAfterIntentNeverRequeuesAndCanEndWait(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.p.deps.DispatchRepair = func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
		return jobs.AutomaticChildState{}, errors.New("synthetic dropped admission response")
	}
	if err := f.p.Tick(t.Context()); err != nil || !f.p.Status().NeedsReview {
		t.Fatal("missing child receipt was treated as unsent", err)
	}
	before, err := os.ReadFile(filepath.Join(f.p.root, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.p.deps.DispatchRepair = func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
		t.Fatal("unconfirmed enqueue replayed")
		return jobs.AutomaticChildState{}, nil
	}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(f.p.root, "state.json"))
	if string(before) != string(after) {
		t.Fatal("unchanged unknown intent churned its revision")
	}
	status := f.p.Status()
	if err := f.p.Resolve(t.Context(), status.CycleID, status.Revision); err != nil || f.p.Status().SaveBlocked {
		t.Fatal("proven inactive missing receipt permanently locked the pool", err)
	}
	if f.p.Status().State != "attention" || f.p.Status().ResolvedAt.IsZero() {
		t.Fatal("explicit end converted unknown evidence into success")
	}
}

func TestPoolPipelineNotAdmittedReceiptRecoversParentIntent(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.p.deps.DispatchRepair = func(_ context.Context, _ poolPipelineConfiguration, candidate poolRepairCandidate, ref jobs.AutomationRef) (jobs.AutomaticChildState, error) {
		f.states[ref.ChildID] = jobs.AutomaticChildState{Ref: ref, JobID: candidate.JobID, ExecutionDone: true, Settled: true, PersistenceConfirmed: true, Status: "not_admitted", FinishedAt: f.clock}
		return jobs.AutomaticChildState{}, errors.New("synthetic lost definite rejection")
	}
	if err := f.p.Tick(t.Context()); err != nil || !f.p.Status().NeedsReview {
		t.Fatal(err)
	}
	if err := f.p.Tick(t.Context()); err != nil || f.p.Status().SaveBlocked || f.p.Status().NeedsReview {
		t.Fatal("durable not-admitted child could not settle original parent", err)
	}
}

func TestPoolPipelineResolvedLegacyOperationIsNotReadopted(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.legacy = poolPipelineMaintenance{OperationID: "legacy-unknown", Found: true, NeedsReview: true, FinishedAt: f.clock, PolicyRevision: 1, ConfigRevision: f.cfg.ConfigRevision}
	f.runs[f.legacy.OperationID] = f.legacy
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	status := f.p.Status()
	if err := f.p.Resolve(t.Context(), status.CycleID, status.Revision); err != nil {
		t.Fatal(err)
	}
	if err := f.p.Tick(t.Context()); err != nil || f.p.Status().SaveBlocked {
		t.Fatal("resolved scheduled operation was adopted again", err)
	}
	// A later modern run does not replace the release evidence for the old
	// schedule pointer, which still names the legacy operation.
	document, err := f.p.readDocument(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cycle := f.p.newCycle(f.cfg)
	cycle.Phase, cycle.RepairsDone = "maintenance_wait", true
	cycle.Maintenance = poolPipelineMaintenance{OperationID: "modern-unknown", Found: true, NeedsReview: true, FinishedAt: f.clock, PolicyRevision: f.cfg.Policy.Revision, ConfigRevision: f.cfg.ConfigRevision}
	cycle.NeedsReview = true
	document.Current = cycle
	if err := f.p.saveDocument(t.Context(), &document); err != nil {
		t.Fatal(err)
	}
	status = f.p.Status()
	if err := f.p.Resolve(t.Context(), status.CycleID, status.Revision); err != nil {
		t.Fatal(err)
	}
	document, err = f.p.readDocument(t.Context())
	if err != nil || document.ReleasedOperations["cpa"] != "legacy-unknown" {
		t.Fatal("modern release erased legacy unresolved-operation fence", err)
	}
}

func TestPoolPipelineRepairOnlyUsesFreshObservationWithoutMaintenance(t *testing.T) {
	for _, first := range []bool{true, false} {
		name := "after-repair"
		if !first {
			name = "before-repair"
		}
		t.Run(name, func(t *testing.T) {
			f := newPipelineFixture(t, first)
			f.cfg.RepairOnly = true
			f.cfg.Policy.Enabled, f.cfg.Policy.CleanupEnabled = false, false
			f.p.deps.StartMaintenance = func(context.Context, poolPipelineConfiguration, string) (poolPipelineMaintenance, error) {
				t.Fatal("session-only repair invented an inventory operation")
				return poolPipelineMaintenance{}, nil
			}
			f.p.deps.ObserveRepairOnly = func(context.Context, poolPipelineConfiguration) (cpaMonitorSummary, error) {
				f.order = append(f.order, "observe-only")
				return cpaMonitorSummary{Checked: 7, Missing: 2}, nil
			}
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			expected := []string{"plan", "dispatch"}
			if !first {
				expected = []string{"observe-only", "plan", "dispatch"}
			}
			if !reflect.DeepEqual(f.order, expected) {
				t.Fatal("repair-only order changed", f.order)
			}
			state := f.child(t)
			state.ExecutionDone, state.Settled, state.PersistenceConfirmed = true, true, true
			state.FinishedAt = f.clock
			state.Status = jobs.StatusFailed
			f.states[state.Ref.ChildID] = state
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			if first {
				expected = append(expected, "observe-only")
			}
			status := f.p.Status()
			if !reflect.DeepEqual(f.order, expected) || status.SaveBlocked || status.MaintenanceOperationID != "" || status.MaintenanceCode != "repair_observed" || status.ObservationSummary == nil || status.ObservationSummary.Checked != 7 {
				t.Fatal("repair-only did not preserve its real fresh observation", f.order, status)
			}
			status.ObservationSummary.Checked = 100
			if f.p.Status().ObservationSummary.Checked != 7 {
				t.Fatal("public observation mutated authoritative status")
			}
		})
	}
}

func TestPoolPipelineRepairOnlyFailureIsRecordedWithoutRemoteMaintenance(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.cfg.RepairOnly, f.cfg.AutoReloginEnabled = true, false
	f.cfg.Policy.Enabled, f.cfg.Policy.CleanupEnabled = false, false
	f.p.deps.ObserveRepairOnly = func(context.Context, poolPipelineConfiguration) (cpaMonitorSummary, error) {
		f.order = append(f.order, "observe-only")
		return cpaMonitorSummary{}, errors.New("synthetic read failure")
	}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	document, err := f.p.readDocument(t.Context())
	if err != nil || document.Current != nil || document.Last == nil || document.Last.Code != "repair_observation_failed" || document.Last.Maintenance.OperationID != "" || !reflect.DeepEqual(f.order, []string{"observe-only"}) {
		t.Fatal("failed read created inventory work or disappeared", err, f.order)
	}
}

func TestPoolPipelineRepairOnlyDoesNotAdoptLegacyInventoryReceipt(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.cfg.RepairOnly, f.cfg.AutoReloginEnabled = true, false
	f.cfg.Policy.Enabled, f.cfg.Policy.CleanupEnabled = false, false
	f.legacy = poolPipelineMaintenance{OperationID: "legacy-unknown", Found: true, NeedsReview: true, FinishedAt: f.clock, PolicyRevision: 1, ConfigRevision: "historical-inventory-connection"}
	f.runs[f.legacy.OperationID] = f.legacy
	f.p.deps.ResumeMaintenance = func(context.Context, poolPipelineConfiguration, poolPipelineMaintenance) (poolPipelineMaintenance, error) {
		t.Fatal("repair-only reclaimed an unresolved inventory operation")
		return poolPipelineMaintenance{}, nil
	}
	f.p.deps.StartMaintenance = func(context.Context, poolPipelineConfiguration, string) (poolPipelineMaintenance, error) {
		t.Fatal("repair-only attempted inventory receipt recovery")
		return poolPipelineMaintenance{}, nil
	}
	f.p.deps.ObserveRepairOnly = func(context.Context, poolPipelineConfiguration) (cpaMonitorSummary, error) {
		f.order = append(f.order, "observe-only")
		return cpaMonitorSummary{Checked: 1}, nil
	}
	if err := f.p.Tick(t.Context()); err != nil || !reflect.DeepEqual(f.order, []string{"observe-only"}) || f.p.Status().SaveBlocked || f.runs[f.legacy.OperationID] != f.legacy {
		t.Fatal("repair-only changed the historical inventory receipt", err, f.order)
	}
}

func TestPoolPipelineConfirmsOnlyLocalChildReceiptBeforeHandoff(t *testing.T) {
	f := newPipelineFixture(t, true)
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	state := f.child(t)
	state.ExecutionDone, state.Settled, state.PersistenceConfirmed = true, false, false
	state.Status, state.FinishedAt = jobs.StatusFailed, f.clock
	state.NeedsReview, state.Code = true, "completion_not_confirmed"
	f.states[state.Ref.ChildID] = state
	confirmCalls := 0
	f.p.deps.ConfirmChild = func(_ context.Context, ref jobs.AutomationRef) (jobs.AutomaticChildState, error) {
		confirmCalls++
		confirmed := f.states[ref.ChildID]
		confirmed.Settled, confirmed.PersistenceConfirmed, confirmed.NeedsReview = true, true, false
		confirmed.Code = ""
		if confirmCalls == 1 {
			// A visible candidate cannot override an uncertain commit error.
			return confirmed, privatefile.ErrDurabilityUncertain
		}
		f.states[ref.ChildID] = confirmed
		return confirmed, nil
	}
	if err := f.p.Tick(t.Context()); err != nil || !f.p.Status().NeedsReview || len(f.order) != 2 {
		t.Fatal("post-write uncertainty triggered maintenance", err)
	}
	if err := f.p.Tick(t.Context()); err != nil || f.p.Status().SaveBlocked || confirmCalls != 2 || !reflect.DeepEqual(f.order, []string{"plan", "dispatch", "maintain"}) {
		t.Fatal("confirmed local receipt failed to resume the original cycle", err, f.order)
	}
}

func TestPoolPipelineRejectsPolicyContentChangeAtSameRevision(t *testing.T) {
	f := newPipelineFixture(t, true)
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	state := f.child(t)
	state.ExecutionDone, state.Settled, state.PersistenceConfirmed = true, true, true
	state.Status, state.FinishedAt = jobs.StatusFailed, f.clock
	f.states[state.Ref.ChildID] = state
	f.cfg.Policy.SourcePreference = replenish.AccountsFirst
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !f.p.Status().NeedsReview || !f.p.Status().SaveBlocked || len(f.order) != 2 {
		t.Fatal("partial restore with the same revision silently replaced cycle policy")
	}
	writes := f.writes.Load()
	if err := f.p.Tick(t.Context()); err != nil || f.writes.Load() != writes {
		t.Fatal("unchanged configuration conflict churned the parent journal", err)
	}
}

func TestPoolPipelineResolveArchivesFinalLocalMaintenanceProjection(t *testing.T) {
	f := newPipelineFixture(t, false)
	f.p.deps.StartMaintenance = func(_ context.Context, cfg poolPipelineConfiguration, id string) (poolPipelineMaintenance, error) {
		state := poolPipelineMaintenance{OperationID: id, Found: true, Waiting: true, Code: "waiting_account", PolicyRevision: cfg.Policy.Revision, ConfigRevision: cfg.ConfigRevision}
		f.runs[id] = state
		return state, nil
	}
	f.p.deps.ResolveMaintenance = func(_ context.Context, _ poolPipelineConfiguration, prior poolPipelineMaintenance) (poolPipelineMaintenance, func(), error) {
		id := prior.OperationID
		state := f.runs[id]
		state.Waiting, state.NeedsReview = false, true
		state.Code, state.FinishedAt = "account_wait_ended_review", f.clock
		f.runs[id] = state
		return state, func() {}, nil
	}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	status := f.p.Status()
	if err := f.p.Resolve(t.Context(), status.CycleID, status.Revision); err != nil {
		t.Fatal(err)
	}
	document, err := f.p.readDocument(t.Context())
	if err != nil || document.Current != nil || document.Last == nil || document.Last.Maintenance.Waiting || document.Last.Maintenance.Code != "account_wait_ended_review" || !document.Last.NeedsReview || f.p.Status().MaintenanceCode != "account_wait_ended_review" {
		t.Fatal("archive retained the pre-resolution waiting projection", err)
	}
}

func TestPoolPipelineCloseWaitsForExplicitResolutionCleanup(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.p.deps.DispatchRepair = func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
		return jobs.AutomaticChildState{}, errors.New("synthetic uncertain admission")
	}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	entered, proceed := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(resume)
	f.p.deps.ResolveMaintenance = func(_ context.Context, _ poolPipelineConfiguration, prior poolPipelineMaintenance) (poolPipelineMaintenance, func(), error) {
		close(entered)
		<-proceed
		return prior, func() {}, nil
	}
	status := f.p.Status()
	resolved := make(chan error, 1)
	go func() { resolved <- f.p.Resolve(context.Background(), status.CycleID, status.Revision) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("resolution did not enter its owned cleanup")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := f.p.Close(ctx); !errors.Is(err, context.DeadlineExceeded) || f.p.Activity() != 1 {
		t.Fatal("shutdown reported drained while resolution still owned a write", err)
	}
	resume()
	select {
	case <-resolved:
	case <-time.After(time.Second):
		t.Fatal("resolution did not finish after cleanup")
	}
	if err := f.p.Close(t.Context()); err != nil || f.p.Activity() != 0 {
		t.Fatal("closed pipeline retained completed resolution activity", err)
	}
	if err := f.p.Resolve(t.Context(), status.CycleID, status.Revision); !errors.Is(err, context.Canceled) {
		t.Fatal("closed pipeline accepted a new local mutation", err)
	}
}

func TestPoolPipelineResolveCrashBoundariesPreserveUnknownEvidence(t *testing.T) {
	for _, boundary := range []string{"archive-before-write", "archive-after-write", "state-before-write", "state-after-write"} {
		t.Run(boundary, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			f.p.deps.DispatchRepair = func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
				return jobs.AutomaticChildState{}, errors.New("synthetic missing child response")
			}
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			before := f.p.Status()
			persist := f.p.persist
			f.p.persist = func(ctx context.Context, path string, data []byte) error {
				archive := filepath.Base(filepath.Dir(path)) == "cycles"
				matched := archive && (boundary == "archive-before-write" || boundary == "archive-after-write") || !archive && (boundary == "state-before-write" || boundary == "state-after-write")
				if matched {
					if boundary == "archive-after-write" || boundary == "state-after-write" {
						if err := persist(ctx, path, data); err != nil {
							return err
						}
						return privatefile.ErrDurabilityUncertain
					}
					return errors.New("synthetic local write failure")
				}
				return persist(ctx, path, data)
			}
			if err := f.p.Resolve(t.Context(), before.CycleID, before.Revision); err == nil {
				t.Fatal("unconfirmed local resolution reported success")
			}
			restarted, err := newPoolPipeline(f.p.dataRoot, f.p.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close(context.Background())
			restarted.now = f.p.now
			restarted.deps.DispatchRepair = func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
				t.Fatal("resolution recovery replayed unknown admission")
				return jobs.AutomaticChildState{}, nil
			}
			if err := restarted.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			current := restarted.Status()
			if boundary != "state-after-write" {
				if !current.SaveBlocked || current.ResolvedAt.IsZero() == false {
					t.Fatal("archive overrode the still-current parent")
				}
				if err := restarted.Resolve(t.Context(), current.CycleID, current.Revision); err != nil {
					t.Fatal("explicit retry could not complete local acknowledgement", err)
				}
			} else if current.SaveBlocked {
				t.Fatal("durable resolution was not recognized after restart")
			}
			final := restarted.Status()
			if final.State != "attention" || final.ResolvedAt.IsZero() || final.SaveBlocked || len(final.Children) != 1 || final.Children[0].Settled || !final.Children[0].NeedsReview {
				t.Fatal("resolution rewrote unknown child evidence", final)
			}
			if err := restarted.Resolve(t.Context(), before.CycleID, before.Revision); !errors.Is(err, errPoolMonitorChanged) {
				t.Fatal("stale resolution CAS was accepted", err)
			}
		})
	}
}

func TestPoolPipelineResolveRejectsLiveAndFinalizingChildren(t *testing.T) {
	f := newPipelineFixture(t, true)
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{jobs.StatusQueued, jobs.StatusRunning, jobs.StatusWaitingInput, "finalizing"} {
		state := f.child(t)
		state.Status, state.ExecutionDone = status, false
		f.states[state.Ref.ChildID] = state
		parent := f.p.Status()
		if err := f.p.Resolve(t.Context(), parent.CycleID, parent.Revision); !errors.Is(err, errPoolPipelineBusy) {
			t.Fatal("explicit acknowledgement canceled or skipped live child", status, err)
		}
	}
}
