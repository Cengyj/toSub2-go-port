package replenish

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestAccountWaitMissingChildNeverRepeatsAdmission(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			f := newMixedSourceFixture(t, target, AccountsFirst, 1, 0, 1, 1, 2)
			ready := suspendMixedAccounts(t, f)
			run := f.execute(t, "lost-child-receipt")
			if run.Code != "waiting_account" || len(run.AccountAttempts) != 1 {
				t.Fatal("expected an accepted preparation")
			}
			child := run.AccountAttempts[0].ChildID
			_, initialReads := f.upstream.snapshot()
			hooks := f.x.svc.deps.AccountSource
			inspect := hooks.Inspect
			missing := errors.New("missing synthetic child receipt")
			hooks.Inspect = func(context.Context, AccountSourceRequest, AccountPreparation) (AccountPreparation, error) {
				return AccountPreparation{}, missing
			}
			hooks.Prepare = func(context.Context, AccountSourceRequest, AccountCandidate, string) (AccountPreparation, error) {
				t.Fatal("recovery tried to admit another login")
				return AccountPreparation{}, missing
			}
			svc, err := New(f.x.svc.dataRoot, f.x.repo, f.x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close(context.Background())
			if err := f.x.svc.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			ready.Store(true)
			var previous os.FileInfo
			for range 2 {
				if err := svc.ContinuePendingManual(t.Context()); err != nil {
					t.Fatal(err)
				}
				current, err := svc.loadRun(target, run.OperationID)
				if err != nil || current.Code != "waiting_account" || !current.FinishedAt.IsZero() || len(current.AccountAttempts) != 1 {
					t.Fatal("lost the original wait", err)
				}
				attempt := current.AccountAttempts[0]
				if !attempt.NeedsReview || attempt.Code != "account_prepare_unconfirmed" || attempt.ChildID != child || attempt.Delivery.Outcome != "" {
					t.Fatal("missing evidence was classified as an action or a terminal receipt")
				}
				info, err := os.Stat(svc.runPath(target, run.OperationID))
				if err != nil || previous != nil && !os.SameFile(previous, info) {
					t.Fatal("repeated receipt error rewrote the unchanged checkpoint", err)
				}
				previous = info
				if writes, reads := f.upstream.snapshot(); reads != initialReads || len(writes) != 0 {
					t.Fatal("unconfirmed receipt allowed a fresh remote operation")
				}
			}
			hooks.Inspect = inspect
			finished, err := svc.Continue(t.Context(), target, run.OperationID)
			if err != nil || !finished.Settled() || finished.AccountAttempts[0].ChildID != child || f.accounts.preparationCount() != 1 {
				t.Fatal("the original recovered receipt could not finish its own round", err)
			}
			f.assertWrites(t, finished, []string{"account-00@example.invalid"}, 1)
		})
	}
}

func TestAccountWaitConfirmOnlyOriginalFinishedWorker(t *testing.T) {
	f := newMixedSourceFixture(t, "cpa", AccountsFirst, 1, 0, 1, 1, 2)
	ready := suspendMixedAccounts(t, f)
	run := f.execute(t, "confirm-local-receipt")
	ready.Store(true)
	svc := f.x.svc
	hooks := svc.deps.AccountSource
	before := run.AccountAttempts[0].AccountPreparation
	_, reads := f.upstream.snapshot()
	terminal, err := hooks.Inspect(t.Context(), accountRequest(&run, f.policy, f.x.c), before)
	if err != nil || !terminal.terminalReceipt() {
		t.Fatal("missing synthetic terminal receipt", err)
	}
	state := terminal
	state.Status, state.ExecutionDone = "finalizing", false
	hooks.Inspect = func(_ context.Context, _ AccountSourceRequest, p AccountPreparation) (AccountPreparation, error) {
		if !before.sameChild(p) {
			t.Fatal("inspection changed the original child")
		}
		return state, nil
	}
	confirmed, confirmErr := terminal, errors.New("unconfirmed synthetic write")
	confirms := 0
	hooks.Confirm = func(_ context.Context, request AccountSourceRequest, p AccountPreparation) (AccountPreparation, error) {
		confirms++
		if request.OperationID != run.OperationID || p != state || !p.ExecutionDone || p.PersistenceConfirmed || !p.sameChild(before) {
			t.Fatal("confirmation was not limited to the original finished worker")
		}
		return confirmed, confirmErr
	}
	checkWaiting := func(wantErr error) {
		t.Helper()
		got, err := svc.Continue(t.Context(), run.Target, run.OperationID)
		if !errors.Is(err, wantErr) || got.Code != "waiting_account" || !got.FinishedAt.IsZero() || !got.AccountAttempts[0].NeedsReview ||
			!got.AccountAttempts[0].sameChild(before) || got.AccountAttempts[0].Delivery.Outcome != "" {
			t.Fatal("incomplete receipt was accepted or changed its owner", got.Code, err)
		}
		if writes, after := f.upstream.snapshot(); after != reads || len(writes) != 0 || f.accounts.preparationCount() != 1 {
			t.Fatal("incomplete receipt performed remote work or readmitted a child")
		}
	}
	checkWaiting(nil) // Settled alone cannot prove actual exit.
	if _, err := svc.FinishWaitingAccount(t.Context(), run.Target, run.OperationID); !errors.Is(err, ErrBusy) || confirms != 0 {
		t.Fatal("explicit acknowledgement ignored an active finalizer", err)
	}
	state = terminal
	state.ChildID = "another-child"
	checkWaiting(ErrStorage)
	state = terminal
	state.Settled, state.PersistenceConfirmed, state.NeedsReview = false, false, true
	checkWaiting(confirmErr) // Ignore a successful-looking result returned with an error.
	confirmErr, confirmed.Candidate.Email = nil, "unrelated@example.invalid"
	checkWaiting(ErrStorage)
	confirmed = terminal
	got, err := svc.Continue(t.Context(), run.Target, run.OperationID)
	if err != nil || !got.Settled() || confirms != 3 || f.accounts.preparationCount() != 1 {
		t.Fatal("local receipt confirmation did not finish the original wait", confirms, err)
	}
	f.assertWrites(t, got, []string{"account-00@example.invalid"}, 1)
}

