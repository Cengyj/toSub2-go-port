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
			// Use an enabled policy from the previous launch. A damaged
			// policy must never admit another check after restart.
			service, err := replenish.New(cfg.OutputRoot, repo, replenish.Dependencies{Connection: func(string) replenish.Connection {
				return replenish.Connection{Configured: true, Revision: "fixture-connection"}
			}})
			if err != nil {
				t.Fatal(err)
			}
			saved := replenish.DefaultPolicy()
			saved.TargetCount = 23
			saved.Enabled, saved.CleanupEnabled, saved.ConfigRevision = true, true, "fixture-connection"
			saved, err = service.Save(t.Context(), damaged, saved)
			if closeErr := service.Close(t.Context()); err != nil || closeErr != nil {
				t.Fatal("save initial target policy", err, closeErr)
			}
			file := filepath.Join(cfg.OutputRoot, "inventory-control-v1", damaged, "policy.json")
			backup, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			corrupt := []byte(`{"schema":2,"policy":{"enabled":true`)
			if err := privatefile.Write(t.Context(), file, corrupt); err != nil {
				t.Fatal(err)
			}
			startLifecycleConsole(t, cfg)
			request := func(method, path string, input any, status int, result any) []byte {
				t.Helper()
				got, headers, data := requestConsoleHTTP(t, "http://"+cfg.Addr(), cfg.StartupToken, method, "/api/"+path, input)
				if got != status || headers.Get("Cache-Control") != "no-store" {
					t.Fatalf("%s %s: HTTP %d, cache control %q", method, path, got, headers.Get("Cache-Control"))
				}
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
			request("GET", policyPath, nil, 503, &problem)
			if problem.Code != "policy_unreadable" || !strings.Contains(problem.Error, "策略") {
				t.Fatal("target status did not identify its unreadable policy")
			}
			// The old editor must not bypass the unified controller, including
			// while a legacy policy is unreadable. A unified migration cannot
			// replace that unreadable policy with defaults either.
			request("PUT", policyPath+"/policy", replenish.DefaultPolicy(), 409, &problem)
			if !strings.Contains(problem.Error, "号池监控") {
				t.Fatal("legacy policy write did not identify the unified entry point")
			}
			var monitor struct {
				Version, Revision int64
				Mode              string
			}
			request("GET", "pool-monitor", nil, 200, &monitor)
			monitorFile := filepath.Join(cfg.OutputRoot, "pool-monitor.json")
			monitorBefore, err := os.ReadFile(monitorFile)
			if err != nil {
				t.Fatal(err)
			}
			request("POST", "pool-monitor", map[string]any{
				"mode": "inventory", "target": damaged, "revision": monitor.Revision,
				"inventoryPolicy": replenish.DefaultPolicy(),
			}, 409, &problem)
			if problem.Code != "conflict" || problem.Outcome != "failed" {
				t.Fatal("unreadable legacy policy was accepted for migration")
			}
			if after, err := os.ReadFile(monitorFile); err != nil || !bytes.Equal(after, monitorBefore) {
				t.Fatal("failed migration changed the authoritative monitor configuration", err)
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
			if healthy == "cpa" {
				request("POST", "cpa/settings", map[string]any{"revision": 0, "baseUrl": target.URL, "adminApiKey": "fixture-cpa"}, 200, nil)
			} else {
				request("PUT", "integration-settings/sub2api", map[string]any{"revision": 0, "config": map[string]any{"baseUrl": target.URL, "adminApiKey": testSub2Key}}, 200, nil)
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
			request("POST", policyPath+"/execute", op, 503, &problem)
			var runs struct{ Total int }
			request("GET", "inventory/runs?target="+damaged, nil, 200, &runs)
			kept, err := os.ReadFile(file)
			if problem.Code != "policy_unreadable" || runs.Total != 0 || err != nil || !bytes.Equal(kept, corrupt) {
				t.Fatal("damaged target created a run or changed its original evidence")
			}
			if err := privatefile.Write(t.Context(), file, backup); err != nil {
				t.Fatal(err)
			}
			var restored replenish.Status
			request("GET", policyPath, nil, 200, &restored)
			if restored.Policy != saved {
				t.Fatal("repaired policy could not be reloaded without restarting the console")
			}
			// Once explicitly applied, v2 owns both policies. Legacy files are
			// preserved as migration evidence and cannot silently supersede it.
			request("GET", "pool-monitor", nil, 200, &monitor)
			policy := state.Policy
			policy.ConfigRevision = state.Connection.Revision
			request("POST", "pool-monitor", map[string]any{
				"mode": "inventory", "target": healthy, "revision": monitor.Revision,
				"inventoryPolicy": policy,
			}, 200, &monitor)
			if monitor.Version != 2 || monitor.Mode != "inventory" {
				t.Fatal("explicit policy apply did not install the unified authority")
			}
			if after, err := os.ReadFile(file); err != nil || !bytes.Equal(after, backup) {
				t.Fatal("migration modified the legacy policy evidence", err)
			}
			if err := privatefile.Write(t.Context(), file, corrupt); err != nil {
				t.Fatal(err)
			}
			request("GET", policyPath, nil, 200, &restored)
			if restored.Policy != saved {
				t.Fatal("legacy policy replaced the unified saved policy")
			}
			central, err := os.ReadFile(monitorFile)
			if err != nil {
				t.Fatal(err)
			}
			if err := privatefile.Write(t.Context(), monitorFile, []byte(`{"version":2,"mode":"inventory"`)); err != nil {
				t.Fatal(err)
			}
			for _, target := range []string{damaged, healthy} {
				request("GET", "inventory/targets/"+target, nil, 503, &problem)
				if problem.Code != "policy_unreadable" {
					t.Fatal("unreadable central policy fell back to an old target policy")
				}
			}
			request("GET", "inventory/items", nil, 200, &list)
			request("GET", "inventory/imports/"+batch.ID, nil, 200, &receipt)
			request("GET", "inventory/runs?target="+healthy, nil, 200, &runs)
			if list.Total != 1 || !reflect.DeepEqual(receipt, batch) || runs.Total != 1 ||
				!bytes.Equal(request("GET", "inventory/items/"+id+"/download?version=current", nil, 200, nil), current) {
				t.Fatal("central policy failure blocked independent inventory, history or download")
			}
			if err := privatefile.Write(t.Context(), monitorFile, central); err != nil {
				t.Fatal(err)
			}
			request("GET", policyPath, nil, 200, &restored)
			if restored.Policy != saved || writes.Load() != 0 {
				t.Fatal("restoring the exact central document lost policy or issued a remote mutation")
			}
		})
	}
}
