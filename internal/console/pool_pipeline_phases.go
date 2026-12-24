package console

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

// A pass can only move forward through the two configured stages. Each
// handler checkpoints a transition or remains at the same wait until the
// next tick. No retry loop may turn a missing receipt into a new operation.
func (p *poolPipeline) advance(ctx context.Context, document *poolPipelineDocument) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		cycle := document.Current
		phase := cycle.Phase
		if cycle.Code == "configuration_changed" {
			return nil
		}
		var err error
		switch phase {
		case "repair_plan":
			err = p.planRepairs(ctx, document)
		case "repair_wait":
			err = p.advanceRepairs(ctx, document)
		case "maintenance_intent", "maintenance_wait":
			err = p.advanceMaintenance(ctx, document)
		case "finalizing":
			if !cycle.readyToFinish() {
				return errPoolPipelineStorage
			}
			completed := *cycle
			completed.Phase, completed.FinishedAt = "settled", p.now().UTC()
			return p.archiveCycle(ctx, document, completed)
		default:
			return errPoolPipelineStorage
		}
		if err != nil || cycle.Phase == phase || cycle.Phase == "maintenance_wait" {
			return err
		}
	}
}

func (p *poolPipeline) planRepairs(ctx context.Context, document *poolPipelineDocument) error {
	cycle := document.Current
	if !cycle.Configuration.AutoReloginEnabled {
		cycle.RepairCapability, cycle.RepairsDone = "disabled", true
		return p.nextPhase(ctx, document)
	}
	plan, err := p.deps.PlanRepairs(ctx, cycle.Configuration)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		// Planning does not send. Preserve the actual failure and take the
		// whole interval instead of trying again at every scheduler tick.
		cycle.Code, cycle.RepairsDone, cycle.MaintenanceDone = "repair_observation_failed", true, true
		return p.nextPhase(ctx, document)
	}
	if len(plan.Candidates) > poolPipelineMaxChildren {
		return errPoolPipelineStorage
	}
	cycle.RepairCapability, cycle.RepairSummary = plan.Capability, plan.Summary
	cycle.Skipped401IDs = plan.Skipped401IDs
	p.mu.Lock()
	p.absenceCycle, p.absence = cycle.ID, plan.absence
	p.mu.Unlock()
	cycle.Children = make([]poolPipelineChild, len(plan.Candidates))
	for i, candidate := range plan.Candidates {
		cycle.Children[i] = poolPipelineChild{Candidate: candidate, Admission: "planned", Ref: jobs.AutomationRef{
			CycleID: cycle.ID, ChildID: poolPipelineID(), Purpose: jobs.AutomaticPurposeRepair401, Target: cycle.Configuration.Target,
			ConfigRevision: cycle.Configuration.ConfigRevision, PolicyRevision: cycle.Configuration.Revision,
		}}
	}
	cycle.Phase = "repair_wait"
	return p.saveDocument(ctx, document)
}

func (p *poolPipeline) advanceRepairs(ctx context.Context, document *poolPipelineDocument) error {
	cycle := document.Current
	if cycle.NeedsReview {
		return nil
	}
	for i := range cycle.Children {
		child := &cycle.Children[i]
		if child.Admission != "planned" {
			continue
		}
		// The checkpoint precedes the only admission attempt. Any later
		// process may inspect the child's receipt, never dispatch this ID.
		child.Admission = "intent"
		if err := p.saveDocument(ctx, document); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		state, err := p.deps.DispatchRepair(ctx, cycle.Configuration, child.Candidate, child.Ref)
		child.applyReceipt(state, err)
		cycle.updateRepairCounts()
		cycle.NeedsReview = pipelineNeedsReview(cycle)
		if err := p.saveDocument(ctx, document); err != nil || cycle.NeedsReview {
			return err
		}
	}
	if !cycle.childrenSettled() {
		return nil
	}
	cycle.RepairsDone = true
	return p.nextPhase(ctx, document)
}

