package console

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/sub2api"
)

// Synthetic credentials following the scoped key service wire format.
const fixtureScopedKey = "adm_sc_111111111111111111111111_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const rotatedScopedKey = "adm_sc_222222222222222222222222_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
const scopedImportEndpoint = "/api/v1/admin/accounts/import/codex-session"

func scopedErrorAccount(id int, name string) map[string]any {
	return map[string]any{"id": id, "name": name, "platform": "openai", "type": "oauth", "status": "error", "group_ids": []int{7}}
}

func writeScopedList(w http.ResponseWriter, rows ...map[string]any) {
	if rows == nil {
		rows = []map[string]any{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": len(rows), "items": rows}})
}

func writeScopedReceipt(w http.ResponseWriter, action string, id int) {
	entry := map[string]any{"index": 1, "action": action, "account_id": id}
	data := map[string]any{"total": 1, "created": 0, "updated": 0, "skipped": 0, "failed": 0, "items": []any{entry}}
	data[action] = 1
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
}

func serveActiveScopedAccount(w http.ResponseWriter, r *http.Request, id int) bool {
	if r.Method != http.MethodGet || id <= 0 || r.URL.Path != "/api/v1/admin/accounts/"+strconv.Itoa(id) {
		return false
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
		"id": id, "platform": "openai", "type": "oauth", "status": "active", "schedulable": true,
	}})
	return true
}

func TestConsoleScopedKeyRejectsObsoleteFormatAndRecovers(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); writeScopedList(w) }))
	defer remote.Close()
	cfg := sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey}
	if w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": cfg.BaseURL, "adminApiKey": cfg.APIKey}); w.Code != http.StatusOK {
		t.Fatal("failed to apply scoped key", w.Code)
	}
	before, err := os.ReadFile(s.monitorFile())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUB2API_ADMIN_API_KEY", "legacy-secret-canary")
	s.initializeMonitor()
	invalid := map[string]any{"baseUrl": remote.URL, "adminApiKey": "legacy-secret-canary"}
	job := savedManualUploadFixture(t, s, s.jobs, "invalid-key")
	for route, result := range map[string]*httptest.ResponseRecorder{
		"options": frontendRequest(s, http.MethodPost, "/api/sub2api/options", map[string]any{"config": invalid}, "test"),
		"upload":  postWithUploadRevision(s, "/api/sub2api/upload", map[string]any{"ids": []string{job.ID}, "config": invalid}, sub2TestHeader, "1"),
	} {
		if result.Code != http.StatusBadRequest || strings.Contains(result.Body.String(), "legacy-secret-canary") || !strings.Contains(result.Body.String(), "adm_sc_") {
			t.Fatal("obsolete key rejection", route, result.Code)
		}
	}
	state := s.publicMonitorState()
	if state["configured"] != false || state["enabled"] != false || state["configurationError"] != sub2api.ErrScopedAdminKey.Error() {
		t.Fatal("obsolete key remained active", state)
	}
	after, err := os.ReadFile(s.monitorFile())
	if err != nil || !bytes.Equal(before, after) || calls.Load() != 0 {
		t.Fatal("obsolete key triggered a remote call or changed saved policy", err)
	}
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	cfg.APIKey = rotatedScopedKey
	if w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": cfg.BaseURL, "adminApiKey": cfg.APIKey}); w.Code != http.StatusOK {
		t.Fatal("failed to apply scoped key", w.Code)
	}
	s.initializeMonitor()
	if s.monitorConfig.APIKey != rotatedScopedKey || s.publicMonitorState()["configured"] != true || s.publicMonitorState()["configurationError"] != "" {
		t.Fatal("rotated key was not adopted")
	}
}

func TestConsoleScopedOptionsReportIndependentPermissions(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	for _, tc := range []struct {
		name                            string
		groupStatus, proxyStatus, calls int
	}{
		{"groups-only", 200, 403, 2}, {"proxies-only", 403, 200, 2}, {"invalid-key", 401, 200, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get("x-api-key") != fixtureScopedKey {
					t.Error("missing scoped management key")
				}
				status := tc.groupStatus
				switch r.URL.Path {
				case "/api/v1/admin/groups/all":
					if status == 200 {
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []any{map[string]any{"id": 2, "name": "allowed group"}}})
						return
					}
				case "/api/v1/admin/proxies":
					status = tc.proxyStatus
					if status == 200 {
						writeScopedList(w, map[string]any{"id": 3, "name": "allowed proxy", "password": "response-secret-canary"})
						return
					}
				default:
					t.Error("unexpected options endpoint", r.URL.Path)
					status = 404
				}
				http.Error(w, "response-secret-canary", status)
			}))
			defer remote.Close()
			result := frontendRequest(s, http.MethodPost, "/api/sub2api/options", map[string]any{"config": map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey}}, "test")
			if int(calls.Load()) != tc.calls || strings.Contains(result.Body.String(), "response-secret-canary") || strings.Contains(result.Body.String(), fixtureScopedKey) {
				t.Fatal("credential or permission scope error", result.Code, calls.Load())
			}
			if tc.groupStatus == 401 {
				if result.Code < 400 || !strings.Contains(result.Body.String(), "401") {
					t.Fatal("key refusal was not reported", result.Code, result.Body.String())
				}
				return
			}
			var body struct {
				Groups, Proxies            []any
				GroupWarning, ProxyWarning string
			}
			if err := json.Unmarshal(result.Body.Bytes(), &body); err != nil || result.Code != 200 || (len(body.Groups) == 1) != (tc.groupStatus == 200) || (len(body.Proxies) == 1) != (tc.proxyStatus == 200) || (body.GroupWarning != "") != (tc.groupStatus == 403) || (body.ProxyWarning != "") != (tc.proxyStatus == 403) {
				t.Fatal("permission warnings discarded an independent choice", result.Code, body, err)
			}
		})
	}
}
