package console

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
)

func TestPoolPipelineLongCycleSkipsMissedIntervals(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			f.cfg.Target = target
			f.cfg.Policy.IntervalMinutes = 1
			// An earlier deadline caused this pass. It isn't the next deadline.
			d := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{target: f.clock}}
			if err := f.p.saveDocument(t.Context(), &d); err != nil {
				t.Fatal(err)
			}
			stale := f.checkSnapshot()
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			original := f.p.Status()
			if !original.NextInspectionAt.IsZero() {
				t.Error("expired deadline displayed while child was active")
			}
			child := f.child(t)
			peer, err := newPoolPipeline(f.p.dataRoot, f.p.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close(context.Background())
			peer.now = f.p.now
			for i, state := range []string{"queued", "running", "waiting_input", "running", "finalizing"} {
				f.clock = f.clock.Add(3 * time.Minute)
				child.Status = state
				if i >= 3 {
					child.AuthorizationSaved = true
					child.UploadStatus = "running"
				}
				f.states[child.Ref.ChildID] = child
				if err := peer.Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := f.p.CheckNow(t.Context(), stale); !errors.Is(err, errPoolPipelineBusy) {
					t.Fatal("manual overlap", err)
				}
				if st := peer.Status(); st.CycleID != original.CycleID || !st.SaveBlocked || !st.NextInspectionAt.IsZero() || len(f.order) != 2 {
					t.Errorf("late tick changed cycle or deadline: %s %v %v", state, st.NextInspectionAt, f.order)
				}
			}
			child.Status, child.UploadStatus = "succeeded", "succeeded"
			child.ExecutionDone, child.Settled, child.FinishedAt = true, true, f.clock
			f.states[child.Ref.ChildID] = child
			if err := peer.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			due := f.clock.Add(time.Minute)
			if st := peer.Status(); st.CycleID != original.CycleID || st.SaveBlocked || !st.NextInspectionAt.Equal(due) {
				t.Fatal("not scheduled from completion", st)
			}
			if err := f.p.CheckNow(t.Context(), stale); !errors.Is(err, errPoolMonitorChanged) {
				t.Fatal("old page triggered second pass", err)
			}
			f.clock = due.Add(-time.Nanosecond)
			for range 3 {
				if err := f.p.Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(f.order, []string{"plan", "dispatch", "maintain"}) {
				t.Fatal("replayed missed checks", f.order)
			}
			f.clock = due
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := peer.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(f.order, []string{"plan", "dispatch", "maintain", "plan", "dispatch"}) || peer.Status().CycleID == original.CycleID {
				t.Fatal("due boundary missed or duplicated", f.order)
			}
		})
	}
}

func TestPoolRepairCooldownBoundaries(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	finished := at.Add(15 * time.Minute)
	due := finished.Add(5 * time.Minute)
	cfg := poolPipelineConfiguration{ReloginCooldownMinutes: 5}
	old := &jobs.Job{AutoRepairLastAttemptAt: &at, FinishedAt: &finished, LastOperationType: "automatic_relogin",
		Automation: jobs.AutomationRef{Purpose: jobs.AutomaticPurposeRepair401}}
	if !cfg.repairCoolingDown(old, due.Add(-time.Nanosecond)) || cfg.repairCoolingDown(old, due) || cfg.repairCoolingDown(old, due.Add(time.Nanosecond)) {
		t.Fatal("old v3 repair did not receive a full cooldown")
	}
	other := *old
	other.LastOperationType = "relogin"
	if cfg.repairCoolingDown(&other, finished) {
		t.Fatal("a manual login extended a previous repair cooldown")
	}
	old.Automation = jobs.AutomationRef{}
	if cfg.repairCoolingDown(old, finished) {
		t.Fatal("legacy repair cooldown changed")
	}
	old.AutoRepairLastAttemptAt = &finished
	if !cfg.repairCoolingDown(old, finished) {
		t.Fatal("recent timestamp ignored")
	}
	cfg.ReloginCooldownMinutes = 0
	if cfg.repairCoolingDown(old, finished) {
		t.Fatal("zero cooldown imposed a delay")
	}
}
