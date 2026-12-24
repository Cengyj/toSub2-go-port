package inventory

import (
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
