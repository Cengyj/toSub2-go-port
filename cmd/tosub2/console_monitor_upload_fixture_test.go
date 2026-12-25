package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/console"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
)

// The initial authorization runs through the production runner. A scoped error
// row exposes an editable name but no grant identity or upstream 401 evidence.
func runConsoleMonitorUploadFixture(t *testing.T, cfg config.Config, manager *jobs.Manager, runner jobs.Runner, vault credentials.Store, email, password string) {
	t.Helper()
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	local := httptest.NewUnstartedServer(nil)
	address := local.Listener.Addr().(*net.TCPAddr)
	cfg.Host, cfg.Port = address.IP.String(), address.Port
	cfg.StartupToken = "synthetic-monitor-console-token"
	app := console.NewServer(cfg, manager, staticFiles, nil, vault)
	defer app.Close()
	manager.SetRunner(runner)
	manager.Start()
	local.Config.Handler = app.Handler()
	local.Start()
	defer local.Close()
	request := fixtureConsoleHTTP(t, cfg)
	request("POST", "/api/jobs/batch", map[string]any{"text": email + "----" + password}, http.StatusCreated)
	list := manager.List()
	if len(list) != 1 || list[0].Status != "imported" {
		t.Fatal("HTTP import started authentication")
	}
	id := list[0].ID
	waitSaved := func(attempts int) *jobs.Job {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			job, _ := manager.Get(id)
			if job.Attempts >= attempts && job.FinishedAt != nil {
				if !job.ResultSaved || job.OperationStatus != "succeeded" || job.Status != jobs.StatusSucceeded {
					t.Fatalf("production OAuth runner failed: attempt=%d status=%s error=%s", job.Attempts, job.Status, job.Error)
				}
				if !job.LastAuthAutomated || !job.LastAuthRequirements["password"] {
					t.Fatal("production login did not record its reusable password automation evidence")
				}
				return job
			}
			if time.Now().After(deadline) {
				t.Fatalf("production OAuth runner did not finish: attempt=%d status=%s", job.Attempts, job.Status)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	request(http.MethodPost, "/api/jobs/"+id+"/relogin", map[string]any{}, http.StatusOK, request.account(t, id).headers("relogin"))
	initial := waitSaved(1)
	if initial.Attempts != 1 || len(initial.AutoRepairPendingAccountIDs) != 0 {
		t.Fatal("initial login unexpectedly admitted an automatic repair")
	}
	readGrant := func(wantAccess, wantRefresh string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(cfg.OutputRoot, id, "sub2api-import-oauth.json"))
		var document struct {
			Accounts []struct {
				Credentials struct {
					AccessToken  string `json:"access_token"`
					RefreshToken string `json:"refresh_token"`
				} `json:"credentials"`
			} `json:"accounts"`
		}
		if err != nil || json.Unmarshal(data, &document) != nil || len(document.Accounts) != 1 || document.Accounts[0].Credentials.AccessToken != wantAccess || document.Accounts[0].Credentials.RefreshToken != wantRefresh {
			t.Fatal("the production runner did not commit the expected issued OAuth grant")
		}
	}
	readGrant("fixture-access", "fixture-refresh")
	var mu sync.Mutex
	var calls []string
	account := map[string]any{
		"id": 61, "name": email, "platform": "openai", "type": "oauth", "status": "error", "schedulable": false,
		"group_ids": []int{7}, "credentials": map[string]any{"model_mapping": map[string]string{}},
	}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path+" status="+r.URL.Query().Get("status"))
		if r.Header.Get("x-api-key") != testSub2Key || r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" {
			t.Error("monitor used an unexpected route or credential")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("status") == "" {
			_, _ = w.Write([]byte(scopedEmptyAccounts))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{account}, "page": 1, "page_size": 100, "total": 1}})
	}))
	defer remote.Close()
	connection := map[string]any{"baseUrl": remote.URL, "adminApiKey": testSub2Key, "groupIds": []int{7}}
	request(http.MethodPost, "/api/sub2api/monitor", map[string]any{"config": connection}, http.StatusBadRequest)
	request.applySub2(t, connection)
	saved := request.enableSub2Inspection(t)
	request(http.MethodPost, "/api/pool-monitor/check", map[string]any{"revision": saved.Revision}, http.StatusConflict)
	state := fixturePoolState(t, request(http.MethodPost, "/api/pool-monitor/check", saved.check(), http.StatusOK))
	summary := state.Pipeline.RepairSummary
	if summary.Started != 0 || summary.Failed != 0 || summary.Checked != 1 || summary.Ineligible != 1 ||
		len(state.Pipeline.Children) != 0 || state.Pipeline.SaveBlocked || state.Pipeline.NeedsReview || state.Pipeline.MaintenanceOperationID == "" {
		t.Fatalf("monitor did not preserve the scoped evidence boundary: %+v", summary)
	}
	after, _ := manager.Get(id)
	if after.Attempts != 1 || !after.ResultSaved || len(after.AutoRepairPendingAccountIDs) != 0 {
		t.Fatal("an editable display name triggered reauthorization")
	}
	readGrant("fixture-access", "fixture-refresh")
	public := request("GET", "/api/jobs/"+id, nil, http.StatusOK)
	for _, secret := range []string{password, "fixture-access", "fixture-refresh", "fixture-session", testSub2Key} {
		if bytes.Contains(public, []byte(secret)) {
			t.Fatal("monitor exposed private material")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(calls, []string{"GET /api/v1/admin/accounts status=error", "GET /api/v1/admin/accounts status="}) {
		t.Fatal("a redacted scoped account triggered additional remote calls", calls)
	}
}
