package replenish

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/protocol"
)

const expiredFixture = "2000-01-01T00:00:00Z"

func enableFixtureRefresh(t *testing.T, x *fixture) {
	t.Helper()
	x.p.RefreshEnabled, x.p.TargetCount = true, 1
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
}

func fixtureRotation() protocol.TokenSet {
	return protocol.TokenSet{AccessToken: "synthetic-new-access", RefreshToken: "synthetic-new-refresh", ExpiresIn: 3600}
}

func countFixtureRefreshes(t *testing.T, x *fixture, response protocol.TokenSet, failure error) *int {
	t.Helper()
	attempts := 0
	x.svc.deps.Refresh = func(ctx context.Context, item inventory.Item, account map[string]any) (protocol.TokenSet, error) {
		attempts++
		persisted, err := x.repo.Get(ctx, item.ID)
		if err != nil || item.State != "refreshing" || item.OperationID == "" || persisted.OperationID != item.OperationID ||
			persisted.State != "refreshing" || persisted.Generation != 1 || persisted.ConfigVersion != x.c.Version || persisted.PolicyVersion != x.p.Revision {
			t.Fatal("refresh without its durable intent", item.State, persisted.State, err)
		}
		creds := account["credentials"].(map[string]any)
		if creds["refresh_token"] != "synthetic-r-0" || creds["email"] != item.Email {
			t.Fatal("refresh received another generation or identity")
		}
		return response, failure
	}
	return &attempts
}

func refreshItem(t *testing.T, x *fixture, id, state string, generation int64) inventory.Item {
	t.Helper()
	item, err := x.repo.Get(t.Context(), id)
	if err != nil || item.State != state || item.Generation != generation {
		t.Fatalf("want %s generation %d, got %s generation %d (%v)", state, generation, item.State, item.Generation, err)
	}
	return item
}

func TestInventoryRefreshRequiresDemandAndExplicitPolicy(t *testing.T) {
	x := setup(t)
	item := x.addWithExpiry(t, 1, true, expiredFixture)[0]
	rotated := fixtureRotation()
	attempts := countFixtureRefreshes(t, x, rotated, nil)
	if x.p.RefreshEnabled {
		t.Fatal("refresh enabled by default")
	}
	if r := x.act(t, "automatic"); r.Code != "inventory_empty" || r.Dispatched != 0 || *attempts != 0 {
		t.Fatal(r.Code, r.Dispatched, *attempts)
	}
	refreshItem(t, x, item.ID, "needs_update", 1)
	enableFixtureRefresh(t, x)
	x.f.rows = []remote.Record{record("healthy", 10000)}
	if r := x.act(t, "automatic"); r.Code != "satisfied" || *attempts != 0 {
		t.Fatal("refreshed without a gap", r.Code, *attempts)
	}
	x.f.rows = nil
	x.act(t, "observe")
	if r := x.act(t, "preview"); r.Planned != 1 || *attempts != 0 || x.calls != 0 || x.f.creates != 0 {
		t.Fatal("observation or preview consumed a grant", r, *attempts)
	}
	x.svc.deps.Quality = func(ctx context.Context, current inventory.Item, account map[string]any, guard func() error, _ func(string) error) (func() error, error) {
		x.calls++
		material, err := x.repo.Material(ctx, current.ID, 2)
		if err != nil || current.Generation != 2 || !current.ExpiresAt.After(time.Now()) {
			t.Fatal("new grant was not committed before the upload gate", err, current.Generation, current.ExpiresAt)
		}
		stored, err := material.Account()
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range []map[string]any{stored, account} {
			c := a["credentials"].(map[string]any)
			if c["access_token"] != rotated.AccessToken || c["refresh_token"] != rotated.RefreshToken {
				t.Fatal("upload gate received stale material")
			}
		}
		return guard, guard()
	}
	if r := x.act(t, "automatic"); r.Code != "satisfied" || r.Dispatched != 1 || r.Accepted != 1 || *attempts != 1 || x.f.creates != 1 || x.calls != 1 {
		t.Fatal(r.Code, r.Dispatched, r.Accepted, *attempts, x.f.creates, x.calls)
	}
	owned := refreshItem(t, x, item.ID, "verified", 2)
	for _, event := range owned.History {
		if event.State == "dispatching" && event.Generation == 2 && event.OperationID == owned.OperationID {
			return
		}
	}
	t.Fatal("dispatch intent missing the rotated generation")
}

func TestInventoryRefreshLeavesUnexpiredGrantAlone(t *testing.T) {
	x := setup(t)
	enableFixtureRefresh(t, x)
	item := x.add(t, 1, true)[0]
	attempts := countFixtureRefreshes(t, x, fixtureRotation(), nil)
	if r := x.act(t, "execute"); r.Accepted != 1 || *attempts != 0 {
		t.Fatal(r.Code, *attempts)
	}
	refreshItem(t, x, item.ID, "verified", 1)
}

