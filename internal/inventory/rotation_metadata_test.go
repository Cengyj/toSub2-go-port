package inventory

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"tosub2-go-port/internal/protocol"
)

func rotationMetadataTokens(creds map[string]any, plan string, expiry any, reportsExpiry bool) protocol.TokenSet {
	auth := map[string]any{"chatgpt_account_id": creds["chatgpt_account_id"], "chatgpt_user_id": creds["chatgpt_user_id"], "chatgpt_plan_type": plan}
	if reportsExpiry {
		auth["subscription_expires_at"] = expiry
	}
	return protocol.TokenSet{
		AccessToken:  fixtureJWT(map[string]any{"email": creds["email"], "client_id": protocol.DefaultCodexClientID, "https://api.openai.com/auth": auth}),
		RefreshToken: "synthetic-new-subscription-refresh-" + plan,
		ExpiresIn:    3600,
	}
}

func TestRotationMetadataTracksReturnedPlanAndClearsStaleDates(t *testing.T) {
	for _, scenario := range []struct {
		name, oldPlan, nextPlan, wantExpiry string
		reported                            bool
		expiry                              any
	}{
		{"upgrade-without-date", "free", "plus", "", false, nil},
		{"downgrade-without-date", "plus", "free", "", false, nil},
		{"same-plan-new-date", "plus", "plus", "2033-02-03T04:05:06Z", true, "2033-02-03T04:05:06Z"},
		{"same-plan-unknown-date", "plus", "plus", "", true, nil},
		{"same-plan-invalid-date", "plus", "plus", "", true, "invalid"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			r, protector := setup(t)
			a := account(6301)
			creds := a["credentials"].(map[string]any)
			oldTokens := rotationMetadataTokens(creds, scenario.oldPlan, "2031-01-01T00:00:00Z", true)
			oldID := fixtureJWT(map[string]any{"email": creds["email"], "aud": protocol.DefaultCodexClientID, "https://api.openai.com/auth": map[string]any{"chatgpt_account_id": creds["chatgpt_account_id"], "chatgpt_user_id": creds["chatgpt_user_id"], "chatgpt_plan_type": scenario.oldPlan, "subscription_expires_at": "2031-01-01T00:00:00Z"}})
			creds["access_token"], creds["id_token"], creds["plan_type"], creds["subscription_expires_at"] = oldTokens.AccessToken, oldID, scenario.oldPlan, "2031-01-01T00:00:00Z"
			a["chatgpt_plan_type"] = scenario.oldPlan
			a["extra"].(map[string]any)["planType"] = scenario.oldPlan
			item := importSubscriptionFixture(t, r, "rotation-metadata-import", a)
			manual := time.Date(2034, 1, 2, 3, 4, 5, 0, time.UTC)
			item, err := r.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, &manual)
			if err != nil {
				t.Fatal(err)
			}
			lease := acquireQuery(t, r, item)
			_, err = lease.CommitSubscription(t.Context(), subscriptionObservation(item, scenario.oldPlan))
			lease.Release()
			if err != nil {
				t.Fatal(err)
			}
			claimed := take(t, r, "rotation-metadata")
			calls := 0
			next, err := r.Refresh(t.Context(), claimed.ID, claimed.OperationID, func(Item) (protocol.TokenSet, error) {
				calls++
				return rotationMetadataTokens(creds, scenario.nextPlan, scenario.expiry, scenario.reported), nil
			})
			if err != nil || calls != 1 || next.Generation != item.Generation+1 || next.Code != "ROTATION_CONFIRMED" || next.Plan != scenario.nextPlan || next.SubscriptionExpiresAt != scenario.wantExpiry || next.ManualExpiresAt != manual.Format(time.RFC3339) || !next.SubscriptionPlanCheckedAt.IsZero() || next.SubscriptionPlanSource != "" || !next.SubscriptionPlanStale {
				t.Fatal("rotation kept stale plan/date or lost local metadata", next, err)
			}
			material, err := r.Material(t.Context(), next.ID, next.Generation)
			if err != nil {
				t.Fatal(err)
			}
			current, err := material.Account()
			if err != nil {
				t.Fatal(err)
			}
			if current["credentials"].(map[string]any)["id_token"] != oldID {
				t.Fatal("omitted ID token was not preserved")
			}
			parsed, code := parseEntry(material.Current, nil)
			if parsed == nil || parsed.item.Plan != scenario.nextPlan || parsed.item.SubscriptionExpiresAt != scenario.wantExpiry {
				t.Fatal("new token metadata did not override retained ID token or explicit old plan", code)
			}
			direct, err := r.Get(t.Context(), next.ID)
			if err != nil || direct.Plan != scenario.nextPlan {
				t.Fatal("detail kept stale rotation plan", err)
			}
			page, err := r.List(t.Context(), Query{})
			if err != nil || len(page.Items) != 1 || page.Items[0].Plan != scenario.nextPlan {
				t.Fatal("list kept stale rotation plan", err)
			}
			directory, err := r.DirectorySnapshot(t.Context(), Query{})
			if err != nil || len(directory.Items) != 1 || directory.Items[0].Plan != scenario.nextPlan {
				t.Fatal("directory kept stale rotation plan", err)
			}
			restart := New(filepath.Dir(filepath.Dir(r.root)), protector)
			restored, err := restart.Get(t.Context(), next.ID)
			if err != nil || restored.Plan != scenario.nextPlan || restored.SubscriptionExpiresAt != scenario.wantExpiry || !restored.SubscriptionPlanStale {
				t.Fatal("restart resurrected old plan or expiry", err)
			}
		})
	}
}