func (p *poolPipeline) advanceMaintenance(ctx context.Context, document *poolPipelineDocument) error {
	cycle := document.Current
	cfg := cycle.Configuration
	if cfg.RepairOnly {
		if p.deps.ObserveRepairOnly == nil {
			return errPoolPipelineStorage
		}
		// Session-only CPA supports a pure observation, without creating
		// an inventory operation or a connection that cannot be restored.
		summary, err := p.deps.ObserveRepairOnly(ctx, cfg)
		cycle.ObservationSummary = &summary
		cycle.Maintenance.Code, cycle.MaintenanceDone = "repair_observed", true
		if err != nil {
			cycle.Code, cycle.Maintenance.Code = "repair_observation_failed", "repair_observation_failed"
		}
		return p.nextPhase(ctx, document)
	}
	// On recovery reconcileCheckpoints has already compared the original
	// terminal receipt. Never send a settled checkpoint through resume twice.
	if !cycle.Maintenance.Settled {
		var state poolPipelineMaintenance
		var err error
		fresh := cycle.Maintenance.OperationID == ""
		if fresh {
			cycle.Maintenance = poolPipelineMaintenance{OperationID: poolPipelineID(), PolicyRevision: cfg.Policy.Revision, ConfigRevision: cfg.ConfigRevision}
			if err := p.saveDocument(ctx, document); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			maintenanceCtx := cycle.cleanupContext(ctx)
			p.mu.Lock()
			if cycle.RepairBeforeCleanup && cycle.RepairsDone && p.absenceCycle == cycle.ID && p.absence != nil {
				maintenanceCtx = inventoryremote.WithSub2LocalAbsence(maintenanceCtx, p.absence)
			}
			p.absenceCycle, p.absence = "", nil
			p.mu.Unlock()
			state, err = p.deps.StartMaintenance(maintenanceCtx, cfg, cycle.Maintenance.OperationID)
		} else {
			// A persisted ID, even in the intent phase, only permits
			// recovery. No fallback to a new run is available here.
			state, err = p.deps.ResumeMaintenance(ctx, cfg, cycle.Maintenance)
			if errors.Is(err, replenish.ErrBusy) {
				return nil
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := p.acceptMaintenance(ctx, document, state, err, fresh); err != nil || !cycle.Maintenance.Settled || cycle.Maintenance.waitEnded() {
			return err
		}
	}
	cycle.MaintenanceDone = true
	return p.nextPhase(ctx, document)
}

// Observation classifications are immutable. Derive admission counts from
// exact children so receipt recovery cannot count a child twice.
func (cycle *poolPipelineCycle) updateRepairCounts() {
	cycle.RepairSummary.Started, cycle.RepairSummary.Failed = 0, 0
	for _, child := range cycle.Children {
		switch child.Admission {
		case "admitted":
			cycle.RepairSummary.Started++
		case "not_admitted":
			cycle.RepairSummary.Failed++
		}
	}
}

func (cfg poolPipelineConfiguration) protectSub2Repairs() bool {
	return cfg.Target == "sub2api" && cfg.AutoReloginEnabled && cfg.Policy.CleanupEnabled
}

// Keep every original 401 protected even if it now reports another
// diagnostic. Rejected children and locally absent records use distinct proofs.
// A pre-upgrade cycle still carries the IDs of its planned children.
func (cycle *poolPipelineCycle) cleanupContext(ctx context.Context) context.Context {
	if !cycle.Configuration.protectSub2Repairs() {
		return ctx
	}
	revisions := make(map[string]string, len(cycle.Children))
	for _, child := range cycle.Children {
		state := child.State
		var revision string
		if cycle.RepairsDone && child.Admission == "admitted" && child.matches(state) && state.ConfirmedTerminal() &&
			state.Status == jobs.StatusFailed && !state.AuthorizationSaved && state.UploadStatus == "skipped" &&
			state.RejectedRepairRevision != "" {
			revision = state.RejectedRepairRevision
		}
		revisions[child.Candidate.RemoteID] = revision
	}
	return inventoryremote.WithSub2RepairFailures(ctx, revisions, cycle.Skipped401IDs...)
}

// First phase and subsequent handoffs use the same ordering rule.
func (cycle *poolPipelineCycle) nextStage() string {
	switch {
	case cycle.RepairsDone && cycle.MaintenanceDone:
		return "finalizing"
	case !cycle.RepairsDone && (cycle.RepairBeforeCleanup || cycle.Configuration.ReloginFirst || cycle.MaintenanceDone):
		return "repair_plan"
	default:
		return "maintenance_intent"
	}
}

func (p *poolPipeline) nextPhase(ctx context.Context, document *poolPipelineDocument) error {
	document.Current.Phase = document.Current.nextStage()
	return p.saveDocument(ctx, document)
}

func (p *poolPipeline) acceptMaintenance(ctx context.Context, document *poolPipelineDocument, state poolPipelineMaintenance, runErr error, fresh bool) error {
	cycle := document.Current
	prior := cycle.Maintenance
	switch {
	case fresh && errors.Is(runErr, errPoolPipelineNotStarted) && !state.Found:
		// This local refusal is the complete receipt. No run file will
		// exist for it, including after an interrupted phase handoff.
		state = prior
		state.Found, state.Settled, state.Code = true, true, "not_started"
	case (runErr == nil || errors.Is(runErr, replenish.ErrRunIndex)) && prior.owns(state) && state.validReceipt() && prior.preservesResult(state):
		// ErrRunIndex can only follow durable publication of the exact
		// operation journal. The convenience last-run index is secondary.
	case !prior.FinishedAt.IsZero():
		// Absence, rollback and a conflicting result cannot overwrite a
		// finished operation while its independent proof is outstanding.
		state = prior
		state.NeedsReview = true
	default:
		state = poolPipelineMaintenance{OperationID: prior.OperationID, PolicyRevision: prior.PolicyRevision,
			ConfigRevision: prior.ConfigRevision, Code: "operation_unconfirmed", NeedsReview: true}
	}
	review := state.NeedsReview || state.waitEnded()
	if prior == state && cycle.Phase == "maintenance_wait" && cycle.NeedsReview == review {
		return nil
	}
	cycle.Maintenance, cycle.Phase = state, "maintenance_wait"
	cycle.NeedsReview = review || pipelineNeedsReview(cycle)
	return p.saveDocument(ctx, document)
}

func (cycle *poolPipelineCycle) nextInspection() time.Time {
	return cycle.FinishedAt.Add(time.Duration(cycle.Configuration.Policy.IntervalMinutes) * time.Minute)
}

func (p *poolPipeline) archiveCycle(ctx context.Context, document *poolPipelineDocument, completed poolPipelineCycle) error {
	if !completed.valid() || completed.FinishedAt.IsZero() {
		return errPoolPipelineStorage
	}
	if err := p.saveJSON(ctx, filepath.Join(p.root, "cycles", completed.ID+".json"), completed); err != nil {
		return err
	}
	// Explicit resolution can finish a wait before maintenance starts.
	p.mu.Lock()
	p.absenceCycle, p.absence = "", nil
	p.mu.Unlock()
	document.Next[completed.Configuration.Target] = completed.nextInspection()
	document.Current, document.Last = nil, &completed
	return p.saveDocument(ctx, document)
}
