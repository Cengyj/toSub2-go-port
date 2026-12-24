package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tosub2-go-port/internal/inventory"
)

const itemStatesPath = "/api/inventory/item-states?ids="

func TestInventoryItemStatesReadBoundary(t *testing.T) {
	s := newManualInventoryTestServer(t)
	id := strings.Repeat("a", 64)
	for _, tc := range []struct {
		method, token string
		status        int
	}{
		{http.MethodGet, "wrong", http.StatusForbidden},
		{http.MethodPost, "test", http.StatusNotFound},
	} {
		w := frontendRequest(s, tc.method, itemStatesPath+id, nil, tc.token)
		if w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("request boundary %s returned HTTP %d, cache %q", tc.method, w.Code, w.Header().Get("Cache-Control"))
		}
	}
	ids := make([]string, inventoryStateLimit+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("%064x", i)
	}
	for _, value := range []string{
		"", id + ",", "," + id, id + "," + id, id + "&ids=" + id,
		strings.ToUpper(id), id[:63], strings.Repeat("z", 64), "../items/" + id,
		"id=" + id, id + "&extra=1", id + "&ids=%xx", id + "&ids=;x",
		strings.Join(ids, ","), strings.Repeat(",", 10000),
	} {
		w := frontendRequest(s, http.MethodGet, itemStatesPath+value, nil, "test")
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"invalid"`) || strings.Contains(w.Body.String(), id) {
			t.Fatalf("invalid selection length %d: HTTP %d, response %s", len(value), w.Code, w.Body.String())
		}
	}
	if w := frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": true, "revision": 0}, "test"); w.Code != http.StatusOK {
		t.Fatalf("maintenance returned HTTP %d", w.Code)
	}
	w := frontendRequest(s, http.MethodGet, itemStatesPath+strings.Join(ids[:inventoryStateLimit], "%2C"), nil, "test")
	var result struct {
		Items []struct{ ID, ReadError string }
	}
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Items) != inventoryStateLimit {
		t.Fatalf("maintenance read: HTTP %d, %d items", w.Code, len(result.Items))
	}
	for i, row := range result.Items {
		if row.ID != ids[i] || row.ReadError != "inventory_not_found" {
			t.Fatalf("missing item %d returned the wrong outcome", i)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, itemStatesPath+id, nil)
	req.Host = "127.0.0.1"
	req.Header.Set("X-Console-Token", "test")
	cancelled := httptest.NewRecorder()
	s.Handler().ServeHTTP(cancelled, req)
	if cancelled.Body.Len() != 0 {
		t.Fatal("cancelled read published a response")
	}
}

func TestInventoryItemStatesReadbackAndIndependentFailure(t *testing.T) {
	s := newManualInventoryTestServer(t)
	a := importManualSub2Credential(t, s, "state-first")
	b := importManualSub2Credential(t, s, "state-second")
	corrupt := importManualSub2Credential(t, s, "state-corrupt")
	path := filepath.Join(s.cfg.OutputRoot, "credential-inventory", "v1", "items", corrupt.ID+".json")
	if err := os.WriteFile(path, []byte(`{"synthetic-private":`), 0600); err != nil {
		t.Fatal(err)
	}
	missing := strings.Repeat("b", 64)
	read := func() inventory.Item {
		t.Helper()
		w := frontendRequest(s, http.MethodGet, itemStatesPath+strings.Join([]string{a.ID, missing, corrupt.ID, b.ID}, ","), nil, "test")
		var result struct{ Items []json.RawMessage }
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" ||
			json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Items) != 4 {
			t.Fatalf("batch status HTTP %d items=%d", w.Code, len(result.Items))
		}
		for _, forbidden := range []string{"synthetic-access", "synthetic-refresh", "synthetic-private", s.cfg.OutputRoot} {
			if strings.Contains(w.Body.String(), forbidden) {
				t.Fatalf("batch contained a private field or diagnostic")
			}
		}
		for idx, want := range map[int]struct{ id, code string }{1: {missing, "inventory_not_found"}, 2: {corrupt.ID, "inventory_unavailable"}} {
			var got map[string]string
			if json.Unmarshal(result.Items[idx], &got) != nil || len(got) != 2 || got["id"] != want.id || got["readError"] != want.code {
				t.Fatalf("failure %d did not preserve its own safe outcome", idx)
			}
		}
		var first inventory.Item
		for idx, id := range map[int]string{0: a.ID, 3: b.ID} {
			var fields map[string]json.RawMessage
			var got inventory.Item
			if json.Unmarshal(result.Items[idx], &fields) != nil || json.Unmarshal(result.Items[idx], &got) != nil {
				t.Fatalf("invalid result at %d", idx)
			}
			for name := range fields {
				switch name {
				case "id", "revision", "generation", "email", "state", "actions", "compatible", "scopedReferences", "useTargetSettings", "removalRequestedAt", "removedAt":
				default:
					t.Fatalf("unneeded field %q in selection read", name)
				}
			}
			want, err := s.inventory.Get(t.Context(), id)
			if err != nil || got.ID != want.ID || got.Revision != want.Revision || got.Generation != want.Generation || got.State != want.State ||
				got.Email != want.Email || got.Actions != want.Actions || !slices.Equal(got.Compatible, want.Compatible) ||
				got.ScopedReferences != want.ScopedReferences || got.UseTargetSettings != want.UseTargetSettings ||
				!got.RemovalRequestedAt.Equal(want.RemovalRequestedAt) || !got.RemovedAt.Equal(want.RemovedAt) {
				t.Fatalf("row %d disagrees with current local item, err %v", idx, err)
			}
			if idx == 0 {
				first = got
			}
		}
		return first
	}
	active := read()
	if !active.Actions.Activate || !active.Actions.Remove || !active.Actions.Download || !active.Actions.Upload {
		t.Fatal("active selection lost actions")
	}
	for _, enabled := range []bool{false, true} {
		_, err := s.inventory.Activate(t.Context(), []inventory.Selection{{ID: a.ID, Revision: active.Revision}}, enabled)
		if err != nil {
			t.Fatal(err)
		}
		current := read()
		if current.Revision <= active.Revision || enabled && current.State != "available" || !enabled && current.State != "paused" {
			t.Fatal("stale activation readback")
		}
		active = current
	}
	if _, err := s.inventory.Remove(t.Context(), []inventory.Selection{{ID: a.ID, Revision: active.Revision}}); err != nil {
		t.Fatal(err)
	}
	if tombstone := read(); tombstone.RemovedAt.IsZero() || tombstone.RemovalRequestedAt.IsZero() || tombstone.Actions != (inventory.LocalActions{}) {
		t.Fatal("local removal was not confirmed by durable tombstone")
	}
}
