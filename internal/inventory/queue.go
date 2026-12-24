package inventory

import (
	"slices"
	"time"
)

// Visit the current activity rows, including any in-place receipt recoveries,
// together with the unchanged local rows from the same validated scan.
func (s TargetStock) each(visit func(*Item)) {
	for i := range s.Activity {
		visit(&s.Activity[i])
	}
	for _, row := range s.local {
		visit(&row.Item)
	}
}

func (s TargetStock) Counts() (total, pending, paused int) {
	s.each(func(i *Item) {
		if !i.RemovedAt.IsZero() {
			return
		}
		total++
		switch i.State {
		case "paused":
			paused++
		case "pending":
			pending++
		}
	})
	return
}

// QueueEntry is a read-only reference into a single validated scan.
type QueueEntry struct{ item *Item }

func (s TargetStock) Queue() []QueueEntry {
	q := make([]QueueEntry, 0, s.Len())
	s.each(func(i *Item) {
		if (i.State == "available" || i.State == "needs_update") && i.RemovalRequestedAt.IsZero() && i.RemovedAt.IsZero() {
			q = append(q, QueueEntry{i})
		}
	})
	slices.SortFunc(q, func(a, b QueueEntry) int { return a.item.CompareCandidate(b.item) })
	return q
}

func (q QueueEntry) ID() string { return q.item.ID }

func (q QueueEntry) Selection() Selection {
	return Selection{ID: q.item.ID, Revision: q.item.Revision}
}

// ClaimCandidate validates these fields and reloads every other field from
// the live item under its lease. Do not disclose any cached mutable slices.
func (q QueueEntry) ClaimVersion() Item {
	return Item{ID: q.item.ID, Revision: q.item.Revision, Generation: q.item.Generation}
}

func (q QueueEntry) Identity() (email, user, workspace string) {
	return q.item.Email, q.item.UserID, q.item.Workspace
}

func (q QueueEntry) Eligibility(target string, allowRefresh bool, now time.Time) (state, reason string) {
	i := q.item
	if i.CanPlan(target, allowRefresh, now) {
		return i.State, ""
	}
	switch {
	case !slices.Contains(i.Compatible, target):
		reason = "target_incompatible"
	case i.ScopedReferences && !i.UseTargetSettings:
		reason = "source_mapping_required"
	case i.UserID == "":
		reason = "user_identity_unknown"
	default:
		reason = "authorization_expired"
	}
	return i.State, reason
}
