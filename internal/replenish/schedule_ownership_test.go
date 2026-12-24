package replenish

import (
	"errors"
	"testing"
	"time"
)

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
		if _, err := s.previousInspection(t.Context(), r.Target, 7); !errors.Is(err, ErrStorage) {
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
		{"legacy-before-reference", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := setup(t)
			s := x.svc
			r := historyRun(11)
			r.Target, r.Action, r.Code, r.FinishedAt, r.Scheduled = "cpa", "auto-maintain", "started", time.Time{}, tc.marked
			if r.Scheduled {
				r.PolicySnapshot = &RunPolicy{IntervalMinutes: 7}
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

func TestScheduledStepNotDueSkipsConnectionAndAdmission(t *testing.T) {
	x := setup(t)
	s := x.svc
	r := historyRun(12)
	r.Target, r.Action, r.Code, r.Scheduled = "cpa", "auto-maintain", "satisfied", true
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
