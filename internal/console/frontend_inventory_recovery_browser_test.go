package console

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

func testInventorySavedQuotaBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-write-recovery.jsx")
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "saved-quota")
	var creates, quotaReads atomic.Int32
	var mu sync.Mutex
	var name string
	var material map[string]any
	const path = "/v8/management/credentials"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + path + "/download":
			if name == "" {
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"error":"file not found"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(material)
		case "POST " + path:
			if json.NewDecoder(r.Body).Decode(&material) != nil {
				t.Error("missing uploaded material")
			}
			name = r.URL.Query().Get("name")
			creates.Add(1)
			io.WriteString(w, `{"status":"ok"}`)
		case "GET " + path:
			row := map[string]any{"name": name, "auth_index": "saved-index", "type": "codex", "provider": "codex", "account_type": "oauth", "source": "file",
				"status": "active", "disabled": false, "unavailable": false, "runtime_only": false, "updated_at": time.Now().UTC(), "email": item.Email,
				"id_token": map[string]any{"chatgpt_account_id": item.Workspace, "plan_type": "plus"}, "note": material["note"]}
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{row}, "total": 1, "page": 1, "page_size": 100, "has_more": false, "observed_at": time.Now().UTC()})
		case "POST /v8/management/requests/api-call":
			quotaReads.Add(1)
			w.WriteHeader(http.StatusForbidden)
		default:
			t.Errorf("unexpected CPA request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()
	saveCPAFixture(t, s, target.URL)
	s.initializePoolMonitor()
	handler := s.Handler()
	inventoryBrowserScenario(t, assets, 390, "light", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/counts" {
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": "quota"})
			return
		}
		handler.ServeHTTP(w, r)
	}))
	rows, _, err := s.replenish.Runs("cpa", "", 1, 1)
	if err != nil || len(rows) != 1 || rows[0].Accepted != 1 || rows[0].InspectionCode != "management_forbidden" ||
		rows[0].Observation == nil || rows[0].Observation.QuotaComplete || creates.Load() != 1 || quotaReads.Load() != 1 {
		t.Fatalf("CPA creates %d, quota reads %d, runs %d, err %v", creates.Load(), quotaReads.Load(), len(rows), err)
	}
}

