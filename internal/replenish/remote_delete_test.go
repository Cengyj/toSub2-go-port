package replenish

import (
	"context"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

type selectedDeleteFixture struct{ *fixtureRemote }

func (f selectedDeleteFixture) Observe(ctx context.Context) (remote.Observation, error) {
	o, err := f.fixtureRemote.Observe(ctx)
	o.IdentitiesRedacted = true
	return o, err
}

func (f selectedDeleteFixture) DeleteAccount(ctx context.Context, id string) error {
	if err := remote.CheckBeforeSend(ctx); err != nil {
		return err
	}
	f.deletes++
	f.rows = nil
	return nil
}

func observedSub2Selection(t *testing.T, x *fixture, p Policy) time.Time {
	t.Helper()
	read, err := x.svc.Act(t.Context(), "sub2api", "observe", newID(), p.Revision, x.c.Revision)
	if err != nil || read.Observation == nil || !read.Observation.Complete {
		t.Fatalf("could not read selection: %s %v", read.Code, err)
	}
	return read.Observation.At
}

func TestRemoteAccountDeletionRechecksConnectionAndSource(t *testing.T) {
	x := setup(t)
	x.c.Adapter = selectedDeleteFixture{x.f}
	x.f.rows = []remote.Record{record("42", 1000)}
	const target = "sub2api"
	p := DefaultPolicy()
	p.ConfigRevision, p.SourceScope = x.c.Revision, SourceProject
	p, err := x.svc.Save(t.Context(), target, p)
	if err != nil {
		t.Fatal(err)
	}
	selectedAt := observedSub2Selection(t, x, p)
	act := func(rev int64) (Run, error) {
		return x.svc.DeleteSub2Account(t.Context(), newID(), rev, p.ConfigRevision, "42", selectedAt)
	}
	if r, err := act(p.Revision); err != nil || r.Code != "delete_account_unavailable" || x.f.deletes != 0 {
		t.Fatal("external account entered project-only deletion", r.Code, err)
	}
	p.SourceScope = SourceAll
	p, err = x.svc.Save(t.Context(), target, p)
	if err != nil {
		t.Fatal(err)
	}
	selectedAt = observedSub2Selection(t, x, p)
	ready, release := make(chan struct{}), make(chan struct{})
	x.f.started, x.f.release = ready, release
	completed := make(chan Run, 1)
	go func() {
		r, err := act(p.Revision)
		if err != nil {
			t.Error(err)
		}
		completed <- r
	}()
	<-ready
	if _, err := act(p.Revision); err != ErrBusy {
		t.Errorf("concurrent deletion: %v", err)
	}
	x.c.Revision = "abc002"
	close(release)
	r := <-completed
	if r.Code != "revision_changed" || r.CleanupDispatched != 0 || x.f.deletes != 0 {
		t.Fatal("target changed during preflight", r.Code)
	}
}

func TestRemoteAccountDeletionRechecksSelection(t *testing.T) {
	x := setup(t)
	x.c.Adapter = selectedDeleteFixture{x.f}
	p := DefaultPolicy()
	p.ConfigRevision = x.c.Revision
	x.f.rows = []remote.Record{record("42", 1000)}
	x.f.rows[0].Account = &remote.AccountSettings{Name: "shown to operator", GroupIDs: []int64{7}}
	selectedAt := observedSub2Selection(t, x, p)
	if _, err := x.svc.DeleteSub2Account(t.Context(), newID(), p.Revision, x.c.Revision, "42", time.Time{}); err != ErrPolicy {
		t.Fatal("selection without observation timestamp", err)
	}
	if r, err := x.svc.DeleteSub2Account(t.Context(), newID(), p.Revision, x.c.Revision, "42", selectedAt.Add(-time.Second)); err != nil || r.Code != "delete_account_unavailable" {
		t.Fatal("selection from a replaced observation", r.Code, err)
	}
	x.f.rows[0].Account.Name = "current account name"
	if r, err := x.svc.DeleteSub2Account(t.Context(), newID(), p.Revision, x.c.Revision, "42", selectedAt); err != nil || r.Code != "delete_account_unavailable" || x.f.deletes != 0 {
		t.Fatal("changed account was deleted", r.Code, err)
	}
	var prior storedObservation
	path := x.svc.path("sub2api", "observation")
	if err := read(path, &prior); err != nil {
		t.Fatal(err)
	}
	prior.Summary.At = time.Now().UTC().Add(-12 * time.Minute)
	if err := commit(t.Context(), path, prior); err != nil {
		t.Fatal(err)
	}
	if r, err := x.svc.DeleteSub2Account(t.Context(), newID(), p.Revision, x.c.Revision, "42", prior.Summary.At); err != nil || r.Code != "delete_account_unavailable" || x.f.deletes != 0 {
		t.Fatal("expired selection was deleted", r.Code, err)
	}
}

func TestSelectedDeleteRequiresFreshObservationAfterLegacySnapshot(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	x.c.Adapter = selectedDeleteFixture{x.f}
	x.f.rows = []remote.Record{record("42", 1000)}
	x.f.rows[0].ProjectMarker = "tosub2-upload-v1-" + strings.Repeat("a", 64)
	p := DefaultPolicy()
	at := observedSub2Selection(t, x, p)
	status, err := x.svc.Status("sub2api")
	if err != nil || status.Observation == nil {
		t.Fatal("observation unavailable", err)
	}
	path := x.svc.path("sub2api", "observation")
	var current storedObservation
	if err := read(path, &current); err != nil || len(current.ProjectMarkerDigests) != 1 || len(current.ProjectMarkerDigests["42"]) != 64 {
		t.Fatal("missing project-marker fingerprint in the local selection", err)
	}
	// Schema 2 originally saved only the public row; it cannot distinguish
	// an unmarked account from a marker since cleared by the target.
	old := map[string]any{"Schema": 2, "Revision": x.c.Revision, "Summary": status.Observation}
	if err := commit(ctx, path, old); err != nil {
		t.Fatal(err)
	}
	x.f.rows[0].ProjectMarker = ""
	for range 2 {
		status, err = x.svc.Status("sub2api")
		if err != nil || status.Observation == nil || !status.Observation.At.Equal(at) || len(status.Observation.Records) != 1 {
			t.Fatal("legacy observation must still be readable", err)
		}
		run, err := x.svc.DeleteSub2Account(ctx, newID(), p.Revision, x.c.Revision, "42", at)
		if err != nil || run.Code != "delete_account_unavailable" || run.CleanupDispatched != 0 || x.f.deletes != 0 {
			t.Fatal("missing marker evidence authorized a deletion", run.Code, x.f.deletes, err)
		}
	}
	at = observedSub2Selection(t, x, p)
	run, err := x.svc.DeleteSub2Account(ctx, newID(), p.Revision, x.c.Revision, "42", at)
	if err != nil || run.Code != "delete_confirmed" || x.f.deletes != 1 {
		t.Fatal("an explicitly observed unmarked account could not be deleted", run.Code, x.f.deletes, err)
	}
}

func TestSelectedDeleteReplayAfterRestart(t *testing.T) {
	x := setup(t)
	x.c.Adapter = selectedDeleteFixture{x.f}
	x.f.rows = []remote.Record{record("42", 1000)}
	ctx := t.Context()
	for _, phase := range []struct {
		code             string
		pending, cleaned int
	}{
		{"started", 0, 0}, {"started", 1, 0}, {"delete_confirmed", 0, 1},
	} {
		op := newID()
		original := Run{Schema: 1, Target: "sub2api", Action: "delete-account", RemoteID: "42", OperationID: op, SelectedAt: time.Now().UTC(),
			PolicyRevision: 0, ConfigRevision: x.c.Revision, Planned: 1, Code: phase.code, Pending: phase.pending, Cleaned: phase.cleaned}
		if err := commit(ctx, x.svc.runPath("sub2api", op), original); err != nil {
			t.Fatal(err)
		}
		after, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
		if err != nil {
			t.Fatal(err)
		}
		r, err := after.DeleteSub2Account(ctx, op, 0, x.c.Revision, "42", original.SelectedAt)
		expected := "delete_unsent"
		if phase.pending == 1 {
			expected = "delete_unknown"
		}
		if phase.cleaned == 1 {
			expected = "delete_confirmed"
		}
		if err != nil || r.Code != expected || r.Pending != phase.pending || r.Cleaned != phase.cleaned || x.f.deletes != 0 {
			t.Errorf("recover %s with pending=%d: %+v, %v", phase.code, phase.pending, r, err)
		}
		if err := after.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSelectedDeleteIdentitySurvivesInterruptedReceipt(t *testing.T) {
	for _, phase := range []struct{ outcome, code string }{
		{"not_sent", "delete_unsent"}, {"unknown", "delete_unknown"}, {"deleted", "delete_confirmed"},
	} {
		t.Run(phase.outcome, func(t *testing.T) {
			x := setup(t)
			x.c.Adapter = selectedDeleteFixture{x.f}
			op, stamp := newID(), time.Now().UTC()
			row := CleanupResult{OperationID: op, RemoteID: "42", Email: "deleted@example.invalid", AccountName: "original name",
				UpstreamStatus: 401, ObservedAt: stamp, Outcome: phase.outcome, Code: phase.code}
			original := Run{Schema: 1, Target: "sub2api", Action: "delete-account", RemoteID: "42", OperationID: op,
				SelectedAt: stamp, ConfigRevision: x.c.Revision, Planned: 1, Code: "started", CleanupResults: []CleanupResult{row}}
			if err := commit(t.Context(), x.svc.runPath("sub2api", op), original); err != nil {
				t.Fatal(err)
			}
			if err := x.svc.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			after, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer after.Close(t.Context())
			r, err := after.DeleteSub2Account(t.Context(), op, 0, x.c.Revision, "42", stamp)
			if err != nil || r.Code != phase.code || len(r.CleanupResults) != 1 || r.CleanupResults[0] != row || x.f.deletes != 0 ||
				(r.Pending == 1) != (phase.outcome == "unknown") || (r.Cleaned == 1) != (phase.outcome == "deleted") {
				t.Fatalf("interrupted receipt lost identity, counters or replay fence: %+v, %v", r, err)
			}
		})
	}
}

func TestDeletingAcceptedSub2AccountAllowsNextPreview(t *testing.T) {
	x := setup(t)
	x.c.Adapter = selectedDeleteFixture{x.f}
	ctx := t.Context()
	stock := x.add(t, 2, true)
	// The first credential was uploaded by this instance. Only the second
	// remains eligible to fill the visible gap after the operator's deletion.
	i, err := x.repo.Claim(ctx, "sub2api", x.c.BaseURL, x.c.Version, 0, newID())
	if err != nil {
		t.Fatal(err)
	}
	sent := inventory.Update{State: "dispatching", Code: "upload_intent", Binding: "fixture-marker", Digest: strings.Repeat("a", 64)}
	i, err = x.svc.transition(i, sent)
	if err != nil {
		t.Fatal(err)
	}
	i, err = x.svc.transition(i, inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	row := record("42", 0)
	row.Binding = i.Binding
	x.f.rows = []remote.Record{row}
	p := DefaultPolicy()
	p.ConfigRevision, p.SourceScope, p.TargetCount = x.c.Revision, SourceProject, 1
	p, err = x.svc.Save(ctx, "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	r, err := x.svc.DeleteSub2Account(ctx, newID(), p.Revision, x.c.Revision, "42", observedSub2Selection(t, x, p))
	if err != nil || r.Cleaned != 1 || x.f.deletes != 1 {
		t.Fatalf("delete: %s %v", r.Code, err)
	}
	r, err = x.svc.Act(ctx, "sub2api", "preview", newID(), p.Revision, x.c.Revision)
	if err != nil || r.Code != "plan_ready" || r.Planned != 1 || r.Pending != 0 || x.f.creates != 0 || x.f.deletes != 1 {
		t.Fatalf("next preview: %+v %v", r, err)
	}
	for _, original := range stock {
		if _, err := x.repo.Download(ctx, original.ID, false); err != nil {
			t.Fatal("local material", err)
		}
	}
}
