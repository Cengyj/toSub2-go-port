package console

import (
	"bytes"
	"embed"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
				case "GET /api/v1/admin/accounts/12":
					// The saved account exists in scope while the synthetic list
					// has not caught up. Reconciliation must still wait.
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
						"id": 12, "platform": "openai", "type": "oauth", "status": "active", "group_ids": []int{7, 19},
					}})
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
			config := map[string]any{"baseUrl": target.URL, "adminApiKey": fixtureScopedKey, "groupIds": []string{"7", "19"},
				"proxyId": "13", "concurrency": "100", "priority": "1", "loadFactor": "250",
				"codexFingerprintMode": "full", "modelWhitelist": "model-one\nmodel-two"}
			resp := frontendRequest(s, http.MethodPut, "/api/integration-settings/sub2api", map[string]any{"revision": 0, "config": config}, "test")
			if resp.Code != http.StatusOK {
				t.Fatalf("protected settings save returned %d", resp.Code)
			}
			resp = frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"protectedRevision": 1}, "test")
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
			p = saveInventoryPolicyV3(t, restarted, "sub2api", false, p)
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
				// The confirmed upload fills one slot. The remaining current
				// deficit ends because this fixture has no independent stock.
				wantCode := "inventory_empty"
				if action == "manual-upload" {
					wantCode = "manual_upload_complete"
				}
				if writes.Load() != 1 || run.Accepted != 1 || run.Code != wantCode || action == "execute" && run.Pending != 0 {
					t.Fatalf("receipts %d, writes %d, outcome %s", run.Accepted, writes.Load(), run.Code)
				}
			} else if writes.Load() != 0 || len(run.Claims) != 0 || run.Planned != 1 || run.Code != "inventory_limited" {
				t.Fatalf("preview did not leave one unsent planned credential, writes %d, outcome %s", writes.Load(), run.Code)
			}
		})
	}
}

// A service connection that was once applied is not a substitute for the
// private settings file. Test a restart as well as the process that saw it.
func TestInventoryMissingSettingsCannotReuseAppliedMonitor(t *testing.T) {
	s := newManualInventoryTestServer(t)
	var calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer target.Close()
	configureInventorySub2(t, s, target.URL, fixtureScopedKey, 7)
	previous := s.inventoryConnection("sub2api")
	policy := replenish.DefaultPolicyForTarget("sub2api")
	policy.ConfigRevision, policy.Enabled = previous.Revision, true
	policy = saveInventoryPolicyV3(t, s, "sub2api", true, policy)
	settingsPath := filepath.Join(s.cfg.OutputRoot, "console-settings", "sub2api.json")
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}
	restarted := NewServer(s.cfg, s.jobs, embed.FS{}, slog.Default(), s.monitorVault)
	t.Cleanup(restarted.Close)
	for _, server := range []*Server{s, restarted} {
		if _, _, ok := server.confirmedSub2Settings(); !ok {
			t.Fatal("fixture lacks a separately persisted monitor binding")
		}
		if current := server.inventoryConnection("sub2api"); current.Configured || current.Revision != "" || current.Adapter != nil {
			t.Fatal("missing service settings revived an applied monitor binding")
		}
		if _, err := server.pipelineConfiguration(t.Context()); err == nil {
			t.Fatal("automatic work was admitted without its service settings")
		}
		request := map[string]any{"operationId": "missing-service-settings", "policyRevision": policy.Revision, "configRevision": previous.Revision}
		res := frontendRequest(server, http.MethodPost, "/api/inventory/targets/sub2api/preview", request, server.token)
		if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "connection_required") || calls.Load() != 0 {
			t.Fatalf("missing service settings: HTTP %d, remote calls %d", res.Code, calls.Load())
		}
	}
	if _, err := os.Lstat(settingsPath); !os.IsNotExist(err) {
		t.Fatal("missing service settings were silently recreated", err)
	}
}

