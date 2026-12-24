package replenish

import (
	"context"
	"time"
)

func automaticStage(enabled bool) *RunStage {
	code := "automatic_disabled"
	if enabled {
		code = "not_attempted"
	}
	return &RunStage{Code: code}
}

func stageResult(r *Run, result string, cleanup bool) *RunStage {
	dispatched, cleaned := r.Dispatched, 0
	if cleanup {
		dispatched, cleaned = r.CleanupDispatched, r.Cleaned
	}
	return &RunStage{Code: result, Planned: r.Planned, Dispatched: dispatched,
		Accepted: r.Accepted, Cleaned: cleaned, Pending: r.Pending,
		Remaining: max(0, r.Planned-dispatched), HTTPStatus: r.HTTPStatus, InspectionCode: r.InspectionCode}
}

// A target-wide failure in a stage or its follow-up observation closes the
// cycle. Preserve the stage's own result when the follow-up failed separately.
func maintenanceStop(stage *RunStage) string {
	for _, reason := range [...]string{stage.Code, stage.InspectionCode} {
		if managementRefused(reason) {
			return reason
		}
		switch reason {
		case "local_commit_pending", "local_write_failed", "run_write_failed", "inventory_unavailable", "cleanup_local_unavailable", "policy_unreadable",
			"paused", "revision_changed", "automatic_target_changed", "automatic_target_unreadable":
			return reason
		}
	}
	return ""
}

// A cycle owns one target lease and one operation journal across both phases.
// Deletion receipts remain in that journal while replenishment obtains a fresh
// observation; neither phase can overwrite the other's outcome.
func (s *Service) maintain(ctx context.Context, target string, p Policy, c Connection, r *Run) string {
	if p.CleanupEnabled {
		r.CleanupStage.Code = "started"
		var result string
		if target == "sub2api" {
			result = s.cleanupSub2Accounts(ctx, p, c, r)
		} else {
			observation, items, err := s.observe(ctx, target, p, c, r)
			if err != nil {
				result = code(err)
			} else {
				// Cleanup selects only current, evidenced remote rows and verifies
				// each owner's deletion fence. Unrelated historical uploads or
				// deletions cannot gate this cycle's replenishment stage.
				result = s.cleanup(ctx, target, p, c, items, observation, r, false)
			}
		}
		r.CleanupStage = stageResult(r, result, true)
		r.Planned, r.Dispatched, r.Accepted, r.Pending, r.Remaining = 0, 0, 0, 0, 0
		r.HTTPStatus, r.InspectionCode = 0, ""
		// Commit the completed cleanup before any replenishment claim. A crash
		// here leaves cleanup readable and replenishment explicitly unattempted.
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err := commit(finish, s.runPath(target, r.OperationID), *r)
		cancel()
		if err != nil {
			r.Pending = r.CleanupStage.Pending
			return "local_commit_pending"
		}
		if reason := maintenanceStop(r.CleanupStage); reason != "" {
			r.Pending = r.CleanupStage.Pending
			r.HTTPStatus = r.CleanupStage.HTTPStatus
			return reason
		}
	}
	if p.Enabled {
		if err := s.current(ctx, r, c); err != nil {
			r.Pending = r.CleanupStage.Pending
			return code(err)
		}
		r.ReplenishStage.Code = "started"
		if err := commit(ctx, s.runPath(target, r.OperationID), *r); err != nil {
			r.ReplenishStage.Code = "not_attempted"
			r.Pending = r.CleanupStage.Pending
			return "local_commit_pending"
		}
		return s.finishReplenishStage(r, s.perform(ctx, target, p, c, r))
	}
	r.Pending = maintenancePending(r)
	return r.maintenanceResult()
}

// A resumed preparation and a newly admitted cycle use the same stage
// counters. Snapshot the replenishment holds before adding cleanup once,
// including when the next account suspends this cycle again.
func (s *Service) finishReplenishStage(r *Run, result string) string {
	r.ReplenishStage = stageResult(r, result, false)
	r.Remaining = r.ReplenishStage.Remaining
	r.Pending = maintenancePending(r)
	switch result {
	case "waiting_account", "account_upload_unknown", "account_preparation_review":
		return result
	}
	return r.maintenanceResult()
}

