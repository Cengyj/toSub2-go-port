package inventory

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestManualSelectionChecksRevisionAndScopedReferences(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	other := importItem(t, r, 1)
	enableItem(t, r, other)
	a := account(2)
	a["group_ids"] = []int{123}
	b, err := r.Import(ctx, "scoped", []File{wrapped(a)})
	if err != nil || b.Status != "complete" {
		t.Fatal(b, err)
	}
	i, err := r.Get(ctx, b.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	selection := Selection{ID: i.ID, Revision: i.Revision - 1}
	claim := func() (Item, error) { return r.ClaimSelected(ctx, "sub2api", instance, 21, 3, "send-one", selection) }
	reads := protector.openCalls.Load()
	got, err := claim()
	if !errors.Is(err, SelectionError("revision_conflict")) || got.ID != i.ID || got.Revision != i.Revision {
		t.Fatal("stale selection", got, err)
	}
	selection.Revision = i.Revision
	if _, err = claim(); !errors.Is(err, SelectionError("source_mapping_required")) || protector.openCalls.Load() != reads {
		t.Fatal("mapping check should precede material access", err)
	}
	selection.UseTargetSettings = true
	got, err = claim()
	if err != nil || got.ID != i.ID || got.Target != "sub2api" || got.OperationID != "send-one" ||
		got.State != "claimed" || got.ConfigVersion != 21 || got.PolicyVersion != 3 || protector.openCalls.Load() != reads+1 {
		t.Fatal("wrong selected grant or binding", got, err)
	}
	got = move(t, r, got, Update{State: "available", Code: "account_busy"})
	if got.State != "pending" || got.UseTargetSettings || !got.EnabledAt.IsZero() {
		t.Fatal("manual upload changed activation or future mapping", got)
	}
	selection.Revision, selection.UseTargetSettings = got.Revision, false
	if _, err = claim(); !errors.Is(err, SelectionError("source_mapping_required")) {
		t.Fatal("the previous operation's consent was reused", err)
	}
	if got = take(t, r, "first-auto"); got.ID != other.ID {
		t.Fatal("another grant was consumed instead of the selection")
	}
}

func TestManualClaimRestoresOriginalQueueAfterRestart(t *testing.T) {
	for _, tc := range []struct{ origin, release, reason, want string }{
		{"pending", "available", "claim_recovered", "pending"},
		{"paused", "available", "claim_recovered", "paused"},
		{"available", "available", "claim_recovered", "available"},
		{"pending", "paused", "quality_gate_blocked", "pending"},
		{"paused", "needs_update", "authorization_expired", "paused"},
		{"available", "needs_update", "authorization_expired", "needs_update"},
	} {
		t.Run(tc.origin+"-"+tc.release, func(t *testing.T) {
			r, p := setup(t)
			ctx := t.Context()
			item := importItem(t, r, 11)
			if tc.origin != "pending" {
				c, err := r.Activate(ctx, []Selection{{ID: item.ID, Revision: item.Revision}}, tc.origin == "available")
				if err != nil || c[0].State != tc.origin {
					t.Fatal(c, err)
				}
				item.Revision = c[0].Revision
			}
			i, err := r.ClaimSelected(ctx, "cpa", instance, 1, 0, "manual", Selection{ID: item.ID, Revision: item.Revision})
			if err != nil {
				t.Fatal(err)
			}
			i = move(t, r, i, Update{State: "claimed", Code: "quality_probe_started"})
			restart := New(filepath.Dir(filepath.Dir(r.root)), p)
			rec, err := restart.load(ctx, i.ID)
			if err != nil || rec.Schema != 2 || rec.ManualClaimFrom != tc.origin {
				t.Fatal("manual claim is missing downgrade protection", rec.Schema, rec.ManualClaimFrom, err)
			}
			if _, err = restart.Transition(ctx, i.ID, i.OperationID, Update{State: "refreshing", Code: "refresh_intent"}); !errors.Is(err, ErrConflict) {
				t.Fatal("manual claim permitted a refresh", err)
			}
			i = move(t, restart, i, Update{State: tc.release, Code: tc.reason})
			if i.State != tc.want || i.Code != tc.reason {
				t.Fatal("unsent release after restart", i.State, i.Code)
			}
			rec, err = restart.load(ctx, i.ID)
			if err != nil || rec.Schema != 1 || rec.ManualClaimFrom != "" {
				t.Fatal("completed claim cannot be read by the prior release", rec.Schema, err)
			}
			_, err = restart.Claim(ctx, "sub2api", instance, 1, 1, "automatic", true)
			if (err == nil) != (tc.origin == "available") || err != nil && !errors.Is(err, ErrEmpty) {
				t.Fatal("unexpected automatic eligibility", err)
			}
		})
	}
}

func TestManualSelectionExpiredAndUnreadable(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 21)
	sel := Selection{ID: i.ID, Revision: i.Revision}
	r.clock = func() time.Time { return i.ExpiresAt }
	if got, err := r.ClaimSelected(ctx, "cpa", instance, 1, 1, "expired", sel); !errors.Is(err, SelectionError("authorization_expired")) || got.State != "pending" {
		t.Fatal("expired pending grant was enrolled", got.State, err)
	}
	if _, err := r.Claim(ctx, "sub2api", instance, 1, 1, "auto-refresh", true); !errors.Is(err, ErrEmpty) {
		t.Fatal("an expired manual selection was eligible for auto refresh", err)
	}
	r.clock = time.Now
	p.failOpen.Store(true)
	if got, err := r.ClaimSelected(ctx, "cpa", instance, 1, 1, "broken", sel); !errors.Is(err, ErrDecrypt) || got.State != "quarantined" {
		t.Fatal("unreadable selection", got.State, err)
	}
}

