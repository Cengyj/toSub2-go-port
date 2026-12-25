package console

import (
	"context"
	"embed"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/sub2api"
)

// Exercise the same private JSON format as the console while keeping
// credential lookups observable for the connection transaction fixtures.
type monitorMemoryVault struct {
	mu     sync.RWMutex
	values map[string]credentials.Credentials
	state  credentials.SecureFileStore
}

func (v *monitorMemoryVault) SealContext(ctx context.Context, identity string, data, binding []byte) ([]byte, error) {
	return v.state.SealContext(ctx, identity, data, binding)
}

func (v *monitorMemoryVault) OpenContext(ctx context.Context, identity string, data, binding []byte) ([]byte, error) {
	return v.state.OpenContext(ctx, identity, data, binding)
}

func (v *monitorMemoryVault) Save(id string, c credentials.Credentials) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.values[id] = c
	return nil
}
func (v *monitorMemoryVault) Load(id string) (credentials.Credentials, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	c, ok := v.values[id]
	if !ok {
		return c, os.ErrNotExist
	}
	return c, nil
}
func (v *monitorMemoryVault) Delete(id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.values, id)
	return nil
}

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
	vault := &monitorMemoryVault{values: map[string]credentials.Credentials{}, state: *plaintextConsoleVault(t, root)}
	srv := NewServer(config.Config{OutputRoot: root, StartupToken: "test"}, jm, embed.FS{}, slog.Default(), vault)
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

func TestMonitorAPIConfigSecretsAndRestore(t *testing.T) {
	srv, _ := newMonitorTestServer(t)
	config := map[string]any{"baseUrl": "https://example.com", "adminApiKey": fixtureScopedKey, "groupIds": []int{7}}
	w := applyTestSub2Connection(t, srv, config)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), fixtureScopedKey) {
		t.Fatal("connection activation failed or exposed the key", w.Code)
	}
	b, err := os.ReadFile(srv.monitorFile())
	if err != nil || strings.Contains(string(b), fixtureScopedKey) {
		t.Fatal("connection metadata contains the key", err)
	}
	vault := srv.monitorVault.(*monitorMemoryVault)
	reference := srv.monitor.Configuration().CredentialRef
	if !sub2api.ValidMonitorCredentialReference("https://example.com", reference) || vault.values[reference].Password != fixtureScopedKey {
		t.Fatal("missing verified connection reference")
	}
	for _, request := range []map[string]any{
		{"enabled": true, "config": config}, {"enabled": false}, {"config": config},
		{"protectedRevision": 1, "config": config}, {"groupIds": []int{8}}, {},
	} {
		w := frontendRequest(srv, http.MethodPost, "/api/sub2api/monitor", request, srv.token)
		if w.Code < 400 || w.Code >= 500 || strings.Contains(w.Body.String(), fixtureScopedKey) || len(vault.values) != 1 {
			t.Fatal("obsolete connection edit was admitted or leaked private data", w.Code)
		}
	}
	restored := sub2api.NewMonitorService(nil, sub2api.MonitorConfig{}, sub2api.MonitorHooks{}, srv.monitorFile())
	if cfg := restored.Configuration(); cfg.Enabled || cfg.BaseURL != "https://example.com" || cfg.CredentialRef != reference {
		t.Fatal("connection edits changed the saved binding or started a separate scheduler")
	}
}

func TestMonitorShutdownCancelsRequest(t *testing.T) {
	srv, _ := newMonitorTestServer(t)
	started := make(chan struct{})
	canceled := make(chan struct{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); <-r.Context().Done(); close(canceled) }))
	defer remote.Close()
	activateScheduledSub2(t, srv, remote.URL)
	srv.StartMonitor(context.Background())
	defer srv.Close()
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
	cfg := publishSub2RepairPlans(t, srv, remote.URL)
	plan, err := srv.planPoolRepairs(t.Context(), cfg)
	if err != nil || plan.Capability != poolRepairCapabilitySub2 || len(plan.Candidates) != 0 || plan.Summary.Ineligible != 3 {
		t.Fatalf("unexpected scoped repair plan: %+v err=%v", plan.Summary, err)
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
