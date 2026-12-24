package console

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/settings"
)

func plaintextConsoleVault(t *testing.T, root string) *credentials.SecureFileStore {
	t.Helper()
	vault, err := credentials.NewSecureFileStore(filepath.Join(root, "credentials"))
	if err != nil {
		t.Fatal(err)
	}
	return vault
}

func TestCPAPlaintextFileSettingsRestoreWithFreshStore(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	s.monitorVault = plaintextConsoleVault(t, s.cfg.OutputRoot)
	saveCPAFixture(t, s, "https://cpa.example.test")
	public := frontendRequest(s, http.MethodGet, "/api/cpa/settings", nil, "test")
	if public.Code != http.StatusOK || !strings.Contains(public.Body.String(), `"credentialPersistence":"plaintext"`) || strings.Contains(public.Body.String(), "cpa-private-admin-canary") {
		t.Fatal("CPA settings failed to report plaintext persistence privately")
	}
	metadata, err := os.ReadFile(filepath.Join(s.cfg.OutputRoot, "cpa-settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var connection struct{ CredentialRef string }
	if json.Unmarshal(metadata, &connection) != nil || connection.CredentialRef == "" || strings.Contains(string(metadata), "cpa-private-admin-canary") {
		t.Fatal("CPA connection lost its separate credential reference")
	}
	entries, err := os.ReadDir(filepath.Join(s.cfg.OutputRoot, "credentials"))
	if err != nil || len(entries) != 1 {
		t.Fatal("CPA did not create a standalone credential file", err)
	}
	file := filepath.Join(s.cfg.OutputRoot, "credentials", entries[0].Name())
	raw, err := os.ReadFile(file)
	if err != nil || !json.Valid(raw) || !strings.Contains(string(raw), "cpa-private-admin-canary") {
		t.Fatal("CPA credential file is not readable plaintext JSON", err)
	}
	info, err := os.Stat(file)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatal("CPA credential file lacks private permissions", err)
	}
	restored := &Server{cfg: s.cfg, monitorVault: plaintextConsoleVault(t, s.cfg.OutputRoot)}
	restored.initializeCPA()
	cfg, err := restored.configuredCPA()
	if err != nil || cfg.APIKey != "cpa-private-admin-canary" || cfg.BaseURL != "https://cpa.example.test" || restored.publicCPAMonitorState()["credentialPersistence"] != "plaintext" {
		t.Fatal("CPA configuration did not survive opening a fresh file store", err)
	}
	for _, token := range []string{"", "wrong"} {
		denied := frontendRequest(s, http.MethodGet, "/api/cpa/settings", nil, token)
		if denied.Code != http.StatusForbidden || strings.Contains(denied.Body.String(), "cpa-private-admin-canary") {
			t.Fatal("CPA settings authentication changed")
		}
	}
}

func TestIntegrationSettingsPlaintextFilesKeepRevisionAndPrivateReads(t *testing.T) {
	root := t.TempDir()
	vault := plaintextConsoleVault(t, root)
	s := &Server{token: "test", monitorVault: vault, integrationSettings: settings.New(root, vault)}
	config := map[string]any{"method": "GET", "headersText": `{"Authorization":"synthetic-local-mail-key"}`, "unknown": map[string]any{"enabled": false, "zero": 0, "empty": []string{}}}
	request := map[string]any{"revision": 0, "config": config}
	path := "/api/integration-settings/mail"
	saved := frontendRequest(s, http.MethodPut, path, request, "test")
	if saved.Code != http.StatusOK || !strings.Contains(saved.Body.String(), `"credentialPersistence":"plaintext"`) || !strings.Contains(saved.Body.String(), `"verified":true`) {
		t.Fatal("integration settings did not confirm plaintext persistence")
	}
	raw, err := os.ReadFile(filepath.Join(root, "console-settings", "mail.json"))
	if err != nil || !json.Valid(raw) || !strings.Contains(string(raw), "synthetic-local-mail-key") || strings.Contains(string(raw), `"ciphertext"`) {
		t.Fatal("integration config is not readable plaintext JSON", err)
	}
	fresh := plaintextConsoleVault(t, root)
	restored := &Server{token: "test", monitorVault: fresh, integrationSettings: settings.New(root, fresh)}
	got, err := restored.integrationSettings.Load(context.Background(), settings.Mail)
	want, _ := json.Marshal(config)
	var actual any
	var expected any
	if err != nil || got.Revision != 1 || json.Unmarshal(got.Config, &actual) != nil || json.Unmarshal(want, &expected) != nil {
		t.Fatal("integration settings did not restore", err)
	}
	a, _ := json.Marshal(actual)
	b, _ := json.Marshal(expected)
	if string(a) != string(b) {
		t.Fatal("plaintext restore changed false, zero, empty or unknown settings")
	}
	stale := frontendRequest(restored, http.MethodPut, path, request, "test")
	if stale.Code != http.StatusConflict || strings.Contains(stale.Body.String(), "synthetic-local-mail-key") {
		t.Fatal("plaintext storage admitted a stale overwrite or exposed a secret in an error")
	}
	denied := frontendRequest(restored, http.MethodGet, path, nil, "wrong")
	if denied.Code != http.StatusForbidden || denied.Header().Get("Cache-Control") != "no-store" || strings.Contains(denied.Body.String(), "synthetic-local-mail-key") {
		t.Fatal("private integration settings read boundary changed")
	}
}
