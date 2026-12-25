package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/protocol"
)

func TestCPASchedulingSettingsPersistAndRejectMissingFields(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	if defaults := s.publicCPASettings(); defaults["priority"] != 0 || defaults["weight"] != 1 {
		t.Fatal("default routing options changed", defaults)
	}
	saveCPAFixture(t, s, "https://cpa.example.test")
	w := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{"baseUrl": "https://cpa.example.test", "revision": 1, "priority": -8, "weight": 0}, "test")
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	restored := &Server{cfg: s.cfg, monitorVault: s.monitorVault}
	restored.initializeCPA()
	cfg, err := restored.configuredCPA()
	if err != nil || cfg.Priority != -8 || cfg.EffectiveWeight() != 0 {
		t.Fatal("routing options not restored", err)
	}
	// A connection-only update must preserve the saved routing fields.
	w = frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{"baseUrl": "https://cpa.example.test", "revision": 2}, "test")
	if w.Code != http.StatusOK || s.publicCPASettings()["weight"] != 0 || s.publicCPASettings()["priority"] != -8 {
		t.Fatal("connection edit reset scheduling")
	}
	before, _ := os.ReadFile(filepath.Join(s.cfg.OutputRoot, "cpa-settings.json"))
	for _, values := range []map[string]any{
		{"weight": -1}, {"weight": 1_000_001}, {"weight": 1.5}, {"priority": int64(2147483648)}, {"priority": "1"},
		{"weight": nil}, {"priority": nil}, {"adminApiKey": nil}, {"Weight": 1}, {"unknown": true},
	} {
		values["baseUrl"], values["revision"] = "https://cpa.example.test", 3
		w = frontendRequest(s, http.MethodPost, "/api/cpa/settings", values, "test")
		after, _ := os.ReadFile(filepath.Join(s.cfg.OutputRoot, "cpa-settings.json"))
		if w.Code != http.StatusBadRequest || string(after) != string(before) {
			t.Fatal("invalid options persisted", w.Code)
		}
	}
	// The writer always saves both fields. An incomplete file must not
	// authorize an upload with inferred routing settings.
	for _, key := range []string{"priority", "weight"} {
		var document map[string]any
		if json.Unmarshal(before, &document) != nil {
			t.Fatal("invalid fixture")
		}
		delete(document, key)
		data, _ := json.Marshal(document)
		if err := os.WriteFile(filepath.Join(s.cfg.OutputRoot, "cpa-settings.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		restored.initializeCPA()
		if got := restored.publicCPASettings(); got["configured"] != false || got["error"] == "" {
			t.Fatal("incomplete disk settings were accepted", key)
		}
	}
}

func TestCPAManualUploadFreezesSchedulingForWholeBatch(t *testing.T) {
	s, m := newMonitorTestServer(t)
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v0/management/auth-files/download" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"file not found"}`))
			return
		}
		n := calls.Add(1)
		var doc map[string]any
		if json.NewDecoder(r.Body).Decode(&doc) != nil || doc["priority"] != float64(9) || doc["weight"] != float64(4) {
			t.Error("batch settings changed or were not uploaded")
		}
		if n == 1 {
			priority, weight := 20, 0
			cfg, err := s.configuredCPA()
			if err != nil {
				t.Error(err)
			}
			if _, err := s.commitCPASettings(r.Context(), cpaSettingsRequest{BaseURL: cfg.BaseURL, Revision: 1, Priority: &priority, Weight: &weight}); err != nil {
				t.Error(err)
			}
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer remote.Close()
	w := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{"baseUrl": remote.URL, "adminApiKey": "key", "revision": 0, "priority": 9, "weight": 4}, "test")
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, id := range []string{"scheduled-first", "scheduled-second"} {
		cpaAccountFixture(t, s, m, id, protocol.DefaultCodexClientID)
	}
	w = postWithCPARevision(s, "/api/cpa/upload", map[string]any{"ids": []string{"scheduled-first", "scheduled-second"}}, "1")
	if w.Code != http.StatusOK || calls.Load() != 2 {
		t.Fatal("scheduled batch failed", w.Code, calls.Load(), w.Body.String())
	}
	if s.publicCPASettings()["weight"] != 0 {
		t.Fatal("fixture settings didn't change")
	}
}
