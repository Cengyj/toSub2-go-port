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

func (child *poolPipelineChild) needsReview() bool {
	return child.Code == "child_unconfirmed" || child.State.NeedsReview
}

func (child *poolPipelineChild) settled() bool {
	if child.needsReview() {
		return false
	}
	if child.Admission == "not_admitted" {
		return child.localRefusal() || !child.State.Admitted && child.State.ConfirmedTerminal()
	}
	return child.Admission == "admitted" && child.State.Admitted && child.State.ConfirmedTerminal()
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
	status := poolPipelineStatus{Available: true, State: "idle", Revision: document.Revision, Target: target, NextInspectionAt: document.Next[target]}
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
		status.NextInspectionAt = document.Next[status.Target]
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
		case cycle.NeedsReview:
			status.Reason = "outcome_unconfirmed"
		}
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
