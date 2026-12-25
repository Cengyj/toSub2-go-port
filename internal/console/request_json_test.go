package console

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/settings"
)

func TestMailConfigurationRejectsAmbiguousOrNonObjectRequestsWithoutMutation(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	const path = "/api/integration-settings/mail"
	seed := map[string]any{"method": http.MethodPost, "url": "https://retained.invalid/mail", "body": "retained", "headersText": `{"X-Key":"synthetic-secret"}`}
	w := frontendRequest(s, http.MethodPut, path, map[string]any{"revision": 0, "config": seed}, s.token)
	if w.Code != http.StatusOK {
		t.Fatal("cannot seed mail preferences", w.Code)
	}
	for name, body := range map[string]string{
		"null": `null`, "array": `[]`, "boolean": `true`,
		"method_alias":         `{"revision":1,"config":{"method":"POST","Method":"GET","url":"https://synthetic.invalid/mail"}}`,
		"headers_map":          `{"revision":1,"config":{"method":"GET","headers":{"X-Key":"one"}}}`,
		"mixed_header_formats": `{"revision":1,"config":{"method":"GET","headers":{"X-Key":"one"},"headersText":"{}"}}`,
		"header_alias":         `{"revision":1,"config":{"method":"GET","headersText":"{\"X-Key\":\"one\",\"x-key\":\"two\"}"}}`,
		"repeated_header":      `{"revision":1,"config":{"method":"GET","headersText":"{\"X-Key\":\"one\",\"X-Key\":\"two\"}"}}`,
		"config_alias":         `{"revision":1,"config":{"method":"POST","url":"https://synthetic.invalid/mail"},"Config":{"method":"GET"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
			req.Host = "127.0.0.1"
			req.Header.Set("X-Console-Token", s.token)
			response := httptest.NewRecorder()
			s.Handler().ServeHTTP(response, req)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("invalid request returned %d", response.Code)
			}
			mail, err := s.accountMailConfig(t.Context())
			saved, loadErr := s.integrationSettings.Load(t.Context(), settings.Mail)
			if err != nil || loadErr != nil || saved.Revision != 1 || mail.Method != http.MethodPost || mail.URL != seed["url"] || mail.Body != seed["body"] || mail.Headers["X-Key"] != "synthetic-secret" {
				t.Fatal("invalid request changed mail configuration")
			}
			if strings.Contains(response.Body.String(), "synthetic-secret") {
				t.Fatal("request error exposed private configuration")
			}
		})
	}
}

func TestAccountImportCaseInsensitiveExplicitClearsMatchTypedDecoding(t *testing.T) {
	s, m := newMonitorTestServer(t)
	m.SetCredentialStore(credentials.NewMemoryStore())
	seed := map[string]any{"email": "case-clear@example.invalid", "password": "Synthetic-password9!", "totpSecret": "JBSWY3DPEHPK3PXP", "mailApiUrl": "https://synthetic.invalid/mail", "mailRequestBody": "synthetic-body", "proxyUrl": "http://synthetic.invalid:8080"}
	for _, method := range []string{"", http.MethodGet} {
		if method != "" {
			seed["input"] = map[string]any{"mailRequestMethod": method}
		}
		bad := frontendRequest(s, http.MethodPost, "/api/jobs/batch", map[string]any{"jobs": []any{map[string]any{"email": "other@example.test"}, seed}}, "test")
		if bad.Code != http.StatusBadRequest || len(m.List()) != 0 {
			t.Fatal("ambiguous mailbox body admitted part of a batch", bad.Code)
		}
	}
	seed["input"] = map[string]any{"mailRequestMethod": http.MethodPost}
	created := frontendRequest(s, http.MethodPost, "/api/jobs/batch", map[string]any{"jobs": []any{seed}}, "test")
	if created.Code != http.StatusCreated {
		t.Fatalf("fixture import returned %d", created.Code)
	}
	j := m.List()[0]
	omitted := frontendRequest(s, http.MethodPost, "/api/jobs/batch", map[string]any{"jobs": []any{map[string]any{"EMAIL": j.Email}}}, "test")
	retained, _ := m.InputCopy(j.ID)
	if omitted.Code != http.StatusCreated || retained["password"] != seed["password"] || retained["mailRequestBody"] != seed["mailRequestBody"] {
		t.Fatal("omitted credentials changed existing account")
	}
	cleared := frontendRequest(s, http.MethodPost, "/api/jobs/batch", map[string]any{"jobs": []any{map[string]any{"EMAIL": j.Email, "PASSWORD": "", "TOTPSECRET": "", "MAILAPIURL": "", "MAILREQUESTBODY": "", "PROXYURL": ""}}}, "test")
	input, _ := m.InputCopy(j.ID)
	if cleared.Code != http.StatusCreated {
		t.Fatalf("unambiguous credential clears returned %d", cleared.Code)
	}
	for _, key := range []string{"password", "totpSecret", "mailApiUrl", "mailRequestBody", "proxyUrl"} {
		if input[key] != "" {
			t.Fatalf("explicit %s clear was treated as absent", key)
		}
	}
	_, err := m.LoadCredentials(j.ID)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("credential clear was not durably reflected in the private store")
	}
}

func TestRequestJSONRetainsSingleCaseInsensitiveFieldAndUnknownValues(t *testing.T) {
	var body struct {
		Config struct {
			Method string
			Extra  map[string]any
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"CONFIG":{"METHOD":"POST","extra":{"businessField":"retained"}}}`))
	response := httptest.NewRecorder()
	if !decodeJSON(response, req, &body) || body.Config.Method != "POST" || body.Config.Extra["businessField"] != "retained" {
		t.Fatal("unambiguous legacy case or business value was rejected")
	}
}