func testInventoryUploadRecoveryBrowser(t *testing.T, mode string) {
	assets := inventoryBrowserAssets(t, "inventory-write-recovery.jsx")
	s := newManualInventoryTestServer(t)
	if mode == "upload-reload" {
		importManualSub2Credential(t, s, "other-pick")
	}
	item := importManualSub2Credential(t, s, "upload-reload")
	var creates, submissions, reads atomic.Int32
	interrupted := mode == "interrupted-receipt"
	runDir := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs")
	checkpoint := make(chan []byte, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint || r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Errorf("unexpected target request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if interrupted {
			// Preserve the actual run checkpoint on disk at send time.
			paths, err := filepath.Glob(filepath.Join(runDir, "*.json"))
			if err != nil || len(paths) != 1 {
				t.Error("missing admitted upload")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			b, err := os.ReadFile(paths[0])
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			checkpoint <- b
		}
		writeScopedReceipt(w, "created", int(creates.Add(1)))
	}))
	defer target.Close()
	if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey}, false, true); err != nil {
		t.Fatal(err)
	}
	maintenance := mode == "maintenance-admission"
	if maintenance {
		if err := s.maintenance.Change(t.Context(), true, s.maintenance.Status().Revision); err != nil {
			t.Fatal(err)
		}
		s.applyMaintenance()
	}
	var acceptedID atomic.Value
	committed := make(chan struct{})
	reloaded := make(chan struct{})
	var markCommit, markReload sync.Once
	handler := s.Handler()
	inventoryBrowserScenario(t, assets, 390, "dark", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/fixture/counts":
			if r.URL.Query().Has("afterCommit") {
				select {
				case <-committed:
				case <-r.Context().Done():
					return
				}
			}
			if r.URL.Query().Get("phase") == "1" && acceptedID.Load() != nil {
				markReload.Do(func() { close(reloaded) })
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": mode, "creates": creates.Load(), "submissions": submissions.Load(), "committed": acceptedID.Load() != nil})
			return
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/manual-upload"):
			submissions.Add(1)
			if !maintenance {
				reply := httptest.NewRecorder()
				handler.ServeHTTP(reply, r)
				var run replenish.Run
				if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &run) != nil || run.Accepted != 1 {
					t.Errorf("original upload not committed: status %d accepted %d", reply.Code, run.Accepted)
				}
				if interrupted {
					// Simulate a stop after the item was saved but before the
					// final numbered run could replace its previous checkpoint.
					select {
					case saved := <-checkpoint:
						if err := privatefile.Write(r.Context(), filepath.Join(runDir, run.OperationID+".json"), saved); err != nil {
							t.Error(err)
						}
					default:
						t.Error("missing upload checkpoint")
					}
				}
				acceptedID.Store(run.OperationID)
				markCommit.Do(func() { close(committed) })
				// The browser reloads the whole document while this response
				// is still outstanding. No error callback can save its ID.
				select {
				case <-r.Context().Done():
				case <-reloaded:
				case <-time.After(15 * time.Second):
					t.Error("browser did not reload the pending upload")
				}
				return
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/inventory/runs" && r.URL.Query().Has("operationId"):
			n := reads.Add(1)
			if r.URL.Query().Get("target") != "sub2api" || r.URL.Query().Get("operationId") != acceptedID.Load() {
				t.Error("receipt lookup did not use the original target and operation")
			}
			if interrupted && n == 1 {
				// The journal for the selected item is unavailable only on this GET.
				path := filepath.Join(s.cfg.OutputRoot, "credential-inventory", "v1", "items", item.ID+".json")
				if err := os.Rename(path, path+".held"); err != nil {
					t.Error(err)
					return
				}
				defer func() {
					if err := os.Rename(path+".held", path); err != nil {
						t.Error(err)
					}
				}()
			}
		}
		handler.ServeHTTP(w, r)
	}))
	wantSubmissions, wantReads := int32(1), int32(1)
	if maintenance {
		wantSubmissions, wantReads = 2, 0
	} else if interrupted {
		wantReads = 2
	}
	current, err := s.inventory.Get(t.Context(), item.ID)
	if err != nil || current.State != "accepted" || current.RemoteID != "1" || submissions.Load() != wantSubmissions || reads.Load() != wantReads || creates.Load() != 1 {
		t.Fatalf("final state %s, remote id %s, submissions %d, reads %d, remote writes %d: %v", current.State, current.RemoteID, submissions.Load(), reads.Load(), creates.Load(), err)
	}
}

func testInventoryActivationRecoveryBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-write-recovery.jsx")
	s := newManualInventoryTestServer(t)
	first := importManualSub2Credential(t, s, "activation-a")
	second := importManualSub2Credential(t, s, "activation-b")
	var writes, readsA, readsB atomic.Int32
	handler := s.Handler()
	inventoryBrowserScenario(t, assets, 1280, "light", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/fixture/counts":
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": "activation", "firstId": first.ID, "secondId": second.ID})
			return
		case r.Method == http.MethodPost && r.URL.Path == "/api/inventory/activation":
			writes.Add(1)
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, r)
			if reply.Code != http.StatusOK {
				t.Errorf("activation returned %d", reply.Code)
			}
			w.WriteHeader(http.StatusBadGateway)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/api/inventory/items/"+first.ID:
			readsA.Add(1)
		case r.Method == http.MethodGet && r.URL.Path == "/api/inventory/items/"+second.ID:
			if readsB.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	for _, id := range []string{first.ID, second.ID} {
		item, err := s.inventory.Get(t.Context(), id)
		if err != nil || item.State != "paused" {
			t.Fatalf("activation state %s: %v", item.State, err)
		}
	}
	if writes.Load() != 1 || readsA.Load() != 1 || readsB.Load() != 2 {
		t.Fatalf("activation writes %d, first item reads %d, second item reads %d", writes.Load(), readsA.Load(), readsB.Load())
	}
}
