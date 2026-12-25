package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatestate"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

func TestRestoredJobsHTTPPreservesPriorOutputAndBatchIntent(t *testing.T) {
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	root, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	operationAt := time.Date(2026, 8, 12, 8, 30, 0, 0, time.UTC)
	entries := []struct {
		id, status, operation, result, want string
		output, checkpoint                  bool
	}{
		{"failed-output", "failed", "relogin", "", "full", true, false},
		{"interrupted", "email_otp", "login", "", "full", false, false},
		{"password-result", "password_add_starting", "add-password", "password", "full", false, true},
		{"totp-result", "totp_starting", "setup-2fa", "totp", "full", false, true},
		{"completed", "completed", "login", "", "reauthorize", true, false},
	}
	registerCompletionFixture(t, root.Root)
	vault := credentials.NewMemoryStore()
	for i, entry := range entries {
		dir, err := store.New(filepath.Join(root.Root, entry.id))
		if err != nil {
			t.Fatal(err)
		}
		email := entry.id + "@example.test"
		write := func(name string, v any) {
			t.Helper()
			if err := dir.WriteJSON(context.Background(), name, v); err != nil {
				t.Fatal(err)
			}
		}
		write("job-meta.json", jobMetadataFixture(map[string]any{"id": entry.id, "email": email, "operation": entry.operation, "status": entry.status, "last_operation_type": entry.operation, "last_operation_at": operationAt, "created_at": operationAt.Add(time.Duration(i) * time.Minute), "updated_at": operationAt.Add(time.Hour), "last_error": "previous safe error"}))
		if entry.output {
			write("sub2api-import-oauth.json", map[string]any{"type": "sub2api-data", "version": 1, "accounts": []any{map[string]any{"name": "oauth---" + email, "credentials": map[string]any{"email": email}}}})
		}
		if entry.checkpoint {
			write("login-checkpoint.json", map[string]any{"version": 1, "email": email, "stage": "email_verified"})
		}
		if entry.result == "password" {
			const password = "Synthetic-Recovered9!"
			if err := vault.Save(email, credentials.Credentials{PendingPassword: password}); err != nil {
				t.Fatal(err)
			}
			if err := privatestate.WriteJSON(t.Context(), dir.Path("password-add-result.json"), "password-add", email, entry.id, map[string]any{
				"version": 1, "email": email, "password": password, "operation_id": entry.id, "added_at": operationAt.Format(time.RFC3339),
			}); err != nil {
				t.Fatal(err)
			}
		}
		if entry.result == "totp" {
			const seed, factor = "JBSWY3DPEHPK3PXP", "new-factor"
			uri, err := protocol.BuildTOTPURI(email, seed)
			if err != nil {
				t.Fatal(err)
			}
			if err := vault.Save(email, credentials.Credentials{PendingTOTPSecret: seed, PendingTOTPURI: uri, PendingTOTPFactorID: factor}); err != nil {
				t.Fatal(err)
			}
			if err := writeResetJournalFixture(t.Context(), dir.Path("totp-setup-result.json"), email, map[string]any{
				"version": 1, "email": email, "secret": seed, "operation_id": entry.id, "session_id": "setup-session",
				"setup_evidence_schema": 1, "activation_mode": "automatic", "activation_succeeded": true, "seed_verified": true,
				"already_enabled": false, "account_id": "setup-account", "activated_at": operationAt.Format(time.RFC3339),
				"enrollment_dispatch": "may_have_been_sent", "activation_dispatch": "may_have_been_sent", "activation_confirmation_source": "business_receipt",
				"otpauth_uri": uri, "new_totp_factor_id": factor, "enrollment_factor": map[string]any{"id": factor, "factor_type": "totp", "is_recovery": false},
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	m := jobs.NewManager(context.Background(), 1, root, nil)
	m.SetCredentialStore(vault)
	if err := m.Restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := NewServer(config.Config{OutputRoot: root.Root, StartupToken: "fixture-token"}, m, embed.FS{}, nil, vault)
	t.Cleanup(s.Close)
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	request := func(method, path string, body any) (int, []byte, http.Header) {
		t.Helper()
		var input []byte
		if body != nil {
			input, _ = json.Marshal(body)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, bytes.NewReader(input))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Console-Token", "fixture-token")
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, b, resp.Header
	}
	ids := []string{}
	for page := 1; page <= 3; page++ {
		path := "/api/jobs?page=" + string(rune('0'+page)) + "&pageSize=2"
		code, b, _ := request("GET", path, nil)
		if code != 200 {
			t.Fatal(code, string(b))
		}
		var response struct{ Jobs []map[string]any }
		if err := json.Unmarshal(b, &response); err != nil {
			t.Fatal(err)
		}
		for _, j := range response.Jobs {
			ids = append(ids, j["id"].(string))
			if j["lastOperationAt"] != operationAt.Format(time.RFC3339) {
				t.Fatal("public operation time was replaced by latest update")
			}
		}
		for _, secret := range []string{"Synthetic-Recovered9!", "JBSWY3DPEHPK3PXP"} {
			if strings.Contains(string(b), secret) {
				t.Fatal("private recovery value leaked to paginated API")
			}
		}
	}
	if len(ids) != len(entries) {
		t.Fatal("pagination omitted restored tasks")
	}
	code, b, h := request(http.MethodPost, localReadPath, confirmedPrivateSelection(s, "failed-output"))
	if code != 200 || !strings.Contains(h.Get("Content-Disposition"), "attachment") || !json.Valid(b) {
		t.Fatal("old completed output no longer downloadable after failed relogin", code)
	}
	versions := make(map[string]string, len(ids))
	for _, id := range ids {
		j, ok := m.Get(id)
		if !ok {
			t.Fatal("missing account in confirmed selection")
		}
		versions[id] = j.AccountVersion()
	}
	bad := append(append([]string{}, ids...), "stale-selection-id")
	code, _, _ = request("POST", "/api/jobs/reauthorize-batch", map[string]any{"ids": bad, "accountVersions": versions})
	if code != 404 {
		t.Fatal("stale cross-page selection was not rejected", code)
	}
	for _, j := range m.List() {
		if j.Status == jobs.StatusQueued {
			t.Fatal("stale selection partially queued jobs")
		}
	}
	code, _, _ = request("POST", "/api/jobs/reauthorize-batch", map[string]any{"ids": append(ids, ids[0]), "accountVersions": versions})
	if code != http.StatusBadRequest || m.ActivitySnapshot().Queued != 0 {
		t.Fatal("duplicated selection bypassed the exact version check", code)
	}
	code, b, _ = request("POST", "/api/jobs/reauthorize-batch", map[string]any{"ids": ids, "accountVersions": versions})
	var batch struct {
		Queued int
		Jobs   []map[string]any
	}
	if code != 200 || json.Unmarshal(b, &batch) != nil || batch.Queued != len(entries) {
		t.Fatal("batch failed to queue complete cross-page selection", code, string(b))
	}
	for _, j := range batch.Jobs {
		if _, merged := j["lastError"]; merged || j["operationError"] != "" || j["credentialWarning"] != "" {
			t.Fatal("retry kept stale diagnostics in the public response")
		}
	}
	for _, entry := range entries {
		j, _ := m.Get(entry.id)
		if j.Operation != entry.want {
			t.Fatalf("%s queued %s, want %s", entry.id, j.Operation, entry.want)
		}
	}
	started := make(chan string, len(entries))
	m.SetRunner(func(ctx context.Context, j *jobs.Job, _ func(jobs.JobEvent)) error { started <- j.ID; return nil })
	m.Start()
	defer m.Shutdown(context.Background())
	for range entries {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("recovered batch did not execute")
		}
	}
}
