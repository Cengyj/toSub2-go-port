package inventory

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestSelectionsBindReviewedStateBeforeChange(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	item := importItem(t, r, 74)
	stale := Selection{ID: item.ID, Revision: item.Revision, ExpectedState: "paused"}
	if item.State == "paused" {
		t.Fatal("fixture already paused")
	}
	if changes, err := r.Activate(ctx, []Selection{stale}, false); err != nil || changes[0].Code != "STATE_CONFLICT" {
		t.Fatal(changes, err)
	}
	pick := stale
	pick.ExpectedState = item.State
	if changes, err := r.Activate(ctx, []Selection{pick}, false); err != nil || changes[0].Code != "PAUSED_BY_USER" {
		t.Fatal(changes, err)
	}
	item, err := r.Get(ctx, item.ID)
	if err != nil || item.State != "paused" {
		t.Fatal(err)
	}
	pick.Revision = item.Revision
	pick.ExpectedState = "not a state"
	if _, err := r.Remove(ctx, []Selection{pick}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := r.ClaimSelected(ctx, "cpa", instance, 1, 1, "invalid", pick); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	pick.ExpectedState = "paused"
	if changes, err := r.Remove(ctx, []Selection{pick}); err != nil || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatal(changes, err)
	}
}

func TestRemovalReceiptOnlyAcknowledgesCurrentRemoval(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	item := importItem(t, r, 74)
	first := Selection{ID: item.ID, Revision: item.Revision, ExpectedState: item.State}
	check := func(pick Selection, want string) Change {
		t.Helper()
		rows, err := r.Remove(ctx, []Selection{pick})
		if err != nil || len(rows) != 1 || rows[0].Code != want {
			t.Fatalf("removal from revision %d: wanted %s, got %+v, %v", pick.Revision, want, rows, err)
		}
		return rows[0]
	}
	done := check(first, "LOCAL_REMOVED")
	if done.Revision != first.Revision+2 {
		t.Fatal("removal must publish one intent and one completion")
	}
	r = New(filepath.Dir(filepath.Dir(r.root)), p)
	check(first, "LOCAL_REMOVED")
	resume := first
	resume.Revision++
	check(resume, "LOCAL_REMOVED")
	future := first
	future.Revision = done.Revision + 1
	check(future, "REVISION_CONFLICT")
	wrong := first
	wrong.ExpectedState = "paused"
	check(wrong, "STATE_CONFLICT")
	batch, err := r.Import(ctx, "restore-original", []File{wrapped(account(74))})
	if err != nil || batch.Status != "complete" {
		t.Fatal("restore", err)
	}
	restored, err := r.Get(ctx, item.ID)
	if err != nil || restored.State != first.ExpectedState || restored.Revision <= done.Revision {
		t.Fatal("expected a newer copy in the same state", err)
	}
	second := Selection{ID: item.ID, Revision: restored.Revision, ExpectedState: restored.State}
	last := check(second, "LOCAL_REMOVED")
	check(first, "REVISION_CONFLICT")
	check(resume, "REVISION_CONFLICT")
	first.ExpectedState = ""
	check(first, "REVISION_CONFLICT")
	if replay := check(second, "LOCAL_REMOVED"); replay != last {
		t.Fatal("second completion changed on replay")
	}
}

func TestRemovalReceiptMatchesInterruptedReimportIntent(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	item := importItem(t, r, 49)
	if change := removeItem(t, r, item); change.Code != "LOCAL_REMOVED" {
		t.Fatal(change)
	}
	p.failSealAt.Store(p.sealCalls.Load() + 1)
	batch, err := r.Import(ctx, "restore-incomplete", []File{wrapped(account(49))})
	if err != nil || batch.Results[0].Status != "save_pending" {
		t.Fatal("expected interrupted reimport", err)
	}
	pending, err := r.Get(ctx, item.ID)
	if err != nil || pending.State != "save_pending" {
		t.Fatal(err)
	}
	pick := Selection{ID: item.ID, Revision: pending.Revision, ExpectedState: pending.State}
	for range 2 {
		rows, err := r.Remove(ctx, []Selection{pick})
		if err != nil || rows[0].Code != "LOCAL_REMOVED" || rows[0].State != item.State {
			t.Fatalf("the intent state is distinct from the restored state: %+v %v", rows, err)
		}
	}
	pick.ExpectedState = item.State
	if rows, err := r.Remove(ctx, []Selection{pick}); err != nil || rows[0].Code != "STATE_CONFLICT" {
		t.Fatal("matched the final state instead of the removal intent", rows, err)
	}
}
