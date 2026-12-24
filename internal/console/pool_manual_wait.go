package console

import (
	"context"
	"errors"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/replenish"
)

func independentAccountWait(run *replenish.Run) bool {
	return run.Code == "waiting_account" && run.WaitingChildID() != "" ||
		run.Code == "interrupted_check_receipts" && run.CanEndTransferWait()
}

// Legacy standalone automatic waits predate the unified owner. A scheduled
// flag alone cannot establish ownership: a v3 maintenance run can also be
// unscheduled. This predicate is shared by the read-only history hint and
// the locked write path. Both still require proof of worker exit on POST.
func (s *Server) legacyPoolWait(ctx context.Context, run *replenish.Run) bool {
	if (run.Action != "automatic" && run.Action != "auto-maintain") || !independentAccountWait(run) {
		return false
	}
	cfg, err := s.pipelineConfiguration(ctx)
	if err != nil || (cfg.Version != 1 && cfg.Version != 2) || s.poolPipeline == nil {
		return false
	}
	if indexed, err := s.replenish.HasAccountWait(run.Target, run.OperationID); err != nil || !indexed {
		return false
	}
	if run.Scheduled || run.IsScheduledMaintenance() {
		scheduled, err := s.replenish.ScheduleState(ctx, run.Target)
		// The oldest scheduled journals predate both the explicit marker
		// and reference. An existing reference remains authoritative.
		if err == nil && !run.Scheduled && scheduled.OperationID == "" {
			return true
		}
		if err != nil || scheduled.OperationID != run.OperationID || scheduled.Action != run.Action ||
			scheduled.PolicyRevision != run.PolicyRevision || scheduled.ConfigRevision != run.ConfigRevision {
			return false
		}
	}
	return true
}

// This explicit local operation cannot cancel a login, release an unknown
// grant or replay an upload. Unified automatic waits always use Resolve.
func (s *Server) finishIndependentPoolWait(ctx context.Context, target, operationID string, policyRevision int64, configRevision, expectedAction string) (replenish.Run, error) {
	if s.replenish == nil || !replenish.ValidID(operationID) || configRevision == "" {
		return replenish.Run{}, replenish.ErrPolicy
	}
	task, err := maintenance.AcquireTask(s.cfg.OutputRoot)
	if err != nil {
		return replenish.Run{}, replenish.ErrPaused
	}
	defer task()
	identity, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
	if err != nil {
		return replenish.Run{}, replenish.ErrStorage
	}
	policy, err := accountlock.Acquire("https://pool-monitor-interlock.invalid", identity)
	if err != nil {
		return replenish.Run{}, replenish.ErrBusy
	}
	defer policy()
	control, err := s.replenish.TryHoldControlResolution(ctx)
	if err != nil {
		return replenish.Run{}, err
	}
	defer control()
	run, err := s.replenish.RunReceipt(ctx, target, operationID)
	if err != nil {
		return run, err
	}
	if expectedAction == "" {
		expectedAction = "execute" // existing manual clients
	}
	if run.Action != expectedAction || run.PolicyRevision != policyRevision || run.ConfigRevision != configRevision {
		return run, replenish.ErrRevision
	}
	if (run.Code == "account_wait_ended" || run.Code == "account_wait_ended_review") && !run.FinishedAt.IsZero() {
		return run, nil
	}
	if !independentAccountWait(&run) {
		return run, replenish.ErrRevision
	}
	if run.Action != "execute" {
		if !s.legacyPoolWait(ctx, &run) {
			return run, replenish.ErrRevision
		}
		if err := s.poolPipeline.checkIdle(ctx, false); err != nil {
			return run, replenish.ErrBusy
		}
	}
	run, err = s.replenish.FinishWaitingAccountHeld(ctx, target, operationID)
	if errors.Is(err, accountlock.ErrBusy) {
		err = replenish.ErrBusy
	}
	return run, err
}
