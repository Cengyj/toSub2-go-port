package console

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/inventory"
)

func TestFrontendInventoryRemovalInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-removal.jsx")
	for _, scenario := range []struct {
		width int
		theme string
	}{{1280, "light"}, {390, "dark"}} {
		t.Run(fmt.Sprintf("%d/%s", scenario.width, scenario.theme), func(t *testing.T) {
			inventoryBrowserScenario(t, assets, scenario.width, scenario.theme, nil)
		})
	}
	reload := inventoryBrowserAssets(t, "inventory-removal-reload.jsx")
	t.Run("reload-committed", func(t *testing.T) { testInventoryRemovalReload(t, reload, true) })
	t.Run("reload-unsubmitted", func(t *testing.T) { testInventoryRemovalReload(t, reload, false) })
}

func TestFrontendInventoryReimportInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-reimport.jsx")
	app := newManualInventoryTestServer(t)
	var imports, removals, otherWrites atomic.Int32
	handler := app.Handler()
	inventoryBrowserScenario(t, assets, 1280, "light", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			switch r.URL.Path {
			case "/api/inventory/imports":
				imports.Add(1)
			case "/api/inventory/removal":
				removals.Add(1)
			default:
				otherWrites.Add(1)
			}
		}
		handler.ServeHTTP(w, r)
	}))
	page, err := app.inventory.List(t.Context(), inventory.Query{})
	if err != nil || page.Total != 1 || page.Items[0].Generation != 2 || imports.Load() != 2 || removals.Load() != 1 || otherWrites.Load() != 0 {
		t.Fatalf("stock=%d imports=%d removals=%d other writes=%d err=%v", page.Total, imports.Load(), removals.Load(), otherWrites.Load(), err)
	}
}

func testInventoryRemovalReload(t *testing.T, assets map[string][]byte, committed bool) {
	app := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, app, "remove-reload")
	spare := importManualSub2Credential(t, app, "remove-spare")
	var attempts, reads, targetRequests atomic.Int32
	handler := app.Handler()
	inventoryBrowserScenario(t, assets, 390, "dark", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/inventory/removal":
			if attempts.Add(1) == 1 {
				if committed {
					first := httptest.NewRecorder()
					handler.ServeHTTP(first, r)
					if first.Code != http.StatusOK {
						t.Errorf("first local deletion returned HTTP %d", first.Code)
					}
				}
				w.WriteHeader(http.StatusBadGateway)
				return
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/inventory/items/"+item.ID:
			reads.Add(1)
		case strings.HasPrefix(r.URL.Path, "/api/inventory/targets/"):
			targetRequests.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	want := int32(1)
	if !committed {
		want++ // The browser explicitly retries the still-current selection.
	}
	if attempts.Load() != want || reads.Load() != 1 || targetRequests.Load() != 0 {
		t.Fatalf("removal writes=%d, receipt reads=%d, target requests=%d", attempts.Load(), reads.Load(), targetRequests.Load())
	}
	page, err := app.inventory.List(t.Context(), inventory.Query{})
	if err != nil || page.Total != 1 || page.Items[0].ID != spare.ID {
		t.Fatalf("unexpected stock after recovery: total=%d err=%v", page.Total, err)
	}
}
