package replenish

import (
	"context"
	"time"
)

func (s *Service) suspendAccountRun(ctx context.Context, r Run) (Run, error) {
	r.FinishedAt, r.NextInspectionAt = time.Time{}, time.Time{}
	r.checkpointRound()
	if err := s.checkpointAccountWait(ctx, r); err != nil {
		return r, err
	}
	data, err := encodeAndCommit(ctx, s.runPath(r.Target, r.OperationID), r)
	if err != nil {
		return r, err
	}
	if err := commitEncoded(ctx, s.path(r.Target, "last"), data); err != nil {
		return r, ErrRunIndex
	}
	return r, nil
}

// The parent intent may be the last durable write before a crash. Only the
// original child's own receipt can prove admission and completed execution.
// On a failed confirmation retain the last *observed* evidence, never a
// possibly successful result returned together with an error.
func (hooks *AccountSourceHooks) resume(ctx context.Context, request AccountSourceRequest, prior AccountPreparation) (AccountPreparation, error) {
	state, err := hooks.Inspect(ctx, request, prior)
	if err != nil {
		return prior, err
	}
	if !prior.sameChild(state) {
		return prior, ErrStorage
	}
	if !state.ExecutionDone || state.PersistenceConfirmed || hooks.Confirm == nil {
		return state, nil
	}
	confirmed, err := hooks.Confirm(ctx, request, state)
	if err != nil {
		return state, err
	}
	if !prior.sameChild(confirmed) {
		return state, ErrStorage
	}
	return confirmed, nil
}

// Continue resumes only a checkpointed, unsent account preparation. Ordinary
// Act retries always retain their receipt-only contract. Every continuation
// obtains fresh leases, confirms the original policy and connection, and reads
// the current pool after the login child has actually settled.
func (s *Service) Continue(parent context.Context, target, id string) (Run, error) {
	if !validTarget(target) || !ValidID(id) {
		return Run{}, ErrPolicy
	}
	r, err := s.loadRun(target, id)
	if err != nil {
		return r, err
	}
	if r.Code != "waiting_account" || !r.FinishedAt.IsZero() {
		return r, ErrRevision
	}
	return s.ResumeRun(parent, r)
}

// processRun already owns the target lease and has checked the original
// operation and both revisions. A different waiting child needs its own read.
func (s *Service) continueAccount(ctx context.Context, r, prior Run, interval int) (Run, error) {
	target, id, action := r.Target, r.OperationID, r.Action
	attempt, err := r.waitingAttempt()
	if err != nil {
		return r, err
	}
	original, err := prior.waitingAttempt()
	if err != nil || !original.sameChild(attempt.AccountPreparation) {
		return r, ErrRevision
	}
	if indexed, err := s.HasAccountWait(target, id); err != nil || !indexed {
		return r, ErrStorage
	}
	hooks := s.activeAccountSource()
	if hooks == nil || hooks.Inspect == nil {
		return r, ErrPaused
	}
	operationEnd, err := s.lock(target, "operation/"+id)
	if err != nil {
		return r, err
	}
	defer operationEnd()
	if automaticAction(r.Action) {
		end, err := s.lock(target, "automatic-run")
		if err != nil {
			return r, err
		}
		defer end()
		var stopReads func()
		ctx, _, stopReads, err = s.beginAutomaticRound(ctx, target)
		if err != nil {
			return r, err
		}
		defer stopReads()
	}
	p, err := s.policy(target)
	if err != nil {
		return r, err
	}
	c := s.deps.Connection(target)
	if !c.Configured || c.Adapter == nil {
		return r, ErrConnection
	}
	if c.Revision != r.ConfigRevision || p.Revision != r.PolicyRevision || c.BaseURL != attempt.Delivery.Instance {
		return r, ErrRevision
	}
	if err := s.current(ctx, &r, c); err != nil {
		return r, err
	}
	prepared, err := hooks.resume(ctx, accountRequest(&r, p, c), attempt.AccountPreparation)
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	if err != nil || prepared.Settled && !prepared.terminalReceipt() {
		prepared.Code, prepared.NeedsReview = "account_prepare_unconfirmed", true
	}
	if !prepared.terminalReceipt() || prepared.NeedsReview {
		if prepared != attempt.AccountPreparation {
			attempt.AccountPreparation = prepared
			if _, writeErr := s.suspendAccountRun(ctx, r); writeErr != nil {
				return r, writeErr
			}
		}
		return r, err
	}
	if err := s.restorePreparationDelivery(ctx, &r, attempt); err != nil {
		return r, err
	}
	var resumed *resumedRound
	if attempt.Delivery.Outcome == "" {
		resumed, err = r.resumeBudget(p.RoundLimit)
		if err != nil {
			return r, err
		}
	}
	r.leaveAccountWait(attempt)
	attempt.AccountPreparation = prepared
	if attempt.Delivery.Outcome != "" {
		result := "account_recovery_complete"
		if accountDeliveryOutcome(attempt.Delivery) == "unknown" {
			result = "account_upload_unknown"
		}
		r.recordRecoveryResult(result)
	} else {
		r.restoreRound()
		// Persist the transition before new observations or candidate work.
		// A crash afterwards is receipt-only and cannot repeat a delivery.
		if err := commit(ctx, s.runPath(target, id), r); err != nil {
			return r, err
		}
		r.Code = s.replenishRound(ctx, &r, p, c, resumed)
		if action == "auto-maintain" {
			r.Code = s.finishReplenishStage(&r, r.Code)
		} else {
			r.Remaining = max(0, r.Planned-r.Dispatched-r.CleanupDispatched)
		}
	}
	finish, end := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer end()
	return s.finishRun(finish, r, interval)
}
