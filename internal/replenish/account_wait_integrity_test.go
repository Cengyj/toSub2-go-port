package replenish

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
)

func TestAccountWaitTerminalStatus(t *testing.T) {
	p := AccountPreparation{Settled: true, ExecutionDone: true, PersistenceConfirmed: true}
	for _, status := range []string{"", "completed", "succeeded", "failed", "canceled", "skipped", "interrupted", "superseded", "not_admitted"} {
		p.Status = status
		if !p.terminalReceipt() {
			t.Errorf("rejected terminal or compatible status %q", status)
		}
	}
	for _, status := range []string{"preparing", "admission_unknown", "queued", "running", "waiting_input", "finalizing", "attention", "unknown"} {
		p.Status = status
		if p.terminalReceipt() {
			t.Errorf("accepted contradictory status %q", status)
		}
	}
}

func secondAccountWait(t *testing.T) (*mixedSourceFixture, Run) {
	t.Helper()
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 2, 0, 2, 2, 3)
	svc := f.x.svc
	hooks := svc.deps.AccountSource
	f.accounts.failed[f.accounts.candidates[0].SourceID] = true
	prepare := hooks.Prepare
	hooks.Prepare = func(ctx context.Context, req AccountSourceRequest, c AccountCandidate, id string) (AccountPreparation, error) {
		p, err := prepare(ctx, req, c, id)
		if p.AuthorizationSaved {
			p.Status, p.Settled, p.ExecutionDone, p.AuthorizationSaved = "waiting_input", false, false, false
		}
		return p, err
	}
	base := f.execute(t, "wait-predecessor")
	if len(base.AccountAttempts) != 2 || base.WaitingChildID() != base.AccountAttempts[1].ChildID {
		t.Fatal("expected a failed login followed by a single pending child", base.Code)
	}
	return f, base
}

func TestAccountWaitRejectsInconsistentPredecessor(t *testing.T) {
	f, base := secondAccountWait(t)
	svc := f.x.svc
	hooks := svc.deps.AccountSource
	for _, scenario := range []string{"worker live", "waiting not last", "contradictory status", "needs review", "unconfirmed", "reservation", "two waits"} {
		t.Run(scenario, func(t *testing.T) {
			r := base
			r.AccountAttempts = slices.Clone(base.AccountAttempts)
			prior := &r.AccountAttempts[0]
			switch scenario {
			case "worker live":
				prior.Status, prior.ExecutionDone, prior.Settled = "finalizing", false, false
			case "waiting not last":
				r.AccountAttempts[0], r.AccountAttempts[1] = r.AccountAttempts[1], r.AccountAttempts[0]
			case "contradictory status":
				prior.Status = "finalizing"
			case "needs review":
				prior.NeedsReview = true
			case "unconfirmed":
				prior.PersistenceConfirmed = false
			case "reservation":
				prior.Delivery.Code = "not_attempted"
			case "two waits":
				prior.Delivery.Outcome, prior.Delivery.Code = "", ""
			}
			commitResponse(t, f.x, r)
			hooks.Inspect = func(context.Context, AccountSourceRequest, AccountPreparation) (AccountPreparation, error) {
				t.Fatal("inconsistent parent reached child inspection")
				return AccountPreparation{}, ErrStorage
			}
			_, reads := f.upstream.snapshot()
			if r.WaitingChildID() != "" {
				t.Error("inconsistent parent advertised a resolvable child")
			}
			if _, err := svc.ResumeRun(t.Context(), r); !errors.Is(err, ErrStorage) {
				t.Error("resumed an inconsistent parent", err)
			}
			if _, err := svc.FinishWaitingAccount(t.Context(), r.Target, r.OperationID); !errors.Is(err, ErrStorage) {
				t.Error("ended an inconsistent wait", err)
			}
			if indexed, err := svc.HasAccountWait(r.Target, r.OperationID); err != nil || !indexed {
				t.Error("lost original wait", err)
			}
			if writes, after := f.upstream.snapshot(); len(writes) != 0 || after != reads || f.accounts.preparationCount() != 2 {
				t.Fatal("invalid wait caused new account or remote work")
			}
		})
	}
}

func TestAccountWaitEndRechecksAllWorkers(t *testing.T) {
	f, run := secondAccountWait(t)
	svc := f.x.svc
	hooks := svc.deps.AccountSource
	_, reads := f.upstream.snapshot()
	for _, scenario := range []string{"finalizing", "other operation", "other authorization", "exited"} {
		hooks.Inspect = func(_ context.Context, _ AccountSourceRequest, p AccountPreparation) (AccountPreparation, error) {
			state := f.accounts.preparations[p.ChildID]
			if p.ChildID == run.AccountAttempts[0].ChildID {
				switch scenario {
				case "finalizing":
					state.Status, state.ExecutionDone = "finalizing", false
				case "other operation":
					state.OperationAt = state.OperationAt.Add(1)
				case "other authorization":
					state.AuthorizationID = "another"
				}
			}
			return state, nil
		}
		ended, err := svc.FinishWaitingAccount(t.Context(), run.Target, run.OperationID)
		indexed, indexErr := svc.HasAccountWait(run.Target, run.OperationID)
		wantEnd := scenario == "exited"
		if indexErr != nil || indexed == wantEnd || (err == nil) != wantEnd || ended.FinishedAt.IsZero() == wantEnd {
			t.Fatal("incorrect worker exit decision", scenario, err, indexErr)
		}
	}
	if writes, after := f.upstream.snapshot(); len(writes) != 0 || reads != after || f.accounts.preparationCount() != 2 {
		t.Fatal("local release caused new remote or account work")
	}
}