func TestInventoryRefreshRechecksPolicyBeforeSending(t *testing.T) {
	x := setup(t)
	enableFixtureRefresh(t, x)
	item := x.addWithExpiry(t, 1, true, expiredFixture)[0]
	attempts := countFixtureRefreshes(t, x, fixtureRotation(), nil)
	guards := 0
	x.svc.deps.Guard = func(ctx context.Context, i inventory.Item) error {
		guards++
		if guards == 2 && i.State == "claimed" {
			x.p.RefreshEnabled = false
			var err error
			x.p, err = x.svc.Save(ctx, "cpa", x.p)
			if err != nil {
				t.Fatal(err)
			}
		}
		return nil
	}
	if r := x.act(t, "automatic"); r.Code != "refresh_unsent" || r.Dispatched != 0 || *attempts != 0 {
		t.Fatal("used an obsolete refresh policy", r.Code, *attempts)
	}
	refreshItem(t, x, item.ID, "needs_update", 1)
	if r := x.act(t, "automatic"); r.Code != "inventory_empty" || *attempts != 0 {
		t.Fatal("refresh continued after policy was disabled", r.Code, *attempts)
	}
}

func TestInventoryRefreshUnsentTransportFailurePreservesGrant(t *testing.T) {
	x := setup(t)
	enableFixtureRefresh(t, x)
	item := x.addWithExpiry(t, 1, true, expiredFixture)[0]
	attempts := countFixtureRefreshes(t, x, protocol.TokenSet{}, inventory.ErrRefreshUnsent)
	if r := x.act(t, "automatic"); r.Code != "refresh_unsent" || r.Dispatched != 0 || *attempts != 1 || x.calls != 0 {
		t.Fatal(r.Code, r.Dispatched, *attempts)
	}
	refreshItem(t, x, item.ID, "needs_update", 1)
	sends := countFixtureRefreshes(t, x, fixtureRotation(), nil)
	if r := x.act(t, "automatic"); r.Accepted != 1 || *sends != 1 {
		t.Fatal("the unsent grant could not resume after recovery", r.Code, *sends)
	}
	refreshItem(t, x, item.ID, "verified", 2)
}

