package console

import (
	"context"
	"errors"

	"tosub2-go-port/internal/jobs"
)

func (p *poolPipeline) Status() poolPipelineStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	status := p.status
	status.Children = append([]poolPipelineChildStatus(nil), status.Children...)
	if status.ObservationSummary != nil {
		summary := *status.ObservationSummary
		status.ObservationSummary = &summary
	}
	status.Active = p.active > 0
	return p.withRecovery(status)
}

// A local account hold is independent of the outcome of this attempt.
// Keep the original Jobs receipt (and any protected target) intact. Only a
// durable, exited repair with an explicit negative delivery outcome can
// release the pool. In particular, recovery_pending alone proves nothing.
func (child *poolPipelineChild) failedHeldRepair() bool {
	s := child.State
	if child.Admission != "admitted" || !s.Admitted || !child.matches(s) || child.Ref.Purpose != jobs.AutomaticPurposeRepair401 ||
		s.Code != "recovery_pending" || !s.NeedsReview || s.Settled ||
		!s.ExecutionDone || !s.PersistenceConfirmed || s.FinishedAt.IsZero() || s.OperationAt.IsZero() ||
		s.OAuthResultID == "" || s.RejectedRepairRevision != "" {
		return false
	}
	if s.AuthorizationSaved {
		// AutomaticChildState carries OperationStatus ("succeeded"). The
		// reusable Job's display status ("completed") is not a receipt.
		return s.Status == "succeeded" && (s.UploadStatus == "failed" || s.UploadStatus == "skipped")
	}
	return (s.Status == jobs.StatusFailed || s.Status == jobs.StatusCanceled) && s.UploadStatus == "skipped"
}

// A temporary read failure changes child.Code, never the prior receipt.
func (child *poolPipelineChild) finalReceipt() bool {
	return child.State.ConfirmedTerminal() || child.failedHeldRepair()
}

func (child *poolPipelineChild) needsReview() bool {
	return child.Code == "child_unconfirmed" || child.State.NeedsReview && (child.Code != child.State.Code || !child.failedHeldRepair())
}

func (child *poolPipelineChild) settled() bool {
	if child.needsReview() {
		return false
	}
	if child.Admission == "not_admitted" {
		return child.localRefusal() || !child.State.Admitted && child.State.ConfirmedTerminal()
	}
	return child.Admission == "admitted" && child.State.Admitted && child.finalReceipt()
}

// An explicit end never runs skipped stages. For old journals, a review
// flag can be entirely due to a failed repair's account-local hold. Never
// override a possible maintenance conflict or hide an unconfirmed intent.
func (cycle *poolPipelineCycle) closedWaiting() bool {
	if cycle.Phase != "resolved" || cycle.Resolution != "finish-waiting" || cycle.ResolvedAt.IsZero() ||
		!cycle.ResolvedAt.Equal(cycle.FinishedAt) || pipelineNeedsReview(cycle) {
		return false
	}
	held := false
	for i := range cycle.Children {
		child := &cycle.Children[i]
		if child.Admission == "planned" {
			continue
		}
		if !child.settled() {
			return false
		}
		held = held || child.failedHeldRepair()
	}
	if cycle.Maintenance == (poolPipelineMaintenance{}) && !cycle.MaintenanceDone {
		return !cycle.NeedsReview || held
	}
	return !cycle.NeedsReview && cycle.maintenanceComplete()
}

func (child *poolPipelineChild) status() poolPipelineChildStatus {
	s := &child.State
	out := poolPipelineChildStatus{
		ChildID: child.Ref.ChildID, JobID: child.Candidate.JobID, Purpose: child.Ref.Purpose, Code: child.Code,
		Settled: child.settled(), NeedsReview: child.needsReview(),
		PersistenceConfirmed: child.Admission == "not_admitted" || s.PersistenceConfirmed,
	}
	switch {
	case out.NeedsReview:
		out.State = "attention"
	case out.Settled:
		out.State = "settled"
		if s.Admitted {
			out.LoginFailed = s.Status == jobs.StatusFailed && !s.AuthorizationSaved && s.UploadStatus == "skipped"
			out.SyncFailed = s.AuthorizationSaved && (s.UploadStatus == "skipped" || s.UploadStatus == "failed")
		}
	case s.ExecutionDone || s.Status == "finalizing":
		out.State = "finalizing"
	case s.Status == jobs.StatusWaitingInput:
		out.State = "waiting_input"
	case !s.Admitted || s.Status == jobs.StatusQueued:
		out.State = "queued"
	default:
		out.State = "running"
	}
	return out
}

