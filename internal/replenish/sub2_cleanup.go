package replenish

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
)

func cleanupTotals(r *Run) {
	r.CleanupDispatched, r.Cleaned, r.Pending = 0, 0, 0
	for _, row := range r.CleanupResults {
		switch row.Outcome {
		case "deleted":
			r.CleanupDispatched++
			r.Cleaned++
		case "rejected":
			r.CleanupDispatched++
		case "unknown":
			r.CleanupDispatched++
			r.Pending++
		}
	}
	r.Remaining = max(0, r.Planned-r.CleanupDispatched)
}

// A per-account pointer fences uncertain delivery across new scheduled runs as
// well as a replay of the original operation. Definitive rejection can be tried
// by a new operation after the administrator fixes permissions/configuration.
func (s *Service) pendingAccountDeletion(instance, id string) (string, error) {
	var operation string
	if err := read(s.selectedDeletionPath(instance, id), &operation); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil || !ValidID(operation) {
		return "", ErrStorage
	}
	// Use the original journal, not a projection which can rebuild aggregate
	// counters on restart and hide disagreement with the per-account row.
	r, err := s.loadRun("sub2api", operation)
	if err != nil {
		return "", ErrStorage
	}
	pending, status := r.Pending, r.Code
	switch r.Action {
	case "delete-account":
		if r.RemoteID != id || len(r.CleanupResults) > 1 || r.Pending < 0 || r.Pending > 1 || r.Cleaned < 0 || r.Cleaned > 1 {
			return "", ErrStorage
		}
		if r.Pending > 0 || r.Code == "delete_unknown" {
			return operation, nil
		}
		// Older manual deletions had only counters, without a row.
		if len(r.CleanupResults) == 0 {
			outcome := settledDeletionOutcome(r.Code, r.HTTPStatus)
			if outcome == "" || (outcome == "deleted") != (r.Cleaned == 1) {
				return "", ErrStorage
			}
			return "", nil
		}
	case "cleanup", "auto-cleanup":
	case "auto-maintain":
		// During cleanup the counters are still on the run. After that
		// checkpoint the top-level count can include pending uploads.
		if stage := r.CleanupStage; stage != nil && stage.Code != "started" {
			pending, status = stage.Pending, stage.Code
		}
	default:
		return "", ErrStorage
	}
	var found *CleanupResult
	unknown := 0
	for i := range r.CleanupResults {
		row := &r.CleanupResults[i]
		if row.RemoteID != id {
			if row.Outcome == "unknown" && remote.ValidSub2AccountID(row.RemoteID) &&
				(row.OperationID == "" || row.OperationID == operation) {
				unknown++
			}
			continue
		}
		if found != nil || row.OperationID != "" && row.OperationID != operation {
			return "", ErrStorage
		}
		found = row
	}
	if found == nil {
		return "", ErrStorage
	}
	if found.Outcome == "unknown" {
		return operation, nil // Includes old pending rows without a child ID.
	}
	// A pending deletion without an identifiable owner might be this one.
	// Older interrupted journals can omit counters, so check only excess.
	if pending < 0 || pending > unknown || status == "delete_unknown" && unknown == 0 {
		return "", ErrStorage
	}
	// Only the live automatic 401 path can veto after the intent was
	// published. A retained display row alone cannot release a delete fence.
	outcome := settledDeletionOutcome(found.Code, found.HTTPStatus)
	if r.Action == "auto-maintain" && r.CleanupStage != nil && found.RepairDecision == "local_absence" &&
		found.UpstreamStatus == http.StatusUnauthorized && !found.ObservedAt.IsZero() && found.HTTPStatus == 0 &&
		(found.Code == "cleanup_local_changed" || found.Code == "cleanup_local_unavailable") {
		outcome = "retained"
	}
	if found.OperationID != operation || found.Outcome == "" || found.Outcome != outcome ||
		found.VerificationCode != "" && found.VerificationCode != found.Code {
		return "", ErrStorage
	}
	if r.Action == "delete-account" && (!found.ObservedAt.Equal(r.SelectedAt) || (found.Outcome == "deleted") != (r.Cleaned == 1) ||
		r.HTTPStatus != 0 && r.HTTPStatus != found.HTTPStatus ||
		r.Code != found.Code && !(r.Code == "started" && found.Code == "not_attempted")) {
		return "", ErrStorage
	}
	return "", nil
}

