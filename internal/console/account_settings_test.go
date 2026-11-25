package console

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/settings"
)

func TestAccountCommandsUseSavedPreferencesAfterRestart(t *testing.T) {
	root := t.TempDir()
	key, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	s, _ := newMonitorTestServer(t)
	s.integrationSettings = settings.New(root, key)
	save := func(scope string, revision int, config map[string]any) {
		t.Helper()
		result := frontendRequest(s, http.MethodPut, "/api/integration-settings/"+scope, map[string]any{"revision": revision, "config": config}, "test")
		if result.Code != http.StatusOK {
			t.Fatalf("saving %s returned %d", scope, result.Code)
		}
	}
	save("mail", 0, map[string]any{"method": "POST", "url": "https://mail.example.invalid/messages", "headers": map[string]string{"Removed": "old"}, "headersText": `{"Current":"new"}`})
	const proxy = "socks5h://saved-proxy.invalid:1080"
	save("proxy", 0, map[string]any{"url": proxy})

	restarted, manager := newMonitorTestServer(t)
	restarted.integrationSettings = settings.New(root, key)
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
	fallback := map[string]any{"method": "GET", "headersText": `{"Old-Browser":"old"}`}
	values := create("first", map[string]any{"useSavedProxy": true, "proxyUrl": "http://old-browser.invalid", "legacyMailConfig": fallback})
	headers, _ := values["mailRequestHeaders"].(map[string]string)
	if values["proxyUrl"] != proxy || values["mailRequestMethod"] != "POST" || values["mailApiUrl"] != "https://mail.example.invalid/messages" || len(headers) != 1 || headers["Current"] != "new" {
		t.Fatal("command did not use current saved preferences")
	}
	save("mail", 1, map[string]any{"method": "GET", "url": "https://inactive-post.invalid", "headersText": "{}"})
	save("proxy", 1, map[string]any{"url": ""})
	values = create("second", map[string]any{"useSavedProxy": true, "proxyUrl": "http://stale.invalid", "legacyMailConfig": fallback})
	if values["proxyUrl"] != "" || values["mailApiUrl"] != nil || values["mailRequestHeaders"] != nil {
		t.Fatal("updated preferences kept old proxy, POST endpoint or headers")
	}
}

func TestAccountSettingsDistinguishMissingAndUnreadablePreferences(t *testing.T) {
	root := t.TempDir()
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	s, _ := newMonitorTestServer(t)
	s.integrationSettings = settings.New(root, protector)
	fallback := json.RawMessage(`{"method":"POST","url":"https://legacy.example.invalid/otp","headersText":"{}"}`)
	mail, err := s.accountMailConfig(context.Background(), fallback)
	if err != nil || mail.URL != "https://legacy.example.invalid/otp" {
		t.Fatal("missing service document did not allow browser configuration", err)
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
	if _, err := s.accountMailConfig(context.Background(), fallback); err == nil || !strings.Contains(err.Error(), "邮件") {
		t.Fatal("unreadable service mail silently used browser fallback")
	}
}

func TestReplacingAccountMailboxScopesSharedPOSTConfiguration(t *testing.T) {
	for _, route := range []string{"/api/jobs", "/api/jobs/batch"} {
		t.Run(route, func(t *testing.T) {
			s, manager := newMonitorTestServer(t)
			const shared = "https://shared.example.invalid/messages"
			const personal = "https://personal.example.invalid/messages"
			const email = "mailbox@example.invalid"
			key, err := credentials.NewMemoryStateProtector()
			if err != nil {
				t.Fatal(err)
			}
			s.integrationSettings = settings.New(t.TempDir(), key)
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
