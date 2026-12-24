package replenish

import (
	"context"
	"time"

	"tosub2-go-port/internal/inventory"
)

// An old restart recounted only this run's claims. That both omitted prior
// holds and counted earlier Sub2API saves that no longer required listing
// evidence. Limit the compatibility scan to that exact persisted recount.
// The normal "started" checkpoint has its original reconciliation intact.
func (s *Service) repairLegacySub2Pending(ctx context.Context, r *Run) error {
	check, o := r.UploadReadback, r.Observation
	if r.Code != "interrupted_check_receipts" || r.Target != "sub2api" || check == nil || r.Schema != 1 ||
		r.Action != "execute" && r.Action != "automatic" && r.Action != "auto-maintain" ||
		r.PolicySnapshot == nil || o == nil || !o.Complete || !o.IdentitiesRedacted || !o.CountComplete || o.CountBasis != "eligible_oauth_records" ||
		r.PendingOverlap != 0 || len(r.Claims) == 0 || len(r.Results) != len(r.Claims) || s.repo == nil {
		return nil
	}
	last := len(r.Claims) - 1
	if r.Claims[last] != check.ClaimRef || r.Results[last].Outcome != "unknown" {
		return nil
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
			return nil
		}
	}
	previous := 0
	for n, row := range r.Results {
		if row.ID != r.Claims[n].ID || row.OperationID != r.Claims[n].OperationID {
			return nil
		}
		if n == last {
			break
		}
		switch row.Outcome {
		case "saved":
			if row.State != "verified" {
				previous++
			}
		case "rejected", "not_sent":
		default:
			return nil
		}
	}
	if r.Pending != pending+previous {
		return nil
	}
	attempt, err := s.repo.ReadUploadAttempt(ctx, check.ID, check.OperationID)
	if err != nil || !attempt.Intent || attempt.Result.Instance == "" || !r.matchesAttempt(check.ClaimRef, attempt.Result) ||
		attempt.Result.Generation != check.Generation {
		return ErrStorage
	}
	// Legacy inventory deletions were counted independently, without a
	// ReceiptCheck row. A later resolution cannot rewrite the original run.
	instance := attempt.Result.Instance
	items, _, err := s.repo.TargetActivity(ctx, r.Target, instance)
	if err != nil {
		return ErrStorage
	}
	// The inventory snapshot preceded the final claim. A local removal
	// or a different target's claim can interleave despite the target lock.
	// In the absence of a legacy claim event, the result is a looser bound.
	until := attempt.Result.At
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
	pending += len(r.ReceiptChecks)
	for n := range items {
		if held, uncertain := legacyDeletionAt(&items[n], instance, r.At, until); uncertain {
			// Keep ambiguous totals open rather than publishing a false success.
			return ErrStorage
		} else if held {
			pending++
		}
	}
	r.Pending = pending
	return nil
}

// Replay the item's full projection. A tombstone retains the former
// remote state, and a subsequent claim can move the item to another target.
// If the answer changed within the possible snapshot window, the old
// checkpoint cannot establish which state was counted.
func legacyDeletionAt(item *inventory.Item, instance string, start, end time.Time) (held, uncertain bool) {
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

// Older interrupted journals could refresh just the advance reservation
// from a later inventory observation. Treat that one projection as a copy of
// the raw response for validation only. The original journal, including both
// points in time, is retained. All identity and uniqueness checks still apply.
func (s *Service) alignLegacyAdvance(ctx context.Context, r *Run, claim ClaimRef, e inventory.Event) {
	if r.Code != "interrupted_check_receipts" || r.UploadReadback == nil || r.UploadReadback.ClaimRef != claim ||
		len(r.Results) == 0 || len(r.Claims) == 0 || r.Claims[len(r.Claims)-1] != claim || e.Generation != claim.Generation ||
		e.Binding == "" || e.Digest == "" || e.RemoteID == "" || deliveryOutcome(e.State, e.Code) != "saved" {
		return
	}
	raw := r.Results[len(r.Results)-1]
	if raw.ID != claim.ID || raw.OperationID != claim.OperationID || raw.Outcome != "unknown" || raw.Code != "upload_result_unknown" ||
		raw.RemoteID != "" || raw.State != "upload_unknown" && raw.State != "unconfirmed" {
		return
	}
	for i := range r.AdvanceUploads {
		if r.AdvanceUploads[i].Source == "account" {
			continue
		}
		a := &r.AdvanceUploads[i]
		confirmed := a.State == "accepted" && (a.Code == "remote_binding_confirmed" || a.Code == "local_commit_pending")
		// A subsequent CPA observation can already have advanced the same
		// binding to a health or quota result. Neither one is an HTTP reply.
		health := r.Target == "cpa" && (a.State == "verified" && a.Code == "remote_verified" || a.State == "quota_pending" && a.Code == "remote_quota_pending")
		if a.ID == claim.ID && a.OperationID == claim.OperationID && a.Outcome == "saved" && a.RemoteID == e.RemoteID && (confirmed || health) &&
			s.provedAdvanceProjection(ctx, a, &e) {
			a.UploadResult = raw
		}
	}
}

// Health can have moved on by the time the owner restarts. Accept a
// different projection only if this exact upload's own journal records it.
func (s *Service) provedAdvanceProjection(ctx context.Context, a *AdvanceUpload, current *inventory.Event) bool {
	code := a.Code
	if code == "local_commit_pending" {
		// A failed second read used to keep the destination but mask the
		// original confirmation. The warning alone proves nothing.
		code = "remote_binding_confirmed"
	}
	if current.State == a.State && current.Code == code {
		return true
	}
	item, err := s.repo.Get(ctx, a.ID)
	if err != nil {
		return false
	}
	for n := range item.History {
		e := &item.History[n]
		if e.OperationID == current.OperationID && e.Generation == current.Generation && e.Target == current.Target &&
			e.Instance == current.Instance && e.ConfigVersion == current.ConfigVersion && e.PolicyVersion == current.PolicyVersion &&
			e.Binding == current.Binding && e.Digest == current.Digest && e.RemoteID == current.RemoteID && e.State == a.State && e.Code == code {
			return true
		}
	}
	return false
}
