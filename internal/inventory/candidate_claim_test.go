package inventory

import (
	"context"
	"errors"
	"testing"
)

// Keep this interface assertion in the regression test so the original API
// fails with the missing behavior, rather than a compile failure.
type candidateClaimer interface {
	ClaimCandidate(context.Context, string, string, int64, int64, string, Item, bool) (Item, error)
}

func reviewedClaimer(t *testing.T, r *Repository) candidateClaimer {
	t.Helper()
	c, ok := any(r).(candidateClaimer)
	if !ok {
		t.Fatal("automatic claim cannot claim the candidate reviewed by the shared planner")
	}
	return c
}

func TestAutomaticClaimUsesReviewedCandidate(t *testing.T) {
	r, p := setup(t)
	first, second := importItem(t, r, 1), importItem(t, r, 2)
	c := reviewedClaimer(t, r)
	reads := p.openCalls.Load()
	got, err := c.ClaimCandidate(t.Context(), "cpa", instance, 1, 1, "reviewed-second", second, false)
	if err != nil || got.ID != second.ID || got.State != "claimed" {
		t.Fatal("claim did not follow reviewed candidate", got.ID, err)
	}
	untouched, err := r.Get(t.Context(), first.ID)
	if err != nil || untouched.State != "available" || p.openCalls.Load() != reads+1 {
		t.Fatal("claim read or consumed an unrelated grant", untouched.State, err)
	}
}

func TestAutomaticClaimRechecksSnapshotBeforeOpeningMaterial(t *testing.T) {
	for _, change := range []string{"revision", "generation", "paused", "busy"} {
		t.Run(change, func(t *testing.T) {
			r, p := setup(t)
			item := importItem(t, r, 1)
			c := reviewedClaimer(t, r)
			snapshot := item
			switch change {
			case "revision":
				snapshot.Revision++
			case "generation":
				snapshot.Generation++
			case "paused":
				if _, err := r.Activate(t.Context(), []Selection{{ID: item.ID, Revision: item.Revision}}, false); err != nil {
					t.Fatal(err)
				}
			case "busy":
				release, err := r.lock("item/" + item.ID)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			reads := p.openCalls.Load()
			_, err := c.ClaimCandidate(t.Context(), "cpa", instance, 1, 1, "reviewed-first", snapshot, false)
			if !errors.Is(err, ErrConflict) || p.openCalls.Load() != reads {
				t.Fatal("changed candidate opened material or was claimed", err)
			}
		})
	}
}
