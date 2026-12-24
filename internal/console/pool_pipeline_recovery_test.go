package console

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

func TestPoolPipelineConfirmedNonAdmissionSurvivesPhaseInterruption(t *testing.T) {
	f := newPipelineFixture(t, false)
	f.cfg.AutoReloginEnabled = false
	launches := 0
	f.p.deps.StartMaintenance = func(context.Context, poolPipelineConfiguration, string) (poolPipelineMaintenance, error) {
		launches++
		return poolPipelineMaintenance{}, errPoolPipelineNotStarted
	}
	persist := f.p.persist
	interrupted := false
	f.p.persist = func(ctx context.Context, path string, data []byte) error {
		var d poolPipelineDocument
		if filepath.Base(path) == "state.json" && json.Unmarshal(data, &d) == nil && d.Current != nil &&
			d.Current.Maintenance.Code == "not_started" && d.Current.MaintenanceDone {
			interrupted = true
			return errors.New("interrupted phase handoff")
		}
		return persist(ctx, path, data)
	}
	if err := f.p.Tick(t.Context()); !interrupted || err == nil {
		t.Fatal("expected fault after definite refusal", err)
	}
	f.p.persist = persist
	restarted, err := newPoolPipeline(f.p.dataRoot, f.p.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close(t.Context())
	restarted.now = f.p.now
	if err := restarted.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	st := restarted.Status()
	if st.SaveBlocked || st.NeedsReview || st.MaintenanceCode != "not_started" || launches != 1 || st.NextInspectionAt.IsZero() {
		t.Fatal("definite refusal became an unknown operation or was retried", st, launches)
	}
}

func TestPoolPipelineWaitingJournalIsStableAndResumesUnderOriginalID(t *testing.T) {
	f := newPipelineFixture(t, false)
	f.cfg.AutoReloginEnabled = false
	var operation string
	confirmed := false
	f.p.deps.StartMaintenance = func(_ context.Context, cfg poolPipelineConfiguration, id string) (poolPipelineMaintenance, error) {
		if operation != "" {
			t.Fatal("wait was relaunched")
		}
		operation = id
		return poolPipelineMaintenance{OperationID: id, PolicyRevision: cfg.Policy.Revision, ConfigRevision: cfg.ConfigRevision, Found: true, Waiting: true, Code: "waiting_account", NeedsReview: true}, nil
	}
	f.p.deps.ResumeMaintenance = func(_ context.Context, _ poolPipelineConfiguration, m poolPipelineMaintenance) (poolPipelineMaintenance, error) {
		if operation != m.OperationID {
			t.Fatal("wrong recovery owner")
		}
		if confirmed {
			m.Waiting, m.NeedsReview, m.Settled, m.Code, m.FinishedAt = false, false, true, "completed", f.clock
		}
		return m, nil
	}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	st, writes := f.p.Status(), f.writes.Load()
	if !st.NeedsReview || !st.SaveBlocked {
		t.Fatal("missing visible local review")
	}
	for range 3 {
		if err := f.p.Tick(t.Context()); err != nil || f.p.Status().Revision != st.Revision || f.writes.Load() != writes {
			t.Fatal("unchanged review churned CAS", err)
		}
	}
	confirmed = true
	if err := f.p.Tick(t.Context()); err != nil || f.p.Status().SaveBlocked || f.p.Status().MaintenanceCode != "completed" {
		t.Fatal("review prevented local receipt confirmation", err)
	}
}

func TestPoolPipelineOrdinaryWaitingDoesNotRewrite(t *testing.T) {
	f := newPipelineFixture(t, false)
	f.p.deps.StartMaintenance = func(_ context.Context, cfg poolPipelineConfiguration, id string) (poolPipelineMaintenance, error) {
		m := poolPipelineMaintenance{OperationID: id, PolicyRevision: cfg.Policy.Revision, ConfigRevision: cfg.ConfigRevision, Found: true, Waiting: true, Code: "waiting_account"}
		f.runs[id] = m
		return m, nil
	}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	st, writes := f.p.Status(), f.writes.Load()
	for range 3 {
		if err := f.p.Tick(t.Context()); err != nil || f.p.Status().Revision != st.Revision || f.writes.Load() != writes {
			t.Fatal("unchanged waiting parent was rewritten", err)
		}
	}
	if err := f.p.Resolve(t.Context(), st.CycleID, st.Revision); err != nil {
		t.Fatal("unchanged wait invalidated user's original CAS", err)
	}
}

func TestPoolPipelineProjectsUnfinishedRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, action, code string
		attempt            replenish.AccountPreparation
		review             bool
	}{
		{"interrupted-observe", "observe", "interrupted_check_receipts", replenish.AccountPreparation{}, true},
		{"local-doubt", "auto-maintain", "waiting_account", replenish.AccountPreparation{NeedsReview: true}, true},
		{"missing-receipt", "auto-maintain", "waiting_account", replenish.AccountPreparation{Code: "account_prepare_unconfirmed"}, true},
		{"active-input", "auto-maintain", "waiting_account", replenish.AccountPreparation{Status: "waiting_input"}, false},
		{"recoverable-maintenance", "auto-maintain", "interrupted_check_receipts", replenish.AccountPreparation{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := replenish.Run{OperationID: "original-run", Action: tc.action, Code: tc.code}
			if tc.code == "waiting_account" {
				r.AccountAttempts = []replenish.AccountAttempt{{AccountPreparation: tc.attempt}}
			}
			m := poolMaintenanceProjection(r)
			if m.Settled || m.NeedsReview != tc.review || m.Waiting != (tc.code == "waiting_account") {
				t.Fatal("lost waiting or uncertainty", m)
			}
		})
	}
}

