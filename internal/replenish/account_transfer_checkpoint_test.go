package replenish

import (
	"context"
	"errors"
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
)

// Simulate an exit after the mock service accepted the request but before
// its response reached the parent. The operation must remain read-only.
type interruptAccountReply struct {
	remote.Adapter
	remote.AccountPreparer
}

func (a interruptAccountReply) Create(ctx context.Context, d remote.Dispatch) (string, error) {
	id, err := a.Adapter.Create(ctx, d)
	if err == nil {
		panic("after-account-send")
	}
	return id, err
}

func expectTransferInterruption(t *testing.T, reason string, fn func()) {
	t.Helper()
	defer func() {
		if got := recover(); got != reason {
			t.Fatalf("missed simulated interruption at %s", reason)
		}
	}()
	fn()
}

func TestAccountTransferIntentProtectsAbandonedSend(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			f := newMixedSourceFixture(t, target, AccountsFirst, 1, 0, 1, 1, 3)
			svc := f.x.svc
			suspendMixedAccounts(t, f).Store(true)
			adapter := f.x.c.Adapter
			f.x.c.Adapter = interruptAccountReply{adapter, adapter.(remote.AccountPreparer)}
			const id = "lost-account-response"
			expectTransferInterruption(t, "after-account-send", func() {
				_, _ = svc.Act(t.Context(), target, "execute", id, f.policy.Revision, f.x.c.Revision)
			})
			f.x.c.Adapter = adapter
			intent, err := svc.loadRun(target, id)
			if err != nil || len(intent.AccountAttempts) != 1 || intent.AccountAttempts[0].Delivery.Outcome != "dispatching" ||
				!intent.HasPendingTransfer() || intent.CanEndTransferWait() {
				t.Fatal("send intent was mistaken for a completed transfer", err)
			}
			expectAccountControlBlocked(t, svc, true)
			if err := svc.ContinuePendingManual(t.Context()); err != nil {
				t.Fatal(err)
			}
			checked, err := svc.loadRun(target, id)
			if err != nil || !checked.HasPendingTransfer() || !checked.CanEndTransferWait() || checked.AccountAttempts[0].Delivery.Outcome != "unknown" ||
				checked.AccountAttempts[0].ReadbackAt.IsZero() || checked.Dispatched != 1 || checked.Accepted+checked.Pending != 1 || checked.Settled() {
				t.Fatal("receipt check failed to preserve the unresolved local transfer", err, checked.Code)
			}
			_, reads := f.upstream.snapshot()
			if err := svc.ContinuePendingManual(t.Context()); err != nil {
				t.Fatal(err)
			}
			expectAccountControlBlocked(t, svc, true)
			end, err := svc.FinishWaitingAccount(t.Context(), target, id)
			if err != nil || end.Settled() || end.Code != "account_wait_ended_review" || end.AccountAttempts[0] != checked.AccountAttempts[0] ||
				end.Accepted != checked.Accepted || end.Pending != checked.Pending || end.Dispatched != 1 {
				t.Fatal("local release lost original delivery", err, end.Code)
			}
			if writes, after := f.upstream.snapshot(); len(writes) != 1 || after != reads || f.accounts.preparationCount() != 1 {
				t.Fatal("local release replayed a read, send or login")
			}
		})
	}
}

func TestAccountTransferRejectsContradictorySequence(t *testing.T) {
	_, base := interruptedTransferFixture(t, "sub2api", "execute")
	last := base.AccountAttempts[0]
	first := last
	first.ChildID, first.Delivery.OperationID, first.TransferPending = "previous-attempt", "previous-attempt", false
	first.Delivery.RemoteID, first.Delivery.UploadedAt = "", time.Time{}
	first.Delivery.Outcome, first.Delivery.Code = "rejected", "rejected"
	for _, scenario := range []string{"known", "earlier reservation", "earlier confirmed unknown", "last reservation"} {
		t.Run(scenario, func(t *testing.T) {
			r := base
			r.AccountAttempts = []AccountAttempt{first, last}
			d := &r.AccountAttempts[0].Delivery
			switch scenario {
			case "earlier reservation":
				d.Outcome, d.Code = "not_sent", "not_attempted"
			case "earlier confirmed unknown":
				d.Outcome, d.Code, d.ConfirmedAt, d.ConfirmedRemoteID = "unknown", "account_upload_unknown", base.At, "earlier"
			case "last reservation":
				d = &r.AccountAttempts[1].Delivery
				d.Outcome, d.Code, d.RemoteID, d.UploadedAt = "not_sent", "not_attempted", "", time.Time{}
			}
			if err := r.validateAccountReceipts(); err != nil {
				t.Fatal("invalid fixture", err)
			}
			for _, code := range []string{"started", "interrupted_check_receipts"} {
				r.Code = code
				if r.CanEndTransferWait() != (scenario == "known") {
					t.Errorf("unexpected transfer resolution for %s", code)
				}
			}
		})
	}
}