func TestAccountWaitLegacyCanOnlyEndAnExistingWait(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 1, 2)
	ready := suspendMixedAccounts(t, f)
	run := f.execute(t, "legacy-wait")
	ready.Store(true)
	svc := f.x.svc
	svc.deps.AccountSource.Available = func() bool { return false }
	_, before := f.upstream.snapshot()
	if err := svc.ContinuePendingManual(t.Context()); err != nil {
		t.Fatal("an inactive source blocked other scheduler work", err)
	}
	if _, err := svc.Continue(t.Context(), run.Target, run.OperationID); !errors.Is(err, ErrPaused) {
		t.Fatal("legacy policy resumed a mixed-source operation", err)
	}
	if end, err := svc.TryHoldControlUpdate(t.Context()); !errors.Is(err, ErrBusy) || end != nil {
		t.Fatal("a dormant wait allowed accidental migration", err)
	}
	got, err := svc.FinishWaitingAccount(t.Context(), run.Target, run.OperationID)
	if err != nil || !got.Settled() || got.Code != "account_wait_ended" || got.AccountAttempts[0].Delivery.Outcome != "not_sent" {
		t.Fatal("explicit local resolution became unavailable under legacy policy", got.Code, err)
	}
	if writes, after := f.upstream.snapshot(); after != before || len(writes) != 0 || f.accounts.preparationCount() != 1 {
		t.Fatal("legacy resolution readmitted or delivered an account")
	}
}

func TestAccountWaitRestoresStageCountersBeforeFailedObservation(t *testing.T) {
	for _, stage := range []string{"started", "waiting_account"} {
		t.Run(stage, func(t *testing.T) {
			f := newMixedSourceFixture(t, "cpa", AccountsFirst, 1, 0, 1, 1, 2)
			ready := suspendMixedAccounts(t, f)
			svc := f.x.svc
			run, err := svc.Act(t.Context(), f.target, "auto-maintain", "staged-account-wait", f.policy.Revision, f.x.c.Revision)
			if err != nil || run.Code != "waiting_account" || run.ReplenishStage == nil || run.CleanupStage == nil {
				t.Fatal("automatic operation did not suspend", run.Code, err)
			}
			// A historical started checkpoint kept only replenishment holds
			// in Pending. A waiting checkpoint includes the cleanup holds.
			run.CleanupStage.Code, run.CleanupStage.Pending = "cleanup_complete", 2
			run.ReplenishStage.Code, run.ReplenishStage.Pending, run.Pending = stage, 3, 5
			if stage == "started" {
				run.ReplenishStage.Pending, run.Pending = 0, 3
			}
			if err := commit(t.Context(), svc.runPath(run.Target, run.OperationID), run); err != nil {
				t.Fatal(err)
			}
			ready.Store(true)
			f.x.c.Adapter, f.x.f.err = f.x.f, errors.New("synthetic observation failed")
			got, err := svc.Continue(t.Context(), run.Target, run.OperationID)
			if err != nil || got.Code != "automatic_attention" || got.ReplenishStage.Code != "observation_failed" ||
				got.Pending != 5 || got.ReplenishStage.Pending != 3 || got.CleanupStage.Pending != 2 || got.AccountAttempts[0].Delivery.Outcome != "not_sent" ||
				f.x.f.creates != 0 || f.x.f.deletes != 0 || f.accounts.preparationCount() != 1 {
				t.Fatal("stage counters or outcome changed during failed continuation", got.Code, got.Pending, got.ReplenishStage, err)
			}
		})
	}
}

