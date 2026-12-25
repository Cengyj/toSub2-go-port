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
	"strconv"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/console"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
)

// The authentication side is the real HTTP/Sentinel/OAuth fixture. This adds
// the actual console import/input/download/upload consumers around its runner.
func runConsoleLoginUploadFixture(t *testing.T, cfg config.Config, manager *jobs.Manager, runner jobs.Runner, vault credentials.Store, email string, cancelAtEmail bool) {
	t.Helper()
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	local := httptest.NewUnstartedServer(nil)
	address := local.Listener.Addr().(*net.TCPAddr)
	cfg.Host, cfg.Port = address.IP.String(), address.Port
	cfg.StartupToken = "synthetic-console-token"
	app := console.NewServer(cfg, manager, staticFiles, nil, vault)
	defer app.Close()
	manager.SetRunner(runner)
	manager.Start()
	local.Config.Handler = app.Handler()
	local.Start()
	defer local.Close()
	request := fixtureConsoleHTTP(t, cfg)
	const fixturePassword, fixtureSeed = "Fixture!ee37807713575c5eaaa6fe152ee3376c", "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	line := email
	if cancelAtEmail {
		line += "----" + fixturePassword + "----" + fixtureSeed
	}
	request("POST", "/api/jobs/batch", map[string]any{"text": line}, 201)
	list := manager.List()
	if len(list) != 1 || list[0].Status != "imported" {
		t.Fatal("HTTP import started authentication")
	}
	id := list[0].ID
	selected := request.account(t, id)
	request(http.MethodPost, "/api/jobs/"+id+"/relogin", map[string]any{}, http.StatusBadRequest)
	request(http.MethodPost, "/api/jobs/"+id+"/relogin", map[string]any{}, http.StatusOK, selected.headers("relogin"))
	deadline := time.Now().Add(20 * time.Second)
	for {
		job, _ := manager.Get(id)
		if job.Status == "email_otp" {
			break
		}
		if job.FinishedAt != nil || time.Now().After(deadline) {
			t.Fatalf("fresh login did not request input: %s %s", job.Status, job.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if cancelAtEmail {
		public := request("GET", "/api/jobs/"+id, nil, 200)
		history := request("GET", "/api/jobs/"+id+"/logs", nil, 200, readFixtureAccount(t, id, public).headers("logs"))
		var current struct {
			Status, LoginMode, OperationStatus string
			HasTotpKey, AutoEmailOtp           bool
		}
		if json.Unmarshal(public, &current) != nil || current.LoginMode != "password" || !current.HasTotpKey || current.AutoEmailOtp || current.Status != "email_otp" || current.OperationStatus != "waiting" {
			t.Fatal("saved credentials and the current login step were conflated")
		}
		for _, body := range [][]byte{public, history} {
			if !bytes.Contains(body, []byte("尚未提交密码")) || bytes.Contains(body, []byte(fixturePassword)) || bytes.Contains(body, []byte(fixtureSeed)) || bytes.Contains(body, []byte("r=resend")) {
				t.Fatal("missing direct email reason or private/CLI material in console response")
			}
		}
		request("POST", "/api/jobs/"+id+"/cancel", map[string]any{}, 200, readFixtureAccount(t, id, public).headers("cancel"))
		for {
			job, _ := manager.Get(id)
			if job.FinishedAt != nil {
				if job.OperationStatus != "canceled" || job.ResultSaved || job.Stage != "email_otp" {
					t.Fatal("canceled email wait lost its stage or reported authorization")
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("email wait did not cancel")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waiting := request.account(t, id)
	if waiting.Status != "email_otp" || waiting.PromptVersion == "" {
		t.Fatal("missing email prompt revision")
	}
	input := map[string]any{"action": "email_otp", "value": "123456",
		"expectation": map[string]any{"operationAt": waiting.LastOperationAt, "stage": waiting.Status}}
	request(http.MethodPost, "/api/jobs/"+id+"/input", input, http.StatusBadRequest)
	headers := waiting.headers("input")
	request(http.MethodPost, "/api/jobs/"+id+"/input", input, http.StatusOK, headers)
	request(http.MethodPost, "/api/jobs/"+id+"/input", input, http.StatusConflict, headers)
	for {
		job, _ := manager.Get(id)
		if job.FinishedAt != nil {
			if !job.ResultSaved || job.OperationStatus != "succeeded" {
				t.Fatalf("OAuth result not saved: %s", job.Error)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("OAuth completion timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
	saved, err := os.ReadFile(filepath.Join(cfg.OutputRoot, id, "sub2api-import-oauth.json"))
	if err != nil || !bytes.Contains(saved, []byte("fixture-refresh")) {
		t.Fatal("committed grant missing")
	}
	assertNoTaskCheckpoint(t, filepath.Join(cfg.OutputRoot, id, "login-checkpoint.json"))
	public := request("GET", "/api/jobs/"+id, nil, 200)
	for _, secret := range []string{"fixture-refresh", "fixture-access", "fixture-session", "123456"} {
		if bytes.Contains(public, []byte(secret)) {
			t.Fatal("public projection exposed authentication material")
		}
	}
	completed := readFixtureAccount(t, id, public)
	if !completed.CanDownload {
		t.Fatal("saved grant not available for download")
	}
	if downloaded := request(http.MethodPost, "/api/jobs/download-batch?format=sub2api", completed.selection(), http.StatusOK); !bytes.Contains(downloaded, []byte("fixture-refresh")) {
		t.Fatal("authorized download lost grant")
	}
	// The default quality policy is disabled; its gate must pass without
	// creating model traffic. Enabled/blocked policy is covered by real
	// application + console gate fixtures with independent request counters.
	var policy struct{ Enabled, BeforeUpload bool }
	if json.Unmarshal(request("GET", "/api/account-quality/settings", nil, 200), &policy) != nil || policy.Enabled || policy.BeforeUpload {
		t.Fatal("fixture unexpectedly enabled model traffic")
	}
	var mu sync.Mutex
	var calls []string
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			io.WriteString(w, scopedEmptyAccounts)
		case "POST /api/v1/admin/accounts/import/codex-session":
			var payload struct {
				GroupIDs    []int  `json:"group_ids"`
				Concurrency *int   `json:"concurrency"`
				Content     string `json:"content"`
			}
			encoded, err := io.ReadAll(r.Body)
			if err != nil || json.Unmarshal(encoded, &payload) != nil || payload.Content == "" {
				t.Error("invalid scoped Codex session import")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !reflect.DeepEqual(payload.GroupIDs, []int{7}) || payload.Concurrency == nil || *payload.Concurrency != 2 {
				t.Error("browser upload options were not preserved")
			}
			if !bytes.Contains(encoded, []byte("fixture-refresh")) || bytes.Contains(encoded, []byte("fixture-session")) {
				t.Error("upload changed committed grant boundary")
			}
			io.WriteString(w, scopedImportCreated)
		default:
			t.Errorf("unexpected downstream mutation: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer remote.Close()
	// Match the browser's saved text options, including its blank defaults.
	config := map[string]any{
		"baseUrl": remote.URL, "adminApiKey": testSub2Key, "groupIds": []string{"7"},
		"proxyId": "", "concurrency": "2", "loadFactor": "", "priority": "",
	}
	revision := request.applySub2(t, config)
	body := completed.selection()
	body["config"] = config
	const path = "/api/sub2api/upload"
	request(http.MethodPost, path, body, http.StatusBadRequest)
	request(http.MethodPost, path, body, http.StatusConflict, http.Header{"X-Sub2API-Revision": {strconv.FormatInt(revision+1, 10)}})
	current := http.Header{"X-Sub2API-Revision": {strconv.FormatInt(revision, 10)}}
	request(http.MethodPost, path, map[string]any{"ids": []string{id}, "config": config}, http.StatusBadRequest, current)
	stale := completed
	stale.AccountVersion = selected.AccountVersion
	staleBody := stale.selection()
	staleBody["config"] = config
	request(http.MethodPost, path, staleBody, http.StatusConflict, current)
	result := request(http.MethodPost, path, body, http.StatusOK, current)
	var receipt struct {
		OK       bool
		Uploaded int
	}
	if json.Unmarshal(result, &receipt) != nil || !receipt.OK || receipt.Uploaded != 1 {
		t.Fatalf("upload receipt not successful: %s", result)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(calls, []string{"POST /api/v1/admin/accounts/import/codex-session"}) {
		t.Fatalf("remote actions repeated: %v", calls)
	}
}
