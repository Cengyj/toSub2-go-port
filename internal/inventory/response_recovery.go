package inventory

import (
	"context"
	"time"
)

// RecoverUploadRejection applies a conclusive rejection from the original
// durable parent response. The caller must first verify that response against
// the selected item and operation; an uncertain remote observation is not a
// rejection. This is deliberately separate from ordinary state transitions.
func (r *Repository) RecoverUploadRejection(ctx context.Context, expected Item, reason string) (Item, error) {
	if !UploadRejected(reason) {
		return Item{}, ErrInvalid
	}
	rec, err := r.recoveryIntent(ctx, expected, reason)
	if err != nil {
		return Item{}, err
	}
	i := rec.Item
	if i.State != "dispatching" && i.State != "upload_unknown" || !i.UploadAttempt(i.OperationID).Intent {
		return Item{}, ErrConflict
	}
	current := i.event(time.Time{}, i.State, i.Code)
	found := false
	for n := len(i.History) - 1; n >= 0; n-- {
		event := i.History[n]
		if !sameIntentIdentity(event, current) {
			break
		}
		if event.State == "dispatching" && event.Code == "upload_intent" {
			found = true
			break
		}
		if event.State != "upload_unknown" {
			break
		}
	}
	if !found {
		return Item{}, ErrConflict
	}
	if _, err := r.publishReceipt(ctx, i, Update{State: "available", Code: reason}); err != nil {
		return Item{}, err
	}
	return r.RecoverReceipt(ctx, i.ID, i.OperationID)
}

// RecoverCleanupRejection restores the exact upload preceding a conclusively
// rejected or unsent deletion. A prior local recovery may already have marked
// the deletion unknown; its original intent and parent response still agree.
// outcome is the durable parent response's original outcome, not a conclusion
// inferred from its reason: a storage error can mean a definite unsent request.
func (r *Repository) RecoverCleanupRejection(ctx context.Context, expected Item, outcome, reason string) (Item, error) {
	switch outcome {
	case "rejected":
		if !ManagementRejected(reason) && reason != "delete_rejected" {
			return Item{}, ErrInvalid
		}
	case "not_sent":
		if !unsent(reason, true) {
			return Item{}, ErrInvalid
		}
	default:
		return Item{}, ErrInvalid
	}
	rec, err := r.recoveryIntent(ctx, expected, reason)
	if err != nil {
		return Item{}, err
	}
	origin, ok := cleanupOrigin(rec.Item)
	if !ok {
		return Item{}, ErrConflict
	}
	if _, err := r.publishReceipt(ctx, rec.Item, Update{State: origin.State, Code: reason}); err != nil {
		return Item{}, err
	}
	return r.RecoverReceipt(ctx, expected.ID, expected.OperationID)
}

// ManagementRejected includes the legacy combined refusal and specific manager responses.
func ManagementRejected(reason string) bool {
	return reason == "management_unauthorized" || reason == "management_forbidden" || reason == "management_locked" || reason == "management_denied"
}

func (r *Repository) recoveryIntent(ctx context.Context, expected Item, reason string) (record, error) {
	if !operationPattern.MatchString(reason) {
		return record{}, ErrInvalid
	}
	rec, err := r.load(ctx, expected.ID)
	if err != nil {
		return record{}, err
	}
	i := rec.Item
	if !validClaim(i.Target, i.Instance, i.ConfigVersion, i.PolicyVersion, i.OperationID) || i.Binding == "" || !validID(i.Digest) ||
		i.Revision != expected.Revision || i.State != expected.State || !i.RemovalRequestedAt.IsZero() ||
		!sameIntentIdentity(i.event(time.Time{}, i.State, i.Code), expected.event(time.Time{}, expected.State, expected.Code)) {
		return record{}, ErrConflict
	}
	return rec, nil
}

func sameUploadIdentity(a, b Event) bool {
	return a.OperationID == b.OperationID && a.Generation == b.Generation && a.Target == b.Target && a.Instance == b.Instance &&
		a.ConfigVersion == b.ConfigVersion && a.PolicyVersion == b.PolicyVersion && a.Binding == b.Binding && a.Digest == b.Digest && a.RemoteID == b.RemoteID
}

func sameIntentIdentity(a, b Event) bool {
	return sameUploadIdentity(a, b) && a.CleanupOperationID == b.CleanupOperationID &&
		a.CleanupConfigVersion == b.CleanupConfigVersion && a.CleanupPolicyVersion == b.CleanupPolicyVersion
}

func cleanupOrigin(item Item) (Event, bool) {
	if item.State != "deleting" && item.State != "delete_unknown" || item.CleanupOperationID == "" {
		return Event{}, false
	}
	current := item.event(time.Time{}, item.State, item.Code)
	for n := len(item.History) - 1; n > 0; n-- {
		intent := item.History[n]
		if !sameIntentIdentity(intent, current) {
			break
		}
		if intent.State == "deleting" && intent.Code == "delete_intent" {
			prior := item.History[n-1]
			validState := prior.State == "accepted" || prior.State == "quota_pending" || prior.State == "verified"
			return prior, validState && sameUploadIdentity(prior, intent)
		}
		if intent.State != "delete_unknown" {
			break
		}
	}
	return Event{}, false
}
