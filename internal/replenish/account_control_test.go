package replenish

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func expectAccountControlBlocked(t *testing.T, svc *Service, want bool) {
	t.Helper()
	release, err := svc.TryHoldControlUpdate(t.Context())
	if release != nil {
		release()
	}
	if want && (release != nil || !errors.Is(err, ErrBusy)) || !want && (release == nil || err != nil) {
		t.Fatalf("expected blocked=%t, got %v", want, err)
	}
}

func TestAccountControlFencesTransitionAndCleansAbandonedIndex(t *testing.T) {
	for _, stage := range []string{"before-first-attempt", "after-preparation", "after-final-publication"} {
		t.Run(stage, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 1, 3)
			svc := f.x.svc
			ready := suspendMixedAccounts(t, f)
			r := f.execute(t, "account-transition")
			if r.Code != "waiting_account" {
				t.Fatal("expected suspended preparation", r.Code)
			}
			ready.Store(true)
			a := &r.AccountAttempts[0]
			r.leaveAccountWait(a)
			a.AccountPreparation = f.accounts.preparations[a.ChildID]
			switch stage {
			case "before-first-attempt":
				r.AccountAttempts = nil
			case "after-final-publication":
				r.Code, r.FinishedAt = "satisfied", time.Now().UTC()
				a.Delivery.Outcome, a.Delivery.Code = "not_sent", "satisfied"
			}
			commitResponse(t, f.x, r)
			expectAccountControlBlocked(t, svc, stage != "after-final-publication")
			if exists, err := svc.HasAccountWait(r.Target, r.OperationID); err != nil || !exists {
				t.Fatal("read-only admission mutated index", err)
			}
			_, reads := f.upstream.snapshot()
			for range 2 {
				if err := svc.ContinuePendingManual(t.Context()); err != nil {
					t.Fatal(err)
				}
				if exists, err := svc.HasAccountWait(r.Target, r.OperationID); err != nil || exists {
					t.Fatal("orphaned index after final publication", err)
				}
				final, err := svc.loadRun(r.Target, r.OperationID)
				if err != nil || final.FinishedAt.IsZero() || final.Dispatched != 0 {
					t.Fatal("abandoned intent not closed", err, final.Code)
				}
			}
			writes, after := f.upstream.snapshot()
			if len(writes) != 0 || after != reads || f.accounts.preparationCount() != 1 {
				t.Fatal("index cleanup repeated work")
			}
			expectAccountControlBlocked(t, svc, false)
		})
	}
}

func interruptedTransferFixture(t *testing.T, target, action string) (*mixedSourceFixture, Run) {
	t.Helper()
	f := newMixedSourceFixture(t, target, AccountsFirst, 1, 0, 1, 1, 3)
	svc := f.x.svc
	hooks := svc.deps.AccountSource
	suspendMixedAccounts(t, f).Store(true)
	acquire := hooks.Acquire
	hooks.Acquire = func(ctx context.Context, q AccountSourceRequest, a AccountPreparation) (*AccountGrantLease, error) {
		lease, err := acquire(ctx, q, a)
		if err != nil {
			return nil, err
		}
		lease.Complete = func(context.Context, AccountDelivery) error { return ErrStorage }
		return lease, nil
	}
	r, err := svc.Act(t.Context(), target, action, "transfer-uncertain", f.policy.Revision, f.x.c.Revision)
	if !errors.Is(err, ErrStorage) {
		t.Fatal("expected local failure", r.Code, err)
	}
	r, err = svc.loadRun(target, "transfer-uncertain")
	if err != nil || r.Code != "started" || len(r.AccountAttempts) != 1 || !r.AccountAttempts[0].TransferPending || r.AccountAttempts[0].Delivery.Outcome != "saved" || !r.FinishedAt.IsZero() {
		t.Fatal("missing transfer checkpoint", err, r.Code)
	}
	return f, r
}

