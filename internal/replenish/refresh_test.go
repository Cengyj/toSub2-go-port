package replenish

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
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
	refreshItem(t, x, item.ID, "available", 1) // Public planning does not claim expired material.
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
	if r := x.act(t, "automatic"); r.Code != "revision_changed" || r.Dispatched != 0 || *attempts != 0 {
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
	if r := x.act(t, "automatic"); r.Code != "inventory_empty" || len(r.CandidateSkips) != 1 || r.CandidateSkips[0].Code != "refresh_unsent" || r.Dispatched != 0 || *attempts != 1 || x.calls != 0 {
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
			if r.Code != "inventory_empty" || len(r.CandidateSkips) != 1 || r.CandidateSkips[0].Code != tc.code || r.Dispatched != 0 || r.Accepted != 0 || x.calls != 0 || x.f.creates != 0 || *attempts != 1 {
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

// Simulate another command taking the identity lease while the one-use
// refresh is being answered. The new grant must already have a local owner.
func TestInventoryRefreshOwnsItemUntilGrantIsSaved(t *testing.T) {
	x := setup(t)
	enableFixtureRefresh(t, x)
	item := x.addWithExpiry(t, 1, true, expiredFixture)[0]
	namespace, err := accountlock.DirectoryIdentity(x.svc.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	sends := 0
	x.svc.deps.Refresh = func(context.Context, inventory.Item, map[string]any) (protocol.TokenSet, error) {
		sends++
		release, err := accountlock.Acquire("https://credential-inventory.invalid", namespace+"/item/"+item.ID)
		if err == nil {
			t.Cleanup(func() { _ = release() })
		} else if !errors.Is(err, accountlock.ErrBusy) {
			t.Fatal(err)
		}
		return fixtureRotation(), nil
	}
	r := x.act(t, "execute")
	if r.Accepted != 1 || sends != 1 || x.f.creates != 1 {
		t.Fatalf("returned grant did not reach upload: %s, refreshes=%d creates=%d", r.Code, sends, x.f.creates)
	}
	refreshItem(t, x, item.ID, "verified", 2)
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
			p = DefaultPolicy()
			p.ConfigRevision = x.c.Revision
			p.Enabled, p.RefreshEnabled, p.TargetCount = true, true, 1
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

func TestSettlementRequiresLocalRotationConfirmation(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			memory, err := credentials.NewMemoryStateProtector()
			if err != nil {
				t.Fatal(err)
			}
			protector := &failRotatedSeal{StateProtector: memory, fail: true}
			x := setupWithProtector(t, protector)
			p := saveConnectionPolicy(t, x, target)
			p.RefreshEnabled = true
			x.p, err = x.svc.Save(t.Context(), target, p)
			if err != nil {
				t.Fatal(err)
			}
			item := x.addWithExpiry(t, 1, true, expiredFixture)[0]
			attempts := countFixtureRefreshes(t, x, fixtureRotation(), nil)
			r, err := x.svc.Act(t.Context(), target, "auto-maintain", newID(), x.p.Revision, x.c.Revision)
			if err != nil || r.FinishedAt.IsZero() || r.ReplenishStage == nil || r.ReplenishStage.Code != "refresh_save_pending" ||
				len(r.Results) != 1 || r.Results[0].Outcome != "not_sent" || r.Results[0].State != "refresh_save_pending" {
				t.Fatal("fixture did not stop at local persistence", r.Code, err)
			}
			if r.Settled() {
				t.Error("unsent upload hid an uncommitted rotation")
			}
			file := x.svc.runPath(target, r.OperationID)
			before, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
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
			assertReceipt := func(want bool) {
				t.Helper()
				got, err := x.svc.RunReceipt(t.Context(), target, r.OperationID)
				if err != nil || got.Settled() != want || len(got.Results) != 1 || got.Results[0] != r.Results[0] ||
					got.Dispatched != 0 || got.Accepted != 0 || *attempts != 1 || x.calls+x.f.creates+x.f.deletes != 0 {
					t.Errorf("rotation evidence: settled=%v, want %v; attempts=%d, err=%v", got.Settled(), want, *attempts, err)
				}
				heads, err := x.svc.RunHistoryHeads(t.Context(), target)
				if err != nil || len(heads) != 1 || heads[0].OperationID != r.OperationID ||
					x.svc.ArchiveSettled(t.Context(), heads[0]) != want {
					t.Errorf("archive lost the original rotation evidence: want settled=%v, err=%v", want, err)
				}
			}
			assertReceipt(false)
			protector.fail = false
			// A crash can separate the successful generation change from
			// returning this same unsent claim to the inventory.
			claimed, err := x.repo.RecoverRotation(t.Context(), pending.ID, pending.OperationID)
			if err != nil || claimed.State != "claimed" || claimed.Generation != item.Generation+1 {
				t.Fatal("local receipt did not restore the next generation", err)
			}
			assertReceipt(false)
			if next, err := x.svc.Recover(t.Context(), claimed); err != nil || next.State != "available" || next.Generation != item.Generation+1 {
				t.Fatal("local receipt did not restore the next generation", err)
			}
			assertReceipt(true)
			view, err := x.svc.InspectRunReceipt(t.Context(), target, r.OperationID)
			if err != nil || view.recoveredRotation != nil || len(view.Results) != 1 || view.Results[0] != r.Results[0] {
				t.Error("display inspected private control evidence or lost the original response", err)
			}
			if after, err := os.ReadFile(file); err != nil || !bytes.Equal(before, after) {
				t.Fatal("projecting later evidence rewrote the original receipt", err)
			}
		})
	}
}

func TestSwitchAutomaticTargetDuringRefresh(t *testing.T) {
	for _, phase := range []string{"before send", "after send"} {
		t.Run(phase, func(t *testing.T) {
			x := setup(t)
			enableFixtureRefresh(t, x)
			item := x.addWithExpiry(t, 1, true, expiredFixture)[0]
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			arrived := make(chan struct{})
			resume := func() error {
				close(arrived)
				// The switch publishes its decision, then waits for this round
				// to settle. Hold the callback at the exact send boundary.
				for {
					selected, err := x.svc.AutomaticTarget()
					if err != nil || selected.Target == "sub2api" {
						return err
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(5 * time.Millisecond):
					}
				}
			}
			switchResult := make(chan error, 1)
			go func() {
				select {
				case <-arrived:
					_, err := x.svc.SelectAutomaticTarget(ctx, "sub2api", 0)
					switchResult <- err
				case <-ctx.Done():
					switchResult <- ctx.Err()
				}
			}()
			if phase == "before send" {
				x.svc.deps.Guard = func(_ context.Context, i inventory.Item) error {
					if i.State == "refreshing" {
						return resume()
					}
					return nil
				}
			}
			calls := 0
			x.svc.deps.Refresh = func(context.Context, inventory.Item, map[string]any) (protocol.TokenSet, error) {
				calls++
				if phase == "after send" {
					if err := resume(); err != nil {
						return protocol.TokenSet{}, err
					}
				}
				return fixtureRotation(), nil
			}
			run, err := x.svc.Act(ctx, "cpa", "automatic", newID(), x.p.Revision, x.c.Revision)
			if err != nil || <-switchResult != nil || x.f.creates != 0 || run.Dispatched != 0 {
				t.Fatal("unexpected switch or upload", err, run.Code, x.f.creates)
			}
			if phase == "before send" {
				if calls != 0 || run.Code != "automatic_target_changed" {
					t.Fatal("old refresh entered transport", calls, run.Code)
				}
				if kept := refreshItem(t, x, item.ID, "needs_update", 1); kept.Code != "refresh_unsent" {
					t.Fatal("lost unsent refresh receipt", kept.Code)
				}
			} else {
				if calls != 1 || run.Code != "automatic_target_changed" {
					t.Fatal("lost the refresh response or sent twice", calls, run.Code)
				}
				refreshItem(t, x, item.ID, "available", 2)
				m, err := x.repo.Material(ctx, item.ID, 2)
				if err != nil {
					t.Fatal(err)
				}
				a, err := m.Account()
				if err != nil || a["credentials"].(map[string]any)["refresh_token"] != fixtureRotation().RefreshToken {
					t.Fatal("saved generation does not contain the returned grant", err)
				}
			}
		})
	}
}