func TestAccountTransferCheckpointKeepsPriorCredential(t *testing.T) {
	for _, tc := range []struct{ target, action, stage string }{
		{"sub2api", "execute", "on-complete"},
		{"cpa", "auto-maintain", "on-complete"},
		{"cpa", "execute", "failed-complete"},
		{"sub2api", "auto-maintain", "prior-intent"},
	} {
		t.Run(tc.target+"/"+tc.action+"/"+tc.stage, func(t *testing.T) {
			f := newMixedSourceFixture(t, tc.target, CredentialsFirst, 1, 1, 2, 2, 3)
			svc := f.x.svc
			suspendMixedAccounts(t, f).Store(true)
			hooks := svc.deps.AccountSource
			acquire := hooks.Acquire
			hooks.Acquire = func(ctx context.Context, q AccountSourceRequest, a AccountPreparation) (*AccountGrantLease, error) {
				l, err := acquire(ctx, q, a)
				if err != nil {
					return l, err
				}
				l.Complete = func(context.Context, AccountDelivery) error {
					if tc.stage == "on-complete" {
						panic("before-account-transfer")
					}
					return ErrStorage
				}
				return l, nil
			}
			const id = "interrupted-mixed-transfer"
			run := func() {
				if _, err := svc.Act(t.Context(), tc.target, tc.action, id, f.policy.Revision, f.x.c.Revision); !errors.Is(err, ErrStorage) {
					t.Fatal("simulated failure did not leave the original operation open", err)
				}
			}
			if tc.stage == "on-complete" {
				expectTransferInterruption(t, "before-account-transfer", run)
			} else {
				run()
			}
			r, err := svc.loadRun(tc.target, id)
			if err != nil || r.Code != "started" || len(r.Claims) != 1 || len(r.AccountAttempts) != 1 || !r.HasPendingTransfer() ||
				r.AccountAttempts[0].Delivery.Outcome != "saved" || r.Accepted != 2 || r.Dispatched != 2 {
				t.Fatal("original checkpoint lost an incomplete local transfer", err, r.Code)
			}
			a := r.AccountAttempts[0]
			if tc.stage == "prior-intent" {
				// Stop after publishing the parent response and before the
				// independent dispatch intent has acquired that response.
				d := a.Delivery
				d.Outcome, d.Code, d.RemoteID, d.UploadedAt = "dispatching", "upload_intent", "", time.Time{}
				if err := commit(t.Context(), svc.accountDeliveryPath(r.Target, a.ChildID), storedAccountDelivery{1, d}); err != nil {
					t.Fatal(err)
				}
			}
			_, reads := f.upstream.snapshot()
			expectAccountControlBlocked(t, svc, true)
			if again, err := svc.ResumeRun(t.Context(), r); !errors.Is(err, ErrStorage) || again.Settled() {
				t.Fatal("recovery skipped unresolved account transfer", err, again.Code)
			}
			end, err := svc.FinishWaitingAccount(t.Context(), tc.target, id)
			if err != nil || end.Code != "account_wait_ended_review" || end.FinishedAt.IsZero() || end.Settled() || end.AccountAttempts[0] != a ||
				end.Dispatched != 2 || end.Accepted != 2 || len(end.Results) != 1 || end.Results[0].Outcome != "saved" ||
				end.Results[0].OperationID != r.Claims[0].OperationID || end.Results[0].ID != r.Claims[0].ID {
				t.Fatal("release lost the earlier credential or changed the account response", err, end.Code, len(end.Results))
			}
			d, err := svc.readAccountDelivery(t.Context(), tc.target, a.ChildID)
			if err != nil || d != a.Delivery {
				t.Fatal("independent intent was not reconciled to its own response", err)
			}
			if blocked, err := svc.AccountSourceBlocked(t.Context(), a.Candidate.SourceID, a.JobID); err != nil || !blocked {
				t.Fatal("account fence missing after explicit release", err)
			}
			if writes, after := f.upstream.snapshot(); len(writes) != 2 || after != reads || f.accounts.preparationCount() != 1 {
				t.Fatal("local resolution repeated remote work")
			}
			expectAccountControlBlocked(t, svc, false)
		})
	}
}