// Only an explicit, consistent terminal receipt may release an earlier
// deletion fence. A new or damaged status must not silently authorize a retry.
func settledDeletionOutcome(code string, status int) string {
	switch code {
	case "delete_confirmed":
		if status == 0 || status == http.StatusOK {
			return "deleted"
		}
	case "delete_rejected":
		if status == 0 || remote.Sub2DeleteRejected(status) {
			return "rejected"
		}
	case "delete_account_not_found_or_forbidden":
		if status == 0 || status == http.StatusNotFound {
			return "rejected"
		}
	case "not_attempted", "delete_unsent", "upload_unsent", "cleanup_account_changed", "delete_account_unavailable",
		"local_write_failed", "local_commit_pending", "paused", "run_timeout", "revision_changed",
		"policy_unreadable", "automatic_target_changed", "automatic_target_unreadable":
		if status == 0 {
			return "not_sent"
		}
	}
	if managementRefused(code) && refusalStatusMatches(code, status) {
		return "rejected"
	}
	return ""
}

// Index the unsent receipt before committing possible delivery. Both manual
// and automatic deletions must be discoverable after every crash boundary.
func (s *Service) publishDeletionIntent(ctx context.Context, c Connection, r *Run, row *CleanupResult) error {
	if err := s.current(ctx, r, c); err != nil {
		return err
	}
	if err := commit(ctx, s.runPath(r.Target, r.OperationID), *r); err != nil {
		return err
	}
	if err := commit(ctx, s.selectedDeletionPath(c.BaseURL, row.RemoteID), r.OperationID); err != nil {
		return err
	}
	row.Outcome, row.Code = "unknown", "delete_unknown"
	cleanupTotals(r)
	if err := commit(ctx, s.runPath(r.Target, r.OperationID), *r); err != nil {
		return err
	}
	return s.current(ctx, r, c)
}

