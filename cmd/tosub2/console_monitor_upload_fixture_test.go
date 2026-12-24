package main

import (
	"bytes"
	"encoding/json"
	"io"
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
	"tosub2-go-port/internal/sub2api"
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
	request := func(method, path string, body any, want int) []byte {
		t.Helper()
		var data []byte
		if body != nil {
			var err error
			data, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequestWithContext(t.Context(), method, local.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Console-Token", cfg.StartupToken)
		req.Header.Set("Origin", local.URL)
		req.Header.Set("Content-Type", "application/json")
		resp, err := local.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err = io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("local %s %s: status=%d err=%v body=%s", method, path, resp.StatusCode, err, data)
		}
		return data
	}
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
	request("POST", "/api/jobs/"+id+"/relogin", map[string]any{}, http.StatusOK)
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
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("x-api-key") != testSub2Key || r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" {
			t.Error("monitor used an unexpected route or credential")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{account}, "page": 1, "page_size": 100, "total": 1}})
	}))
	defer remote.Close()
	request("POST", "/api/sub2api/monitor", map[string]any{"config": map[string]any{
		"baseUrl": remote.URL, "adminApiKey": testSub2Key, "groupIds": []int{7},
	}}, http.StatusOK)
	var state struct {
		Revision   int64                  `json:"revision"`
		LastResult sub2api.MonitorSummary `json:"lastResult"`
	}
	decodeState := func(data []byte) {
		t.Helper()
		if json.Unmarshal(data, &state) != nil {
			t.Fatal("monitor returned malformed state")
		}
	}
	decodeState(request("GET", "/api/pool-monitor", nil, http.StatusOK))
	decodeState(request("POST", "/api/pool-monitor", map[string]any{
		"revision": state.Revision, "target": "sub2api", "enabled": true,
		"excludedPlanTypes": []string{}, "intervalMinutes": 5, "cooldownMinutes": 5,
	}, http.StatusOK))
	check := func() {
		t.Helper()
		decodeState(request("POST", "/api/pool-monitor/check", map[string]any{"revision": state.Revision}, http.StatusOK))
	}
	check()
	if state.LastResult.Started != 0 || state.LastResult.Updated != 0 || state.LastResult.Checked != 1 || state.LastResult.Ineligible != 1 {
		t.Fatalf("monitor did not preserve the scoped evidence boundary: %+v", state.LastResult)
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
	if !reflect.DeepEqual(calls, []string{"GET /api/v1/admin/accounts"}) {
		t.Fatal("a redacted scoped account triggered additional remote calls", calls)
	}
}