// The combined outcome must retain cleanup and inspection warnings even
// when the final upload was confirmed during recovery.
func (r *Run) maintenanceResult() string {
	if reason := maintenanceStop(r.ReplenishStage); reason != "" {
		return reason
	}
	if r.Pending > 0 || r.CleanupStage.InspectionCode != "" || r.ReplenishStage.InspectionCode != "" {
		return "automatic_attention"
	}
	for _, phase := range []*RunStage{r.CleanupStage, r.ReplenishStage} {
		switch phase.Code {
		case "automatic_disabled", "cleanup_complete", "satisfied", "count_satisfied_quota_unsupported", "gap_rechecked", "saved_waiting_quota_reading", "remote_binding_confirmed",
			"advance_limit_zero", "advance_batch_limit", "advance_waiting", "advance_already_handled", "advance_headroom_full", "advance_waiting_for_count", "advance_next_cycle":
		default:
			return "automatic_attention"
		}
	}
	return "automatic_complete"
}

func (s *Service) interruptedMaintenance(ctx context.Context, checkpoint Run) Run {
	r := checkpoint
	r.ReviewProgress = nil
	r.Code = "interrupted_check_receipts"
	if r.CleanupStage == nil || r.ReplenishStage == nil {
		return r
	}
	cleanup, replenish := *r.CleanupStage, *r.ReplenishStage
	r.CleanupStage, r.ReplenishStage = &cleanup, &replenish
	if cleanup.Code == "started" {
		if r.Target == "sub2api" {
			cleanupTotals(&r)
		} else {
			s.recoverCPACleanup(ctx, &r)
		}
		r.CleanupStage = stageResult(&r, "interrupted_check_receipts", true)
		r.Planned, r.Dispatched, r.Accepted, r.Pending, r.Remaining = 0, 0, 0, 0, 0
	}
	if replenish.Code == "started" {
		// Reuse per-claim recovery while retaining the cycle's cleanup receipts.
		upload := checkpoint
		upload.Action, upload.CleanupResults = "automatic", nil
		upload.CleanupStage, upload.ReplenishStage = nil, nil
		upload = s.interruptedContext(ctx, upload)
		r.Dispatched, r.Accepted, r.Remaining = upload.Dispatched, upload.Accepted, upload.Remaining
		r.ReplenishStage = stageResult(&upload, "interrupted_check_receipts", false)
		r.ReplenishStage.Remaining = upload.Remaining
		r.Results = upload.Results
	}
	r.Pending = maintenancePending(&r)
	return r
}

func maintenancePending(r *Run) int {
	overlap := r.PendingOverlap // legacy journals without per-operation checks
	if r.Target == "cpa" && r.CleanupStage.Pending > 0 && r.ReplenishStage.Pending > 0 && len(r.ReceiptChecks) > 0 {
		// Use this cycle's two receipts even if reconciliation stopped early.
		// A later inventory projection cannot establish what either stage saw.
		pendingDeletes := make(map[string]bool)
		for _, row := range r.CleanupResults {
			if row.OperationID == r.OperationID && row.InventoryID != "" && row.Outcome == "unknown" {
				pendingDeletes[row.InventoryID] = true
			}
		}
		overlap = 0
		for _, check := range r.ReceiptChecks {
			if check.Code == "cpa_delete_verification_pending" && check.OperationID == r.OperationID && pendingDeletes[check.ID] {
				overlap++
				delete(pendingDeletes, check.ID)
			}
		}
	}
	return r.CleanupStage.Pending + r.ReplenishStage.Pending - min(overlap, r.CleanupStage.Pending, r.ReplenishStage.Pending)
}

// Readers may observe a durable intent while its owner is running. Project
// current counters into that phase without treating it as an interrupted run.
func runningMaintenance(r Run) Run {
	if r.Action != "auto-maintain" || r.CleanupStage == nil || r.ReplenishStage == nil {
		return r
	}
	if r.CleanupStage.Code == "started" {
		current := r
		cleanupTotals(&current)
		r.CleanupStage = stageResult(&current, "started", true)
		r.Planned, r.Dispatched, r.Accepted, r.Remaining = 0, 0, 0, 0
	} else if r.ReplenishStage.Code == "started" {
		r.ReplenishStage = stageResult(&r, "started", false)
		r.Remaining = r.ReplenishStage.Remaining
	}
	r.Pending = maintenancePending(&r)
	return r
}