func TestRotationMetadataRecoveryUsesAcceptedGrantWithoutAnotherRefresh(t *testing.T) {
	r, protector := setup(t)
	a := account(6302)
	creds := a["credentials"].(map[string]any)
	item := importSubscriptionFixture(t, r, "recover-metadata-import", a)
	claimed := take(t, r, "recover-metadata")
	_, err := r.Refresh(t.Context(), claimed.ID, claimed.OperationID, func(Item) (protocol.TokenSet, error) {
		write := r.writeFile
		r.writeFile = func(ctx context.Context, path string, data []byte) error {
			if path == r.itemPath(item.ID) {
				return io.ErrShortWrite
			}
			return write(ctx, path, data)
		}
		return rotationMetadataTokens(creds, "pro", "2035-01-01T00:00:00Z", true), nil
	})
	if err == nil {
		t.Fatal("projection fault was ignored")
	}
	restart := New(filepath.Dir(filepath.Dir(r.root)), protector)
	recovered, err := restart.RecoverRotation(t.Context(), claimed.ID, claimed.OperationID)
	if err != nil || recovered.Generation != 2 || recovered.Plan != "pro" || recovered.SubscriptionExpiresAt != "2035-01-01T00:00:00Z" {
		t.Fatal("local recovery lost accepted subscription metadata", recovered, err)
	}
	if _, err := restart.Refresh(t.Context(), recovered.ID, recovered.OperationID, func(Item) (protocol.TokenSet, error) {
		t.Error("recovery repeated a token exchange")
		return protocol.TokenSet{}, nil
	}); !errors.Is(err, ErrConflict) {
		t.Fatal("completed operation could refresh twice", err)
	}
}

func TestSubscriptionStaleMarkerSurvivesSuccessiveGrantInvalidations(t *testing.T) {
	rec := record{Item: Item{Plan: "plus", SubscriptionPlanCheckedAt: time.Now().UTC(), SubscriptionPlanSource: "chatgpt_accounts", ManualExpiresAt: "2032-01-01T00:00:00Z"}}
	for range 2 {
		invalidateSubscription(&rec, Item{Plan: "free"})
		if !rec.Item.SubscriptionPlanStale || !rec.Item.SubscriptionPlanCheckedAt.IsZero() || rec.Item.SubscriptionPlanSource != "" || rec.Item.ManualExpiresAt != "2032-01-01T00:00:00Z" {
			t.Fatal("new grant lost invalidation history or manual deadline")
		}
	}
}
