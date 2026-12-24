package console

import (
	"context"
	"errors"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/replenish"
)

func (s *Server) initializePoolPipeline() {
	if s.replenish == nil || s.jobs == nil {
		s.poolPipelineInitErr = errPoolPipelineStorage
		return
	}
	pipeline, err := newPoolPipeline(s.cfg.OutputRoot, poolPipelineDependencies{
		MaintenanceEnabled: func() bool { return s.maintenance.Status().Enabled },
		Configuration:      s.pipelineConfiguration, Guard: s.guardPoolPipeline,
		PlanRepairs: s.planPoolRepairs, DispatchRepair: s.dispatchPoolRepair,
		ChildState: s.jobs.AutomaticChild, Schedule: s.poolPipelineSchedule,
		ChildInactive:    s.jobs.AutomaticChildInactive,
		ConfirmChild:     s.jobs.ConfirmAutomaticChild,
		StartMaintenance: s.startPoolPipelineMaintenance, ResumeMaintenance: s.resumePoolPipelineMaintenance,
		ResolveMaintenance:    s.holdPoolPipelineResolution,
		ObserveRepairOnly:     s.observePoolRepairOnly,
		ContinuePendingManual: s.replenish.ContinuePendingManual,
		LegacyTick:            s.legacyPoolPipelineTick,
		LegacyScheduleDelay:   s.poolLegacyScheduleDelay,
		ResetLegacySchedule:   s.resetPoolLegacySchedule,
	})
	s.poolPipeline, s.poolPipelineInitErr = pipeline, err
	if err == nil {
		s.jobs.SetAutomaticChildGuard(s.guardPoolPipelineChild)
	}
}

func (s *Server) holdPoolPipelineResolution(ctx context.Context, cfg poolPipelineConfiguration, prior poolPipelineMaintenance) (poolPipelineMaintenance, func(), error) {
	release, err := s.replenish.TryHoldControlResolution(ctx)
	if err != nil {
		return prior, nil, err
	}
	state, err := s.resolveMaintenanceHeld(ctx, cfg, prior)
	if err != nil {
		release()
		return prior, nil, err
	}
	return state, release, nil
}

// The caller owns both targets until the parent archive is published. Only
// a verified, still-open account wait may change the underlying run here.
func (s *Server) resolveMaintenanceHeld(ctx context.Context, cfg poolPipelineConfiguration, prior poolPipelineMaintenance) (poolPipelineMaintenance, error) {
	if prior.OperationID == "" {
		return prior, nil
	}
	var run replenish.Run
	var state poolPipelineMaintenance
	var err error
	refused := prior.Code == "not_started" && prior.validReceipt()
	if !refused {
		run, err = s.readOwnedMaintenance(ctx, cfg, prior)
		if err != nil {
			return prior, err
		}
		state = poolMaintenanceProjection(run)
		if run.OperationID != "" && !prior.canEndWait(state) {
			return prior, errPoolPipelineStorage
		}
	}
	endingAccount := run.FinishedAt.IsZero() && (run.Code == "waiting_account" || run.HasPendingTransfer())
	if run.FinishedAt.IsZero() && !endingAccount {
		// An index can precede the first preparation or outlive it. Only
		// recovery under the original operation may retire that index.
		indexed, err := s.replenish.HasAccountWait(cfg.Target, prior.OperationID)
		if err != nil {
			return prior, err
		}
		if indexed {
			return prior, errPoolPipelineBusy
		}
	}
	switch {
	case refused:
		return prior, nil
	case run.OperationID == "":
		// Drained admissions prove absence of a live sender, never a
		// successful delivery or permission to start a new one.
		if s.replenish.Activity() != 0 || !s.jobs.ActivitySnapshot().Drained {
			return prior, errPoolPipelineBusy
		}
		prior.Settled, prior.NeedsReview, prior.Waiting = false, true, false
		prior.Code = "operation_unconfirmed"
		return prior, nil
	case run.NeedsTransferRecovery():
		// Only the scheduler can reconcile a dispatch intent. Explicit
		// release must not make a remote request.
		return prior, errPoolPipelineBusy
	case endingAccount:
		// This verifies all preparations under the operation lease.
		run, err = s.replenish.FinishWaitingAccountHeld(ctx, cfg.Target, prior.OperationID)
		if err != nil {
			return prior, err
		}
		state = poolMaintenanceProjection(run)
	default:
		for _, attempt := range run.AccountAttempts {
			ref := jobs.AutomationRef{CycleID: run.OperationID, ChildID: attempt.ChildID, Purpose: jobs.AutomaticPurposeReplenishAccount, Target: run.Target, PolicyRevision: run.PolicyRevision, ConfigRevision: run.ConfigRevision}
			state, err := s.jobs.AutomaticChild(ctx, ref)
			if err == nil && (state.Ref != ref || state.JobID != attempt.JobID) {
				return prior, errPoolPipelineStorage
			}
			if err != nil || !state.ExecutionDone {
				if inactive, checkErr := s.jobs.AutomaticChildInactive(ctx, ref); checkErr != nil || !inactive {
					return prior, errPoolPipelineBusy
				}
			}
		}
	}
	state.NeedsReview = !state.Settled
	return state, nil
}

