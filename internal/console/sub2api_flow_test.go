package console

import (
	"context"
	"embed"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/sub2api"
)

func TestMonitorConnectionAndEnvironmentCannotEnableAutomaticWork(t *testing.T) {
	t.Setenv("SUB2API_MONITOR_INTERVAL_MS", "1000")
	t.Setenv("SUB2API_AUTO_REPAIR_COOLDOWN_MS", "120")
	s, _ := newMonitorTestServer(t)
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeScopedList(w)
	}))
	defer remote.Close()
	t.Setenv("SUB2API_BASE_URL", remote.URL)
	t.Setenv("SUB2API_ADMIN_API_KEY", fixtureScopedKey)
	s.initializeMonitor()
	if cfg := s.monitor.Configuration(); cfg.Enabled || cfg.Interval != 5*time.Minute || cfg.Cooldown != 5*time.Minute || s.monitorConfig.APIKey != fixtureScopedKey {
		t.Fatal("environment settings activated an independent timer or lost the connection")
	}
	if w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey}); w.Code != http.StatusOK {
		t.Fatal("could not configure current connection", w.Code)
	}
	if err := s.poolPipeline.Tick(t.Context()); err != nil || calls.Load() != 0 || s.poolMonitor.Enabled {
		t.Fatal("saving a connection started an inspection without a published policy", err)
	}
}

func TestMonitorPartialTransferStaysPausedAfterManagerAndServerRestart(t *testing.T) {
	srv, jm := newMonitorTestServer(t)
	vault := srv.monitorVault
	var reads atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" {
			t.Error("historical transfer attempted a remote mutation")
			http.NotFound(w, r)
			return
		}
		reads.Add(1)
		writeScopedList(w)
	}))
	defer remote.Close()
	cfg := sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey}
	activateScheduledSub2(t, srv, remote.URL)
	j, _ := jm.Submit(jobs.Spec{ID: "restart-transfer", Email: "owner@example.test"})
	jm.Cancel(j.ID)
	jm.Emit(jobs.JobEvent{JobID: j.ID, Status: jobs.StatusSucceeded})
	jm.UpdateResult(j.ID, true, "")
	jm.UpdateAutoRepair(j.ID, []int{1, 2}, sub2api.RepairBackendIdentity(cfg), "", false)
	if err := writeFlowExport(srv.cfg.OutputRoot, j.ID, j.Email); err != nil {
		t.Fatal(err)
	}
	current, _ := jm.Get(j.ID)
	if _, err := jm.BeginAutoRepairTransfer(current); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	if err := jm.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, err := store.New(srv.cfg.OutputRoot)
	if err != nil {
		t.Fatal(err)
	}
	restoredManager := jobs.NewManager(context.Background(), 1, st, slog.Default())
	restoredManager.SetCredentialStore(vault)
	if err := restoredManager.Restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	var logins atomic.Int32
	restoredManager.SetRunner(func(context.Context, *jobs.Job, func(jobs.JobEvent)) error { logins.Add(1); return nil })
	restored := NewServer(srv.cfg, restoredManager, embed.FS{}, slog.Default(), vault)
	t.Cleanup(func() { restored.Close(); _ = restoredManager.Shutdown(context.Background()) })
	if restored.monitor.Configuration().Enabled || !restored.poolMonitor.Enabled || restored.monitorConfig.APIKey != cfg.APIKey {
		t.Fatal("monitor configuration or secure key not restored")
	}
	restoredManager.Start()
	if err := restored.poolPipeline.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	paused, _ := restoredManager.Get(j.ID)
	if !paused.AutoRepairSyncPaused || !reflect.DeepEqual(paused.AutoRepairPendingAccountIDs, []int{1, 2}) || paused.AutoRepairLastSuccessAt != nil {
		t.Fatal("restart replayed an unconfirmed transfer or discarded pending data")
	}
	if logins.Load() != 0 {
		t.Fatal("pending transfer repeated authorization")
	}
	if reads.Load() != 1 || restored.monitorHooks(cfg).PausedPending(t.Context()) != 1 {
		t.Fatal("restored inspection did not preserve pending history", reads.Load())
	}
	for _, name := range []string{"job-meta.json", "sub2api-monitor.json"} {
		data, err := os.ReadFile(filepath.Join(srv.cfg.OutputRoot, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), fixtureScopedKey) || strings.Contains(string(data), "synthetic-access") {
			t.Fatal("restart persisted credentials in ordinary metadata")
		}
	}
}

func writeFlowExport(root, id, email string) error {
	st, err := store.New(filepath.Join(root, id))
	if err != nil {
		return err
	}
	return st.WriteJSON(context.Background(), "sub2api-import-oauth.json", map[string]any{
		"type": "sub2api-data", "version": 1, "proxies": []any{},
		"accounts": []any{map[string]any{"name": email, "platform": "openai", "type": "oauth", "credentials": map[string]any{"email": email, "access_token": "synthetic-access", "refresh_token": "synthetic-refresh", "id_token": "synthetic-id"}}},
	})
}

