package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
)

func TestInventoryManualUploadAdmission(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	path := "/api/inventory/targets/cpa/manual-upload"
	pick := map[string]any{"id": strings.Repeat("a", 64), "revision": 1}
	request := map[string]any{
		"operationId": "manual-synthetic-selection", "policyRevision": 0,
		"configRevision": "fixture-connection", "ids": []any{pick},
	}
	if w := frontendRequest(s, http.MethodPost, path, request, "wrong-token"); w.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated upload returned %d", w.Code)
	}
	for _, field := range []string{"operationId", "policyRevision", "configRevision", "ids"} {
		t.Run("missing_"+field, func(t *testing.T) {
			body := make(map[string]any)
			for k, v := range request {
				if k != field {
					body[k] = v
				}
			}
			if w := frontendRequest(s, http.MethodPost, path, body, "test"); w.Code != http.StatusBadRequest {
				t.Fatalf("invalid upload accepted, status %d", w.Code)
			}
		})
	}
	if w := frontendRequest(s, http.MethodPost, path, request, "test"); w.Code != http.StatusConflict {
		t.Fatalf("unconfigured target returned %d", w.Code)
	}
}

func TestManualCPAUploadLostReceiptStopsNamedBatch(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.replenish.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.monitorVault = &inventoryBrowserVault{&lockedSMSVault{values: map[string]credentials.Credentials{}}, protector}
	s.initializeInventory()
	var writes atomic.Int32
	const endpoint = "/v8/management/credentials"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cpa-private-admin-canary" {
			t.Error("incorrect management credentials")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + endpoint:
			_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "page_size": 100, "total": 0, "has_more": false, "observed_at": time.Now().UTC(), "files": []any{}})
		case "GET " + endpoint + "/download":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "file not found"})
		case "POST " + endpoint:
			writes.Add(1)
			var file map[string]any
			if json.NewDecoder(r.Body).Decode(&file) != nil || file["email"] != "one@example.test" || file["note"] != strings.TrimSuffix(r.URL.Query().Get("name"), ".json") {
				t.Error("wrong credential or remote binding")
			}
			w.WriteHeader(http.StatusOK) // The target accepted the request but lost its JSON receipt.
		default:
			t.Error("unexpected target request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()
	saveCPAFixture(t, s, target.URL)
	var selected []inventory.Selection
	for _, name := range []string{"one", "two"} {
		account := map[string]any{"type": "codex", "email": name + "@example.test", "client_id": protocol.DefaultCodexClientID,
			"access_token": "synthetic-access-" + name, "refresh_token": "synthetic-refresh-" + name, "chatgpt_user_id": name,
			"account_id": "shared-manual-cpa", "expired": "2099-01-01T00:00:00Z"}
		data, err := json.Marshal(account)
		if err != nil {
			t.Fatal(err)
		}
		batch, err := s.inventory.Import(t.Context(), "fixture-"+name, []inventory.File{{Name: name + ".json", Data: data}})
		if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
			t.Fatal("synthetic import failed", err)
		}
		item, err := s.inventory.Get(t.Context(), batch.Results[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		selected = append(selected, inventory.Selection{ID: item.ID, Revision: item.Revision})
	}
	request := map[string]any{"operationId": "manual-cpa-receipt", "configRevision": s.inventoryConnection("cpa").Revision, "policyRevision": 0, "ids": selected}
	for range 2 {
		res := frontendRequest(s, http.MethodPost, "/api/inventory/targets/cpa/manual-upload", request, "test")
		var run replenish.Run
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &run) != nil || len(run.Results) != 2 ||
			run.Code != "upload_result_unknown" || run.Results[0].State != "upload_unknown" || run.Results[1].State != "not_attempted" || writes.Load() != 1 {
			t.Fatalf("status=%d result=%s writes=%d", res.Code, run.Code, writes.Load())
		}
		if strings.Contains(res.Body.String(), "synthetic-access-") || strings.Contains(res.Body.String(), "synthetic-refresh-") || strings.Contains(res.Body.String(), "cpa-private-admin-canary") {
			t.Fatal("manual upload receipt exposed protected material")
		}
	}
	item, err := s.inventory.Get(t.Context(), selected[1].ID)
	if err != nil || item.State != "pending" || item.Revision != selected[1].Revision {
		t.Fatal("second pending credential was touched", err)
	}
}
