package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
)

// Share only this fixture's private file root with runConsole.
func lifecycleVault(t *testing.T, cfg config.Config) *credentials.SecureFileStore {
	t.Helper()
	root := filepath.Join(cfg.OutputRoot, "credentials")
	vault, err := credentials.NewSecureFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	return vault
}

func TestConsoleInventoryPolicyFailureIsIsolated(t *testing.T) {
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	for _, damaged := range []string{"cpa", "sub2api"} {
		t.Run(damaged, func(t *testing.T) {
			cfg := lifecycleConfig(t)
			vault := lifecycleVault(t, cfg)
			repo := inventory.New(cfg.OutputRoot, vault)
			account := map[string]any{"type": "oauth", "platform": "openai", "credentials": map[string]any{
				"email": "policy-fixture@example.invalid", "client_id": protocol.DefaultCodexClientID,
				"chatgpt_account_id": "shared", "chatgpt_user_id": "person", "access_token": "private-access", "refresh_token": "private-refresh",
			}, "extension": false}
			raw, err := json.Marshal(account)
			if err != nil {
				t.Fatal(err)
			}
			batch, err := repo.Import(t.Context(), "isolated-import", []inventory.File{{Name: "account.json", Data: raw}})
			if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
				t.Fatal("synthetic credential was not saved", err, batch)
			}
			healthy := "sub2api"
			if damaged == healthy {
				healthy = "cpa"
			}
			var reads, writes atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/admin/accounts":
					_, _ = io.WriteString(w, scopedEmptyAccounts)
				case "/v8/management/credentials":
					_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}, "page": 1, "page_size": 100, "total": 0, "has_more": false, "observed_at": time.Now().UTC()})
				default:
					t.Error("unexpected target request", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(target.Close)
			// Both targets now share a single policy document. A leftover
			// standalone file cannot override it or block the other target.
			var saved fixturePoolView
			seedConsolePolicy(t, cfg, func(request consoleFixtureRequest) {
				request.applySub2(t, map[string]any{"baseUrl": target.URL, "adminApiKey": testSub2Key})
				request(http.MethodPost, "/api/cpa/settings", map[string]any{
					"revision": 0, "baseUrl": target.URL, "adminApiKey": "fixture-cpa", "priority": 0, "weight": 1,
				}, http.StatusOK)
				view := fixturePoolState(t, request(http.MethodGet, "/api/pool-monitor", nil, http.StatusOK))
				p := view.InventoryPolicies[damaged]
				p.Enabled, p.CleanupEnabled, p.TargetCount = true, true, 23
				view.InventoryPolicies[damaged] = p
				saved = fixturePoolState(t, request(http.MethodPost, "/api/pool-monitor", view.draft(damaged, false), http.StatusOK))
			})
			monitorFile := filepath.Join(cfg.OutputRoot, "pool-monitor.json")
			central, err := os.ReadFile(monitorFile)
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(cfg.OutputRoot, "inventory-control-v1", damaged, "policy.json")
			obsolete := []byte(`{"schema":2,"policy":{"enabled":true`)
			if err := privatefile.Write(t.Context(), file, obsolete); err != nil {
				t.Fatal(err)
			}
			server := startLifecycleConsole(t, cfg)
			httpRequest := fixtureConsoleHTTP(t, cfg)
			request := func(method, path string, input any, status int, result any) []byte {
				t.Helper()
				data := httpRequest(method, "/api/"+path, input, status)
				if result != nil {
					if err := json.Unmarshal(data, result); err != nil {
						t.Fatal(path, err)
					}
				}
				return data
			}
			var bootstrap struct {
				Features struct{ CredentialInventory bool }
			}
			request("GET", "bootstrap", nil, 200, &bootstrap)
			var list inventory.Page
			listBytes := request("GET", "inventory/items", nil, 200, &list)
			id := batch.Results[0].ID
			if !bootstrap.Features.CredentialInventory || list.Total != 1 || len(list.Items) != 1 || list.Items[0].ID != id || list.Items[0].State != "available" {
				t.Fatal("local inventory unavailable")
			}
			var receipt inventory.Batch
			batchBytes := request("GET", "inventory/imports/"+batch.ID, nil, 200, &receipt)
			if !reflect.DeepEqual(receipt, batch) || bytes.Contains(listBytes, []byte("private-refresh")) || bytes.Contains(batchBytes, []byte("private-access")) {
				t.Fatal("public list or original import receipt changed")
			}
			var source struct{ Accounts []json.RawMessage }
			request("GET", "inventory/items/"+id+"/download?version=source", nil, 200, &source)
			if len(source.Accounts) != 1 || !bytes.Equal(source.Accounts[0], raw) {
				t.Fatal("source download did not contain the original credential")
			}
			current, err := repo.Download(t.Context(), id, true)
			if err != nil || !bytes.Contains(current, []byte("private-access")) ||
				!bytes.Equal(request("GET", "inventory/items/"+id+"/download?version=current", nil, 200, nil), current) {
				t.Fatal("current grant was not downloadable", err)
			}
			var problem struct {
				Code, Error, Outcome string
			}
			policyPath := "inventory/targets/" + damaged
			var restored replenish.Status
			verifySaved := func() {
				t.Helper()
				request("GET", policyPath, nil, 200, &restored)
				p := restored.Policy
				if p != saved.InventoryPolicies[damaged] || !p.Enabled || !p.CleanupEnabled || p.TargetCount != 23 {
					t.Fatal("standalone settings changed the target's saved switches or limits")
				}
			}
			verifySaved()
			request("PUT", policyPath+"/policy", replenish.DefaultPolicyForTarget(damaged), 404, nil)
			request("POST", "pool-monitor", map[string]any{
				"mode": "inventory", "target": damaged, "revision": saved.Revision, "inventoryPolicy": restored.Policy,
			}, 400, nil)
			if after, err := os.ReadFile(monitorFile); err != nil || !bytes.Equal(after, central) || reads.Load()+writes.Load() != 0 {
				t.Fatal("a retired editor changed the policy or started a remote operation", err)
			}
			var state replenish.Status
			request("GET", "inventory/targets/"+healthy, nil, 200, &state)
			if !state.Connection.Configured {
				t.Fatal("healthy target could not load its saved connection")
			}
			var run replenish.Run
			op := map[string]any{"operationId": "isolation-observe", "policyRevision": state.Policy.Revision, "configRevision": state.Connection.Revision}
			request("POST", "inventory/targets/"+healthy+"/observe", op, 200, &run)
			if run.Target != healthy || run.Observation == nil || !run.Observation.Complete || reads.Load() == 0 || writes.Load() != 0 {
				t.Fatal("healthy target observation did not complete", run.Code)
			}
			// An enabled document missing one target switch must fail closed
			// for both targets, including before the first pass after restart.
			var broken map[string]any
			if err := json.Unmarshal(central, &broken); err != nil {
				t.Fatal(err)
			}
			broken["enabled"] = true
			delete(broken["inventoryPolicies"].(map[string]any)[damaged].(map[string]any), "cleanupEnabled")
			corrupt, err := json.Marshal(broken)
			if err != nil {
				t.Fatal(err)
			}
			replace := func(data []byte) {
				t.Helper()
				if err := privatefile.Write(t.Context(), monitorFile, data); err != nil {
					t.Fatal(err)
				}
			}
			restart := func() {
				t.Helper()
				server.cancel()
				select {
				case <-server.done:
					if server.err != nil {
						t.Fatal("console failed to stop", server.err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("console shutdown timed out")
				}
				server = startLifecycleConsole(t, cfg)
			}
			priorReads := reads.Load()
			verifyBlocked := func() {
				t.Helper()
				for _, name := range []string{damaged, healthy} {
					request("GET", "inventory/targets/"+name, nil, 503, &problem)
					if problem.Code != "policy_unreadable" || !strings.Contains(problem.Error, "策略") {
						t.Fatal("unreadable central policy did not stop both targets")
					}
				}
				// Execution checks the current selection before loading the
				// target policy. Preview reads only the latter.
				for action, code := range map[string]string{"execute": "automatic_target_unreadable", "preview": "policy_unreadable"} {
					request("POST", policyPath+"/"+action, map[string]any{"operationId": "isolation-rejected-" + action,
						"policyRevision": restored.Policy.Revision, "configRevision": restored.Connection.Revision}, 503, &problem)
					if problem.Code != code || problem.Outcome != "not_accepted" {
						t.Fatal("unexpected response to an unreadable policy", action, problem.Code, problem.Outcome)
					}
				}
				request("POST", "pool-monitor", saved.draft(damaged, false), 409, &problem)
				if problem.Outcome != "failed" {
					t.Fatal("a stale editor replaced a damaged authority")
				}
				var runs struct{ Total int }
				request("GET", "inventory/runs?target="+damaged, nil, 200, &runs)
				if runs.Total != 0 {
					t.Fatal("a blocked operation created a local run")
				}
				request("GET", "inventory/items", nil, 200, &list)
				request("GET", "inventory/imports/"+batch.ID, nil, 200, &receipt)
				request("GET", "inventory/runs?target="+healthy, nil, 200, &runs)
				if list.Total != 1 || !reflect.DeepEqual(receipt, batch) || runs.Total != 1 ||
					!bytes.Equal(request("GET", "inventory/items/"+id+"/download?version=current", nil, 200, nil), current) {
					t.Fatal("central policy failure blocked independent inventory, history or download")
				}
				for name, expected := range map[string][]byte{monitorFile: corrupt, file: obsolete} {
					if after, err := os.ReadFile(name); err != nil || !bytes.Equal(after, expected) {
						t.Fatal("an unreadable file was silently replaced", filepath.Base(name), err)
					}
				}
				if reads.Load() != priorReads || writes.Load() != 0 {
					t.Fatal("an unconfirmed policy reached the target")
				}
			}
			replace(corrupt)
			verifyBlocked()
			replace(central)
			verifySaved()
			replace(corrupt)
			restart()
			verifyBlocked()
			replace(central)
			restart()
			verifySaved()
			if reads.Load() != priorReads || writes.Load() != 0 {
				t.Fatal("restoring a paused policy issued remote requests")
			}
		})
	}
}
