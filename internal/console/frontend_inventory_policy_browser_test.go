package console

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/sub2api"
)

func TestFrontendInventoryPolicyInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-policy.jsx")
	for _, scenario := range []struct {
		width int
		theme string
	}{{1440, "light"}, {1280, "white"}, {390, "dark"}, {320, "light"}} {
		t.Run(fmt.Sprintf("%d/%s", scenario.width, scenario.theme), func(t *testing.T) {
			inventoryBrowserScenario(t, assets, scenario.width, scenario.theme, nil)
		})
	}
	t.Run("remote-deletion-reload", testPolicyDeletionReload)
}

func testPolicyDeletionReload(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-policy-reload.jsx")
	app := newManualInventoryTestServer(t)
	var deletions, observations atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Error("unexpected management authentication")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			observations.Add(1)
			if deletions.Load() == 0 {
				writeScopedList(w, scopedErrorAccount(42, "policy-reload"))
			} else {
				writeScopedList(w)
			}
		case "DELETE /api/v1/admin/accounts/42":
			deletions.Add(1)
			fmt.Fprint(w, `{"code":0,"data":{"id":42,"status":"error"}}`)
		default:
			t.Errorf("unexpected target request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(target.Close)
	if err := app.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}, false, true); err != nil {
		t.Fatal(err)
	}
	var submissions, lookups atomic.Int32
	handler := app.Handler()
	inventoryBrowserScenario(t, assets, 390, "dark", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/inventory/targets/sub2api/delete-account":
			submissions.Add(1)
		case r.Method == http.MethodGet && r.URL.Path == "/api/inventory/runs" && r.URL.Query().Get("operationId") != "":
			lookups.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	if submissions.Load() != 1 || deletions.Load() != 1 || observations.Load() != 3 || lookups.Load() != 1 {
		t.Fatalf("local submissions %d, remote deletions %d, remote lists %d, local receipt lookups %d", submissions.Load(), deletions.Load(), observations.Load(), lookups.Load())
	}
}