func TestSub2APIUploadValidatesWholeSelectionAndCounts(t *testing.T) {
	srv, jm := newMonitorTestServer(t)
	t.Cleanup(func() {
		if err := jm.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	var uploads atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != scopedImportEndpoint || r.Method != http.MethodPost {
			t.Error("wrong scoped import route")
		}
		if r.Header.Get("x-api-key") != fixtureScopedKey || !strings.HasPrefix(r.Header.Get("Idempotency-Key"), "tosub2-upload-") {
			t.Error("missing admin authentication or idempotency")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		var grant map[string]any
		content, _ := body["content"].(string)
		if json.Unmarshal([]byte(content), &grant) != nil || grant["email"] != "owner@example.test" || body["update_existing"] != true {
			t.Error("scoped selected grant missing")
		}
		uploads.Add(1)
		writeScopedReceipt(w, "created", 41)
	}))
	defer remote.Close()
	jm.SetRunner(func(ctx context.Context, j *jobs.Job, _ func(jobs.JobEvent)) error {
		if j.ID == "upload-skipped" {
			<-ctx.Done()
			return ctx.Err()
		}
		if err := writeFlowExport(srv.cfg.OutputRoot, j.ID, j.Email); err != nil {
			return err
		}
		jm.UpdateResult(j.ID, true, "")
		return nil
	})
	jm.Start()
	complete, _ := jm.Submit(jobs.Spec{ID: "upload-complete", Email: "owner@example.test"})
	waitConsoleState(t, jm, complete.ID, func(j *jobs.Job) bool { return j.Status == jobs.StatusSucceeded })
	skipped, _ := jm.Submit(jobs.Spec{ID: "upload-skipped", Email: "other@example.test"})
	jm.Cancel(skipped.ID)
	waitConsoleState(t, jm, skipped.ID, func(j *jobs.Job) bool { return j.Status == jobs.StatusCanceled })
	config := map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []int{7}}
	saveSub2UploadSettings(t, srv.integrationSettings, 0, config)
	post := func(ids []string) (int, map[string]any) {
		t.Helper()
		w := postWithUploadRevision(srv, "/api/sub2api/upload", map[string]any{"ids": ids, "config": config}, sub2TestHeader, "1")
		var reply map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		return w.Code, reply
	}
	if code, _ := post([]string{complete.ID, complete.ID, skipped.ID}); code != http.StatusBadRequest || uploads.Load() != 0 {
		t.Fatal("duplicate confirmations admitted a partial upload", code)
	}
	status, response := post([]string{complete.ID, skipped.ID})
	if status != http.StatusOK || response["selected"] != float64(2) || response["uploaded"] != float64(1) || response["skipped"] != float64(1) {
		t.Fatal("selection counts differ", status, response)
	}
	if code, _ := post([]string{complete.ID, "missing"}); code != http.StatusBadRequest || uploads.Load() != 1 {
		t.Fatal("missing confirmation admitted a partial upload", code)
	}
	confirmed := confirmedAccountRows(srv, complete.ID, skipped.ID)
	confirmed[1]["id"] = "missing"
	missing := postWithUploadRevision(srv, "/api/sub2api/upload", map[string]any{"ids": []string{complete.ID, "missing"}, "accounts": confirmed, "config": config}, sub2TestHeader, "1")
	if missing.Code != http.StatusNotFound || uploads.Load() != 1 {
		t.Fatal("missing selection performed partial upload", missing.Code)
	}
	if err := os.WriteFile(filepath.Join(srv.cfg.OutputRoot, complete.ID, "sub2api-import-oauth.json"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	status, _ = post([]string{complete.ID})
	if status != http.StatusConflict || uploads.Load() != 1 {
		t.Fatal("invalid output was silently skipped")
	}
}

func TestMonitorPendingUploadUsesOnlyLatestAccountTask(t *testing.T) {
	srv, jm := newMonitorTestServer(t)
	var requests atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer remote.Close()
	cfg := sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey}
	old, _ := jm.Submit(jobs.Spec{ID: "old", Email: "owner@example.test"})
	jm.Cancel(old.ID)
	jm.Emit(jobs.JobEvent{JobID: old.ID, Status: jobs.StatusSucceeded})
	jm.UpdateResult(old.ID, true, "")
	jm.UpdateAutoRepair(old.ID, []int{3}, sub2api.RepairBackendIdentity(cfg), "", false)
	if err := writeFlowExport(srv.cfg.OutputRoot, old.ID, old.Email); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	latest, _ := jm.Submit(jobs.Spec{ID: "latest", Email: "OWNER@example.test"})
	jm.Cancel(latest.ID)
	if count := srv.monitorHooks(cfg).PausedPending(t.Context()); count != 0 || requests.Load() != 0 {
		t.Fatal("historical job was mistaken for the current account")
	}
	jm.UpdateAutoRepair(latest.ID, []int{3}, sub2api.RepairBackendIdentity(cfg), "account_disabled", true)
	blocked, _ := jm.Get(latest.ID)
	if !blocked.AutoRepairBlocked || blocked.AutoRepairBlockedReason != "account_disabled" || len(blocked.AutoRepairPendingAccountIDs) != 0 || blocked.AutoRepairBackend != "" {
		t.Fatal("permanent failure did not clear pending repair targets")
	}
}