func TestAccountControlOnlyExplicitEndReleasesUncertainTransfer(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		for _, action := range []string{"execute", "auto-maintain"} {
			t.Run(target+"/"+action, func(t *testing.T) {
				f, r := interruptedTransferFixture(t, target, action)
				svc := f.x.svc
				a := r.AccountAttempts[0]
				_, reads := f.upstream.snapshot()
				expectAccountControlBlocked(t, svc, true)
				if err := svc.ContinuePendingManual(t.Context()); err != nil {
					t.Fatal("manual transfer prevented all other scheduler work", err)
				}
				view, err := svc.RunReceipt(t.Context(), target, r.OperationID)
				if err != nil || view.Code != "interrupted_check_receipts" || view.Settled() || !view.AccountAttempts[0].TransferPending {
					t.Fatal("read-only view lost local uncertainty", err)
				}
				hooks := svc.deps.AccountSource
				inspect := hooks.Inspect
				hooks.Inspect = func(_ context.Context, _ AccountSourceRequest, p AccountPreparation) (AccountPreparation, error) {
					p.Status, p.ExecutionDone, p.Settled = "finalizing", false, false
					return p, nil
				}
				if _, err := svc.FinishWaitingAccount(t.Context(), target, r.OperationID); !errors.Is(err, ErrBusy) {
					t.Fatal("live worker did not block release", err)
				}
				hooks.Inspect = inspect
				expectAccountControlBlocked(t, svc, true)
				ended, err := svc.FinishWaitingAccount(t.Context(), target, r.OperationID)
				if err != nil || ended.Code != "account_wait_ended_review" || ended.FinishedAt.IsZero() || ended.Settled() || ended.AccountAttempts[0] != a || ended.Dispatched != 1 || ended.Accepted != 1 {
					t.Fatal("explicit release discarded original evidence", err, ended.Code)
				}
				if action == "auto-maintain" && ended.ReplenishStage.Code != ended.Code {
					t.Fatal("stage lost local uncertainty")
				}
				if indexed, err := svc.HasAccountWait(target, r.OperationID); err != nil || indexed {
					t.Fatal("completed local release retained index", err)
				}
				expectAccountControlBlocked(t, svc, false)
				again, err := svc.ResumeRun(t.Context(), r)
				if err != nil || again.Settled() || !again.FinishedAt.Equal(ended.FinishedAt) {
					t.Fatal("same-ID recovery rewrote released wait", err)
				}
				if blocked, err := svc.AccountSourceBlocked(t.Context(), a.Candidate.SourceID, a.JobID); err != nil || !blocked {
					t.Fatal("release made the original account eligible again", err)
				}
				d, err := svc.readAccountDelivery(t.Context(), target, a.ChildID)
				if err != nil || d != a.Delivery {
					t.Fatal("independent receipt overwritten", err)
				}
				writes, after := f.upstream.snapshot()
				if len(writes) != 1 || after != reads || f.accounts.preparationCount() != 1 {
					t.Fatal("explicit end or scheduler replayed work")
				}
			})
		}
	}
}

func TestAccountControlPendingTransferRequiresMatchingProof(t *testing.T) {
	f, r := interruptedTransferFixture(t, "sub2api", "execute")
	svc := f.x.svc
	a := r.AccountAttempts[0]
	d := a.Delivery
	d.ParentOperationID = "another-parent"
	path := svc.accountDeliveryPath(r.Target, a.ChildID)
	if err := commit(t.Context(), path, storedAccountDelivery{1, d}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FinishWaitingAccount(t.Context(), r.Target, r.OperationID); !errors.Is(err, ErrStorage) {
		t.Fatal("mismatched delivery cleared transfer", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FinishWaitingAccount(t.Context(), r.Target, r.OperationID); !errors.Is(err, ErrStorage) {
		t.Fatal("missing delivery cleared transfer", err)
	}
	expectAccountControlBlocked(t, svc, true)
}

func TestAccountControlContradictoryRunNeverSettles(t *testing.T) {
	for _, code := range []string{"started", "waiting_account"} {
		if (Run{Code: code, FinishedAt: time.Now().UTC()}).Settled() {
			t.Fatal("unfinished code treated as terminal", code)
		}
	}
}
