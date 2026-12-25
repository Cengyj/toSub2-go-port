package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/settings"
)

func applyTestSub2Connection(t *testing.T, s *Server, config map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	const path = "/api/integration-settings/sub2api"
	current, err := s.integrationSettings.Load(t.Context(), settings.Sub2API)
	if err != nil {
		t.Fatal("test Sub2API settings unavailable", err)
	}
	w := frontendRequest(s, http.MethodPut, path, map[string]any{"revision": current.Revision, "config": config}, s.token)
	if w.Code != http.StatusOK {
		return w
	}
	return frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"protectedRevision": current.Revision + 1}, s.token)
}

func TestIntegrationSettingsPrivateScopeAndExplicitCommit(t *testing.T) {
	p, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{token: "test", integrationSettings: settings.New(t.TempDir(), p)}
	path := "/api/integration-settings/sub2api"
	for _, token := range []string{"", "wrong"} {
		w := frontendRequest(s, http.MethodGet, path, nil, token)
		if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("private read was not protected", w.Code)
		}
	}
	obsolete := frontendRequest(s, http.MethodPut, path, map[string]any{"revision": 0, "config": map[string]any{"adminApiKey": "old-private-canary"}}, "test")
	if obsolete.Code != http.StatusBadRequest || !strings.Contains(obsolete.Body.String(), "SUB2API_SCOPED_KEY_REQUIRED") || strings.Contains(obsolete.Body.String(), "old-private-canary") {
		t.Fatal("obsolete protected key saved or exposed", obsolete.Code)
	}
	request := map[string]any{"revision": 0, "config": map[string]any{"baseUrl": "https://sub.synthetic.invalid", "adminApiKey": fixtureScopedKey, "empty": []string{}, "enabled": false, "zero": 0}}
	w := frontendRequest(s, http.MethodPut, path, request, "test")
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	var receipt struct {
		Revision          int64
		Verified, Applied bool
	}
	if json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.Revision != 1 || !receipt.Verified || receipt.Applied {
		t.Fatal("incorrect persistence/application receipt", w.Body.String())
	}
	w = frontendRequest(s, http.MethodPut, path, request, "test")
	if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), fixtureScopedKey) {
		t.Fatal("stale browser overwrite or secret in error", w.Body.String())
	}
	for _, body := range []map[string]any{{"revision": 1, "config": request["config"]}, {"revision": 1, "confirm": true}, {"revision": 0}, {"Revision": 1}} {
		if w := frontendRequest(s, http.MethodPost, path+"/confirm", body, "test"); w.Code != http.StatusBadRequest {
			t.Fatal("confirmation accepted more than the saved revision", w.Code)
		}
	}
	mixed := map[string]any{"revision": 1, "config": request["config"], "monitorEnabled": true}
	if w := frontendRequest(s, http.MethodPut, path, mixed, "test"); w.Code != http.StatusBadRequest {
		t.Fatal("replacement accepted a detached monitor switch", w.Code)
	}
	w = frontendRequest(s, http.MethodPost, path+"/confirm", map[string]any{"revision": 1}, "test")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"verified":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	// A forged Host cannot obtain secrets, and its rejection remains no-store.
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Host = "rebinding.invalid"
	r.Header.Set("X-Console-Token", "test")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("origin error lost private response headers")
	}
}