func TestInventoryReadsSavedSub2SettingsIndependentlyOfMonitor(t *testing.T) {
	s := newManualInventoryTestServer(t)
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
	config := map[string]any{"baseUrl": oldTarget.URL, "adminApiKey": fixtureScopedKey, "concurrency": "10"}
	apply := func(s *Server, revision int) {
		t.Helper()
		request := map[string]any{"protectedRevision": revision}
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
	save(0)
	apply(s, 1)
	old := s.inventoryConnection("sub2api")
	if !old.Configured {
		t.Fatal("initial service settings did not provide a connection")
	}
	item := importManualSub2Credential(t, s, "config-divergence")
	target := "/api/inventory/targets/sub2api"
	request := map[string]any{"operationId": "upload-fenced-options", "policyRevision": 0, "configRevision": old.Revision,
		"ids": []inventory.Selection{{ID: item.ID, Revision: item.Revision}}}
	expectSavedOptions := func(server *Server) {
		t.Helper()
		current := server.inventoryConnection("sub2api")
		if !current.Configured || current.Adapter == nil || current.BaseURL != config["baseUrl"] || current.Sub2APIUpload == nil ||
			current.Sub2APIUpload.Concurrency == nil || *current.Sub2APIUpload.Concurrency != 100 {
			t.Fatalf("saved settings unavailable to inventory, issue %q", current.Issue)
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
	save(1)
	expectSavedOptions(s)
	restarted := NewServer(s.cfg, s.jobs, embed.FS{}, slog.Default(), s.monitorVault)
	t.Cleanup(restarted.Close)
	expectSavedOptions(restarted)
	checkApplied(restarted, false)
	apply(restarted, 2)
	checkApplied(restarted, true)
	if current := restarted.inventoryConnection("sub2api"); !current.Configured || current.Sub2APIUpload == nil || *current.Sub2APIUpload.Concurrency != 100 {
		t.Fatal("explicit apply did not restore the matching options")
	}
	// A different process publishes the next protected settings file. The
	// running server may already have cached the previous confirmed match.
	config["baseUrl"], config["adminApiKey"] = newTarget.URL, rotatedScopedKey
	save(2)
	expectSavedOptions(restarted)
	checkApplied(restarted, false)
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
	// An incomplete monitor file must never override saved service settings.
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
	if current := restarted.inventoryConnection("sub2api"); !current.Configured || current.Revision != now.Revision || current.Sub2APIUpload == nil || current.Sub2APIUpload.Concurrency == nil || *current.Sub2APIUpload.Concurrency != 100 {
		t.Fatal("an incomplete monitor file replaced saved inventory options")
	}
}

// Saving the service connection is sufficient for future inventory operations.
// The policy's older config revision remains historical evidence, while each
// request must still name the current connection version it intends to use.
func TestInventoryFollowsSavedSub2ConnectionWithoutPolicyRebind(t *testing.T) {
	for _, action := range []string{"execute", "preview", "manual-upload"} {
		t.Run(action, func(t *testing.T) {
			var requests, writes atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Header.Get("x-api-key") != rotatedScopedKey {
					t.Error("inventory used the superseded service management key")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					writeScopedList(w)
				case "GET /api/v1/admin/accounts/83":
					// The saved account exists in scope while the synthetic list
					// has not caught up. Reconciliation must still wait.
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
						"id": 83, "platform": "openai", "type": "oauth", "status": "active", "group_ids": []int{7, 19},
					}})
				case "POST " + scopedImportEndpoint:
					writes.Add(1)
					var payload struct {
						GroupIDs       []int `json:"group_ids"`
						Concurrency    int
						UpdateExisting *bool `json:"update_existing"`
					}
					if json.NewDecoder(r.Body).Decode(&payload) != nil || !slices.Equal(payload.GroupIDs, []int{7, 19}) ||
						payload.Concurrency != 100 || payload.UpdateExisting == nil || *payload.UpdateExisting {
						t.Error("dispatch did not follow current service upload settings")
					}
					writeScopedReceipt(w, "created", 83)
				default:
					t.Errorf("unexpected synthetic target request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer target.Close()
			s := newManualInventoryTestServer(t)
			config := map[string]any{"baseUrl": target.URL, "adminApiKey": fixtureScopedKey, "groupIds": []string{"2"}, "concurrency": "10"}
			saveService := func(revision int) {
				t.Helper()
				resp := frontendRequest(s, http.MethodPut, "/api/integration-settings/sub2api", map[string]any{"revision": revision, "config": config}, "test")
				if resp.Code != http.StatusOK {
					t.Fatalf("service settings save returned %d", resp.Code)
				}
				resp = frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"protectedRevision": revision + 1}, "test")
				if resp.Code != http.StatusOK {
					t.Fatalf("saved service settings apply returned %d", resp.Code)
				}
			}
			saveService(0)
			const endpoint = "/api/inventory/targets/sub2api"
			old := s.inventoryConnection("sub2api")
			policy := replenish.DefaultPolicy()
			policy.Enabled, policy.TargetCount, policy.RoundLimit, policy.ConfigRevision = true, 1, 1, old.Revision
			policy = saveInventoryPolicyV3(t, s, "sub2api", false, policy)
			policyPath := s.poolMonitorFile()
			policyBefore, err := os.ReadFile(policyPath)
			if err != nil {
				t.Fatal(err)
			}
			item := importManualSub2Credential(t, s, "follow-service-"+action)
			selected := []inventory.Selection{{ID: item.ID, Revision: item.Revision}}
			if action != "manual-upload" {
				resp := frontendRequest(s, http.MethodPost, "/api/inventory/activation", map[string]any{"enabled": true, "ids": selected}, "test")
				if resp.Code != http.StatusOK {
					t.Fatalf("inventory activation returned %d", resp.Code)
				}
			}
			config["adminApiKey"], config["groupIds"], config["concurrency"] = rotatedScopedKey, []string{"7", "19"}, "100"
			saveService(1)
			current := s.inventoryConnection("sub2api")
			if !current.Configured || old.Revision == current.Revision {
				t.Fatal("service changes did not produce a current confirmed connection")
			}
			readStatus := func(server *Server) {
				t.Helper()
				for range 3 {
					var status replenish.Status
					resp := frontendRequest(server, http.MethodGet, endpoint, nil, "test")
					if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &status) != nil ||
						!status.Connection.Configured || status.Connection.Revision != current.Revision || !reflect.DeepEqual(status.Policy, policy) {
						t.Fatalf("read or restart changed the policy or lost current configuration, HTTP %d", resp.Code)
					}
					options := status.Connection.Sub2APIUpload
					if options == nil || !slices.Equal(options.GroupIDs, []int{7, 19}) || options.Concurrency == nil || *options.Concurrency != 100 {
						t.Fatal("status did not use service page groups and options")
					}
					if strings.Contains(resp.Body.String(), fixtureScopedKey) || strings.Contains(resp.Body.String(), rotatedScopedKey) {
						t.Fatal("status exposed management credentials")
					}
				}
				actual, err := os.ReadFile(policyPath)
				if err != nil || !bytes.Equal(actual, policyBefore) {
					t.Fatal("local status read rewrote the saved policy", err)
				}
			}
			readStatus(s)
			restarted := NewServer(s.cfg, s.jobs, embed.FS{}, slog.Default(), s.monitorVault)
			t.Cleanup(restarted.Close)
			readStatus(restarted)
			if requests.Load() != 0 {
				t.Fatal("service save, status read or restart contacted the remote target")
			}
			input := map[string]any{"operationId": "service-follows-" + action, "policyRevision": policy.Revision, "configRevision": old.Revision}
			if action == "manual-upload" {
				input["ids"] = selected
			}
			resp := frontendRequest(restarted, http.MethodPost, endpoint+"/"+action, input, "test")
			if resp.Code != http.StatusConflict || requests.Load() != 0 {
				t.Fatalf("old request revision was not fenced before network access, HTTP %d", resp.Code)
			}
			input["configRevision"] = current.Revision
			resp = frontendRequest(restarted, http.MethodPost, endpoint+"/"+action, input, "test")
			var run replenish.Run
			if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &run) != nil || run.ConfigRevision != current.Revision || run.PolicyRevision != policy.Revision {
				t.Fatalf("current connection required a redundant policy save, HTTP %d", resp.Code)
			}
			if action == "preview" {
				if writes.Load() != 0 || run.Planned != 1 || run.Code != "plan_ready" || len(run.Claims) != 0 {
					t.Fatalf("preview changed inventory or lost its plan: code %s, writes %d", run.Code, writes.Load())
				}
			} else if writes.Load() != 1 || run.Accepted != 1 || (action == "execute" && (run.Code != "count_satisfied_pending_visibility" || run.Pending != 0)) || (action == "manual-upload" && run.Code != "manual_upload_complete") {
				t.Fatalf("current service connection did not receive one upload: code %s, writes %d", run.Code, writes.Load())
			}
			if action != "manual-upload" && (run.PolicySnapshot == nil || !slices.Equal(run.PolicySnapshot.GroupIDs, []int{7, 19})) {
				t.Fatal("operation snapshot did not capture current service groups")
			}
			readStatus(restarted)
		})
	}
}