func TestManualSelectionCannotReusePossibleOrConfirmedSend(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 31)
	i, err := r.ClaimSelected(ctx, "cpa", instance, 1, 1, "handoff", Selection{ID: i.ID, Revision: i.Revision})
	if err != nil {
		t.Fatal(err)
	}
	for _, update := range []Update{
		{State: "dispatching", Code: "upload_intent", Digest: hashParts("body"), Binding: "record"},
		{State: "upload_unknown", Code: "upload_result_unknown"},
		{State: "accepted", Code: "remote_accepted", RemoteID: "42"},
		{State: "verified", Code: "remote_verified"},
	} {
		i = move(t, r, i, update)
		restart := New(filepath.Dir(filepath.Dir(r.root)), p)
		if got, err := restart.ClaimSelected(ctx, "sub2api", instance, 4, 3, "other", Selection{ID: i.ID, Revision: i.Revision}); !errors.Is(err, SelectionError("state_conflict")) || got.State != update.State {
			t.Fatal("ownership lost on restart", update.State, got.State, err)
		}
	}
}

func TestManualSelectionCompetesWithAutomaticClaimInAnotherProcess(t *testing.T) {
	r, _ := setup(t)
	i := importItem(t, r, 41)
	enableItem(t, r, i)
	ctx := t.Context()
	locked, resume := make(chan struct{}), make(chan struct{})
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if path == r.itemPath(i.ID) {
			close(locked)
			<-resume
		}
		return write(ctx, path, data)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.Claim(ctx, "cpa", instance, 1, 1, "automatic")
		done <- err
	}()
	select {
	case <-locked: // The automatic claim still holds the OS lease before publication.
	case err := <-done:
		t.Fatal("automatic claim failed before the item commit", err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestClaimProcessHelper$", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), "TOSUB2_INVENTORY_TEST_ROOT="+filepath.Dir(filepath.Dir(r.root)), "TOSUB2_INVENTORY_TEST_SELECTION="+i.ID)
	cmd.Stdin = bytes.NewReader([]byte("1"))
	output, err := cmd.CombinedOutput()
	close(resume)
	parentErr := <-done
	if err != nil || parentErr != nil || !bytes.Contains(output, []byte("CHILD_BUSY")) {
		t.Fatalf("cross-process manual claim: %s %v, automatic claim: %v", output, err, parentErr)
	}
}
