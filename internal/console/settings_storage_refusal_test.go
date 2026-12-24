package console

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/settings"
)

func TestPoolStorageFailureIsNotContention(t *testing.T) {
	for _, tc := range []struct{ name, method, path string }{
		{"protected", "PUT", "/api/integration-settings/sub2api"},
		{"apply", "POST", "/api/sub2api/monitor"},
		{"cpa", "POST", "/api/cpa/settings"},
		{"policy", "POST", "/api/pool-monitor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := isolatedPoolPolicyFixture(t)
			p, err := credentials.NewMemoryStateProtector()
			if err != nil {
				t.Fatal(err)
			}
			s.integrationSettings = settings.New(s.cfg.OutputRoot, p)
			body := map[string]any{"revision": 0, "config": map[string]any{"baseUrl": "https://saved.synthetic.invalid", "adminApiKey": fixtureScopedKey}}
			code := "SETTINGS_UNAVAILABLE"
			switch tc.name {
			case "apply":
				if w := frontendRequest(s, "PUT", "/api/integration-settings/sub2api", body, s.token); w.Code != 200 {
					t.Fatal("seed:", w.Code)
				}
				body = map[string]any{"protectedRevision": 1}
			case "cpa":
				body = map[string]any{"revision": 0, "baseUrl": "https://cpa.synthetic.invalid", "adminApiKey": "local-test"}
			case "policy":
				body = pipelinePoolPolicyBody(t, s, "sub2api", false)
				code = "save_failed"
			}
			state := filepath.Join(s.poolPipeline.root, "state.json")
			if err := privatefile.Write(t.Context(), state, []byte("{")); err != nil {
				t.Fatal(err)
			}
			before := s.poolMonitor.Revision
			w := frontendRequest(s, tc.method, tc.path, body, s.token)
			var got struct {
				Code, Outcome, Error string
				Uncertain            *bool
			}
			if json.Unmarshal(w.Body.Bytes(), &got) != nil || w.Code != http.StatusServiceUnavailable || got.Code != code || got.Outcome != "failed" || got.Uncertain == nil || *got.Uncertain ||
				!strings.Contains(got.Error, "存储") || strings.Contains(got.Error, s.cfg.OutputRoot) || s.poolMonitor.Revision != before {
				t.Errorf("storage problem reported as temporary contention or an unconfirmed write: HTTP %d, code %q", w.Code, got.Code)
			}
			// Unrelated settings remain usable, and a corrected journal admits
			// the original version exactly once without an intervening retry.
			if w := frontendRequest(s, "PUT", "/api/integration-settings/mail", map[string]any{"revision": 0, "config": map[string]any{"method": "GET"}}, s.token); w.Code != 200 {
				t.Fatal("unrelated settings blocked", w.Code)
			}
			if err := privatefile.Write(t.Context(), state, []byte(`{"schemaVersion":1,"revision":0,"next":{}}`)); err != nil {
				t.Fatal(err)
			}
			if w := frontendRequest(s, tc.method, tc.path, body, s.token); w.Code != 200 {
				t.Fatal("explicit retry after journal recovery failed", w.Code)
			}
		})
	}
}
