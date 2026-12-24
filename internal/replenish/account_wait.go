package replenish

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/privatefile"
)

type accountWaitReference struct {
	Schema      int    `json:"schema"`
	OperationID string `json:"operationId"`
}

func (s *Service) accountWaitDir(target string) string {
	return filepath.Join(s.root, target, "waiting-accounts")
}
func (s *Service) accountWaitPath(target, id string) string {
	return filepath.Join(s.accountWaitDir(target), id+".json")
}

// The small intent index precedes the child-owning parent checkpoint. Ticks
// inspect only unresolved operations, never rescan all historical runs.
func (s *Service) checkpointAccountWait(ctx context.Context, r Run) error {
	path := s.accountWaitPath(r.Target, r.OperationID)
	var ref accountWaitReference
	err := read(path, &ref)
	if err == nil {
		if ref.Schema != 1 || ref.OperationID != r.OperationID {
			return ErrStorage
		}
		if privatefile.SyncDirectory(s.accountWaitDir(r.Target)) != nil {
			return ErrStorage
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return commit(ctx, path, accountWaitReference{1, r.OperationID})
}

func (s *Service) clearAccountWait(target, id string) error {
	err := os.Remove(s.accountWaitPath(target, id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || privatefile.SyncDirectory(s.accountWaitDir(target)) != nil {
		return ErrStorage
	}
	return nil
}

func (s *Service) indexedAccountRuns(ctx context.Context) ([]Run, error) {
	var runs []Run
	for _, target := range []string{"cpa", "sub2api"} {
		entries, err := os.ReadDir(s.accountWaitDir(target))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, ErrStorage
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			id, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok {
				continue
			}
			if !ValidID(id) {
				return nil, ErrStorage
			}
			if registered, err := s.HasAccountWait(target, id); err != nil {
				return nil, err
			} else if !registered {
				continue // A concurrent finisher retired it after ReadDir.
			}
			r, err := s.loadRun(target, id)
			if err != nil {
				return nil, ErrStorage
			}
			if !r.FinishedAt.IsZero() && (r.Code == "waiting_account" || r.Code == "started") {
				return nil, ErrStorage
			}
			runs = append(runs, r)
		}
	}
	return runs, nil
}

// A finished child can be idle in the directory while its parent still
// owns the grant. Only an open, unsent preparation holds this reservation.
// A resumed parent may already have entered "started" before dispatch.
func (s *Service) excludeWaitingAccounts(ctx context.Context, current *Run, excluded map[string]bool) error {
	runs, err := s.indexedAccountRuns(ctx)
	if err != nil {
		return err
	}
	for i := range runs {
		r := &runs[i]
		if !r.FinishedAt.IsZero() || r.Target == current.Target && r.OperationID == current.OperationID {
			continue
		}
		if r.Code == "started" && len(r.AccountAttempts) == 0 {
			continue // index published before the first preparation
		}
		last, err := r.lastAccountCheckpoint()
		if err != nil {
			return err
		}
		if last.Delivery.beforeDispatch() {
			excluded[last.JobID] = true
		}
	}
	return nil
}

// ContinuePendingManual is called by the one console scheduler, including
// when future automatic work is disabled. It never creates a new operation ID.
func (s *Service) ContinuePendingManual(ctx context.Context) error {
	runs, err := s.indexedAccountRuns(ctx)
	if err != nil {
		return err
	}
	for _, r := range runs {
		if !r.FinishedAt.IsZero() {
			if err := s.retireCompletedWait(ctx, &r); err != nil && !errors.Is(err, ErrBusy) {
				return err
			}
			continue
		}
		if r.Action != "execute" || r.HasPendingTransfer() && !r.NeedsTransferRecovery() {
			continue
		}
		if r.Code == "waiting_account" {
			if s.activeAccountSource() == nil {
				// Legacy inventory-only policies cannot resume an account.
				// Keep the historical wait for explicit local resolution.
				continue
			}
		}
		final, err := s.ResumeRun(ctx, r)
		if err == nil && !final.FinishedAt.IsZero() && len(final.AccountAttempts) == 0 {
			// The process stopped after indexing but before the first
			// preparation ever reached the parent journal.
			err = s.retireCompletedWait(ctx, &final)
		}
		if err != nil {
			switch {
			case errors.Is(err, ErrStorage), errors.Is(err, ErrWrite), errors.Is(err, ErrRunIndex), errors.Is(err, ErrPolicyUnreadable),
				errors.Is(err, ErrAutomaticTargetUnreadable), errors.Is(err, ErrPaused), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
				return err
			default:
				// A stale or unavailable child remains inspectable under its
				// original ID. It cannot block an unrelated account or target.
			}
		}
	}
	return nil
}

// A crash can leave an index after the final journal rename. Only the
// scheduler may retire it. A policy read or save never repairs local state.
func (s *Service) retireCompletedWait(ctx context.Context, prior *Run) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	endTask, err := maintenance.AcquireTask(s.dataRoot)
	if err != nil {
		return ErrPaused
	}
	defer endTask()
	end, err := s.lock(prior.Target, "run")
	if err != nil {
		return err
	}
	defer end()
	r, err := s.loadRun(prior.Target, prior.OperationID)
	if err != nil || r.FinishedAt.IsZero() || !r.FinishedAt.Equal(prior.FinishedAt) || r.Code != prior.Code ||
		r.Action != prior.Action || !r.At.Equal(prior.At) || r.PolicyRevision != prior.PolicyRevision || r.ConfigRevision != prior.ConfigRevision {
		return ErrStorage
	}
	if registered, err := s.HasAccountWait(r.Target, r.OperationID); err != nil || !registered {
		return err
	}
	if privatefile.SyncDirectory(s.runDir(r.Target)) != nil {
		return ErrStorage
	}
	return s.clearAccountWait(r.Target, r.OperationID)
}

// Only one unsent preparation can own a suspended round. Both continuation
// and explicit resolution must establish that owner before touching a child.
func (r *Run) waitingAttempt() (*AccountAttempt, error) {
	if r.Code != "waiting_account" || !r.FinishedAt.IsZero() {
		return nil, ErrRevision
	}
	last, err := r.lastAccountCheckpoint()
	if err != nil {
		return nil, err
	}
	if last.Delivery.Outcome != "" || last.TransferPending {
		return nil, ErrStorage
	}
	return last, nil
}

// Serial admission stops at the first uncertain preparation or delivery.
// A later readback can confirm an earlier upload, but cannot retrospectively
// authorize an additional preparation after the round stopped.
func (r *Run) lastAccountCheckpoint() (*AccountAttempt, error) {
	switch r.Action {
	case "execute", "automatic":
	case "auto-maintain":
		if r.CleanupStage == nil || r.ReplenishStage == nil {
			return nil, ErrStorage
		}
	default:
		return nil, ErrStorage
	}
	if err := r.validateAccountReceipts(); err != nil {
		return nil, err
	}
	last := len(r.AccountAttempts) - 1
	if last < 0 {
		return nil, ErrStorage
	}
	for n := range r.AccountAttempts[:last] {
		a := &r.AccountAttempts[n]
		if !a.terminalReceipt() || a.NeedsReview || a.TransferPending || a.Delivery.beforeDispatch() ||
			a.Delivery.Outcome == "dispatching" || a.Delivery.Outcome == "unknown" {
			return nil, ErrStorage
		}
	}
	return &r.AccountAttempts[last], nil
}

// Both callers first restore this exact child's independent delivery.
// Only continuation needs a complete budget for additional dispatches.
func (r *Run) leaveAccountWait(a *AccountAttempt) {
	r.Code = "started"
	if r.Action == "auto-maintain" {
		// Older pre-admission checkpoints still had the stage-local
		// counters at the top level and an unfinished "started" stage.
		if r.ReplenishStage.Code == "waiting_account" {
			r.Pending = r.ReplenishStage.Pending
		}
		r.ReplenishStage.Code = "started"
	}
	if a.Delivery.Outcome == "" || a.Delivery.Outcome == "not_sent" {
		return
	}
	r.Dispatched++
	r.Planned = max(r.Planned, r.Dispatched)
	switch accountDeliveryOutcome(a.Delivery) {
	case "saved":
		r.Accepted++
	case "unknown":
		r.Pending++
	}
}

func (s *Service) FinishWaitingAccount(ctx context.Context, target, id string) (Run, error) {
	if !validTarget(target) || !ValidID(id) {
		return Run{}, ErrPolicy
	}
	maintenanceEnd, err := maintenance.AcquireTask(s.dataRoot)
	if err != nil {
		return Run{}, ErrPaused
	}
	defer maintenanceEnd()
	end, err := s.lock(target, "run")
	if err != nil {
		return Run{}, err
	}
	defer end()
	return s.FinishWaitingAccountHeld(ctx, target, id)
}

// The caller holds the target run lease or TryHoldControlResolution. This is
// explicit local acknowledgement, never cancellation or new job admission.
func (s *Service) FinishWaitingAccountHeld(ctx context.Context, target, id string) (Run, error) {
	if !validTarget(target) || !ValidID(id) {
		return Run{}, ErrPolicy
	}
	end, err := s.lock(target, "operation/"+id)
	if err != nil {
		return Run{}, err
	}
	defer end()
	r, err := s.loadRun(target, id)
	if err != nil {
		return r, err
	}
	if indexed, err := s.HasAccountWait(target, id); err != nil || !indexed {
		return r, ErrStorage
	}
	interval, err := s.resumeInterval(&r)
	if err != nil {
		return r, err
	}
	if r.Code == "started" && r.HasPendingTransfer() {
		return s.finishTransferWait(ctx, r, interval)
	}
	a, err := r.waitingAttempt()
	if err != nil {
		return r, err
	}
	c := s.deps.Connection(target)
	p, err := s.policy(target)
	if err != nil {
		return r, err
	}
	state, err := s.waitExitEvidence(ctx, &r, accountRequest(&r, p, c))
	if err != nil {
		return r, err
	}
	if err := s.restorePreparationDelivery(ctx, &r, a); err != nil {
		return r, err
	}
	r.leaveAccountWait(a)
	a.AccountPreparation = state
	result := "account_wait_ended"
	if state.NeedsReview || !state.terminalReceipt() || accountDeliveryOutcome(a.Delivery) == "unknown" {
		result = "account_wait_ended_review"
	}
	if a.Delivery.Outcome == "" {
		a.Delivery.Outcome, a.Delivery.Code = "not_sent", result
	}
	r.recordRecoveryResult(result)
	finish, endFinish := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer endFinish()
	return s.finishRun(finish, r, interval)
}

// A manual or automatic release must cover the whole round. Only the
// last unsent preparation can acquire a different operation time or grant
// while the parent waits. Earlier receipts are never rewritten here.
func (s *Service) waitExitEvidence(ctx context.Context, r *Run, request AccountSourceRequest) (AccountPreparation, error) {
	var last AccountPreparation
	for i := range r.AccountAttempts {
		prior := r.AccountAttempts[i].AccountPreparation
		state, err := s.accountExitEvidence(ctx, request, prior)
		if err != nil {
			return AccountPreparation{}, err
		}
		if r.Code != "waiting_account" || i != len(r.AccountAttempts)-1 {
			if !state.OperationAt.Equal(prior.OperationAt) || state.AuthorizationID != prior.AuthorizationID {
				return AccountPreparation{}, ErrStorage
			}
		}
		last = state
	}
	return last, nil
}

// A missing or uncertain secondary receipt needs independent no-live
// evidence. That evidence cannot turn the outcome into a success.
func (s *Service) accountExitEvidence(ctx context.Context, request AccountSourceRequest, prior AccountPreparation) (AccountPreparation, error) {
	hooks := s.deps.AccountSource
	if hooks == nil || hooks.Inspect == nil {
		return AccountPreparation{}, ErrBusy
	}
	state, err := hooks.Inspect(ctx, request, prior)
	if err != nil {
		if hooks.Inactive == nil {
			return AccountPreparation{}, err
		}
		state = prior
	} else {
		if !prior.sameChild(state) {
			return AccountPreparation{}, ErrStorage
		}
		switch state.Status {
		case "queued", "running", "waiting_input", "finalizing":
			return AccountPreparation{}, ErrBusy
		}
	}
	if err != nil || !state.ExecutionDone || !state.PersistenceConfirmed {
		if hooks.Inactive == nil {
			return AccountPreparation{}, ErrBusy
		}
		inactive, err := hooks.Inactive(ctx, request, state)
		if err != nil {
			return AccountPreparation{}, err
		}
		if !inactive {
			return AccountPreparation{}, ErrBusy
		}
		// No-live proof permits explicit acknowledgement only. Keep the
		// absent child receipt unknown, never invent a successful outcome.
		state.NeedsReview = true
	}
	return state, ctx.Err()
}
