package console

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/settings"
)

func saveTestMailSettings(t *testing.T, s *Server, method, url, headers string) {
	t.Helper()
	receipt := frontendRequest(s, http.MethodPut, "/api/integration-settings/mail", map[string]any{
		"revision": 0,
		"config":   map[string]any{"method": method, "url": url, "headersText": headers},
	}, s.token)
	var view struct {
		Revision          int64
		Applied, Verified bool
	}
	if receipt.Code != http.StatusOK || json.Unmarshal(receipt.Body.Bytes(), &view) != nil || view.Revision != 1 || !view.Verified || !view.Applied {
		t.Fatalf("mail configuration not saved and applied, HTTP %d", receipt.Code)
	}
}

func TestAccountCommandsUseSavedPreferencesAfterRestart(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	root := s.cfg.OutputRoot
	save := func(scope string, revision int, config map[string]any) {
		t.Helper()
		result := frontendRequest(s, http.MethodPut, "/api/integration-settings/"+scope, map[string]any{"revision": revision, "config": config}, "test")
		if result.Code != http.StatusOK {
			t.Fatalf("saving %s returned %d", scope, result.Code)
		}
	}
	save("mail", 0, map[string]any{"method": "POST", "url": "https://mail.example.invalid/messages", "headersText": `{"Current":"new"}`})
	const proxy = "socks5h://saved-proxy.invalid:1080"
	save("proxy", 0, map[string]any{"url": proxy})

	restarted, manager := newMonitorTestServer(t)
	restarted.integrationSettings = settings.New(root, plaintextConsoleVault(t, root))
	create := func(id string, request map[string]any) map[string]any {
		t.Helper()
		request["id"], request["email"] = id, id+"@example.invalid"
		w := frontendRequest(restarted, http.MethodPost, "/api/jobs", request, "test")
		if w.Code != http.StatusCreated {
			t.Fatalf("create returned %d", w.Code)
		}
		input, ok := manager.InputCopy(id)
		if !ok {
			t.Fatal("missing job inputs")
		}
		return input
	}
	values := create("first", map[string]any{"useSavedProxy": true, "proxyUrl": "http://old-browser.invalid"})
	headers, _ := values["mailRequestHeaders"].(map[string]string)
	if values["proxyUrl"] != proxy || values["mailRequestMethod"] != "POST" || values["mailApiUrl"] != "https://mail.example.invalid/messages" || len(headers) != 1 || headers["Current"] != "new" {
		t.Fatal("command did not use current saved preferences")
	}
	save("mail", 1, map[string]any{"method": "GET", "url": "https://inactive-post.invalid", "headersText": "{}"})
	save("proxy", 1, map[string]any{"url": ""})
	values = create("second", map[string]any{"useSavedProxy": true, "proxyUrl": "http://stale.invalid"})
	if values["proxyUrl"] != "" || values["mailApiUrl"] != nil || values["mailRequestHeaders"] != nil {
		t.Fatal("updated preferences kept old proxy, POST endpoint or headers")
	}
}

