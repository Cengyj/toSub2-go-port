package console

import (
	"embed"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/replenish"
)

func TestInventoryUsesSavedSub2UploadSettingsAfterRestart(t *testing.T) {
	for _, action := range []string{"execute", "preview", "manual-upload"} {
		t.Run(action, func(t *testing.T) {
			var writes atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("x-api-key") != fixtureScopedKey {
					t.Error("request did not use the saved management key")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					writeScopedList(w)
				case "POST " + scopedImportEndpoint:
					writes.Add(1)
					var payload struct {
						GroupIDs              []int `json:"group_ids"`
						ProxyID               int   `json:"proxy_id"`
						Concurrency, Priority int
						LoadFactor            int `json:"load_factor"`
						Extra                 struct {
							Fingerprint string `json:"codex_fingerprint_mode"`
						} `json:"extra"`
						CredentialExtras struct {
							Models map[string]string `json:"model_mapping"`
						} `json:"credential_extras"`
						UpdateExisting *bool `json:"update_existing"`
					}
					if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.UpdateExisting == nil || *payload.UpdateExisting ||
						!slices.Equal(payload.GroupIDs, []int{7, 19}) || payload.ProxyID != 13 || payload.Concurrency != 100 ||
						payload.Priority != 1 || payload.LoadFactor != 250 || payload.Extra.Fingerprint != "full" ||
						!reflect.DeepEqual(payload.CredentialExtras.Models, map[string]string{"model-one": "model-one", "model-two": "model-two"}) {
						t.Error("outgoing inventory request differs from the settings saved for this service")
					}
					writeScopedReceipt(w, "created", 12)
				default:
					t.Errorf("unexpected protocol request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer target.Close()

			s := newManualInventoryTestServer(t)
			s.initializeIntegrationSettings()
			config := map[string]any{"baseUrl": target.URL, "adminApiKey": fixtureScopedKey, "groupIds": []string{"7", "19"},
				"proxyId": "13", "concurrency": "100", "priority": "1", "loadFactor": "250",
				"codexFingerprintMode": "full", "modelWhitelist": "model-one\nmodel-two"}
			resp := frontendRequest(s, http.MethodPut, "/api/integration-settings/sub2api", map[string]any{"revision": 0, "config": config}, "test")
			if resp.Code != http.StatusOK {
				t.Fatalf("protected settings save returned %d", resp.Code)
			}
			resp = frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"protectedRevision": 1, "config": config}, "test")
			if resp.Code != http.StatusOK {
				t.Fatalf("apply saved settings returned %d", resp.Code)
			}
			item := importManualSub2Credential(t, s, "config-example")
			restarted := NewServer(s.cfg, s.jobs, embed.FS{}, slog.Default(), s.monitorVault)
			t.Cleanup(restarted.Close)
			const path = "/api/inventory/targets/sub2api"
			var status replenish.Status
			resp = frontendRequest(restarted, http.MethodGet, path, nil, "test")
			if resp.Code != http.StatusOK || strings.Contains(resp.Body.String(), fixtureScopedKey) ||
				json.Unmarshal(resp.Body.Bytes(), &status) != nil || !status.Connection.Configured || status.Connection.Revision != s.inventoryConnection("sub2api").Revision {
				t.Fatalf("restored target configuration not confirmed, status %d", resp.Code)
			}
			o := status.Connection.Sub2APIUpload
			if o == nil || !slices.Equal(o.GroupIDs, []int{7, 19}) || o.ProxyID != 13 || o.Concurrency == nil || *o.Concurrency != 100 ||
				o.Priority == nil || *o.Priority != 1 || o.LoadFactor == nil || *o.LoadFactor != 250 || o.CodexFingerprintMode != "full" ||
				!slices.Equal(o.ModelWhitelist, []string{"model-one", "model-two"}) {
				t.Fatal("upload confirmation data differs from stored settings")
			}
			p := status.Policy
			p.Enabled, p.ConfigRevision = true, status.Connection.Revision
			resp = frontendRequest(restarted, http.MethodPut, path+"/policy", p, "test")
			if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &p) != nil {
				t.Fatalf("policy save status %d", resp.Code)
			}
			selected := []inventory.Selection{{ID: item.ID, Revision: item.Revision}}
			input := map[string]any{"operationId": "service-options-" + action, "policyRevision": p.Revision, "configRevision": p.ConfigRevision}
			if action == "manual-upload" {
				input["ids"] = selected
			} else {
				resp = frontendRequest(restarted, http.MethodPost, "/api/inventory/activation", map[string]any{"enabled": true, "ids": selected}, "test")
				if resp.Code != http.StatusOK {
					t.Fatalf("activation status %d", resp.Code)
				}
			}
			resp = frontendRequest(restarted, http.MethodPost, path+"/"+action, input, "test")
			var run replenish.Run
			if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &run) != nil {
				t.Fatalf("inventory action status %d", resp.Code)
			}
			if action != "preview" {
				if writes.Load() != 1 || run.Accepted != 1 || run.Code != "verification_pending" {
					t.Fatalf("receipts %d, writes %d, outcome %s", run.Accepted, writes.Load(), run.Code)
				}
			} else if writes.Load() != 0 || len(run.Claims) != 0 || run.Planned != 1 || run.Code != "plan_ready" {
				t.Fatalf("preview did not leave one unsent planned credential, writes %d, outcome %s", writes.Load(), run.Code)
			}
		})
	}
}

