package console

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"tosub2-go-port/internal/inventory"
)

// Both import formats use the production App and real HTTP handlers. The
// private fixture has no worker or remote adapter, and rejects unrelated writes.
func TestFrontendAccountDirectoryImportsInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "account-directory-import.jsx")
	for _, width := range []int{1440, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			fixture := newDirectoryBrowserFixture(t, 0)
			s := fixture.server
			handler := s.Handler()
			var mu sync.Mutex
			var accountImports, credentialImports, unexpectedWrites, legacyLists, jobItemRequests int
			requests := map[string]int{}
			inventoryBrowserScenarioWithBudget(t, assets, width, map[bool]string{true: "dark", false: "light"}[width == 390], http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/fixture/counts" {
					mu.Lock()
					counts := map[string]any{
						"accountImports": accountImports, "credentialImports": credentialImports,
						"unexpectedWrites": unexpectedWrites, "legacyLists": legacyLists, "jobItemRequests": jobItemRequests,
					}
					mu.Unlock()
					page, err := s.inventory.List(r.Context(), inventory.Query{})
					if err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					counts["accounts"] = len(s.jobs.List())
					counts["credentials"] = page.Total
					writeJSON(w, http.StatusOK, counts)
					return
				}
				mu.Lock()
				requests[r.Method+" "+r.URL.Path]++
				if r.URL.Path == "/api/jobs" || r.URL.Path == "/api/jobs/query" ||
					r.URL.Path == "/api/inventory/items" || r.URL.Path == "/api/account-summary" {
					legacyLists++
				}
				if strings.HasPrefix(r.URL.Path, "/api/jobs/") && r.URL.Path != "/api/jobs/batch" {
					jobItemRequests++
				}
				blocked := false
				if r.Method != http.MethodGet {
					switch {
					case r.Method == http.MethodPost && r.URL.Path == "/api/jobs/batch":
						accountImports++
					case r.Method == http.MethodPost && r.URL.Path == "/api/inventory/imports":
						credentialImports++
					case r.Method == http.MethodPost && r.URL.Path == "/api/account-directory/query":
						// This is the read-only exact selection query.
					default:
						unexpectedWrites++
						blocked = true
					}
				}
				mu.Unlock()
				if blocked {
					writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "isolated import fixture rejects unrelated writes"})
					return
				}
				handler.ServeHTTP(w, r)
			}), 25000)
			mu.Lock()
			defer mu.Unlock()
			if accountImports != 1 || credentialImports != 1 || unexpectedWrites != 0 || legacyLists != 0 || jobItemRequests != 0 {
				t.Fatalf("import boundary: account imports=%d credential imports=%d unexpected writes=%d legacy lists=%d job item requests=%d requests=%v",
					accountImports, credentialImports, unexpectedWrites, legacyLists, jobItemRequests, requests)
			}
			accounts := s.jobs.List()
			if len(accounts) != 2 {
				t.Fatalf("expected seed plus one imported account, got %d jobs", len(accounts))
			}
			emails := map[string]bool{}
			for _, account := range accounts {
				emails[account.Email] = true
			}
			if !emails["directory-extra@example.invalid"] || !emails["unified-import-account@example.invalid"] {
				t.Fatal("account import lost the seed or admitted a hidden account draft")
			}
			page, err := s.inventory.List(t.Context(), inventory.Query{})
			if err != nil {
				t.Fatal(err)
			}
			if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Email != "unified-import-credential@example.invalid" {
				t.Fatal("credential import did not persist exactly one synthetic credential")
			}
			if requests["GET /api/account-directory"] == 0 {
				t.Fatal("imports did not refresh the unified directory")
			}
			t.Logf("account imports=%d credential imports=%d final accounts=%d credentials=%d; no duplicate, hidden-form, legacy-list, or Job-item request",
				accountImports, credentialImports, len(accounts), page.Total)
		})
	}
}
