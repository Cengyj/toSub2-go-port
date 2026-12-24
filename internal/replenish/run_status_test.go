package replenish

import (
	"context"
	"errors"
	"os"
	"testing"
)

// A parseable hint can survive an interrupted update. It must not replace
// either the recorded result or a failure to validate that result.
func TestRunHistoryStatusReadsJournalBehindHint(t *testing.T) {
	s := historyService(t, t.TempDir())
	s.deps.Connection = func(string) Connection { return Connection{} }
	run := historyRun(1)
	writeHistoryRun(t, s, run)
	hint := run
	hint.Code, hint.Accepted = "stale_hint", 99
	if err := commit(t.Context(), s.path(run.Target, "last"), hint); err != nil {
		t.Fatal(err)
	}
	state, err := s.Status(run.Target)
	if err != nil || state.LastRun == nil || state.LastRun.Code != run.Code || state.LastRun.Accepted != 0 {
		t.Errorf("a stale hint was returned instead of the committed run: %v", err)
	}
	path := s.runPath(run.Target, run.OperationID)
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if state, err := s.Status(run.Target); !errors.Is(err, ErrStorage) || state.LastRun != nil {
		t.Errorf("a hint hid a damaged journal: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if state, err := s.Status(run.Target); err != nil || state.LastRun != nil {
		t.Errorf("a hint invented a missing completion: %v", err)
	}
}

func TestRunHistoryStatusCancellation(t *testing.T) {
	_, s := seedHistoryPaths(t, 64)
	s.deps.Connection = func(string) Connection { return Connection{} }
	for _, when := range []int{1, 12} {
		parent, cancel := context.WithCancel(t.Context())
		ctx := &historyBudget{parent, when, cancel}
		state, err := s.StatusContext(ctx, "sub2api")
		cancel()
		if !errors.Is(err, context.Canceled) || state.LastRun != nil {
			t.Fatalf("canceled status read returned a partial success, budget %d: %v", when, err)
		}
	}
	state, err := s.Status("sub2api")
	if err != nil || state.LastRun == nil || state.LastRun.OperationID != historyRun(63).OperationID {
		t.Fatal("compatibility status after canceled read", err)
	}
}

// A perfectly valid, recently written hint can refer to an older completion.
// The ordering by FinishedAt is independent of the history page's At order.
func TestRunHistoryStatusUsesLatestCompletion(t *testing.T) {
	s := historyService(t, t.TempDir())
	s.deps.Connection = func(string) Connection { return Connection{} }
	newer, older := historyRun(1), historyRun(2)
	newer.FinishedAt = historyRun(3).FinishedAt
	writeHistoryRun(t, s, newer)
	writeHistoryRun(t, s, older)
	hint := func(r Run) {
		t.Helper()
		if err := commit(t.Context(), s.path(r.Target, "last"), r); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want Run) {
		t.Helper()
		state, err := s.Status(want.Target)
		if err != nil || state.LastRun == nil || state.LastRun.OperationID != want.OperationID || state.LastRun.Accepted != want.Accepted {
			t.Errorf("latest completion should be %s (accepted %d), error %v", want.OperationID, want.Accepted, err)
		}
	}
	hint(older)
	check(newer)
	if _, _, err := s.Runs(newer.Target, "", 1, 10); err != nil {
		t.Fatal(err)
	}
	older.FinishedAt, older.Accepted = historyRun(5).FinishedAt, 7
	writeHistoryRun(t, s, older)
	hint(newer)
	check(older)
	newer.FinishedAt = older.FinishedAt
	writeHistoryRun(t, s, newer)
	hint(older)
	check(newer) // lexical order on equal completions
	if err := os.WriteFile(s.runPath(older.Target, older.OperationID), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	hint(newer)
	if state, err := s.Status(newer.Target); !errors.Is(err, ErrStorage) || state.LastRun != nil {
		t.Errorf("recent hint masked damage outside the hinted journal: %v", err)
	}
	writeHistoryRun(t, s, older)
	check(newer)
}

func TestRunHistoryStatusScheduledDoesNotHideStorageFailure(t *testing.T) {
	s := historyService(t, t.TempDir())
	s.deps.Connection = func(string) Connection { return Connection{} }
	run := historyRun(1)
	run.Action = "auto-maintain"
	writeHistoryRun(t, s, run)
	if err := commit(t.Context(), s.path(run.Target, "scheduled-operation"), inspectionReference{run.OperationID, 15}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.runPath(run.Target, historyRun(2).OperationID), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if state, err := s.Status(run.Target); !errors.Is(err, ErrStorage) || state.LastRun != nil {
		t.Errorf("scheduled completion masked damage: %v", err)
	}
}