func (s *Service) cleanupSub2Accounts(ctx context.Context, p Policy, c Connection, r *Run) string {
	observation, _, err := s.observe(ctx, "sub2api", p, c, r)
	if err != nil {
		return code(err)
	}
	preview := r.Action == "cleanup-preview"
	unavailable, blocked := false, false
	// Keep indexes, not another copy of every observed record. A candidate
	// never sent because of an individual local change can give its slot to
	// the next eligible record without changing their order.
	type candidate struct{ observed, result int }
	var candidates []candidate
	local := remote.CheckSub2Absence(ctx, observation.Records)
	for i, row := range observation.Records {
		if !row.InScope {
			continue
		}
		if row.CleanupStatus == "unavailable" {
			unavailable = true
		}
		eligible := remote.Sub2CleanupEligible(row, time.Now())
		if !eligible && (row.UpstreamStatus != http.StatusTooManyRequests || row.Account == nil) {
			continue
		}
		result := CleanupResult{OperationID: r.OperationID, RemoteID: row.RemoteID,
			Email: row.Account.Email, AccountName: row.Account.Name, UpstreamStatus: row.UpstreamStatus,
			ObservedAt: observation.At, Outcome: "not_sent", Code: "not_attempted"}
		if !eligible {
			result.Outcome, result.Code = "retained", "cleanup_quota_unconfirmed"
			r.CleanupResults = append(r.CleanupResults, result)
			continue
		}
		pending, err := s.pendingAccountDeletion(c.BaseURL, row.RemoteID)
		if err != nil {
			return code(err)
		}
		if pending != "" {
			blocked = true
			result.OperationID, result.Code = pending, "cleanup_verification_pending"
			r.CleanupResults = append(r.CleanupResults, result)
			continue
		}
		decision, checkedLocal := local[row.RemoteID]
		if !remote.Sub2CleanupAfterRepair(ctx, row) || checkedLocal && decision != remote.Sub2LocalAbsent {
			result.Outcome, result.Code = "retained", "cleanup_relogin_not_failed"
			if decision == remote.Sub2RemoteChanged || checkedLocal && row.UpstreamStatus == http.StatusUnauthorized {
				result.Code = decision.RetentionCode()
			}
			r.CleanupResults = append(r.CleanupResults, result)
			continue
		}
		if decision == remote.Sub2LocalAbsent {
			result.RepairDecision = "local_absence"
		}
		candidates = append(candidates, candidate{i, len(r.CleanupResults)})
		if len(candidates) > p.CleanupLimit {
			result.Code = "cleanup_limit_deferred"
		} else if preview {
			result.Outcome, result.Code = "planned", "cleanup_planned"
		}
		r.CleanupResults = append(r.CleanupResults, result)
	}
	end := min(len(candidates), p.CleanupLimit)
	r.Planned = end
	if preview {
		if blocked {
			return "cleanup_verification_pending"
		}
		if unavailable {
			return "cleanup_evidence_unavailable"
		}
		if end < len(candidates) {
			return "cleanup_limit"
		}
		return "cleanup_plan_ready"
	}
	for n := 0; n < end; n++ {
		if err := s.current(ctx, r, c); err != nil {
			return code(err)
		}
		next := candidates[n]
		result := &r.CleanupResults[next.result]
		err = s.deleteSub2CleanupCandidate(ctx, p, c, r, result, observation.Records[next.observed])
		result.HTTPStatus = httpStatus(err)
		r.HTTPStatus = result.HTTPStatus
		switch {
		case err == nil:
			result.Outcome, result.Code = "deleted", "delete_confirmed"
		case errors.Is(err, remote.ErrSub2LocalChanged):
			result.Outcome, result.Code = "retained", "cleanup_local_changed"
		case errors.Is(err, remote.ErrSub2LocalUnavailable):
			result.Outcome, result.Code = "retained", "cleanup_local_unavailable"
		case errors.Is(err, remote.ErrNotOwned):
			result.Outcome, result.Code = "not_sent", "cleanup_account_changed"
		case errors.Is(err, remote.ErrUnsent):
			result.Outcome, result.Code = "not_sent", unsentDeletionCode(err)
		case managementRefused(code(err)):
			result.Outcome, result.Code = "rejected", code(err)
		case errors.Is(err, remote.ErrRejected):
			result.Outcome, result.Code = "rejected", "delete_rejected"
		default:
			result.Outcome, result.Code = "unknown", "delete_unknown"
		}
		// Only an individually vetoed, definitely unsent absence candidate
		// can release a slot. Delivery uncertainty and shared failures stop.
		released := result.RepairDecision == "local_absence" && errors.Is(err, remote.ErrUnsent) &&
			(errors.Is(err, remote.ErrSub2LocalChanged) || errors.Is(err, remote.ErrNotOwned))
		if released {
			if end < len(candidates) {
				r.CleanupResults[candidates[end].result].Code = "not_attempted"
				end++
			} else {
				r.Planned--
			}
		}
		cleanupTotals(r)
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		saved := commit(finish, s.runPath(r.Target, r.OperationID), *r)
		cancel()
		if saved != nil {
			return "local_commit_pending"
		}
		if err != nil && !released {
			return result.Code
		}
	}
	if r.Cleaned > 0 {
		if _, _, err := s.observe(ctx, "sub2api", p, c, r); err != nil {
			r.InspectionCode = code(err)
		}
	}
	if unavailable {
		return "cleanup_evidence_unavailable"
	}
	if blocked {
		return "cleanup_verification_pending"
	}
	if end < len(candidates) {
		return "cleanup_limit"
	}
	return "cleanup_complete"
}

func (s *Service) deleteSub2CleanupCandidate(ctx context.Context, p Policy, c Connection, r *Run, result *CleanupResult, row remote.Record) error {
	readCtx := inspectionContext(ctx)
	checkCtx := readCtx
	sourceChecked := p.SourceScope != SourceProject
	if !sourceChecked {
		// Even an unchanged account can lose project membership if an
		// upload marker appears on another row in the final listing.
		checkCtx = remote.WithObservationCheck(readCtx, func(live remote.Observation) error {
			items, _, err := s.repo.TargetActivity(readCtx, "sub2api", c.BaseURL)
			if err != nil {
				return ErrProjectUploads
			}
			scoped, err := s.scopeObservation(readCtx, "sub2api", p, c, live, items)
			if err != nil {
				return err
			}
			if selectedRemoteAccount(scoped.Records, row.RemoteID) == nil {
				return remote.ErrNotOwned
			}
			sourceChecked = true
			return nil
		})
	}
	beforeSend := func() error {
		if !sourceChecked {
			return remote.ErrNotOwned
		}
		return s.publishDeletionIntent(ctx, c, r, result)
	}
	return preflightError(checkCtx, c.Adapter.Delete(remote.WithBeforeSend(checkCtx, beforeSend), row))
}