func TestAccountWaitCancellationAfterPreparation(t *testing.T) {
	for _, scenario := range []string{"not_admitted", "failed", "granted", "unknown", "wrong child", "unconfirmed", "review", "finalizing"} {
		t.Run(scenario, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 2, 0, 1, 2, 3)
			svc := f.x.svc
			hooks := svc.deps.AccountSource
			f.accounts.failed[f.accounts.candidates[0].SourceID] = scenario != "granted"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			prepare := hooks.Prepare
			var child string
			hooks.Prepare = func(ctx context.Context, req AccountSourceRequest, c AccountCandidate, id string) (AccountPreparation, error) {
				child = id
				p, err := prepare(ctx, req, c, id)
				cancel()
				switch scenario {
				case "not_admitted", "finalizing":
					p.Status = scenario
				case "unknown":
					return p, ErrStorage
				case "wrong child":
					p.ChildID = newID()
				case "unconfirmed":
					p.PersistenceConfirmed = false
				case "review":
					p.NeedsReview = true
				}
				return p, err
			}
			hooks.Acquire = func(context.Context, AccountSourceRequest, AccountPreparation) (*AccountGrantLease, error) {
				t.Fatal("opened an account grant after cancellation")
				return nil, ErrBusy
			}
			r, err := svc.Act(ctx, f.target, "execute", "cancel-after-prepare", f.policy.Revision, f.x.c.Revision)
			if err != nil {
				t.Fatal("cancellation lost the child receipt", err, r.Code)
			}
			saved, err := svc.loadRun(f.target, r.OperationID)
			if err != nil || len(saved.AccountAttempts) != 1 || saved.AccountAttempts[0].ChildID != child || saved.Code != r.Code {
				t.Fatal("missing or changed child", err, saved.Code, r.Code)
			}
			if writes, _ := f.upstream.snapshot(); len(writes) != 0 || f.accounts.preparationCount() != 1 || saved.Dispatched != 0 {
				t.Fatal("canceled preparation caused more work")
			}
			indexed, err := svc.HasAccountWait(f.target, r.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			d := saved.AccountAttempts[0].Delivery
			switch scenario {
			case "not_admitted", "failed", "granted":
				if indexed || !saved.Settled() || saved.Code != "paused" || d.Outcome != "not_sent" ||
					scenario != "granted" && d.Code != "account_login_failed" {
					t.Fatal("confirmed outcome left an open wait or lost the login result", saved.Code, d.Code, indexed)
				}
			default:
				if !indexed || saved.Settled() || saved.WaitingChildID() != child || d.Outcome != "" {
					t.Fatal("uncertain child was released on cancellation", saved.Code, indexed)
				}
			}
		})
	}
}

func TestAccountWaitFailedLoginStorageErrorStaysOpen(t *testing.T) {
	for _, scenario := range []string{"checkpoint", "canceled finalization"} {
		t.Run(scenario, func(t *testing.T) {
			f := newMixedSourceFixture(t, "cpa", AccountsFirst, 1, 0, 1, 1, 2)
			f.accounts.failed[f.accounts.candidates[0].SourceID] = true
			svc := f.x.svc
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			const id = "login-write-error"
			path := svc.runPath(f.target, id)
			hooks := svc.deps.AccountSource
			prepare := hooks.Prepare
			hooks.Prepare = func(ctx context.Context, req AccountSourceRequest, c AccountCandidate, child string) (AccountPreparation, error) {
				p, err := prepare(ctx, req, c, child)
				// Keep the intent intact but prevent its atomic replacement.
				if err := os.Rename(path, path+".before"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if scenario == "canceled finalization" {
					cancel()
				}
				return p, err
			}
			r, err := svc.Act(ctx, f.target, "execute", id, f.policy.Revision, f.x.c.Revision)
			if !errors.Is(err, ErrStorage) || !r.FinishedAt.IsZero() || r.Settled() || len(r.AccountAttempts) != 1 {
				t.Fatal("failed publication looked settled", err, r.Code)
			}
			if indexed, err := svc.HasAccountWait(f.target, id); err != nil || !indexed {
				t.Fatal("failed publication retired the wait", err)
			}
			var prior Run
			if err := read(path+".before", &prior); err != nil || prior.WaitingChildID() == "" || prior.WaitingChildID() != r.AccountAttempts[0].ChildID {
				t.Fatal("lost original intent", err)
			}
		})
	}
}
