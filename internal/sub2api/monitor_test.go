package sub2api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMonitorServiceCooldownAndPermanentSkip(t *testing.T) {
	dir := t.TempDir()
	s := NewMonitorService(nil, MonitorConfig{Enabled: true, Cooldown: time.Hour}, MonitorHooks{}, filepath.Join(dir, "state.json"))
	s.markCooldown("a@example.com", "retry")
	s.markPermanent("b@example.com", "deleted")
	if d := s.decision(context.Background(), "a@example.com", nil); d.Action != ActionCooldown {
		t.Fatal(d)
	}
	if d := s.decision(context.Background(), "b@example.com", nil); d.Action != ActionBlocked {
		t.Fatal(d)
	}
}

func TestMonitorDisabledBusyAndSafeError(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.WriteHeader(502)
		_, _ = w.Write([]byte(`access_token=DO_NOT_LEAK`))
	}))
	defer server.Close()
	s := NewMonitorService(New(Config{BaseURL: server.URL, APIKey: testScopedKey}), MonitorConfig{BaseURL: server.URL}, MonitorHooks{}, "")
	if _, err := s.Check(context.Background(), "disabled"); err == nil {
		t.Fatal("disabled monitor ran")
	}
	if err := s.Configure(s.Client, MonitorConfig{BaseURL: server.URL, Enabled: true}, MonitorHooks{}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.Check(context.Background(), "manual"); done <- err }()
	<-started
	if _, err := s.Check(context.Background(), "parallel"); err == nil {
		t.Fatal("parallel check ran")
	}
	if err := s.Configure(s.Client, MonitorConfig{}, MonitorHooks{}); err == nil {
		t.Fatal("changed config during check")
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("remote failure ignored")
	}
	b, _ := json.Marshal(s.PublicState())
	if strings.Contains(string(b), "DO_NOT_LEAK") || strings.Contains(string(b), testScopedKey) {
		t.Fatalf("leak: %s", b)
	}
	if s.PublicState().LastError != "Sub2API returned HTTP 502" {
		t.Fatal(s.PublicState().LastError)
	}
}

func TestMonitorConfigRestoreAndPartialPendingCount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"data":{"items":[]}}`)) }))
	defer server.Close()
	statePath := filepath.Join(t.TempDir(), "sub2api-monitor.json")
	s := NewMonitorService(nil, MonitorConfig{}, MonitorHooks{}, statePath)
	cfg := MonitorConfig{BaseURL: server.URL, Enabled: true, GroupIDs: []int{8}, Cooldown: time.Hour}
	if err := s.Configure(New(Config{BaseURL: server.URL, APIKey: testScopedKey}), cfg, MonitorHooks{RetryPending: func(context.Context) (int, error) { return 2, context.DeadlineExceeded }}); err != nil {
		t.Fatal(err)
	}
	sum, err := s.Check(context.Background(), "manual")
	if err == nil || sum.Updated != 2 {
		t.Fatalf("partial result: %+v %v", sum, err)
	}
	restored := NewMonitorService(nil, MonitorConfig{}, MonitorHooks{}, statePath)
	if got := restored.Configuration(); !got.Enabled || got.BaseURL != server.URL || len(got.GroupIDs) != 1 || got.GroupIDs[0] != 8 {
		t.Fatal(got)
	}
	if err := s.Configure(New(Config{BaseURL: server.URL, APIKey: testScopedKey}), MonitorConfig{BaseURL: server.URL, Enabled: false}, MonitorHooks{}); err != nil {
		t.Fatal(err)
	}
	restored = NewMonitorService(nil, MonitorConfig{}, MonitorHooks{}, statePath)
	if restored.Configuration().Enabled {
		t.Fatal("disabled setting lost")
	}
}

func TestMonitorRejectsRetiredAndMixedLayouts(t *testing.T) {
	for name, raw := range map[string]string{
		"unversioned":   `{"baseUrl":"https://obsolete.example","enabled":true}`,
		"v1":            `{"version":1,"baseUrl":"https://obsolete.example","enabled":true}`,
		"nested":        `{"version":1,"config":{"baseUrl":"https://obsolete.example","adminApiKey":"synthetic-only"}}`,
		"v2_config":     `{"version":2,"config":{"baseUrl":"https://obsolete.example","apiKey":"synthetic-only"}}`,
		"v2_state":      `{"version":2,"state":{"lastResult":{"updated":1}}}`,
		"v2_direct_key": `{"version":2,"adminApiKey":"synthetic-only"}`,
		"v2_key_alias":  `{"version":2,"apiKey":"synthetic-only"}`,
		"v2_case_alias": `{"version":2,"CoNfIg":null}`,
		"future":        `{"version":3,"baseUrl":"https://future.example"}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sub2api-monitor.json")
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			monitor := NewMonitorService(nil, MonitorConfig{}, MonitorHooks{}, path)
			if !errors.Is(monitor.LoadError(), ErrMonitorStateUnavailable) || monitor.Configuration().BaseURL != "" || monitor.Configuration().Enabled {
				t.Fatal("retired monitor state affected the active connection")
			}
			if _, err := monitor.Check(t.Context(), "manual"); !errors.Is(err, ErrMonitorStateUnavailable) {
				t.Fatal("unreadable state did not block inspection", err)
			}
			if !errors.Is(monitor.Save(), ErrMonitorStateUnavailable) {
				t.Fatal("background save replaced unreadable state")
			}
			if err := monitor.Configure(nil, MonitorConfig{Version: 1}, MonitorHooks{}); err == nil {
				t.Fatal("obsolete binding was republished")
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != raw {
				t.Fatal("unsupported state was automatically rewritten", err)
			}
		})
	}
}