func poolMaintenanceProjection(run replenish.Run) poolPipelineMaintenance {
	if run.OperationID == "" {
		return poolPipelineMaintenance{}
	}
	settled := run.Settled()
	waiting := run.Code == "waiting_account" && run.FinishedAt.IsZero()
	review := run.HasPendingTransfer() || !run.FinishedAt.IsZero() && !settled
	if waiting {
		for _, attempt := range run.AccountAttempts {
			if attempt.NeedsReview || attempt.Code == "account_prepare_unconfirmed" || attempt.Code == "account_preparation_mismatch" {
				review = true
				break
			}
		}
	}
	if run.Action == "observe" && run.Code == "interrupted_check_receipts" {
		// An interrupted read has no mutation to reconcile. Never initiate
		// another inspection under that ID or claim a completed observation.
		review = true
	}
	return poolPipelineMaintenance{OperationID: run.OperationID, Code: run.Code, FinishedAt: run.FinishedAt, NextAt: run.NextInspectionAt,
		Found: true, Waiting: waiting, Settled: settled, NeedsReview: review,
		PolicyRevision: run.PolicyRevision, ConfigRevision: run.ConfigRevision}
}

func (s *Server) poolPipelineSchedule(ctx context.Context, target string) (poolPipelineMaintenance, error) {
	run, err := s.replenish.ScheduleState(ctx, target)
	return poolMaintenanceProjection(run), err
}

func (cfg poolPipelineConfiguration) maintenanceAction() string {
	if cfg.Policy.Enabled || cfg.Policy.CleanupEnabled {
		return "auto-maintain"
	}
	return "observe"
}

// The schedule bridge may own a legacy operation under an older revision.
// It never lets a new policy take over a different operation, manual action,
// or connection just because an ID appeared in history.
func (s *Server) readOwnedMaintenance(ctx context.Context, cfg poolPipelineConfiguration, prior poolPipelineMaintenance) (replenish.Run, error) {
	run, err := s.replenish.RunReceipt(ctx, cfg.Target, prior.OperationID)
	if err != nil || run.OperationID == "" {
		return run, err
	}
	if !ownsMaintenanceRun(cfg, prior, &run) {
		return replenish.Run{}, errPoolPipelineStorage
	}
	if !run.IsScheduledMaintenance() {
		return run, nil
	}
	next, err := s.replenish.ConfirmSchedule(ctx, &run)
	if err != nil {
		return replenish.Run{}, errors.Join(errPoolPipelineStorage, err)
	}
	if run.NextInspectionAt.IsZero() && !prior.NextAt.IsZero() {
		run.NextInspectionAt = next
	}
	return run, nil
}

func (s *Server) resumePoolPipelineMaintenance(ctx context.Context, cfg poolPipelineConfiguration, prior poolPipelineMaintenance) (poolPipelineMaintenance, error) {
	run, err := s.readOwnedMaintenance(ctx, cfg, prior)
	state := poolMaintenanceProjection(run)
	if err != nil || !state.Found || prior.Settled || !prior.FinishedAt.IsZero() || !run.FinishedAt.IsZero() || run.Action == "observe" ||
		run.HasPendingTransfer() && !run.NeedsTransferRecovery() {
		return state, err
	}
	// Only the original unsent account checkpoint can continue. Other
	// interrupted operations are limited to their own receipt recovery.
	run, err = s.replenish.ResumeRun(ctx, run)
	return poolMaintenanceProjection(run), err
}

func (s *Server) startPoolPipelineMaintenance(ctx context.Context, cfg poolPipelineConfiguration, id string) (poolPipelineMaintenance, error) {
	run, err := s.replenish.Act(ctx, cfg.Target, cfg.maintenanceAction(), id, cfg.Policy.Revision, cfg.ConfigRevision)
	if run.OperationID == "" && (errors.Is(err, replenish.ErrBusy) || errors.Is(err, replenish.ErrPaused) || errors.Is(err, replenish.ErrConnection) || errors.Is(err, replenish.ErrRevision) || errors.Is(err, replenish.ErrPolicy)) {
		err = errors.Join(errPoolPipelineNotStarted, err)
	}
	return poolMaintenanceProjection(run), err
}