func TestAccountWaitRejectsInconsistentParentBeforeInspection(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 1, 2)
	suspendMixedAccounts(t, f)
	run := f.execute(t, "inconsistent-parent")
	svc := f.x.svc
	svc.deps.AccountSource.Inspect = func(context.Context, AccountSourceRequest, AccountPreparation) (AccountPreparation, error) {
		t.Fatal("inconsistent parent reached the child")
		return AccountPreparation{}, ErrStorage
	}
	for _, mutate := range []func(*Run){
		func(r *Run) { r.Action = "observe" },
		func(r *Run) { r.Action = "auto-maintain" },
		func(r *Run) { r.AccountAttempts[0].Candidate.AccountID = "another-account" },
		func(r *Run) { r.AccountAttempts[0].Delivery.Outcome = "unknown" },
		func(r *Run) { r.AccountAttempts[0].TransferPending = true },
		func(r *Run) {
			other := r.AccountAttempts[0]
			other.ChildID, other.Delivery.OperationID = "second-child", "second-child"
			r.AccountAttempts = append(r.AccountAttempts, other)
		},
	} {
		damaged := run
		damaged.AccountAttempts = []AccountAttempt{run.AccountAttempts[0]}
		mutate(&damaged)
		if err := commit(t.Context(), svc.runPath(run.Target, run.OperationID), damaged); err != nil {
			t.Fatal(err)
		}
		for _, action := range []func(context.Context, string, string) (Run, error){svc.Continue, svc.FinishWaitingAccount} {
			if _, err := action(t.Context(), run.Target, run.OperationID); !errors.Is(err, ErrStorage) {
				t.Fatal("inconsistent wait was treated as an unsent operation", err)
			}
		}
	}
}

func TestAccountWaitPreservesIndependentDeliveryEvidence(t *testing.T) {
	for _, outcome := range []string{"dispatching", "unknown", "confirmed", "saved", "rejected", "mismatch"} {
		for _, mode := range []string{"continue", "end", "interrupted"} {
			t.Run(outcome+"/"+mode, func(t *testing.T) {
				f := newMixedSourceFixture(t, "cpa", AccountsFirst, 1, 0, 1, 1, 2)
				ready := suspendMixedAccounts(t, f)
				run := f.execute(t, "receipt-before-parent")
				ready.Store(true)
				svc := f.x.svc
				_, reads := f.upstream.snapshot()
				attempt := &run.AccountAttempts[0]
				if mode == "interrupted" {
					// The resumed parent was checkpointed before its fresh
					// observation. Only the independent delivery reached disk.
					run.leaveAccountWait(attempt)
					attempt.AccountPreparation = f.accounts.preparations[attempt.ChildID]
					commitResponse(t, f.x, run)
				}
				d := attempt.Delivery
				d.Digest, d.Email, d.UserID, d.WorkspaceID = advanceKey("synthetic-payload"), attempt.Candidate.Email, "user", "workspace"
				d.Outcome, d.Code = outcome, "account_upload_unknown"
				now := time.Now().UTC()
				switch outcome {
				case "saved":
					d.UploadedAt, d.RemoteID, d.Code = now, "synthetic-remote", "remote_accepted"
				case "rejected":
					d.Code, d.HTTPStatus = "management_forbidden", 403
				case "dispatching":
					d.Code = "upload_intent"
				case "confirmed":
					d.Outcome, d.ConfirmedAt, d.ConfirmedRemoteID = "unknown", now, "synthetic-remote"
				case "mismatch":
					d.Outcome, d.ParentOperationID = "dispatching", "other-parent"
				}
				if err := svc.saveAccountDelivery(t.Context(), d); err != nil {
					t.Fatal(err)
				}
				var got Run
				var err error
				switch mode {
				case "continue":
					got, err = svc.Continue(t.Context(), run.Target, run.OperationID)
				case "end":
					got, err = svc.FinishWaitingAccount(t.Context(), run.Target, run.OperationID)
				case "interrupted":
					got, err = svc.ResumeRun(t.Context(), run)
				}
				if writes, after := f.upstream.snapshot(); len(writes) != 0 || after != reads || f.accounts.preparationCount() != 1 {
					t.Fatal("local receipt recovery repeated a remote action")
				}
				if outcome == "mismatch" {
					if !errors.Is(err, ErrStorage) || !got.FinishedAt.IsZero() {
						t.Fatal("unrelated evidence was consumed", err)
					}
					return
				}
				unknown := outcome == "dispatching" || outcome == "unknown"
				saved := outcome == "saved" || outcome == "confirmed"
				if err != nil || got.FinishedAt.IsZero() || got.Settled() == unknown || got.AccountAttempts[0].Delivery != d ||
					got.Dispatched != 1 || (got.Pending == 1) != unknown || (got.Accepted == 1) != saved {
					t.Fatalf("original delivery evidence lost: code=%s sent=%d accepted=%d pending=%d err=%v", got.Code, got.Dispatched, got.Accepted, got.Pending, err)
				}
				again, err := svc.Act(t.Context(), run.Target, run.Action, run.OperationID, run.PolicyRevision, run.ConfigRevision)
				if err != nil || again.AccountAttempts[0].Delivery != d || again.Accepted != got.Accepted || again.Dispatched != got.Dispatched || again.Pending != got.Pending {
					t.Fatal("receipt-only retry changed the original evidence", err)
				}
			})
		}
	}
}