func TestPoolPipelineRejectsIncompleteChildAndMaintenanceEvidence(t *testing.T) {
	for _, tc := range []string{"child-error", "wrong-child", "review", "missing-exit", "missing-commit", "wrong-revision", "wrong-connection", "write-uncertain", "unfinished-clock"} {
		t.Run(tc, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			f.p.deps.DispatchRepair = func(_ context.Context, _ poolPipelineConfiguration, c poolRepairCandidate, ref jobs.AutomationRef) (jobs.AutomaticChildState, error) {
				f.order = append(f.order, "dispatch")
				state := jobs.AutomaticChildState{Ref: ref, JobID: c.JobID, Admitted: true, Settled: true, ExecutionDone: true, PersistenceConfirmed: true, Status: "succeeded", FinishedAt: f.clock}
				switch tc {
				case "child-error":
					return state, privatefile.ErrDurabilityUncertain
				case "wrong-child":
					state.Admitted = false
					state.Ref.ChildID = "another-child"
				case "review":
					state.NeedsReview = true
				case "missing-exit":
					state.ExecutionDone = false
				case "missing-commit":
					state.PersistenceConfirmed = false
				}
				return state, nil
			}
			start := f.p.deps.StartMaintenance
			f.p.deps.StartMaintenance = func(ctx context.Context, c poolPipelineConfiguration, id string) (poolPipelineMaintenance, error) {
				m, err := start(ctx, c, id)
				switch tc {
				case "wrong-revision":
					m.PolicyRevision++
				case "wrong-connection":
					m.ConfigRevision = "another-connection"
				case "write-uncertain":
					err = privatefile.ErrDurabilityUncertain
				case "unfinished-clock":
					m.FinishedAt = time.Time{}
				}
				return m, err
			}
			if err := f.p.Tick(t.Context()); err != nil && !errors.Is(err, errPoolPipelineStorage) {
				t.Fatal(err)
			}
			st := f.p.Status()
			if !st.SaveBlocked || !st.NeedsReview || !st.FinishedAt.IsZero() {
				t.Fatal("inconsistent evidence advanced a cycle", st)
			}
			if tc == "child-error" || tc == "wrong-child" || tc == "review" || tc == "missing-exit" || tc == "missing-commit" {
				if !reflect.DeepEqual(f.order, []string{"plan", "dispatch"}) {
					t.Fatal("maintenance started after unresolved child", f.order)
				}
			}
		})
	}
}

func TestPoolPipelineRejectsContradictoryDurablePhases(t *testing.T) {
	for _, tc := range []string{"last-live", "same-id", "queued-finalizing", "queued-maintenance", "mismatched-child", "repair-bypassed", "waiting-without-id", "settled-wait"} {
		t.Run(tc, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			d, err := f.p.readDocument(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			c := d.Current
			switch tc {
			case "last-live":
				d.Last, d.Current = c, nil
			case "same-id":
				last := historyPoolCycle(c.ID, c.Configuration.Target, f.clock)
				d.Last = &last
			case "queued-finalizing":
				c.Phase, c.RepairsDone, c.MaintenanceDone = "finalizing", true, true
			case "queued-maintenance":
				c.Phase, c.RepairsDone = "maintenance_intent", true
			case "mismatched-child":
				c.Children[0].State.Ref.ChildID = "another-child"
			case "repair-bypassed":
				c.Phase = "maintenance_intent"
			case "waiting-without-id":
				c.Phase, c.Children, c.RepairsDone = "maintenance_wait", nil, true
			case "settled-wait":
				c.Phase, c.Children, c.RepairsDone = "maintenance_wait", nil, true
				c.Maintenance = poolPipelineMaintenance{OperationID: "original-run", Found: true, Waiting: true, Settled: true, Code: "waiting_account"}
			}
			if err := f.p.saveJSON(t.Context(), filepath.Join(f.p.root, "state.json"), d); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(f.p.SaveBarrier(t.Context()), errPoolPipelineStorage) || !errors.Is(f.p.Tick(t.Context()), errPoolPipelineStorage) || f.p.Status().Available || len(f.order) != 2 {
				t.Fatal("contradictory cycle accepted", f.order)
			}
		})
	}
}