// Worker admission verifies the parent's committed phase as well as the
// current durable policy. It deliberately takes no leader lease: the parent
// may be inside QueueAutomaticChild while a worker is selected immediately.
func (s *Server) guardPoolPipelineChild(ctx context.Context, ref jobs.AutomationRef) (func(), error) {
	if s.poolPipeline == nil {
		return nil, errPoolPipelineStorage
	}
	if ref.ChildID == "" {
		return nil, jobs.ErrAutomaticChildChanged
	}
	if ref.Purpose == jobs.AutomaticPurposeReplenishAccount {
		run, err := s.replenish.RunReceipt(ctx, ref.Target, ref.CycleID)
		if err != nil {
			return nil, err
		}
		if run.Action == "execute" {
			return s.guardManualPoolAccount(ctx, ref)
		}
	}
	cfg, err := s.pipelineConfiguration(ctx)
	if err != nil {
		return nil, err
	}
	release, err := s.guardPoolPipeline(ctx, cfg)
	if err != nil {
		return nil, poolChildAdmissionError(err)
	}
	reject := func() (func(), error) {
		release()
		return nil, jobs.ErrAutomaticChildChanged
	}
	document, err := s.poolPipeline.readDocument(ctx)
	if err != nil || document.Current == nil || !samePipelineConfiguration(document.Current.Configuration, cfg) || ref.Target != cfg.Target || ref.ConfigRevision != cfg.ConfigRevision {
		return reject()
	}
	cycle := document.Current
	switch ref.Purpose {
	case jobs.AutomaticPurposeRepair401:
		if cycle.Phase != "repair_wait" || !cfg.AutoReloginEnabled {
			return reject()
		}
		for _, child := range cycle.Children {
			if child.Ref == ref && (child.Admission == "intent" || child.Admission == "admitted") {
				return release, nil
			}
		}
	case jobs.AutomaticPurposeReplenishAccount:
		if ref.CycleID != cycle.Maintenance.OperationID || ref.PolicyRevision != cycle.Maintenance.PolicyRevision || cycle.Phase != "maintenance_intent" && cycle.Phase != "maintenance_wait" {
			return reject()
		}
		run, err := s.replenish.RunReceipt(ctx, ref.Target, ref.CycleID)
		if err != nil || !cfg.Policy.Enabled || !s.ownsPoolAccountWait(&run, ref, "auto-maintain") {
			return reject()
		}
		return release, nil
	}
	return reject()
}

// Both worker paths hold the policy interlock here. A parent without its
// original control reference cannot protect the work from a policy change.
func (s *Server) ownsPoolAccountWait(run *replenish.Run, ref jobs.AutomationRef, action string) bool {
	if !s.poolAccountSourceAvailable() || run.Action != action || run.ConfigRevision != ref.ConfigRevision ||
		run.PolicyRevision != ref.PolicyRevision || run.WaitingChildID() != ref.ChildID {
		return false
	}
	indexed, err := s.replenish.HasAccountWait(run.Target, run.OperationID)
	return err == nil && indexed
}

// A concurrent writer may itself be rejected because this worker is still
// queued. Only lease contention is transient. Recheck the entire parent and
// policy on the next admission instead of skipping the child permanently.
func poolChildAdmissionError(err error) error {
	if errors.Is(err, accountlock.ErrBusy) {
		return errors.Join(jobs.ErrAutomaticAdmissionBusy, err)
	}
	return err
}

func (s *Server) guardManualPoolAccount(ctx context.Context, ref jobs.AutomationRef) (func(), error) {
	maintenanceRelease, err := maintenance.AcquireTask(s.cfg.OutputRoot)
	if err != nil {
		return nil, err
	}
	identity, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
	if err != nil {
		_ = maintenanceRelease()
		return nil, errPoolPipelineStorage
	}
	policyRelease, err := accountlock.AcquireShared("https://pool-monitor-interlock.invalid", identity)
	if err != nil {
		_ = maintenanceRelease()
		return nil, poolChildAdmissionError(err)
	}
	release := func() { _ = policyRelease(); _ = maintenanceRelease() }
	policy, err := s.replenish.ExportPolicy(ref.Target)
	connection := s.inventoryConnection(ref.Target)
	run, readErr := s.replenish.RunReceipt(ctx, ref.Target, ref.CycleID)
	if err != nil || readErr != nil || !connection.Configured || connection.Revision != ref.ConfigRevision ||
		policy.Revision != ref.PolicyRevision || !s.ownsPoolAccountWait(&run, ref, "execute") {
		release()
		return nil, jobs.ErrAutomaticChildChanged
	}
	return release, nil
}
