package replenish

import (
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestRunHistoryLeaseAcrossProcesses(t *testing.T) {
	const key = "TOSUB2_TEST_HISTORY_READ_LEASE"
	r := historyRun(1)
	r.Code, r.FinishedAt = "started", time.Time{}
	if root := os.Getenv(key); root != "" {
		peer := historyService(t, root)
		current, err := peer.readRun(r.Target, r.OperationID)
		if err != nil || current.Code != os.Getenv(key+"_WANT") {
			t.Fatal("unexpected process projection", current.Code, err)
		}
		if release, err := peer.lock(r.Target, "operation/"+r.OperationID); !errors.Is(err, ErrBusy) {
			if release != nil {
				_ = release()
			}
			t.Fatal("a writer entered the parent's operation", err)
		}
		return
	}
	root := t.TempDir()
	s := historyService(t, root)
	writeHistoryRun(t, s, r)
	for _, want := range []string{"interrupted_check_receipts", "started"} {
		t.Run(want, func(t *testing.T) {
			var release func() error
			var err error
			if want == "started" {
				release, err = s.lock(r.Target, "operation/"+r.OperationID)
			} else {
				release, err = s.readOperationLease(r.Target, r.OperationID)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRunHistoryLeaseAcrossProcesses$", "-test.timeout=30s")
			cmd.Env = append(os.Environ(), key+"="+root, key+"_WANT="+want)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("reader process: %v %s", err, out)
			}
		})
	}
}

func TestScheduledRecoveryUsesOriginalOperationLease(t *testing.T) {
	x := setup(t)
	s := x.svc
	r := scheduledHistoryRun(1, 7)
	r.Target, r.Code, r.FinishedAt, r.NextInspectionAt = "cpa", "started", time.Time{}, time.Time{}
	r.ReplenishStage = &RunStage{Code: "started"}
	ref := inspectionReference{r.OperationID, 7}
	writeHistoryRun(t, s, r)
	if err := commit(t.Context(), s.path(r.Target, "scheduled-operation"), ref); err != nil {
		t.Fatal(err)
	}
	done := 0
	s.deps.Completed = func(got Run) {
		if got.OperationID != r.OperationID || got.FinishedAt.IsZero() {
			t.Error("wrong recovery completion")
		}
		done++
	}
	peer := historyService(t, s.dataRoot)
	var schedule targetSchedule
	func() {
		release, err := peer.readOperationLease(r.Target, r.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		s.runScheduled(t.Context(), r.Target, &schedule)
		raw, err := s.loadRun(r.Target, r.OperationID)
		if err != nil || !raw.FinishedAt.IsZero() || raw.Code != "started" || !schedule.due.IsZero() || done != 0 {
			t.Fatal("recovery committed while a reader held the operation", done, err)
		}
	}()
	s.runScheduled(t.Context(), r.Target, &schedule)
	got, err := s.loadRun(r.Target, r.OperationID)
	if err != nil || got.FinishedAt.IsZero() || !schedule.due.Equal(got.FinishedAt.Add(7*time.Minute)) ||
		!schedule.due.Equal(got.NextInspectionAt) || done != 1 || x.f.creates != 0 || x.f.deletes != 0 {
		t.Fatal("deferred recovery did not close once under the original ID", done, err)
	}
}

func TestScheduledStatusDistinguishesActiveRecovery(t *testing.T) {
	root := t.TempDir()
	s, peer := historyService(t, root), historyService(t, root)
	r := scheduledHistoryRun(1, 7)
	r.FinishedAt, r.NextInspectionAt = time.Time{}, time.Time{}
	r.ReplenishStage = &RunStage{Code: "started"}
	ref := inspectionReference{r.OperationID, 7}
	if err := commit(t.Context(), s.path(r.Target, "scheduled-operation"), ref); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"started", "interrupted_check_receipts", "upload_result_unknown"} {
		r.Code = code
		writeHistoryRun(t, s, r)
		for _, writer := range []bool{true, false} {
			var state Status
			var release func() error
			var err error
			if writer {
				release, err = peer.lock(r.Target, "operation/"+r.OperationID)
			} else {
				release, err = peer.readOperationLease(r.Target, r.OperationID)
			}
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.inspectionStatus(t.Context(), r.Target, &state)
			_ = release()
			if err != nil || !state.NextInspectionAt.IsZero() {
				t.Fatal("unexpected completion", code, err)
			}
			if writer {
				if !state.Running || state.ScheduleRecoveryOperationID != "" || state.ActiveInspection == nil ||
					state.ActiveInspection.OperationID != r.OperationID || state.ActiveInspection.Code != code {
					t.Fatal("active recovery appeared abandoned", code)
				}
			} else if state.Running || state.ScheduleRecoveryOperationID != r.OperationID || state.ActiveInspection != nil {
				t.Fatal("reader appeared to be a scheduled writer", code)
			}
		}
	}
}
