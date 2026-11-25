package console

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"tosub2-go-port/internal/inventory"
)

func TestInventoryRemovalAPIAdmissionAndLocalResult(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "local-removal")
	const path = "/api/inventory/removal"
	request := map[string]any{"ids": []inventory.Selection{{ID: item.ID, Revision: item.Revision}}}
	if w := frontendRequest(s, http.MethodPost, path, request, "wrong-token"); w.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated removal returned %d", w.Code)
	}
	for _, body := range []any{map[string]any{}, map[string]any{"ids": []any{}}, map[string]any{"ids": []any{map[string]any{"id": item.ID}}}, map[string]any{"ids": []any{map[string]any{"id": "../materials", "revision": 1}}}} {
		if w := frontendRequest(s, http.MethodPost, path, body, "test"); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid selection accepted: %d", w.Code)
		}
	}
	if w := frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": true, "revision": 0}, "test"); w.Code != http.StatusOK {
		t.Fatal("maintenance could not be enabled", w.Code)
	}
	if w := frontendRequest(s, http.MethodPost, path, request, "test"); w.Code != http.StatusServiceUnavailable {
		t.Fatal("removal crossed maintenance admission", w.Code)
	}
	if w := frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": false, "revision": 1}, "test"); w.Code != http.StatusOK {
		t.Fatal("maintenance could not be disabled", w.Code)
	}
	w := frontendRequest(s, http.MethodPost, path, request, "test")
	var reply struct {
		Results []inventory.Change `json:"results"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply.Results) != 1 || reply.Results[0].Code != "LOCAL_REMOVED" {
		t.Fatal("local removal failed", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "synthetic-access") || strings.Contains(w.Body.String(), "synthetic-refresh") || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("private API protection missing")
	}
	page := frontendRequest(s, http.MethodGet, "/api/inventory/items", nil, "test")
	var items inventory.Page
	if page.Code != http.StatusOK || json.Unmarshal(page.Body.Bytes(), &items) != nil || items.Total != 0 {
		t.Fatal("deleted item still listed", page.Code)
	}
	download := frontendRequest(s, http.MethodGet, "/api/inventory/items/"+item.ID+"/download", nil, "test")
	if download.Code != http.StatusNotFound {
		t.Fatal("removed material download was not blocked", download.Code)
	}
	if w = frontendRequest(s, http.MethodPost, path, request, "test"); w.Code != http.StatusOK {
		t.Fatal("lost-response replay failed", w.Code)
	}
}
