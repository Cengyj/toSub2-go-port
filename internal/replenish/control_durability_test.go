package replenish

import (
	"errors"
	"os"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

func TestControlReceiptConfirmsOnlyTheOpenedJournal(t *testing.T) {
	s := historyService(t, t.TempDir())
	for slot, target := range historyTargets {
		t.Run(target, func(t *testing.T) {
			r := historyRun(21)
			r.Target, r.Action, r.Scheduled, r.Code = target, "auto-maintain", true, "automatic_complete"
			writeHistoryRun(t, s, r)
			if err := commit(t.Context(), s.path(target, "scheduled-operation"), inspectionReference{r.OperationID, 7}); err != nil {
				t.Fatal(err)
			}
			if view, err := s.InspectRunReceipt(t.Context(), target, r.OperationID); err != nil || !view.FinishedAt.Equal(r.FinishedAt) ||
				s.confirmedRuns[slot] != (privatefile.Version{}) {
				t.Fatal("history inspection certified a control decision", err)
			}
			path := s.runPath(target, r.OperationID)
			old, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			// A replacement with the same operation, length and mtime
			// cannot confirm the file opened before the flush.
			r.FinishedAt = r.FinishedAt.Add(time.Minute)
			writeHistoryRun(t, s, r)
			if err := os.Chtimes(path, old.ModTime(), old.ModTime()); err != nil {
				t.Fatal(err)
			}
			if err := s.confirmRunJournal(target, r.OperationID, old); !errors.Is(err, ErrStorage) {
				t.Fatal("certified a replaced journal", err)
			}
			for range 2 {
				run, err := s.ScheduleState(t.Context(), target)
				if err != nil || !run.FinishedAt.Equal(r.FinishedAt) || !run.NextInspectionAt.Equal(r.FinishedAt.Add(7*time.Minute)) {
					t.Fatal("schedule lost the replacement or original interval", err)
				}
			}
			// Reusing the directory proof may never bypass journal decoding.
			other := r
			other.OperationID = newID()
			if err := commit(t.Context(), path, other); err != nil {
				t.Fatal(err)
			}
			if run, err := s.RunReceipt(t.Context(), target, r.OperationID); !errors.Is(err, ErrStorage) || run.Settled() {
				t.Fatal("a different owner inherited completion", err)
			}
			if _, err := s.ScheduleState(t.Context(), target); !errors.Is(err, ErrStorage) {
				t.Fatal("schedule accepted a different owner", err)
			}
		})
	}
}

func TestControlReceiptUnconfirmedDirectoryRemainsRetryable(t *testing.T) {
	s := historyService(t, t.TempDir())
	r := historyRun(22)
	writeHistoryRun(t, s, r)
	info, err := os.Stat(s.runPath(r.Target, r.OperationID))
	if err != nil {
		t.Fatal(err)
	}
	// Lose access to the directory after opening the verified file.
	// This must not look like the parent was never created.
	dir := s.runDir(r.Target)
	if err := os.Rename(dir, dir+"-offline"); err != nil {
		t.Fatal(err)
	}
	err = s.confirmRunJournal(r.Target, r.OperationID, info)
	if !errors.Is(err, ErrStorage) || !errors.Is(err, privatefile.ErrDurabilityUncertain) || errors.Is(err, os.ErrNotExist) {
		t.Fatal("lost publication uncertainty", err)
	}
	if err := os.Rename(dir+"-offline", dir); err != nil {
		t.Fatal(err)
	}
	got, err := s.RunReceipt(t.Context(), r.Target, r.OperationID)
	if err != nil || !got.FinishedAt.Equal(r.FinishedAt) || got.Code != r.Code {
		t.Fatal("retry changed the original completion", err)
	}
}
