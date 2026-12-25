package inventory

import (
	"context"
	"iter"

	"tosub2-go-port/internal/authmaterial"
)

// UploadAttempt describes one claim's delivery evidence. Result stays attached
// to that operation when material is paused, removed, restored or sent again.
// A delete changes the binding's status but cannot undo a saved upload.
type UploadAttempt struct {
	Result  Event
	Intent  bool
	origin  Event
	deleted bool
}

func (a *UploadAttempt) record(event, previous Event) {
	// Local material and queue operations retain the upload operation ID
	// in the item projection. They cannot change its delivery evidence.
	switch event.Code {
	case "LOCAL_REMOVAL_PENDING", "LOCAL_REMOVED", "LOCAL_RESTORE_PENDING", "LOCAL_MATERIAL_RESTORED", "PAUSED_BY_USER", "ENABLED_BY_USER":
		return
	}
	if event.State == "claimed" && event.Code == "CLAIMED" {
		a.origin = previous
	}
	if event.State == "deleted" {
		a.deleted = true
	}
	switch a.Result.State {
	case "", "claimed", "refreshing", "dispatching":
	case "upload_unknown", "quarantined":
		// A schema-1 management refusal can be conclusively restored
		// on read. The synthesized release is also evidence for its run.
		released := a.Result.State == "quarantined" && queueState(event.State) &&
			(event.Code == "management_denied" || event.Code == "management_locked") ||
			a.Result.State == "upload_unknown" && event.State == "upload_failed" && sameIntentIdentity(a.Result, event)
		if event.State != "accepted" && !released {
			return
		}
	case "accepted", "quota_pending", "verified":
		// A negative cleanup receipt restores the prior state using the
		// upload's ID. It is not a new acceptance or health observation.
		if event.CleanupOperationID != "" || previous.State == "deleting" || previous.State == "delete_unknown" ||
			event.State == a.Result.State || event.State != "verified" && event.State != "quota_pending" {
			return
		}
	default:
		return // A concluded failure belongs to this attempt only.
	}
	if event.UploadedAt.IsZero() {
		switch event.State {
		case "accepted":
			event.UploadedAt = event.At // legacy confirmation time
		case "verified", "quota_pending":
			event.UploadedAt, event.UploadTimeSource = a.Result.UploadedAt, a.Result.UploadTimeSource
		}
	}
	a.Result = event
	a.Intent = a.Intent || event.State == "dispatching"
}

// UploadAttempt reads one operation, including schema-1 journals that retained
// only the pre-claim event as evidence of the original queue choice.
func (i Item) UploadAttempt(operation string) UploadAttempt {
	var attempt UploadAttempt
	if operation != "" {
		var previous Event
		for _, event := range i.History {
			if event.OperationID == operation {
				attempt.record(event, previous)
			}
			previous = event
		}
	}
	return attempt
}

// Keep the common single operation local. Later operations may interleave
// with it, and must still be replayed in their original first-seen order.
func (i Item) targetAttempts(target, instance string) (UploadAttempt, []*UploadAttempt) {
	var first UploadAttempt
	var firstID string
	var others []*UploadAttempt
	byOperation := make(map[string]*UploadAttempt)
	for n := range i.History {
		event := &i.History[n]
		if !event.matchesTarget(target, instance) {
			continue
		}
		var previous Event
		if n > 0 {
			previous = i.History[n-1]
		}
		if firstID == "" {
			firstID = event.OperationID
		}
		if event.OperationID == firstID {
			first.record(*event, previous)
			continue
		}
		a := byOperation[event.OperationID]
		if a == nil {
			a = new(UploadAttempt)
			byOperation[event.OperationID] = a
			others = append(others, a)
		}
		a.record(*event, previous)
	}
	return first, others
}

func (e *Event) matchesTarget(target, instance string) bool {
	return e.OperationID != "" && e.Target == target && (instance == "" || e.Instance == instance)
}