func TestInventoryRefreshOutcomeIsIndependentOfUpload(t *testing.T) {
	conflicting := fixtureRotation()
	conflicting.AccessToken = "synthetic." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"other@example.invalid"}`)) + ".synthetic"
	aliased := fixtureRotation()
	aliased.RefreshToken = "synthetic-r-1"
	for _, tc := range []struct {
		name, code, state string
		tokens            protocol.TokenSet
		err               error
	}{
		{"response lost", "refresh_result_unknown", "refresh_unknown", protocol.TokenSet{}, context.DeadlineExceeded},
		{"invalid grant", "refresh_rejected", "needs_update", protocol.TokenSet{}, &protocol.TokenEndpointError{Status: 400, Code: "invalid_grant"}},
		{"conflicting grant", "refresh_identity_conflict", "quarantined", conflicting, nil},
		{"refresh alias owned by another user", "refresh_identity_conflict", "quarantined", aliased, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := setup(t)
			enableFixtureRefresh(t, x)
			item := x.addWithExpiry(t, 1, true, expiredFixture)[0]
			if tc.tokens.RefreshToken == aliased.RefreshToken {
				x.addWithExpiry(t, 2, false, expiredFixture)
			}
			attempts := countFixtureRefreshes(t, x, tc.tokens, tc.err)
			r := x.act(t, "execute")
			if r.Code != tc.code || r.Dispatched != 0 || r.Accepted != 0 || x.calls != 0 || x.f.creates != 0 || *attempts != 1 {
				t.Fatal(r.Code, r.Dispatched, r.Accepted, *attempts)
			}
			i := refreshItem(t, x, item.ID, tc.state, 1)
			if i.Binding != "" || i.Digest != "" || i.RemoteID != "" {
				t.Fatal("refresh acquired an upload binding")
			}
			if _, err := x.svc.Recover(t.Context(), i); !errors.Is(err, inventory.ErrConflict) {
				t.Fatal("local recovery lacked a usable returned grant", err)
			}
			if tc.state == "refresh_unknown" {
				other := x.add(t, 2, false)[1]
				changes, err := x.repo.Activate(t.Context(), []inventory.Selection{{ID: other.ID, Revision: other.Revision}}, true)
				if err != nil || changes[0].State != "available" {
					t.Fatal(changes, err)
				}
				if next := x.act(t, "automatic"); next.Accepted != 1 || *attempts != 1 || x.f.creates != 1 {
					t.Fatal("unknown refresh blocked an independent grant", next.Code, *attempts, x.f.creates)
				}
				refreshItem(t, x, other.ID, "verified", 1)
				refreshItem(t, x, item.ID, tc.state, 1)
				return
			}
			if again := x.act(t, "automatic"); again.Dispatched != 0 || *attempts != 1 || x.f.creates != 0 {
				t.Fatal("replayed a spent or ambiguous grant", again.Code, *attempts, x.f.creates)
			}
			refreshItem(t, x, item.ID, tc.state, 1)
		})
	}
}

func TestInventoryRefreshLateSuccessIsSavedAfterCancellation(t *testing.T) {
	x := setup(t)
	enableFixtureRefresh(t, x)
	item := x.addWithExpiry(t, 1, true, expiredFixture)[0]
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sends := 0
	x.svc.deps.Refresh = func(context.Context, inventory.Item, map[string]any) (protocol.TokenSet, error) {
		sends++
		cancel()
		return fixtureRotation(), nil
	}
	r, err := x.svc.Act(ctx, "cpa", "automatic", newID(), x.p.Revision, x.c.Revision)
	if err != nil || r.Code != "paused" || sends != 1 || r.Dispatched != 0 || x.f.creates != 0 || x.calls != 0 {
		t.Fatal("cancellation hid a completed rotation", r.Code, sends, err)
	}
	refreshItem(t, x, item.ID, "available", 2)
	if r := x.act(t, "automatic"); r.Accepted != 1 || sends != 1 {
		t.Fatal("fresh request did not use the committed grant", r.Code, sends)
	}
}

func TestInventoryRefreshNeverUsesExpiredRemoteOwnedGrant(t *testing.T) {
	x := setup(t)
	enableFixtureRefresh(t, x)
	item := x.addWithExpiry(t, 1, true, expiredFixture)[0]
	claimed, err := x.repo.Claim(t.Context(), "cpa", x.c.BaseURL, x.c.Version, x.p.Revision, newID(), true)
	if err != nil || claimed.ID != item.ID {
		t.Fatal(err)
	}
	for _, u := range []inventory.Update{
		{State: "dispatching", Code: "upload_intent", Digest: strings.Repeat("a", 64), Binding: "owned-binding"},
		{State: "accepted", Code: "remote_accepted", RemoteID: "owned-record"},
	} {
		if _, err = x.repo.Transition(t.Context(), item.ID, claimed.OperationID, u); err != nil {
			t.Fatal(err)
		}
	}
	attempts := countFixtureRefreshes(t, x, fixtureRotation(), nil)
	for _, target := range []string{"cpa", "sub2api"} {
		p := x.p
		if target == "sub2api" {
			p.Revision = 0
			p, err = x.svc.Save(t.Context(), target, p)
			if err != nil {
				t.Fatal(err)
			}
		}
		r, err := x.svc.Act(t.Context(), target, "automatic", newID(), p.Revision, x.c.Revision)
		if err != nil || r.Dispatched != 0 || *attempts != 0 || x.f.creates != 0 {
			t.Fatal("target reused handed-off local material", target, r.Code, *attempts, err)
		}
	}
	refreshItem(t, x, item.ID, "accepted", 1)
}

type failRotatedSeal struct {
	credentials.StateProtector
	fail bool
}

func (p *failRotatedSeal) SealContext(ctx context.Context, id string, plain, aad []byte) ([]byte, error) {
	var value struct {
		Generation int64
		Current    json.RawMessage
	}
	if p.fail && json.Unmarshal(plain, &value) == nil && value.Generation == 2 && len(value.Current) > 0 {
		return nil, credentials.ErrUnavailable
	}
	return p.StateProtector.SealContext(ctx, id, plain, aad)
}

func TestInventoryRefreshSaveFailureResumesOnlyFromProtectedResponse(t *testing.T) {
	memory, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	protector := &failRotatedSeal{StateProtector: memory, fail: true}
	x := setupWithProtector(t, protector)
	enableFixtureRefresh(t, x)
	item := x.addWithExpiry(t, 1, true, expiredFixture)[0]
	attempts := countFixtureRefreshes(t, x, fixtureRotation(), nil)
	if r := x.act(t, "automatic"); r.Code != "refresh_save_pending" || *attempts != 1 || r.Dispatched != 0 || x.calls != 0 || x.f.creates != 0 {
		t.Fatal(r.Code, r.Dispatched, *attempts)
	}
	pending := refreshItem(t, x, item.ID, "refresh_save_pending", 1)
	old := x.svc
	if err := old.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	x.repo = inventory.New(old.dataRoot, protector)
	x.svc, err = New(old.dataRoot, x.repo, old.deps)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.svc.Recover(t.Context(), pending); err == nil || *attempts != 1 {
		t.Fatal("blocked storage was treated as committed", err, *attempts)
	}
	protector.fail = false
	recovered, err := x.svc.Recover(t.Context(), pending)
	if err != nil || recovered.State != "available" || recovered.Generation != 2 || *attempts != 1 || x.f.creates != 0 {
		t.Fatal("protected receipt failed to recover locally", recovered.State, recovered.Generation, *attempts, err)
	}
	if r := x.act(t, "automatic"); r.Accepted != 1 || *attempts != 1 || x.f.creates != 1 {
		t.Fatal("recovered grant was not uploaded exactly once", r.Code, *attempts, x.f.creates)
	}
	refreshItem(t, x, item.ID, "verified", 2)
}
