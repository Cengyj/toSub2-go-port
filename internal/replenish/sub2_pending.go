package replenish

import (
	"context"
	"time"

	"tosub2-go-port/internal/inventory"
)

// A completed, redacted Sub2API listing accounts for every visible save.
// On recovery only the unanswered dispatch, prior receipt checks and
// outstanding deletions can still occupy slots. Never rewrite conflicting
// counters to authorize another dispatch or publish a false completion.
func (s *Service) verifySub2Pending(ctx context.Context, r *Run) error {
	check, o := r.UploadReadback, r.Observation
	if r.Code != "interrupted_check_receipts" || r.Target != "sub2api" || check == nil ||
		o == nil || !o.Complete || !o.IdentitiesRedacted || !o.CountComplete || o.CountBasis != "eligible_oauth_records" ||
		len(r.AccountAttempts) != 0 {
		return nil
	}
	if s.repo == nil || len(r.Claims) == 0 || len(r.Results) != len(r.Claims) || r.Claims[len(r.Claims)-1] != check.ClaimRef {
		return ErrStorage
	}
	pending := 0
	if check.Code != "remote_binding_confirmed" {
		pending++
	}
	if r.CleanupStage != nil {
		pending += r.CleanupStage.Pending
	}
	for _, hold := range r.ReceiptChecks {
		if hold.State != "pending" || hold.Code != "upload_result_unknown" {
			return ErrStorage
		}
		pending++
	}
	if r.Pending < pending {
		return ErrStorage
	}
	attempt, err := s.repo.ReadUploadAttempt(ctx, check.ID, check.OperationID)
	if err != nil || !attempt.Intent || attempt.Result.Instance == "" || !r.matchesAttempt(check.ClaimRef, attempt.Result) ||
		attempt.Result.Generation != check.Generation {
		return ErrStorage
	}
	// An unresolved inventory deletion has no upload ReceiptCheck.
	// Its state at reconciliation matters even after a later resolution.
	instance := attempt.Result.Instance
	items, _, err := s.repo.TargetActivity(ctx, r.Target, instance)
	if err != nil {
		return ErrStorage
	}
	// The inventory snapshot preceded the final claim. A local removal
	// or a different target's claim can interleave despite the target lock.
	var until time.Time
	for n := range items {
		if items[n].ID != check.ID {
			continue
		}
		for _, e := range items[n].History {
			if e.OperationID == check.OperationID && e.State == "claimed" && e.Code == "CLAIMED" {
				until = e.At
				break
			}
		}
		break
	}
	if until.IsZero() {
		return ErrStorage
	}
	for n := range items {
		if held, uncertain := deletionAtReconciliation(&items[n], instance, r.At, until); uncertain {
			// Keep ambiguous totals open rather than publishing a false success.
			return ErrStorage
		} else if held {
			pending++
		}
	}
	if r.Pending != pending {
		return ErrStorage
	}
	return nil
}

// Replay the item's full projection. A tombstone retains the former
// remote state, and a subsequent claim can move the item to another target.
// If the answer changed within the possible snapshot window, the old
// checkpoint cannot establish which state was counted.
func deletionAtReconciliation(item *inventory.Item, instance string, start, end time.Time) (held, uncertain bool) {
	var previous time.Time
	var ambiguous, seen bool
	for n := range item.History {
		e := &item.History[n]
		deleting := e.Target == "sub2api" && e.Instance == instance &&
			(e.State == "deleting" || e.State == "delete_unknown")
		seen = seen || deleting
		active := deleting && e.Code != "LOCAL_REMOVAL_PENDING" && e.Code != "LOCAL_REMOVED"
		ambiguous = ambiguous || e.At.IsZero() || e.At.Before(previous)
		previous = e.At
		if e.At.Before(start) {
			held = active
		} else if !e.At.After(end) && active != held {
			ambiguous = true
		}
	}
	if !seen && item.Target == "sub2api" && item.Instance == instance &&
		(item.State == "deleting" || item.State == "delete_unknown") {
		return false, true
	}
	return held, seen && (ambiguous || start.IsZero() || end.Before(start))
}