func TestScopedUploadAcceptsLocalExtensionsAndOmitsUnsupportedRemoteFields(t *testing.T) {
	for _, metadata := range []string{`"VendorSetting":1,"vendOrSetting":2`, `"sequence":9007199254740993,"ratio":1.0000000000000001`} {
		t.Run(metadata, func(t *testing.T) {
			var calls []string
			var uploaded []byte
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.Method+" "+r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
					t.Error("unexpected scoped import endpoint")
					http.NotFound(w, r)
					return
				}
				uploaded, _ = io.ReadAll(r.Body)
				writeScopedReceipt(w, "created", 7)
			}))
			defer remote.Close()
			s, manager := newMonitorTestServer(t)
			job := savedManualUploadFixture(t, s, manager, "vendor")
			config := manualSub2UploadConfig(t, s, remote.URL)
			payload := []byte(`{"type":"sub2api-data","version":1,"proxies":[],"accounts":[{"name":"vendor@example.test","platform":"openai","type":"oauth","credentials":{"email":"vendor@example.test","access_token":"synthetic-access","refresh_token":"synthetic-refresh","id_token":"synthetic-id"},"extra":{` + metadata + `}}]}`)
			if err := privatefile.Write(t.Context(), filepath.Join(s.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json"), payload); err != nil {
				t.Fatal(err)
			}
			inline := map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "payload": json.RawMessage(payload)}
			if denied := postWithUploadRevision(s, "/api/sub2api/upload", inline, sub2TestHeader, "1"); denied.Code != http.StatusBadRequest || len(calls) != 0 {
				t.Fatal("inline credentials reached the upload path")
			}
			w := postWithUploadRevision(s, "/api/sub2api/upload", map[string]any{"ids": []string{job.ID}, "config": config}, sub2TestHeader, "1")
			if w.Code != http.StatusOK || len(calls) != 1 {
				t.Fatalf("legal opaque upload rejected: status=%d calls=%v", w.Code, calls)
			}
			for _, field := range strings.Split(metadata, ",") {
				if strings.Contains(string(uploaded), strings.SplitN(field, ":", 2)[0]) {
					t.Fatalf("unsupported source extension reached target %s", field)
				}
			}
		})
	}
}

func TestMonitorConfigurationUnknownReceiptNeverBecomesValidationFailure(t *testing.T) {
	w := httptest.NewRecorder()
	status, receipt := monitorConfigurationError(fmt.Errorf("private path and key must stay hidden: %w", privatefile.ErrDurabilityUncertain))
	writeJSON(w, status, receipt)
	var body struct {
		OK        bool
		Outcome   string
		Uncertain bool
		Error     string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusServiceUnavailable || body.OK || body.Outcome != "unknown" || !body.Uncertain || strings.Contains(body.Error, "private path") {
		t.Fatal("ambiguous persistence was misclassified or exposed private details")
	}
}
