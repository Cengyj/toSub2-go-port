package inventory

import (
	"context"
	"errors"
	"time"
)

// UploadRejected identifies definitive upload refusals, including management access errors.
func UploadRejected(code string) bool {
	return ManagementRejected(code) || code == "upload_rejected" || code == "upload_bad_request" ||
		code == "upload_unprocessable" || code == "upload_rate_limited"
}

// After an intent is durable, only the final configuration fence, local
// persistence or a definitely unsent transport attempt can release it.
// Unknown reasons, plans and health observations leave it pending.
func unsent(code string, cleanup bool) bool {
	switch code {
	case "paused", "run_timeout", "revision_changed", "policy_unreadable", "automatic_target_changed", "automatic_target_unreadable",
		"local_write_failed", "local_commit_pending", "inventory_conflict", "inventory_unavailable", "upload_unsent":
		return true
	case "delete_unsent", "cleanup_account_changed":
		return cleanup
	case "identity_conflict", "cpa_filename_conflict", "gap_rechecked":
		return !cleanup
	}
	return false
}

func validReceiptUpdate(intent Event, u Update) bool {
	// A reply cannot change the request that it purports to settle.
	if u != (Update{State: u.State, Code: u.Code, RemoteID: u.RemoteID}) {
		return false
	}
	if intent.CleanupOperationID != "" {
		if u.RemoteID != "" {
			return false
		}
		switch u.State {
		case "deleted":
			return u.Code == "cleanup_accepted" || u.Code == "absence_confirmed"
		case "accepted", "quota_pending", "verified":
			return ManagementRejected(u.Code) || u.Code == "delete_rejected" || unsent(u.Code, true)
		}
		return false
	}
	switch u.State {
	case "accepted":
		return (u.Code == "remote_accepted" || u.Code == "remote_binding_confirmed") &&
			u.RemoteID != "" && validReference(u.RemoteID) && (intent.RemoteID == "" || intent.RemoteID == u.RemoteID)
	case "available":
		return u.RemoteID == "" && (UploadRejected(u.Code) || unsent(u.Code, false))
	}
	return false
}

// receiptOrigin binds a pending response to one intent and the exact state
// which a negative response may restore. An operation can be historical when
// a subsequent claim or local removal already owns the item projection.
func (i *Item) receiptOrigin(pending Event) (Event, bool) {
	if !validClaim(pending.Target, pending.Instance, pending.ConfigVersion, pending.PolicyVersion, pending.OperationID) ||
		pending.Generation < 1 || pending.Binding == "" || !validReference(pending.Binding) || !validID(pending.Digest) || !validReference(pending.RemoteID) {
		return Event{}, false
	}
	cleanup := pending.CleanupOperationID != ""
	if cleanup {
		if pending.State != "deleting" && pending.State != "delete_unknown" || pending.RemoteID == "" ||
			!operationPattern.MatchString(pending.CleanupOperationID) || pending.CleanupConfigVersion < 0 || pending.CleanupPolicyVersion < 0 {
			return Event{}, false
		}
	} else if pending.State != "dispatching" && pending.State != "upload_unknown" || pending.CleanupConfigVersion != 0 || pending.CleanupPolicyVersion != 0 {
		return Event{}, false
	}

	claim, intent := -1, -1
	for n := range i.History {
		e := &i.History[n]
		if cleanup {
			if e.CleanupOperationID != pending.CleanupOperationID || e.State != "deleting" {
				continue
			}
			if e.Code != "delete_intent" {
				return Event{}, false
			}
		} else {
			if e.OperationID != pending.OperationID {
				continue
			}
			if e.State == "claimed" && e.Code == "CLAIMED" {
				if claim >= 0 || n == 0 || e.Generation < 1 || e.Target != pending.Target || e.Instance != pending.Instance ||
					e.ConfigVersion != pending.ConfigVersion || e.PolicyVersion != pending.PolicyVersion ||
					e.Generation != i.History[n-1].Generation || e.Generation > pending.Generation {
					return Event{}, false
				}
				claim = n
			}
			if e.State != "dispatching" {
				continue
			}
			// A confirmed rotation can advance the generation between the
			// original claim and dispatch. Check the one actually sent.
			if e.Code != "upload_intent" && e.Code != "intent" || claim < 0 ||
				i.History[n-1].State != "claimed" || i.History[n-1].Generation != pending.Generation {
				return Event{}, false
			}
		}
		if intent >= 0 || n == 0 || !sameIntentIdentity(*e, pending) {
			return Event{}, false
		}
		intent = n
	}
	if intent < 0 {
		return Event{}, false
	}
	if i.OperationID == pending.OperationID && i.CleanupOperationID == pending.CleanupOperationID &&
		(i.State == "dispatching" || i.State == "upload_unknown" || i.State == "deleting" || i.State == "delete_unknown") {
		last := i.History[len(i.History)-1]
		if last.State != i.State || !sameIntentIdentity(last, pending) ||
			!sameIntentIdentity(i.event(time.Time{}, i.State, i.Code), pending) {
			return Event{}, false
		}
	}
	if cleanup {
		prior := i.History[intent-1]
		validState := prior.State == "accepted" || prior.State == "quota_pending" || prior.State == "verified"
		return prior, validState && sameUploadIdentity(prior, pending)
	}
	origin := i.History[claim-1]
	return origin, queueState(origin.State) || manualClaimable(origin.State)
}

// HasCleanupIntent checks whether the current item owns one pending deletion.
// Callers still verify the parent operation and response before settlement.
func (i *Item) HasCleanupIntent() bool {
	if i.CleanupOperationID == "" || !i.RemovalRequestedAt.IsZero() || i.State != "deleting" && i.State != "delete_unknown" {
		return false
	}
	_, ok := i.receiptOrigin(i.event(time.Time{}, i.State, i.Code))
	return ok
}

// Each outcome has its own immutable path. Looking up only the success path
// can silently choose a winner after a conflicting restore or partial copy.
func (r *Repository) pendingReceipt(ctx context.Context, item *Item, event Event) (receipt, Event, error) {
	origin, ok := item.receiptOrigin(event)
	if !ok {
		return receipt{}, Event{}, ErrConflict
	}
	states := []string{"accepted", "available"}
	if event.CleanupOperationID != "" {
		states = []string{"deleted", "accepted", "quota_pending", "verified"}
	}
	var found receipt
	for _, state := range states {
		ev, err := r.readOutcome(ctx, item.ID, event, state)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return receipt{}, Event{}, err
		}
		if found.Schema != 0 || event.CleanupOperationID != "" && state != "deleted" && state != origin.State {
			return receipt{}, Event{}, ErrConflict
		}
		found = ev
	}
	if found.Schema == 0 {
		return receipt{}, origin, ErrNotFound
	}
	return found, origin, nil
}

func (ev receipt) uploadClock(fallback time.Time) (time.Time, string) {
	if ev.ConfirmedAt.IsZero() {
		if fallback.IsZero() {
			return time.Time{}, ""
		}
		return fallback, "confirmation"
	}
	if ev.Update.Code == "remote_accepted" {
		return ev.ConfirmedAt, "receipt"
	}
	return ev.ConfirmedAt, "confirmation"
}
