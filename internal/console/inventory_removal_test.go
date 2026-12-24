package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tosub2-go-port/internal/inventory"
)

func TestInventoryUnavailableProtectionRejectsBeforeLocalWrite(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "unavailable-protection")
	s.inventory = inventory.NewMetadata(s.cfg.OutputRoot)
	check := func(w *httptest.ResponseRecorder) {
		t.Helper()
		var reply struct {
			Code, Outcome string
			Uncertain     bool
		}
		if w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &reply) != nil ||
			reply.Code != "storage_unavailable" || reply.Outcome != "not_accepted" || reply.Uncertain {
			t.Errorf("pre-admission rejection: HTTP %d %+v", w.Code, reply)
		}
	}
	check(frontendRequest(s, http.MethodPost, "/api/inventory/activation", map[string]any{
		"enabled": false, "ids": []inventory.Selection{{ID: item.ID, Revision: item.Revision}},
	}, "test"))
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	const batchID = "no-protection-import"
	if err := writer.WriteField("operationId", batchID); err != nil {
		t.Fatal(err)
	}
	file, err := writer.CreateFormFile("files", "fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/inventory/imports", &form)
	req.Host = "127.0.0.1"
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("X-Console-Token", "test")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	check(w)
	if _, err := s.inventory.Batch(t.Context(), batchID); !errors.Is(err, inventory.ErrNotFound) {
		t.Fatal("unaccepted import created a batch", err)
	}
	if stored, err := s.inventory.Get(t.Context(), item.ID); err != nil || stored.Revision != item.Revision || stored.State != item.State {
		t.Fatal("unaccepted activation changed the selection", err)
	}
}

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
