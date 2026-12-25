package accountinsight

import (
	"errors"
	"testing"
)

func TestObservedAccountQueryCancellationUsesCurrentTicket(t *testing.T) {
	a := Account{ID: "same", Revision: "grant", CanQuery: true}
	s := newRefreshAllQueueFixture(t, []Account{a})
	first, err := s.Refresh([]string{a.ID})
	if err != nil || len(first.Accepted) != 1 || !s.Cancel(a.ID) {
		t.Fatal("internal cancellation did not retire first query", err)
	}
	second, err := s.Refresh([]string{a.ID})
	if err != nil || len(second.Accepted) != 1 || first.QueryID == second.QueryID {
		t.Fatal("replacement did not start", err)
	}
	for _, old := range []struct{ revision, query string }{{"", first.QueryID}, {a.Revision, first.QueryID}, {"old-grant", second.QueryID}} {
		if cancelled, err := s.CancelExpected(a.ID, old.revision, old.query); cancelled || !errors.Is(err, ErrAuthorizationChanged) {
			t.Fatal("old ticket cancelled a replacement", err)
		}
	}
	snap, ok := s.Snapshot(a.ID)
	if !ok || snap.RefreshState != "queued" || snap.LastAttempt.QueryID != second.QueryID {
		t.Fatal("replacement did not survive stale requests")
	}
	if cancelled, err := s.CancelExpected(a.ID, "", second.QueryID); !cancelled || err != nil {
		t.Fatal("observed ticket alone did not identify the account query", err)
	}
	if cancelled, err := s.CancelExpected(a.ID, a.Revision, second.QueryID); cancelled || err != nil {
		t.Fatal("completed ticket was reported cancelled again", err)
	}
}
