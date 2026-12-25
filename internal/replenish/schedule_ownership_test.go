package replenish

import (
	"errors"
	"testing"
	"time"
)

func scheduledHistoryRun(n, interval int) Run {
	r := historyRun(n)
	r.Action, r.Scheduled, r.Code = "auto-maintain", true, "automatic_complete"
	r.PolicySnapshot = &RunPolicy{IntervalMinutes: interval}
	r.CleanupStage, r.ReplenishStage = automaticStage(false), &RunStage{Code: "satisfied"}
	r.NextInspectionAt = r.FinishedAt.Add(time.Duration(interval) * time.Minute)
	return r
}

func TestScheduleRequiresBoundIntervalAndDeadline(t *testing.T) {
	x := setup(t)
	s, ctx := x.svc, t.Context()
	original := scheduledHistoryRun(9, 7)
	if err := commit(ctx, s.path(original.Target, "scheduled-operation"), inspectionReference{original.OperationID, 7}); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"missing deadline", "wrong deadline", "missing stage", "missing snapshot", "missing interval", "wrong interval", "unfinished with deadline", "unfinished without snapshot"} {
		t.Run(scenario, func(t *testing.T) {
			r := scheduledHistoryRun(9, 7)
			switch scenario {
			case "missing deadline":
				r.NextInspectionAt = time.Time{}
			case "wrong deadline":
				r.NextInspectionAt = r.NextInspectionAt.Add(time.Minute)
			case "missing stage":
				r.ReplenishStage = nil
			case "missing snapshot":
				r.PolicySnapshot = nil
			case "missing interval":
				r.PolicySnapshot.IntervalMinutes = 0
			case "wrong interval":
				r = scheduledHistoryRun(9, 8)
			case "unfinished with deadline":
				r.FinishedAt, r.Code = time.Time{}, "started"
			case "unfinished without snapshot":
				r.FinishedAt, r.NextInspectionAt, r.Code, r.PolicySnapshot = time.Time{}, time.Time{}, "started", nil
			}
			writeHistoryRun(t, s, r)
			if _, err := s.ScheduleState(ctx, r.Target); !errors.Is(err, ErrStorage) {
				t.Fatal("read accepted missing or inconsistent schedule fields", err)
			}
			if _, err := s.ConfirmSchedule(ctx, &original); !errors.Is(err, ErrStorage) {
				t.Fatal("changed schedule confirmed the previous receipt", err)
			}
			var status Status
			if _, err := s.inspectionStatus(ctx, r.Target, &status); !errors.Is(err, ErrStorage) || !status.NextInspectionAt.IsZero() || status.ActiveInspection != nil {
				t.Fatal("published an inconsistent schedule", err)
			}
			if _, err := s.previousInspection(ctx, r.Target); !errors.Is(err, ErrStorage) {
				t.Fatal("scheduler closed or resumed an invalid journal", err)
			}
			if r.FinishedAt.IsZero() {
				if _, err := s.ResumeRun(ctx, r); !errors.Is(err, ErrStorage) {
					t.Fatal("same-ID recovery filled in missing schedule fields", err)
				}
			}
			if got, err := s.loadRun(r.Target, r.OperationID); err != nil || got.Code != r.Code || !got.FinishedAt.Equal(r.FinishedAt) ||
				!got.NextInspectionAt.Equal(r.NextInspectionAt) || x.f.creates+x.f.deletes+x.calls != 0 {
				t.Fatal("invalid schedule resulted in new work", err)
			}
		})
	}
}

