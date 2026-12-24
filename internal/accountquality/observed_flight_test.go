package accountquality

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestObservedAccountProbeCancellationChecksEntireBatch(t *testing.T) {
	s, f, _, _, _ := newCheckedFixture(t, []Account{
		{ID: "a", Key: "first", Revision: "a1", CanCheck: true},
		{ID: "b", Key: "second", Revision: "b1", CanCheck: true},
	})
	s.runGate <- struct{}{}
	defer func() { <-s.runGate }()
	ids := []string{"a", "b"}
	first, err := s.Refresh(t.Context(), []string{"b"}, false)
	if err != nil || len(first.Accepted) != 1 {
		t.Fatal("fixture did not schedule first check", err)
	}
	if _, err := s.Cancel(t.Context(), []string{"b"}); err != nil {
		t.Fatal(err)
	}
	if second, err := s.Refresh(t.Context(), ids, false); err != nil || len(second.Accepted) != 2 {
		t.Fatal("fixture did not schedule the replacement", err)
	}
	rows, _ := s.Snapshots(ids)
	a, b := rows["a"].LastAttempt.CheckID, rows["b"].LastAttempt.CheckID
	if a == "" || b == "" || b == first.CheckID {
		t.Fatal("fixture lacks distinct check IDs")
	}
	for _, tc := range []struct{ revisions, checks map[string]string }{
		{nil, map[string]string{"a": a, "b": first.CheckID}},
		{map[string]string{"a": "a1", "b": "old"}, map[string]string{"a": a, "b": b}},
		{map[string]string{"a": "a1", "b": "b1"}, map[string]string{"a": b, "b": a}},
	} {
		receipt, err := s.CancelWithAuthorizations(t.Context(), ids, tc.revisions, tc.checks)
		if !errors.Is(err, ErrSuperseded) || len(receipt.Cancelled) != 0 || s.Status().Queued != 2 {
			t.Fatal("a stale or transposed receipt cancelled some or all of the batch", err)
		}
	}
	receipt, err := s.CancelWithAuthorizations(t.Context(), ids, nil, map[string]string{"a": a, "b": b})
	if err != nil || len(receipt.Cancelled) != 2 || s.Status().Queued != 0 || f.calls.Load() != 0 {
		t.Fatal("observed checks could not be cancelled without authorization metadata", err)
	}
}

func TestObservedAccountProbeRefreshChecksExplicitRevisions(t *testing.T) {
	s, f, _, _, _ := newCheckedFixture(t, []Account{
		{ID: "a", Key: "first", Revision: "a1", CanCheck: true},
		{ID: "b", Key: "second", Revision: "b1", CanCheck: true},
	})
	s.runGate <- struct{}{}
	defer func() { <-s.runGate }()
	ids := []string{"a", "b"}
	for _, revisions := range []map[string]string{{"b": "b0"}, {"a": "a1", "b": ""}} {
		r, err := s.RefreshWithAuthorizations(t.Context(), ids, false, nil, revisions)
		if !errors.Is(err, ErrSuperseded) || len(r.Accepted) != 0 || s.Status().Queued != 0 {
			t.Fatal("explicit stale revision admitted work", err)
		}
	}
	r, err := s.RefreshWithAuthorizations(t.Context(), ids, false, nil, map[string]string{"b": "b1"})
	if err != nil || len(r.Accepted) != 2 {
		t.Fatal("verified and legacy subjects could not share a request", err)
	}
	f.mu.Lock()
	f.accounts[1].Revision = "b2"
	f.mu.Unlock()
	r, err = s.RefreshWithAuthorizations(t.Context(), []string{"b"}, false, nil, map[string]string{"b": "b2"})
	if err != nil || len(r.Merged) != 0 || len(r.Skipped) != 1 {
		t.Fatal("new grant merged into old grant's check", err)
	}
	if _, err := s.Cancel(t.Context(), ids); err != nil {
		t.Fatal(err)
	}
}

func TestObservedAccountProbeSharedSlotSeparatesHistoryFromFlight(t *testing.T) {
	s, _, _, _, _ := newCheckedFixture(t, []Account{
		{ID: "a", Key: "shared", Revision: "a1", CanCheck: true},
		{ID: "b", Key: "shared", Revision: "b1", CanCheck: true},
	})
	s.runGate <- struct{}{}
	defer func() { <-s.runGate }()
	prior, err := s.Refresh(t.Context(), []string{"b"}, false)
	if err != nil || len(prior.Accepted) != 1 {
		t.Fatal("setup failed", err)
	}
	if _, err := s.Cancel(t.Context(), []string{"b"}); err != nil {
		t.Fatal(err)
	}
	current, err := s.Refresh(t.Context(), []string{"a", "b"}, false)
	if err != nil || len(current.Accepted) != 1 || len(current.Merged) != 1 {
		t.Fatal("same-account checks were not coalesced", err)
	}
	rows, _ := s.Snapshots([]string{"b"})
	wire, err := json.Marshal(rows["b"])
	if err != nil {
		t.Fatal(err)
	}
	var snap struct {
		FlightCheckID string `json:"flightCheckId"`
	}
	if json.Unmarshal(wire, &snap) != nil || snap.FlightCheckID != current.CheckID || rows["b"].FlightAuthorizationRevision != "a1" || rows["b"].LastAttempt.CheckID != prior.CheckID {
		t.Fatal("shared slot exposed the historical receipt as the live check, or replaced the row's own history")
	}
	if _, err := s.CancelWithAuthorizations(t.Context(), []string{"b"}, map[string]string{"b": "b1"}, map[string]string{"b": prior.CheckID}); !errors.Is(err, ErrSuperseded) || s.Status().Queued != 1 {
		t.Fatal("historical alias cancelled a newer check", err)
	}
	r, err := s.CancelWithAuthorizations(t.Context(), []string{"a", "b"}, map[string]string{"a": "a1", "b": "a1"}, map[string]string{"a": current.CheckID, "b": current.CheckID})
	if err != nil || len(r.Cancelled) != 1 || len(r.Unchanged) != 1 || s.Status().Queued != 0 {
		t.Fatal("one shared check was cancelled more than once or failed to drain", err)
	}
}

func TestObservedAccountProbeReusedIDCannotTargetOldAccountSlot(t *testing.T) {
	s, f, _, _, _ := newCheckedFixture(t, []Account{{ID: "a", Key: "first", Revision: "a1", CanCheck: true}})
	s.runGate <- struct{}{}
	defer func() { <-s.runGate }()
	receipt, err := s.Refresh(t.Context(), []string{"a"}, false)
	if err != nil || len(receipt.Accepted) != 1 {
		t.Fatal("fixture did not queue", err)
	}
	f.mu.Lock()
	f.accounts[0].Key, f.accounts[0].Revision = "replacement", "a2"
	f.mu.Unlock()
	rows, _ := s.Snapshots([]string{"a"})
	if rows["a"].FlightAuthorizationRevision != "" || rows["a"].FlightCheckID != "" || rows["a"].State == "queued" {
		t.Fatal("reused ID exposed a different account slot")
	}
	if r, err := s.Cancel(t.Context(), []string{"a"}); err != nil || len(r.Cancelled) != 0 || s.Status().Queued != 1 {
		t.Fatal("a legacy ID cancelled another account's slot", err)
	}
	f.mu.Lock()
	f.accounts[0].Key, f.accounts[0].Revision = "first", "a1"
	f.mu.Unlock()
	if r, err := s.Cancel(t.Context(), []string{"a"}); err != nil || len(r.Cancelled) != 1 {
		t.Fatal("matching account could not cancel its original check", err)
	}
}
