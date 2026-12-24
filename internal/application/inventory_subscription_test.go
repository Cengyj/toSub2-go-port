package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/transport"
)

type inventorySubscriptionFixture struct {
	repository   *inventory.Repository
	manager      *jobs.Manager
	item         inventory.Item
	grant        *AccountInsightGrant
	materialPath string
}

func newInventorySubscriptionFixture(t *testing.T, plan string) *inventorySubscriptionFixture {
	t.Helper()
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	repo := inventory.New(st.Root, protector)
	manager := jobs.NewManager(t.Context(), 1, st, nil)
	manager.SetCredentialStore(credentials.NewMemoryStore())
	manager.SetRunner(func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
		t.Error("subscription query executed a login workflow")
		return errors.New("unexpected account workflow")
	})
	manager.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := manager.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	file, err := json.Marshal(map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{
		"client_id": protocol.DefaultCodexClientID, "email": "subscription-only@example.invalid", "chatgpt_user_id": "synthetic-member", "chatgpt_account_id": "synthetic-workspace",
		"access_token": "synthetic-private-inventory-access", "refresh_token": "synthetic-private-inventory-refresh", "plan_type": plan,
		"expires_at": "2099-01-01T00:00:00Z", "subscription_expires_at": "2030-01-01T00:00:00Z",
	}})
	if err != nil {
		t.Fatal(err)
	}
	batch, err := repo.Import(t.Context(), "subscription-only-import", []inventory.File{{Name: "synthetic.json", Data: file}})
	if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
		t.Fatal("subscription credential import failed", err)
	}
	item, err := repo.Get(t.Context(), batch.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := LoadCredentialInsightGrant(t.Context(), config.Config{OutputRoot: st.Root}, manager, repo, item.ID, item.Revision, item.Generation)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(grant.Release)
	return &inventorySubscriptionFixture{repository: repo, manager: manager, item: item, grant: grant, materialPath: filepath.Join(st.Root, "credential-inventory", "v1", "materials", item.ID, "1.json")}
}

func TestRefreshInventorySubscriptionCommitsWithoutJobOrGrantRewrite(t *testing.T) {
	for _, transition := range [][2]string{{"free", "plus"}, {"plus", "free"}} {
		t.Run(transition[0]+"-to-"+transition[1], func(t *testing.T) {
			f := newInventorySubscriptionFixture(t, transition[0])
			before, err := os.ReadFile(f.materialPath)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			client := &protocol.InsightsClient{Transport: subscriptionRefreshDoer(func(_ context.Context, request transport.Request) (*transport.Response, error) {
				calls++
				if request.Method != http.MethodGet || request.URL != "https://chatgpt.com/backend-api/accounts/check/v4-2023-04-27" || request.Headers.Get("Authorization") != "Bearer synthetic-private-inventory-access" || request.Headers.Get("Chatgpt-Account-Id") != "synthetic-workspace" {
					t.Fatal("subscription refresh used another subject, token or endpoint")
				}
				return subscriptionRefreshResponse(t, transition[1], "2032-02-03T04:05:06Z"), nil
			})}
			updated, result, err := RefreshInventorySubscription(t.Context(), f.grant, client, protocol.InsightsOptions{})
			if err != nil || calls != 1 || updated.Plan != transition[1] || updated.SubscriptionExpiresAt != "2032-02-03T04:05:06Z" || updated.SubscriptionPlanSource != "chatgpt_accounts" || updated.SubscriptionPlanCheckedAt.IsZero() || !result.Subscription.IdentityVerified {
				t.Fatal("verified plan not committed", err)
			}
			if len(f.manager.List()) != 0 {
				t.Fatal("credential refresh created a fake login job")
			}
			compare := updated
			compare.Plan, compare.SubscriptionExpiresAt, compare.SubscriptionPlanSource, compare.SubscriptionPlanCheckedAt, compare.SubscriptionPlanStale, compare.Revision = f.item.Plan, f.item.SubscriptionExpiresAt, f.item.SubscriptionPlanSource, f.item.SubscriptionPlanCheckedAt, f.item.SubscriptionPlanStale, f.item.Revision
			if !reflect.DeepEqual(compare, f.item) || updated.Revision != f.item.Revision+1 {
				t.Fatal("subscription query changed account ownership or inventory lifecycle")
			}
			after, _ := os.ReadFile(f.materialPath)
			if !bytes.Equal(before, after) {
				t.Fatal("subscription query rewrote encrypted grant")
			}
			public, _ := json.Marshal(updated)
			if strings.Contains(string(public), "synthetic-private") {
				t.Fatal("public item exposed private authorization")
			}
		})
	}
}

