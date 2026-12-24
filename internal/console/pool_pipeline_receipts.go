package console

import (
	"context"
	"errors"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

func (child *poolPipelineChild) matches(state jobs.AutomaticChildState) bool {
	// Older admission checkpoints may lack either field. Once observed,
	// neither may disappear or change while polling this child.
	prior := &child.State
	return child.Ref == state.Ref && child.Candidate.JobID == state.JobID &&
		(prior.OperationAt.IsZero() || prior.OperationAt.Equal(state.OperationAt)) &&
		(prior.OAuthResultID == "" || prior.OAuthResultID == state.OAuthResultID)
}

// Only a local refusal has no Jobs receipt to reconcile.
func (child *poolPipelineChild) localRefusal() bool {
	return child.Admission == "not_admitted" && child.Code == "not_admitted" && child.State == (jobs.AutomaticChildState{})
}

func definiteRepairRefusal(err error) bool {
	return errors.Is(err, errPoolRepairNotAdmitted) && !errors.Is(err, jobs.ErrAutomaticChildStorage) && !errors.Is(err, privatefile.ErrDurabilityUncertain)
}

// Keep the last confirmed state on errors. A local refusal before Jobs
// admission has no child record. A refusal after admission was attempted
// requires the terminal receipt of that exact child.
func (child *poolPipelineChild) applyReceipt(state jobs.AutomaticChildState, err error) {
	if child.Admission == "intent" && state == (jobs.AutomaticChildState{}) && definiteRepairRefusal(err) {
		child.Admission, child.Code = "not_admitted", "not_admitted"
		return
	}
	if !child.matches(state) || err != nil && !(definiteRepairRefusal(err) && !state.Admitted && state.ConfirmedTerminal()) ||
		state.Settled && !state.ConfirmedTerminal() || child.Admission == "admitted" && !state.Admitted ||
		child.finalReceipt() && child.State != state {
		child.Code = "child_unconfirmed"
		return
	}
	child.State, child.Code = state, state.Code
	switch {
	case state.Admitted:
		child.Admission = "admitted"
	case state.ConfirmedTerminal():
		child.Admission = "not_admitted"
	default:
		child.Code = "child_unconfirmed"
	}
}

func (cycle *poolPipelineCycle) childrenSettled() bool {
	for i := range cycle.Children {
		if !cycle.Children[i].settled() {
			return false
		}
	}
	return true
}

func (cycle *poolPipelineCycle) maintenanceComplete() bool {
	m := cycle.Maintenance
	if m.OperationID != "" {
		return m.Settled && m.validReceipt()
	}
	if m == (poolPipelineMaintenance{}) {
		// Planning failed before any maintenance was possible.
		return cycle.Code == "repair_observation_failed" && len(cycle.Children) == 0
	}
	return cycle.Configuration.RepairOnly && cycle.ObservationSummary != nil &&
		(m.Code == "repair_observed" || m.Code == "repair_observation_failed") && m == (poolPipelineMaintenance{Code: m.Code})
}

func (cycle *poolPipelineCycle) readyToFinish() bool {
	return cycle.RepairsDone && cycle.MaintenanceDone && cycle.childrenSettled() && !cycle.NeedsReview &&
		cycle.maintenanceComplete() && !pipelineNeedsReview(cycle)
}

func (m poolPipelineMaintenance) owns(state poolPipelineMaintenance) bool {
	return state.Found && m.OperationID != "" && state.OperationID == m.OperationID &&
		state.PolicyRevision == m.PolicyRevision && state.ConfigRevision == m.ConfigRevision
}

// FinishedAt closes execution even if a separate inventory receipt has
// yet to confirm the outcome. Only that proof may change the projection.
// The earliest schedules derived their next due time from a side file.
func (m poolPipelineMaintenance) preservesResult(state poolPipelineMaintenance) bool {
	if m.Settled || m.waitEnded() {
		return m == state
	}
	if m.FinishedAt.IsZero() {
		return true
	}
	return m.owns(state) && m.Code == state.Code && m.FinishedAt.Equal(state.FinishedAt) &&
		(m.NextAt.IsZero() || m.NextAt.Equal(state.NextAt))
}

// A newer settlement check may no longer trust a finished receipt (for
// example, a pre-upgrade preparation with no explicit not_sent outcome).
// Allow only an explicit release of that same inactive operation. Compare
// every other field and keep the original and the conflict in the archive.
func (m poolPipelineMaintenance) canEndWait(state poolPipelineMaintenance) bool {
	if m.Settled && !m.FinishedAt.IsZero() && !m.waitEnded() && !state.Settled && state.NeedsReview {
		state.Settled, state.NeedsReview = m.Settled, m.NeedsReview
	}
	return m.preservesResult(state)
}

// Explicit release ends admission even if all the underlying receipts
// happen to be settled. The parent archive may still need confirmation.
func (m poolPipelineMaintenance) waitEnded() bool {
	return !m.FinishedAt.IsZero() && (m.Code == "account_wait_ended" || m.Code == "account_wait_ended_review")
}

func (m poolPipelineMaintenance) validReceipt() bool {
	if m.Waiting != (m.Code == "waiting_account") {
		return false
	}
	switch m.Code {
	case "not_started":
		return m.Found && m.Settled && !m.NeedsReview && m.FinishedAt.IsZero() && m.NextAt.IsZero()
	case "waiting_account", "started":
		return m.Found && !m.Settled && m.FinishedAt.IsZero()
	case "operation_unconfirmed":
		return m.NeedsReview && !m.Settled
	}
	return !m.Settled || m.Found && !m.NeedsReview && !m.FinishedAt.IsZero()
}

// A checkpoint of an earlier stage is not authority for new work. Recheck
// original receipts on recovery, including both sides of the phase change.
// Never repeat an admission or replace a terminal result with a different one.
func (p *poolPipeline) reconcileCheckpoints(ctx context.Context, document *poolPipelineDocument) (bool, error) {
	cycle := document.Current
	if cycle.Code == "configuration_changed" {
		return false, nil
	}
	changed, planned := false, false
	for i := range cycle.Children {
		child := &cycle.Children[i]
		if child.Admission == "planned" {
			planned = true
			continue
		}
		if child.localRefusal() {
			continue
		}
		before := *child
		read := p.deps.ChildState
		if !child.finalReceipt() && p.deps.ConfirmChild != nil {
			read = p.deps.ConfirmChild
		}
		state, err := read(ctx, child.Ref)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		child.applyReceipt(state, err)
		changed = changed || *child != before
	}
	// A maintenance-first cycle needs the original receipt before it
	// can plan, dispatch another child, or finish. Waiting for an already
	// admitted worker alone needs no additional maintenance lookup.
	m := cycle.Maintenance
	confirmed := (!cycle.RepairsDone || cycle.childrenSettled()) && !m.waitEnded()
	// A terminal receipt is immutable from its first checkpoint. This
	// includes the interval before the next phase itself is published.
	if m.Settled && !m.waitEnded() && m.Code != "not_started" &&
		(cycle.Phase != "repair_wait" || planned || cycle.childrenSettled()) {
		state, err := p.deps.ResumeMaintenance(ctx, cycle.Configuration, m)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(err, replenish.ErrBusy) {
			// A busy receipt cannot advance the phase. Child observations
			// already applied above still need a matching durable revision.
			if !changed {
				return false, nil
			}
			cycle.NeedsReview = cycle.NeedsReview || pipelineNeedsReview(cycle)
			cycle.updateRepairCounts()
			return false, p.saveDocument(ctx, document)
		}
		confirmed = confirmed && err == nil && state == m
	}
	review := !confirmed || pipelineNeedsReview(cycle)
	if !changed && cycle.NeedsReview == review {
		return confirmed, nil
	}
	cycle.NeedsReview = review
	cycle.updateRepairCounts()
	return confirmed, p.saveDocument(ctx, document)
}

func pipelineNeedsReview(cycle *poolPipelineCycle) bool {
	if cycle.Maintenance.NeedsReview || cycle.Code == "configuration_changed" {
		return true
	}
	for _, child := range cycle.Children {
		if child.needsReview() || child.Admission == "intent" && !child.State.Admitted {
			return true
		}
	}
	return false
}