func TestProtectedSub2SettingsFenceStaleMonitorBeforeAndAfterRestart(t *testing.T) {
	s := newManualInventoryTestServer(t)
	s.initializeIntegrationSettings()
	var oldWrites, newWrites atomic.Int32
	oldTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oldWrites.Add(1)
		t.Errorf("contacted previous saved target %s", r.Method)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer oldTarget.Close()
	newTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint || r.Header.Get("x-api-key") != rotatedScopedKey {
			t.Error("did not use the newly applied target and key")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		newWrites.Add(1)
		writeScopedReceipt(w, "created", 43)
	}))
	defer newTarget.Close()
	// First exercise legacy installations with only a confirmed monitor file.
	config := map[string]any{"baseUrl": oldTarget.URL, "adminApiKey": fixtureScopedKey, "concurrency": "10"}
	apply := func(s *Server, revision int) {
		t.Helper()
		request := map[string]any{"config": config}
		if revision > 0 {
			request["protectedRevision"] = revision
		}
		w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", request, "test")
		if w.Code != http.StatusOK {
			t.Fatalf("apply settings returned %d", w.Code)
		}
	}
	save := func(revision int) {
		t.Helper()
		w := frontendRequest(s, http.MethodPut, "/api/integration-settings/sub2api", map[string]any{"config": config, "revision": revision}, "test")
		if w.Code != http.StatusOK {
			t.Fatalf("save settings returned %d", w.Code)
		}
	}
	apply(s, 0)
	old := s.inventoryConnection("sub2api")
	if !old.Configured {
		t.Fatal("existing installation with no protected settings lost the confirmed connection")
	}
	item := importManualSub2Credential(t, s, "config-divergence")
	target := "/api/inventory/targets/sub2api"
	request := map[string]any{"operationId": "upload-fenced-options", "policyRevision": 0, "configRevision": old.Revision,
		"ids": []inventory.Selection{{ID: item.ID, Revision: item.Revision}}}
	expectBlocked := func(server *Server, issue string) {
		t.Helper()
		current := server.inventoryConnection("sub2api")
		if current.Configured || current.Adapter != nil || current.Issue != issue {
			t.Fatalf("unapplied settings allowed stale dispatch or lost reason %q", current.Issue)
		}
		resp := frontendRequest(server, http.MethodPost, target+"/manual-upload", request, "test")
		if resp.Code != http.StatusConflict || oldWrites.Load() != 0 || newWrites.Load() != 0 {
			t.Fatalf("settings disagreement reached the target, status %d", resp.Code)
		}
	}
	checkApplied := func(server *Server, expected bool) {
		t.Helper()
		resp := frontendRequest(server, http.MethodGet, "/api/integration-settings/sub2api", nil, "test")
		var status struct{ Applied *bool }
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &status) != nil || status.Applied == nil || *status.Applied != expected {
			t.Fatalf("expected applied=%t on read, HTTP %d", expected, resp.Code)
		}
	}
	// The service address is unchanged. The newer concurrency alone must fence
	// the previous write settings even if the browser lost its apply request.
	config["concurrency"] = "100"
	save(0)
	expectBlocked(s, "upload_settings_changed")
	restarted := NewServer(s.cfg, s.jobs, embed.FS{}, slog.Default(), s.monitorVault)
	t.Cleanup(restarted.Close)
	expectBlocked(restarted, "upload_settings_changed")
	checkApplied(restarted, false)
	apply(restarted, 1)
	checkApplied(restarted, true)
	if current := restarted.inventoryConnection("sub2api"); !current.Configured || current.Sub2APIUpload == nil || *current.Sub2APIUpload.Concurrency != 100 {
		t.Fatal("explicit apply did not restore the matching options")
	}
	// A different process publishes the next protected settings file. The
	// running server may already have cached the previous confirmed match.
	config["baseUrl"], config["adminApiKey"] = newTarget.URL, rotatedScopedKey
	save(1)
	expectBlocked(restarted, "upload_settings_changed")
	checkApplied(restarted, false)
	apply(restarted, 2)
	checkApplied(restarted, true)
	now := restarted.inventoryConnection("sub2api")
	if !now.Configured || now.BaseURL != newTarget.URL || now.Revision == old.Revision {
		t.Fatal("new target did not acquire a distinct configured revision")
	}
	request["configRevision"] = now.Revision
	resp := frontendRequest(restarted, http.MethodPost, target+"/manual-upload", request, "test")
	var run replenish.Run
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &run) != nil || run.Accepted != 1 || oldWrites.Load() != 0 || newWrites.Load() != 1 {
		t.Fatalf("matching confirmed configuration did not permit one creation, status %d", resp.Code)
	}
	// Startup with a protected document and a legacy monitor that omitted
	// upload options must not silently fall back to the source concurrency.
	raw, err := os.ReadFile(restarted.monitorFile())
	var monitor map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &monitor) != nil {
		t.Fatal("could not load synthetic monitor file", err)
	}
	delete(monitor, "inventoryUploadOptions")
	raw, err = json.Marshal(monitor)
	if err != nil || os.WriteFile(restarted.monitorFile(), raw, 0600) != nil {
		t.Fatal("could not reproduce missing dispatch settings")
	}
	restarted.initializeMonitor()
	if current := restarted.inventoryConnection("sub2api"); current.Configured || current.Issue != "upload_settings_changed" {
		t.Fatal("active monitor with missing saved upload options enabled dispatch")
	}
}