func TestRefreshInventorySubscriptionUnconfirmedResultsPreservePreviousMetadata(t *testing.T) {
	for _, scenario := range []string{"expired", "forbidden", "unauthorized", "unknown-plan", "wrong-workspace", "caller-cancelled", "lease-cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			f := newInventorySubscriptionFixture(t, "plus")
			before, _ := os.ReadFile(f.materialPath)
			if scenario == "expired" {
				past := time.Now().Add(-time.Hour)
				f.grant.ExpiresAt = &past
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			client := &protocol.InsightsClient{Transport: subscriptionRefreshDoer(func(requestCtx context.Context, request transport.Request) (*transport.Response, error) {
				calls++
				if request.Method != http.MethodGet || !strings.HasPrefix(request.URL, "https://chatgpt.com/backend-api/") || strings.Contains(request.URL, "usage") {
					t.Fatal("failed subscription query attempted login, token refresh or usage")
				}
				switch scenario {
				case "caller-cancelled", "lease-cancelled":
					if scenario == "caller-cancelled" {
						cancel()
					} else {
						f.grant.Release()
					}
					select {
					case <-requestCtx.Done():
						return nil, requestCtx.Err()
					case <-time.After(time.Second):
						t.Fatal("subscription request ignored cancellation")
					}
				case "unknown-plan":
					return subscriptionRefreshResponse(t, "future-unrecognized", nil), nil
				case "wrong-workspace":
					return &transport.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"accounts":{"different-workspace":{"account":{"account_id":"different-workspace","plan_type":"pro"},"entitlement":{"expires_at":"2032-01-01T00:00:00Z"}}}}`)}, nil
				}
				status := http.StatusForbidden
				if scenario == "unauthorized" {
					status = http.StatusUnauthorized
				}
				return &transport.Response{StatusCode: status, Header: http.Header{}, Body: []byte(`{"error":"synthetic-private-inventory-access synthetic-private-inventory-refresh"}`)}, nil
			})}
			updated, _, err := RefreshInventorySubscription(ctx, f.grant, client, protocol.InsightsOptions{})
			if err == nil || updated.ID != "" || strings.Contains(err.Error(), "synthetic-private") {
				t.Fatal("unconfirmed result was accepted or exposed authorization", err)
			}
			if scenario == "expired" && calls != 0 {
				t.Fatal("expired grant contacted upstream")
			}
			if scenario == "caller-cancelled" && !errors.Is(err, context.Canceled) || scenario == "lease-cancelled" && !errors.Is(err, jobs.ErrAccountQuerySuperseded) {
				t.Fatal("interruption was misclassified", err)
			}
			current, readErr := f.repository.Get(t.Context(), f.item.ID)
			if readErr != nil || !reflect.DeepEqual(current, f.item) {
				t.Fatal("failed query erased previous metadata or changed lifecycle", readErr)
			}
			after, _ := os.ReadFile(f.materialPath)
			if !bytes.Equal(before, after) || len(f.manager.List()) != 0 {
				t.Fatal("failure changed grant or created a job")
			}
		})
	}
}

func TestRefreshInventorySubscriptionKeepsConfirmedPlanWhenDateUnavailable(t *testing.T) {
	f := newInventorySubscriptionFixture(t, "free")
	client := &protocol.InsightsClient{Transport: subscriptionRefreshDoer(func(_ context.Context, request transport.Request) (*transport.Response, error) {
		if strings.Contains(request.URL, "accounts/check") {
			return subscriptionRefreshResponse(t, "plus", nil), nil
		}
		if request.Method != http.MethodGet || !strings.Contains(request.URL, "subscriptions") {
			t.Fatal("unexpected fallback endpoint")
		}
		return &transport.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: []byte(`{"error":"temporary"}`)}, nil
	})}
	updated, result, err := RefreshInventorySubscription(t.Context(), f.grant, client, protocol.InsightsOptions{})
	if err != nil || updated.Plan != "plus" || updated.SubscriptionExpiresAt != "" || len(result.Errors) != 1 || result.Errors[0].Code != "upstream_error" || len(f.manager.List()) != 0 {
		t.Fatal("missing expiry either erased a confirmed plan or reused an old expiry", err)
	}
}