func TestScheduleReferenceCannotClaimModernMaintenance(t *testing.T) {
	for _, finished := range []bool{false, true} {
		x := setup(t)
		s := x.svc
		r := historyRun(10)
		r.Target, r.Action, r.Code = "cpa", "auto-maintain", "satisfied"
		r.PolicySnapshot = &RunPolicy{IntervalMinutes: 7}
		if !finished {
			r.FinishedAt, r.Code = time.Time{}, "started"
		}
		writeHistoryRun(t, s, r)
		if err := commit(t.Context(), s.path(r.Target, "scheduled-operation"), inspectionReference{r.OperationID, 7}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ScheduleState(t.Context(), r.Target); !errors.Is(err, ErrStorage) {
			t.Error("legacy schedule claimed a modern run", err)
		}
		var status Status
		if _, err := s.inspectionStatus(t.Context(), r.Target, &status); !errors.Is(err, ErrStorage) || status.ScheduleRecoveryOperationID != "" {
			t.Error("status published a modern run as legacy recovery", err)
		}
		if _, err := s.previousInspection(t.Context(), r.Target); !errors.Is(err, ErrStorage) {
			t.Error("legacy scheduler accepted a modern cycle", err)
		}
		if got, err := s.loadRun(r.Target, r.OperationID); err != nil || got.Code != r.Code || !got.FinishedAt.Equal(r.FinishedAt) ||
			got.Scheduled || x.f.creates+x.f.deletes+x.calls != 0 {
			t.Fatal("foreign operation changed during failed admission", err)
		}
	}
}

func TestScheduleResumeRechecksOwnershipUnderTargetLock(t *testing.T) {
	for _, tc := range []struct {
		name                string
		marked, moved, want bool
	}{
		{"moved", true, true, false},
		{"lost", true, false, false},
		{"legacy-moved", false, true, false},
		{"unmarked-before-reference", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := setup(t)
			s := x.svc
			r := historyRun(11)
			r.Target, r.Action, r.Code, r.FinishedAt, r.Scheduled = "cpa", "auto-maintain", "started", time.Time{}, tc.marked
			if r.Scheduled {
				r.PolicySnapshot = &RunPolicy{IntervalMinutes: 7}
				r.CleanupStage, r.ReplenishStage = automaticStage(false), &RunStage{Code: "started"}
			}
			writeHistoryRun(t, s, r)
			if tc.moved {
				if err := commit(t.Context(), s.path(r.Target, "scheduled-operation"), inspectionReference{"replacement", 7}); err != nil {
					t.Fatal(err)
				}
			}
			_, err := s.ResumeRun(t.Context(), r)
			if (err == nil) != tc.want {
				t.Error("unexpected recovery decision", err)
			}
			got, err := s.loadRun(r.Target, r.OperationID)
			if err != nil || got.FinishedAt.IsZero() == tc.want || !tc.want && got.Code != "started" || x.f.creates+x.f.deletes+x.calls != 0 {
				t.Fatal("recovery did not respect current pointer", err)
			}
		})
	}
}

func TestScheduleRestoresOnlyMarkedJournalWithItsOwnInterval(t *testing.T) {
	for _, interval := range []int{0, 7, 10081} {
		x := setup(t)
		r := scheduledHistoryRun(10, interval)
		r.Target = "cpa"
		writeHistoryRun(t, x.svc, r)
		ref, err := x.svc.restoreInspectionReference(t.Context(), r.Target)
		if interval != 7 {
			if !errors.Is(err, ErrStorage) || ref.OperationID != "" {
				t.Fatal("guessed an invalid interval", interval, err)
			}
			continue
		}
		if err != nil || ref.OperationID != r.OperationID || ref.IntervalMinutes != interval {
			t.Fatal("failed to recover marked journal", ref, err)
		}
	}
}

func TestScheduledStepNotDueSkipsConnectionAndAdmission(t *testing.T) {
	x := setup(t)
	s := x.svc
	r := scheduledHistoryRun(12, 60)
	r.Target = "cpa"
	r.At, r.FinishedAt = time.Now().UTC().Add(-time.Minute), time.Now().UTC()
	r.NextInspectionAt = r.FinishedAt.Add(time.Hour)
	writeHistoryRun(t, s, r)
	if err := commit(t.Context(), s.path(r.Target, "scheduled-operation"), inspectionReference{r.OperationID, 60}); err != nil {
		t.Fatal(err)
	}
	s.deps.Connection = func(string) Connection {
		t.Error("early tick opened a connection")
		return Connection{}
	}
	got, err := s.ScheduledStep(t.Context(), r.Target)
	if err != nil || !got.NextInspectionAt.Equal(r.NextInspectionAt) || got.OperationID != r.OperationID || s.Activity() != 0 {
		t.Fatal("unchanged scheduled deadline lost", err)
	}
}