func TestAccountSettingsDistinguishMissingAndUnreadablePreferences(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	root := s.cfg.OutputRoot
	mail, err := s.accountMailConfig(t.Context())
	if err != nil || mail.Method != http.MethodGet || mail.URL != "" || mail.Body != "" || len(mail.Headers) != 0 {
		t.Fatal("missing configuration did not default to an empty GET preference", err)
	}
	for _, scope := range []settings.Scope{settings.Proxy, settings.Mail} {
		if _, err := s.integrationSettings.Save(context.Background(), scope, 0, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "console-settings", string(scope)+".json"), []byte("synthetic-corruption"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// The caller explicitly selected the saved routing policy. A corrupt
	// document cannot turn it into a stale browser proxy or a direct request.
	values := map[string]any{"proxyUrl": "http://old-browser.invalid"}
	if err := s.applyAccountProxy(context.Background(), values, true); err == nil || !strings.Contains(err.Error(), "代理") {
		t.Fatal("unreadable service proxy silently used browser fallback")
	}
	if _, err := s.accountMailConfig(t.Context()); err == nil || !strings.Contains(err.Error(), "邮件") {
		t.Fatal("unreadable service mail silently used browser fallback")
	}
}

func TestAccountCommandsRejectBrowserMailSettings(t *testing.T) {
	s, manager := newMonitorTestServer(t)
	legacy := map[string]any{"method": "POST", "url": "https://legacy.example.invalid", "headersText": `{"Old":"synthetic-private"}`}
	for _, saved := range []bool{false, true} {
		if saved {
			saveTestMailSettings(t, s, http.MethodGet, "", "{}")
		}
		for _, path := range []string{"/api/jobs", "/api/jobs/batch"} {
			for _, item := range []map[string]any{
				{"email": "test@example.invalid", "legacyMailConfig": legacy},
				{"email": "test@example.invalid", "input": map[string]any{"legacyMailConfig": legacy}},
				{"email": "test@example.invalid", "legacy_mail_config": nil},
			} {
				requests := []map[string]any{item}
				if path == "/api/jobs/batch" {
					requests = append(requests, map[string]any{"jobs": []map[string]any{{"email": "first@example.invalid"}, item}})
				}
				for _, body := range requests {
					w := frontendRequest(s, http.MethodPost, path, body, s.token)
					if w.Code != http.StatusBadRequest || len(manager.List()) != 0 || strings.Contains(w.Body.String(), "synthetic-private") {
						t.Fatalf("obsolete mail settings accepted or exposed, saved=%t path=%s status=%d", saved, path, w.Code)
					}
				}
			}
		}
	}
}

func TestReplacingAccountMailboxScopesSharedPOSTConfiguration(t *testing.T) {
	for _, route := range []string{"/api/jobs", "/api/jobs/batch"} {
		t.Run(route, func(t *testing.T) {
			s, manager := newMonitorTestServer(t)
			const shared = "https://shared.example.invalid/messages"
			const personal = "https://personal.example.invalid/messages"
			const email = "mailbox@example.invalid"
			stored := json.RawMessage(`{"method":"POST","url":"` + shared + `","body":"shared-body","headersText":"{\"Provider-Key\":\"shared-key\"}"}`)
			if _, err := s.integrationSettings.Save(t.Context(), settings.Mail, 0, stored); err != nil {
				t.Fatal(err)
			}
			if route == "/api/jobs/batch" {
				// Batch imports cannot replace the inputs of a queued account.
				w := frontendRequest(s, http.MethodPost, route, map[string]any{"email": email, "input": map[string]any{"mailApiUrl": shared, "mailRequestMethod": "POST", "mailRequestBody": "shared-body", "mailRequestHeaders": map[string]string{"Provider-Key": "shared-key"}}}, "test")
				if w.Code != http.StatusCreated {
					t.Fatal("shared mailbox import failed", w.Code)
				}
			} else {
				w := frontendRequest(s, http.MethodPost, route, map[string]any{"email": email, "mailApiUrl": shared}, "test")
				if w.Code != http.StatusCreated {
					t.Fatal("shared mailbox create failed", w.Code)
				}
			}
			id := manager.List()[0].ID
			previous, err := manager.LoadCredentials(id)
			if err != nil || previous.MailHeaders["Provider-Key"] != "shared-key" || previous.MailBody != "shared-body" || previous.MailMethod != "POST" {
				t.Fatal("configured mailbox did not receive its own settings", err)
			}
			replacement := map[string]any{"email": email, "mailApiUrl": personal}
			if route == "/api/jobs/batch" {
				replacement = map[string]any{"text": email + "----" + personal}
			}
			w := frontendRequest(s, http.MethodPost, route, replacement, "test")
			if w.Code < 200 || w.Code >= 300 || len(manager.List()) != 1 {
				t.Fatal("mailbox replacement failed", w.Code)
			}
			current, err := manager.LoadCredentials(id)
			input, _ := manager.InputCopy(id)
			if err != nil || current.MailAPIURL != personal || current.MailMethod == "POST" || current.MailBody != "" || len(current.MailHeaders) != 0 || input["mailRequestHeaders"] != nil || input["mailRequestBody"] != "" {
				t.Fatal("replacement mailbox inherited settings for another endpoint", err)
			}
		})
	}
}

func TestMailGETDoesNotAttachInactivePostBody(t *testing.T) {
	const raw = `{"method":"GET","headersText":"{}","url":"https://inactive.example.invalid","body":"unused-setting"}`
	cfg, err := settings.ParseMailRequest([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	values := applyMailConfig(cfg, map[string]any{"mailApiUrl": "https://current.example.invalid"})
	if _, leaked := values["mailRequestBody"]; leaked || values["mailApiUrl"] != "https://current.example.invalid" {
		t.Fatal("an inactive POST body was copied into a GET mailbox")
	}
}
