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
	if expectedAction != "execute" || run.Action != expectedAction || run.PolicyRevision != policyRevision || run.ConfigRevision != configRevision {
		return run, replenish.ErrRevision
	}
	if (run.Code == "account_wait_ended" || run.Code == "account_wait_ended_review") && !run.FinishedAt.IsZero() {
		return run, nil
	}
	if !independentAccountWait(&run) {
		return run, replenish.ErrRevision
	}
	run, err = s.replenish.FinishWaitingAccountHeld(ctx, target, operationID)
	if errors.Is(err, accountlock.ErrBusy) {
		err = replenish.ErrBusy
	}
	return run, err
}
