package replenish

import (
	"context"
	"errors"
	"testing"
)

func TestWaitingAccountReservationBeforeLimitAcrossRestart(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			f := newMixedSourceFixture(t, target, AccountsFirst, 2, 0, 3, 1, 4)
			a, b := f.accounts.candidates[0], f.accounts.candidates[1]
			ready := suspendMixedAccounts(t, f)
			first := f.execute(t, "manual-first")
			if first.Code != "waiting_account" || len(first.AccountAttempts) != 1 || first.AccountAttempts[0].JobID != a.JobID {
				t.Fatal("missing first child", first.Code)
			}
			f.reopenAccounts(t)
			ready.Store(true)
			f.x.svc.deps.AccountSource.Candidates = func(_ context.Context, q AccountSourceRequest) ([]AccountCandidate, error) {
				for _, row := range []AccountCandidate{a, b} {
					if !q.SkipAccount(row.JobID, row.Email) {
						return []AccountCandidate{row}, nil // directory limit of one
					}
				}
				return nil, nil
			}
			preview := f.accountAction(t, "preview")
			if len(preview.AccountPlan) != 1 || preview.AccountPlan[0] != b || f.accounts.preparationCount() != 1 {
				t.Fatal("preview consumed the occupied account's slot", preview.Code)
			}
			next := f.accountAction(t, "auto-maintain")
			f.assertWrites(t, next, []string{b.Email}, 1)
			resumed, err := f.x.svc.Continue(t.Context(), target, first.OperationID)
			writes, _ := f.upstream.snapshot()
			if err != nil || !resumed.Settled() || resumed.Accepted != 1 || len(resumed.AccountAttempts) != 1 ||
				resumed.AccountAttempts[0].ChildID != first.AccountAttempts[0].ChildID || len(writes) != 2 ||
				writes[1].Email != a.Email || f.accounts.preparationCount() != 2 {
				t.Fatal("original reservation could not continue", resumed.Code, err)
			}
		})
	}
}

func TestWaitingAccountAppearsDuringCrossTargetDiscovery(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 2, 0, 3, 1, 4)
	suspendMixedAccounts(t, f)
	s := f.x.svc
	hooks := s.deps.AccountSource
	candidates := hooks.Candidates
	// Target-scoped operation IDs may coincide. Simulate the other target
	// admitting a child after the initial owner snapshot.
	current := Run{Target: "cpa", Action: "execute", OperationID: "same-operation"}
	hooks.Candidates = func(ctx context.Context, q AccountSourceRequest) ([]AccountCandidate, error) {
		hooks.Candidates = candidates
		first := f.execute(t, current.OperationID)
		if first.Code != "waiting_account" {
			t.Fatal("missing concurrent reservation", first.Code)
		}
		return candidates(ctx, q)
	}
	rows, err := s.planAccounts(t.Context(), &current, f.policy, f.x.c, &roundObservation{})
	if err != nil || len(rows) != 1 || rows[0] != f.accounts.candidates[1] || f.accounts.preparationCount() != 1 {
		t.Fatal("cross-target reservation ignored", len(rows), err)
	}
	if err := commit(t.Context(), s.accountWaitPath(f.target, current.OperationID), accountWaitReference{1, "wrong-operation"}); err != nil {
		t.Fatal(err)
	}
	later := Run{Target: "cpa", Action: "execute", OperationID: "new-operation"}
	rows, err = s.planAccounts(t.Context(), &later, f.policy, f.x.c, &roundObservation{})
	if !errors.Is(err, ErrStorage) || len(rows) != 0 || f.accounts.preparationCount() != 1 {
		t.Fatal("unreadable owner treated as absent", err)
	}
}
