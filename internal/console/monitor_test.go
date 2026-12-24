package console

import (
	"context"
	"embed"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/sub2api"
)

type monitorMemoryVault struct {
	values map[string]credentials.Credentials
}

func (v *monitorMemoryVault) Save(id string, c credentials.Credentials) error {
	v.values[id] = c
	return nil
}
func (v *monitorMemoryVault) Load(id string) (credentials.Credentials, error) {
	c, ok := v.values[id]
	if !ok {
		return c, os.ErrNotExist
	}
	return c, nil
}
func (v *monitorMemoryVault) Delete(id string) error { delete(v.values, id); return nil }

func newMonitorTestServer(t *testing.T) (*Server, *jobs.Manager) {
	t.Helper()
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	root := t.TempDir()
	st, err := store.New(root)
	if err != nil {
		t.Fatal(err)
	}
	jm := jobs.NewManager(context.Background(), 1, st, slog.Default())
	// Production initializes protected credentials before serving private
	// exports. Use a readable isolated store; nil represents a storage failure.
	jm.SetCredentialStore(credentials.NewMemoryStore())
	srv := NewServer(config.Config{OutputRoot: root, StartupToken: "test"}, jm, embed.FS{}, slog.Default())
	srv.monitorVault = &monitorMemoryVault{values: map[string]credentials.Credentials{}}
	// These existing integration tests isolate the legacy engine itself.
	// Shared selection, persistence and admission are covered by pool_monitor_test.
	srv.poolMonitorGate.Store(nil)
	if err := os.Remove(srv.poolMonitorFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	srv.initializeMonitor()
	srv.initializeCPA()
	t.Cleanup(srv.Close)
	return srv, jm
}

func TestManualAuthorizationExplicitlyClearsPermanentMonitorFailure(t *testing.T) {
	_, jm := newMonitorTestServer(t)
	j, _ := jm.Submit(jobs.Spec{ID: "recovered", Email: "recover@example.com"})
	jm.Cancel(j.ID)
	jm.UpdateAutoRepair(j.ID, nil, "https://remote.example", "account_disabled", true)
	before, _ := jm.Get(j.ID)
	if !before.AutoRepairBlocked {
		t.Fatal("missing fixture block")
	}
	jm.RecordAuthorization(j.ID, false, "manual authorization succeeded", nil)
	jm.UpdateResult(j.ID, true, "")
	jm.Emit(jobs.JobEvent{JobID: j.ID, Status: jobs.StatusSucceeded})
	current, _ := jm.Get(j.ID)
	if current.AutoRepairBlocked || current.AutoRepairBlockedReason != "" {
		t.Fatal("successful authorization retained local permanent failure")
	}

}
func TestMonitorAPIConfigSecretsAndDisableRestore(t *testing.T) {
	srv, _ := newMonitorTestServer(t)
	post := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/sub2api/monitor", strings.NewReader(body))
		r.Host = "127.0.0.1"
		r.Header.Set("X-Console-Token", "test")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}
	w := post(`{"enabled":true,"config":{"baseUrl":"https://example.com","adminApiKey":"` + fixtureScopedKey + `","groupIds":[7]}}`)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), fixtureScopedKey) {
		t.Fatal("secret response")
	}
	b, err := os.ReadFile(srv.monitorFile())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), fixtureScopedKey) {
		t.Fatal("plaintext monitor key")
	}
	vault := srv.monitorVault.(*monitorMemoryVault)
	reference := srv.monitor.Configuration().CredentialRef
	if !sub2api.ValidMonitorCredentialReference("https://example.com", reference) || vault.values[reference].Password != fixtureScopedKey {
		t.Fatal("key not in secure store")
	}
	w = post(`{"enabled":false}`)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	restored := sub2api.NewMonitorService(nil, sub2api.MonitorConfig{}, sub2api.MonitorHooks{}, srv.monitorFile())
	if restored.Configuration().Enabled || restored.Configuration().BaseURL != "https://example.com" {
		t.Fatal(restored.Configuration())
	}
	if w := post(`{broken`); w.Code != 400 {
		t.Fatal("invalid JSON accepted", w.Code)
	}
}
func TestMonitorShutdownCancelsRequest(t *testing.T) {
	srv, _ := newMonitorTestServer(t)
	started := make(chan struct{})
	canceled := make(chan struct{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); <-r.Context().Done(); close(canceled) }))
	defer remote.Close()
	if err := srv.configureMonitor(sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey}, true, false); err != nil {
		t.Fatal(err)
	}
	srv.initializePoolMonitor()
	srv.StartMonitor(context.Background())
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("monitor request did not start")
	}
	done := make(chan struct{})
	go func() { srv.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("monitor shutdown blocked")
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("HTTP request not canceled")
	}
}

func TestScopedMonitorDoesNotQueueReloginFromAccountNames(t *testing.T) {
	srv, jm := newMonitorTestServer(t)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeScopedList(w, scopedErrorAccount(1, "auto@example.com"), scopedErrorAccount(2, "auto@example.com"), scopedErrorAccount(3, "manual@example.com"))
	}))
	defer remote.Close()
	auto, _ := jm.Submit(jobs.Spec{ID: "auto", Email: "auto@example.com", Input: map[string]any{"password": "PASSWORD"}})
	jm.Cancel(auto.ID)
	jm.RecordAuthorization(auto.ID, true, "", map[string]bool{"password": true})
	manual, _ := jm.Submit(jobs.Spec{ID: "manual", Email: "manual@example.com", Input: map[string]any{"password": "PASSWORD"}})
	jm.Cancel(manual.ID)
	if err := srv.configureMonitor(sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}, true, false); err != nil {
		t.Fatal(err)
	}
	sum, err := srv.monitorCheck(context.Background(), "manual")
	if err != nil || sum.Error != "" || sum.RepairLimitation != sub2api.ErrScopedRepairIdentity.Error() || sum.Started != 0 || sum.Ineligible != 3 {
		t.Fatalf("%+v", sum)
	}
	job, _ := jm.Get(auto.ID)
	if len(job.AutoRepairPendingAccountIDs) != 0 || job.Status == jobs.StatusQueued {
		t.Fatalf("%+v", job)
	}
	b, err := os.ReadFile(filepath.Join(srv.cfg.OutputRoot, "job-meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), fixtureScopedKey) || strings.Contains(string(b), "REMOTE_SECRET") || strings.Contains(string(b), "PASSWORD") {
		t.Fatal("monitor leaked credentials into metadata")
	}
}