// History and the live card show one interpretation of the same checkpoint.
// In particular, a terminal job status alone cannot close a child.
func (cycle *poolPipelineCycle) progress() (string, []poolPipelineChildStatus) {
	state := "running"
	switch cycle.Phase {
	case "repair_wait":
		state = "queued"
	case "maintenance_wait":
		if cycle.Maintenance.Waiting {
			state = "queued"
		}
	case "finalizing":
		state = "finalizing"
	case "settled":
		state = "settled"
	case "resolved":
		state = "attention"
	}
	children := make([]poolPipelineChildStatus, len(cycle.Children))
	for i := range cycle.Children {
		child := cycle.Children[i].status()
		children[i] = child
		if cycle.Phase != "repair_wait" {
			continue
		}
		switch child.State {
		case "waiting_input":
			state = "waiting_input"
		case "finalizing":
			if state != "waiting_input" {
				state = "finalizing"
			}
		case "running":
			if state == "queued" {
				state = "running"
			}
		}
	}
	if cycle.NeedsReview {
		state = "attention"
	}
	return state, children
}

func (p *poolPipeline) publish(document poolPipelineDocument, err error) {
	if err == errPoolPipelineBusy || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		// Contention proves nothing about an outstanding recovery, and a
		// cancellation may precede commit. Preserve the last publication.
		// A recovery error joined with a busy cause still needs publication.
		return
	}
	p.mu.Lock()
	target := p.selectedTarget
	p.mu.Unlock()
	status := pipelineStatus(document, target, err)
	p.mu.Lock()
	p.status = status
	p.mu.Unlock()
}

// Recovery may change even if cancellation keeps the last confirmed
// parent. Overlay its current gate on both the live card and a resolution.
func (p *poolPipeline) withRecovery(status poolPipelineStatus) poolPipelineStatus {
	if status.Available && p.recoveryPending() {
		status.Reason, status.SaveBlocked = "recovery_unconfirmed", true
	}
	return status
}

func pipelineStatus(document poolPipelineDocument, target string, err error) poolPipelineStatus {
	status := poolPipelineStatus{Available: true, State: "idle", Revision: document.Revision, Target: target}
	cycle := document.Current
	// The most recent archive may belong to a different target. Its clock
	// and child state never override the newly selected target's next time.
	if cycle == nil && document.Last != nil && (target == "" || document.Last.Configuration.Target == target) {
		cycle = document.Last
	}
	if cycle != nil {
		status.CycleID, status.Target = cycle.ID, cycle.Configuration.Target
		status.StartedAt, status.FinishedAt, status.ResolvedAt = cycle.StartedAt, cycle.FinishedAt, cycle.ResolvedAt
		status.RepairCapability, status.RepairSummary = cycle.RepairCapability, cycle.RepairSummary
		if cycle.ObservationSummary != nil {
			summary := *cycle.ObservationSummary
			status.ObservationSummary = &summary
		}
		status.MaintenanceOperationID, status.MaintenanceCode = cycle.Maintenance.OperationID, cycle.Maintenance.Code
		status.NeedsReview, status.SaveBlocked = cycle.NeedsReview, document.Current != nil
		status.State, status.Children = cycle.progress()
		switch cycle.Phase {
		case "repair_plan":
			status.Phase = "observe"
		case "repair_wait":
			status.Phase = "repair"
		case "maintenance_intent", "maintenance_wait":
			status.Phase = "maintain"
		case "finalizing", "settled", "resolved":
			status.Phase = "settled"
		}
		switch {
		case cycle.Phase == "resolved":
			status.Reason = "waiting_explicitly_ended"
			status.ClosedWaiting = cycle.closedWaiting()
		case cycle.NeedsReview:
			status.Reason = "outcome_unconfirmed"
		}
	}
	// While a cycle owns the pool, Next still describes the prior deadline.
	// The next automatic admission is calculated only at archive commit.
	if document.Current == nil {
		status.NextInspectionAt = document.Next[status.Target]
	}
	switch {
	case errors.Is(err, errMonitorInterlock), errors.Is(err, errPoolMonitorInactive):
		// Keep the journal readable when a policy or connection is paused.
		// An existing wait can still be explicitly resolved after exit.
		status.Reason = "configuration_unconfirmed"
		if document.Current != nil {
			status.State, status.NeedsReview = "attention", true
		}
	case errors.Is(err, errPoolLegacyCheck):
		status.Reason = "legacy_check_failed"
	case err != nil:
		// An unvalidated document (or an uncommitted in-memory candidate)
		// cannot establish a cycle ID, a finish time or a CAS version.
		status = poolPipelineStatus{State: "attention", Reason: "pipeline_unavailable", SaveBlocked: true, NeedsReview: true}
	}
	return status
}