func TestProtectedSettingsStaleApplicationCannotOverwriteProcess(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	s.integrationSettings = settings.New(t.TempDir(), protector)
	for scope, config := range map[settings.Scope]json.RawMessage{
		settings.Mail:    json.RawMessage(`{"method":"POST","url":"https://mail.example.test/current"}`),
		settings.Sub2API: json.RawMessage(`{"baseUrl":"https://sub.example.test","adminApiKey":"` + fixtureScopedKey + `"}`),
	} {
		if _, err := s.integrationSettings.Save(context.Background(), scope, 0, json.RawMessage(`{"generation":1}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.integrationSettings.Save(context.Background(), scope, 1, config); err != nil {
			t.Fatal(err)
		}
	}
	w := frontendRequest(s, http.MethodPost, "/api/mail-request-config", map[string]any{"config": map[string]any{"method": "GET"}}, s.token)
	mail, err := s.accountMailConfig(t.Context())
	if w.Code != http.StatusNotFound || err != nil || mail.URL != "https://mail.example.test/current" || mail.Method != "POST" {
		t.Fatal("obsolete mail route changed current settings", w.Code, err)
	}
	monitor := map[string]any{"protectedRevision": 2}
	w = frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", monitor, "test")
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	monitor["protectedRevision"] = 1
	w = frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", monitor, "test")
	if w.Code != http.StatusConflict || s.monitorConfig.APIKey != fixtureScopedKey || strings.Contains(w.Body.String(), "synthetic-") {
		t.Fatal("stale Sub2API configuration applied", w.Code)
	}
}

func TestIntegrationSettingsRejectsUnavailableProtectionAndAmbiguousJSON(t *testing.T) {
	s := &Server{token: "test", integrationSettings: settings.New(t.TempDir(), nil)}
	w := frontendRequest(s, http.MethodPut, "/api/integration-settings/mail", map[string]any{"revision": 0, "config": map[string]any{}}, "test")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "SETTINGS_UNAVAILABLE") {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, raw := range []string{`{"revision":0,"revision":1,"config":{}}`, `{"revision":0,"config":{"key":1,"key":2}}`, `{"config":{}}`} {
		r := httptest.NewRequest(http.MethodPut, "/api/integration-settings/mail", strings.NewReader(raw))
		r.Host = "127.0.0.1"
		r.Header.Set("X-Console-Token", "test")
		w = httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatal("ambiguous update admitted", w.Code)
		}
	}
}

func TestIntegrationSettingsRejectsUnusableSub2ConnectionBeforeSave(t *testing.T) {
	const endpoint = "/api/integration-settings/sub2api"
	const original = "https://valid.synthetic.invalid/sub"
	for _, tc := range []struct {
		name, key string
		value     any
	}{
		{"query", "baseUrl", original + "?bad=1"},
		{"empty_query", "baseUrl", original + "?"},
		{"fragment", "baseUrl", original + "#section"},
		{"userinfo", "baseUrl", "https://ignored@valid.synthetic.invalid"},
		{"null", "baseUrl", nil},
		{"empty", "baseUrl", ""},
		{"type", "baseUrl", 1},
		{"groups", "groupIds", []any{2, json.Number("3.0000000000000001")}},
		{"obsolete_private_key", "apiKey", nil},
		{"obsolete_group", "groupId", 2},
		{"monitor_switch", "monitorEnabled", false},
		{"monitor_exclusions", "excludedPlanTypes", []string{}},
		{"load_factor", "loadFactor", 0},
		{"priority", "priority", -1},
		{"timezone", "openaiRequestTimezone", "Invalid/Synthetic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := credentials.NewMemoryStateProtector()
			if err != nil {
				t.Fatal(err)
			}
			s := &Server{token: "test", integrationSettings: settings.New(t.TempDir(), p)}
			cfg := map[string]any{"baseUrl": original, "adminApiKey": fixtureScopedKey, "groupIds": []string{"02", "2"}, "priority": 0}
			save := func(version int) *httptest.ResponseRecorder {
				return frontendRequest(s, http.MethodPut, endpoint, map[string]any{"revision": version, "config": cfg}, s.token)
			}
			if w := save(0); w.Code != http.StatusOK {
				t.Fatalf("initial connection: HTTP %d", w.Code)
			}
			previous, err := s.integrationSettings.Load(t.Context(), settings.Sub2API)
			if err != nil || previous.Revision != 1 {
				t.Fatal("could not read initial connection")
			}
			cfg[tc.key] = tc.value
			w := save(1)
			var result struct {
				Code      string
				Uncertain *bool
			}
			if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Code != "SETTINGS_INVALID" || result.Uncertain == nil || *result.Uncertain ||
				strings.Contains(w.Body.String(), fixtureScopedKey) || strings.Contains(w.Body.String(), "synthetic.invalid") {
				t.Errorf("invalid connection passed admission or did not give a safe refusal: HTTP %d", w.Code)
			}
			now, err := s.integrationSettings.Load(t.Context(), settings.Sub2API)
			if err != nil || now.Revision != previous.Revision || string(now.Config) != string(previous.Config) {
				t.Error("a rejected edit overwrote the saved connection")
			}
			delete(cfg, tc.key)
			cfg["baseUrl"] = "HTTPS://valid.synthetic.invalid/sub/%3F/%23/"
			if w := save(1); w.Code != http.StatusOK {
				t.Errorf("corrected connection could not commit against the original revision: HTTP %d", w.Code)
			}
		})
	}
}
