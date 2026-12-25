package console

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
)

// The account and first credential share both raw ID and email. The second
// credential shares only their email. All three use real local storage.
func TestFrontendPlanLabelsInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "plan-labels.jsx")
	for _, screen := range []struct {
		width int
		theme string
	}{{1440, "light"}, {390, "dark"}, {320, "white"}} {
		t.Run(fmt.Sprint(screen.width), func(t *testing.T) {
			fixture := newDirectoryBrowserFixture(t, 2)
			server := fixture.server
			current, other := fixture.credentials[0], fixture.credentials[1]
			defaults := make(map[string]string)
			for _, job := range fixture.accounts {
				defaults["account:"+job.ID] = job.CreatedAt.Add(5 * time.Hour).UTC().Format(time.RFC3339Nano)
			}
			for _, item := range fixture.credentials {
				defaults["credential:"+item.ID] = item.ImportedAt.Add(5 * time.Hour).UTC().Format(time.RFC3339Nano)
			}
			// Existing manual and subscription expiry values are distinct from
			// each other, the credential token lifetime and both rotation times.
			manual := time.Date(2038, 3, 18, 10, 23, 0, 0, time.UTC)
			if _, err := server.jobs.SetManualExpiryContext(t.Context(), current.ID, &manual); err != nil {
				t.Fatal(err)
			}
			lease, err := server.inventory.AcquireQuery(t.Context(), current.ID, current.Revision, current.Generation)
			if err != nil {
				t.Fatal(err)
			}
			subscription := "2039-04-19T11:42:00Z"
			current, err = lease.CommitSubscription(t.Context(), inventory.SubscriptionObservation{
				PlanType: "business_premium", Source: "chatgpt_accounts", ObservedAt: time.Now().UTC(),
				AccountID: current.Workspace, ExpiresAt: &subscription,
			})
			lease.Release()
			if err != nil {
				t.Fatal(err)
			}
			accountPath := "/api/jobs/" + current.ID
			credentialPath := "/api/inventory/items/" + current.ID
			want := map[string]int{
				accountPath + "/plan-degradation":    2,
				accountPath + "/rotation":            2,
				credentialPath + "/plan-degradation": 1,
				credentialPath + "/rotation":         1,
			}
			// The desktop scenario loses two receipts after local persistence,
			// then explicitly confirms each original value against a fresh read.
			if screen.width == 1440 {
				want[accountPath+"/rotation"]++
				want[credentialPath+"/plan-degradation"]++
			}
			// A second editor saves just before the first editor's stale clear.
			if screen.width == 390 {
				want[accountPath+"/rotation"] += 2
			}
			clearCredential := screen.width == 320
			if clearCredential {
				want[credentialPath+"/rotation"]++
			}
			handler := server.Handler()
			var mu sync.Mutex
			writes := map[string]int{}
			isolated := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := r.URL.Path
				if r.Method == http.MethodGet && path == "/fixture/counts" {
					writeJSON(w, http.StatusOK, map[string]any{"manual": manual.Format(time.RFC3339), "subscription": subscription, "defaults": defaults})
					return
				}
				if r.Method == http.MethodPost && want[path] != 0 {
					mu.Lock()
					writes[path]++
					mu.Unlock()
				} else if r.Method != http.MethodGet || (strings.HasPrefix(path, "/api/jobs/") && path != accountPath) ||
					(strings.HasPrefix(path, "/api/inventory/items/") && path != credentialPath) {
					t.Error("plan labels requested an unrelated operation or private detail")
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				handler.ServeHTTP(w, r)
			})
			inventoryBrowserScenarioWithBudget(t, assets, screen.width, screen.theme, isolated, 25000)
			mu.Lock()
			defer mu.Unlock()
			if !maps.Equal(writes, want) {
				t.Fatalf("unexpected plan metadata write counts: %v", writes)
			}
			job, ok := server.jobs.Get(current.ID)
			if !ok || job.PlanDegraded || job.RotationAt != "" || job.ManualExpiresAt != manual.Format(time.RFC3339) ||
				job.SubscriptionExpiresAt != fixture.accounts[0].SubscriptionExpiresAt || job.Attempts != fixture.accounts[0].Attempts ||
				!job.LastOperationAt.Equal(fixture.accounts[0].LastOperationAt) || len(server.jobs.List()) != len(fixture.accounts) {
				t.Fatal("account labels did not revert cleanly or changed account operations")
			}
			item, err := server.inventory.Get(t.Context(), current.ID)
			edits := int64(want[credentialPath+"/rotation"] + want[credentialPath+"/plan-degradation"])
			if err != nil || !item.PlanDegraded || (item.RotationAt == "") != clearCredential || item.Revision != current.Revision+edits ||
				item.ManualExpiresAt != "" || item.SubscriptionExpiresAt != subscription || item.SubscriptionPlanSource != current.SubscriptionPlanSource ||
				item.Generation != current.Generation || item.State != current.State || !item.ExpiresAt.Equal(current.ExpiresAt) {
				t.Fatal("credential labels did not persist independently of authorization state", err)
			}
			peer, err := server.inventory.Get(t.Context(), other.ID)
			if err != nil || peer.Revision != other.Revision || peer.PlanDegraded || peer.RotationAt != other.RotationAt || peer.ManualExpiresAt != "" {
				t.Fatal("editing one credential changed its same-email peer", err)
			}
		})
	}
}