// TargetUses returns the last binding evidence for each operation, newest
// operation first. Historical ownership includes claims and deleted bindings.
func (i Item) TargetUses(target, instance string, includeHistorical bool) iter.Seq[Event] {
	return func(yield func(Event) bool) {
		first, others := i.targetAttempts(target, instance)
		if len(others) == 0 && first.Result.State == "" {
			return
		}
		var filename string
		// A single operation cannot supersede a previous file.
		if len(others) > 0 && target == "cpa" && !includeHistorical {
			filename = authmaterial.EmailFilename(i.Email)
		}
		replaced := make(map[string]bool)
		for n := len(others); n >= 0; n-- {
			attempt := &first
			if n > 0 {
				attempt = others[n-1]
			}
			e := attempt.Result
			// A confirmed replacement or deletion supersedes earlier uses of
			// that one file. Unanswered writes leave the preceding file possible.
			if filename != "" && e.RemoteID == filename {
				if replaced[e.Instance] {
					continue
				}
				if attempt.deleted || e.State == "accepted" || e.State == "verified" || e.State == "quota_pending" {
					replaced[e.Instance] = true
				}
			}
			if attempt.deleted && !includeHistorical {
				continue
			}
			switch e.State {
			case "claimed":
				if !includeHistorical {
					continue
				}
			case "quarantined":
				if e.RemoteID == "" {
					continue
				}
			case "dispatching", "upload_unknown", "accepted", "verified", "quota_pending", "existing":
			default:
				continue
			}
			if !yield(e) {
				return
			}
		}
	}
}

// VisitUploadIdentities rechecks the latest local evidence before creating
// a remote entry. No scoped copy, sorting or material access is needed.
func (r *Repository) VisitUploadIdentities(ctx context.Context, visit func(email, user, workspace string)) error {
	rows, err := r.scanRecords(ctx)
	if err != nil {
		return err
	}
	TargetStock{local: rows}.VisitUploadIdentities(visit)
	return ctx.Err()
}

// VisitUploadIdentities projects vetoes for replenishment from the whole
// validated scan. Activity remains scoped to the original target for receipt
// reconciliation, capacity, and cleanup.
func (s TargetStock) VisitUploadIdentities(visit func(email, user, workspace string)) {
	s.each(func(i *Item) {
		if !i.hasUploadEvidence() {
			return
		}
		if i.UserID != "" && i.Workspace != "" {
			visit(i.Email, i.UserID, i.Workspace)
		} else if i.Email != "" {
			// An incomplete legacy identity can only reserve its own mailbox.
			visit(i.Email, "", "")
		}
	})
}

func (i *Item) hasUploadEvidence() bool {
	// The current projection can predate the journal. Legacy account
	// transfers also leave entries without a target or operation ID.
	legacy := func(code string) bool { return code == "LEGACY_UPLOAD_SAVED" || code == "LEGACY_UPLOAD_INTENT" }
	if legacy(i.Code) || uploadVeto(i.State) {
		return true
	}

	// A save is permanent. Only outstanding writes need tracking, even
	// when local removal, retries and different destinations interleave.
	// Refer to immutable events instead of copying a journal per attempt.
	type operation struct {
		target, instance, id       string
		generation, config, policy int64
	}
	pending := make(map[operation]*Event)
	for n := range i.History {
		e := &i.History[n]
		if legacy(e.Code) {
			return true
		}
		if e.OperationID == "" || e.Target != "sub2api" && e.Target != "cpa" {
			continue
		}
		key := operation{e.Target, e.Instance, e.OperationID, e.Generation, e.ConfigVersion, e.PolicyVersion}
		switch e.State {
		case "accepted", "verified", "quota_pending":
			return true
		case "dispatching", "upload_unknown":
			pending[key] = e
		default:
			if intent := pending[key]; intent != nil && e.settlesUnsuccessfulUpload(intent) {
				delete(pending, key)
			}
		}
	}
	return len(pending) != 0
}

func (e *Event) settlesUnsuccessfulUpload(intent *Event) bool {
	switch {
	case e.State == "upload_failed":
		// Recovery records a definite negative receipt under its original
		// binding before restoring the previous queue state.
		return sameIntentIdentity(*intent, *e) && (UploadRejected(e.Code) || unsent(e.Code, false))
	case intent.State != "dispatching":
		return false
	case queueState(e.State):
		// A direct release restores the pre-claim binding and digest.
		return UploadRejected(e.Code) || unsent(e.Code, false)
	case e.State == "quarantined":
		// An ambiguous quarantine after dispatch is still outstanding.
		return sameIntentIdentity(*intent, *e) && UploadRejected(e.Code)
	}
	return false
}

func uploadVeto(state string) bool {
	switch state {
	case "accepted", "quota_pending", "verified", "dispatching", "upload_unknown":
		return true
	}
	return false
}
