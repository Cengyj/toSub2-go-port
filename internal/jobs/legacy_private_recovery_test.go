package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/store"
)

type failedRecoverySave struct{ candidate credentials.Credentials }

func (v *failedRecoverySave) Load(string) (credentials.Credentials, error) {
	return v.candidate, nil
}
func (*failedRecoverySave) Save(string, credentials.Credentials) error {
	return errors.New("password=Synthetic-Do-Not-Expose")
}
func (*failedRecoverySave) Delete(string) error { return nil }

func TestPrivateSettingRecoveryFailureRetainsOriginalOutputAndSafeError(t *testing.T) {
	for _, op := range []string{"password", "totp"} {
		t.Run(op, func(t *testing.T) {
			root, _ := store.New(t.TempDir())
			dir, _ := store.New(filepath.Join(root.Root, "pending"))
			write := func(name string, v any) {
				t.Helper()
				if err := dir.WriteJSON(context.Background(), name, v); err != nil {
					t.Fatal(err)
				}
			}
			status := "totp_starting"
			file := "totp-setup-result.json"
			vault := &failedRecoverySave{}
			if op == "password" {
				status = "password_add_starting"
				file = "password-add-result.json"
				vault.candidate.PendingPassword = "Synthetic-Do-Not-Expose9!"
				writePasswordResultFixture(t, dir.Path(file), "owner@example.test", vault.candidate.PendingPassword)
			} else {
				writeSetupResultFixture(t, dir.Path(file), "owner@example.test", "JBSWY3DPEHPK3PXP", &vault.candidate)
			}
			write("job-meta.json", jobMetadataFixture(map[string]any{"id": "pending", "email": "owner@example.test", "status": status}))
			write("sub2api-import-oauth.json", map[string]any{"type": "sub2api-data", "accounts": []any{map[string]any{"credentials": map[string]any{"email": "owner@example.test"}}}})
			m := NewManager(context.Background(), 1, root, nil)
			m.SetCredentialStore(vault)
			if err := m.Restore(context.Background()); err != nil {
				t.Fatal(err)
			}
			j, _ := m.Get("pending")
			if j.Status != StatusSucceeded || !j.ResultSaved || len(m.pending) != 0 {
				t.Fatal("failed secure recovery replays mutation or hides old authorization")
			}
			if (op == "password" && j.PasswordAddError == "") || (op == "totp" && j.TOTPSetupError == "") {
				t.Fatal("credential failure was not visible without a logger")
			}
			if _, err := os.Stat(dir.Path(file)); err != nil {
				t.Fatal("failed recovery deleted private recovery file")
			}
			meta, _ := os.ReadFile(root.Path("job-meta.json"))
			if strings.Contains(string(meta), "Synthetic-Do-Not-Expose") {
				t.Fatal("raw vault error leaked")
			}
		})
	}
}

func TestRecoveryRejectsForeignArtifacts(t *testing.T) {
	root, _ := store.New(t.TempDir())
	dir, _ := store.New(filepath.Join(root.Root, "mixed"))
	for name, value := range map[string]any{
		"job-meta.json":             jobMetadataFixture(map[string]any{"id": "mixed", "email": "owner@example.test", "status": "phone_otp"}),
		"sub2api-import-oauth.json": map[string]any{"type": "sub2api-data", "accounts": []any{map[string]any{"credentials": map[string]any{"email": "unrelated@example.test"}}}},
		"login-checkpoint.json":     map[string]any{"version": 1, "email": "owner@example.test", "oauth": map[string]any{"phone": "+12025550171"}},
	} {
		if err := dir.WriteJSON(context.Background(), name, value); err != nil {
			t.Fatal(err)
		}
	}
	m := NewManager(context.Background(), 1, root, nil)
	if err := m.Restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	if j, _ := m.Get("mixed"); j.Status != StatusFailed || j.ResultSaved || j.CurrentPhone != "" {
		t.Fatal("unrelated output masked or contaminated matching phone checkpoint")
	}
}

func TestObsoleteDirectoryMetadataCannotAuthorizeRecoveryOrRemoval(t *testing.T) {
	const id, email = "retired", "retired@example.test"
	for name, manifest := range map[string]string{
		"single":  `{"id":"retired","email":"retired@example.test","mail_api_url":"https://mail.example.test/retired"}`,
		"v1":      `{"version":1,"jobs":[{"id":"retired","email":"retired@example.test"}],"trash":[]}`,
		"partial": `{"version":2,"jobs":[{"id":"retired","email":"retired@example.test"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			vault := &rejectingGrantVault{}
			m.SetCredentialStore(vault)
			discoveryFixture(t, st.Root, id, email, StatusImported, true, false)
			path := filepath.Join(st.Root, id, "job-meta.json")
			if err := os.WriteFile(path, []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			if err := m.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := m.SyncOutputs(t.Context(), true); err != nil {
				t.Fatal(err)
			}
			if len(m.List()) != 0 || vault.calls.Load() != 0 {
				t.Fatal("obsolete record imported directly or through an adjacent export")
			}
			if _, err := m.AccountAbsence(t.Context(), []AccountSubject{{Email: email}}); !errors.Is(err, ErrAccountOutputUnreadable) {
				t.Fatal("obsolete metadata was treated as proof of absence", err)
			}
			if _, err := m.inspectAccountDirectory(id, email, true); !errors.Is(err, ErrTrashConflict) {
				t.Fatal("obsolete metadata permitted directory deletion", err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != manifest {
				t.Fatal("recovery modified an obsolete manifest")
			}
		})
	}
}

func TestCurrentMetadataCannotImportObsoleteCredentialFields(t *testing.T) {
	const id, email = "active", "active@example.test"
	for _, source := range []string{"root", "directory", "both"} {
		for _, saved := range []bool{false, true} {
			t.Run(source+map[bool]string{false: "/no-vault-data", true: "/current-vault"}[saved], func(t *testing.T) {
				m, st, _ := trashManager(t)
				defer m.cancel()
				vault := &privateRecoveryReadbackVault{}
				m.SetCredentialStore(vault)
				before := credentials.Credentials{}
				if saved {
					before.MailAPIURL = "https://mail.example.test/current"
					if err := vault.memoryVault.Save(email, before); err != nil {
						t.Fatal(err)
					}
				}
				row := map[string]any{
					"id": id, "email": email, "status": StatusImported,
					"mail_api_url": "https://mail.example.test/retired-canary", "mail_request_body": "retired-canary",
					"has_stored_credentials": true, "queued_mode": "relogin", "sms_number": "retired-canary",
					"luban_service_id": "retired-canary", "auto_repair_pending_backend": "retired-canary",
				}
				if source != "directory" {
					if err := st.WriteJSON(t.Context(), "job-meta.json", jobMetadataFixture(row)); err != nil {
						t.Fatal(err)
					}
				}
				if source != "root" {
					dir, err := store.New(st.Path(id))
					if err != nil {
						t.Fatal(err)
					}
					var metadata any = jobMetadataFixture(row)
					if source == "both" {
						metadata = row
					}
					if err := dir.WriteJSON(t.Context(), "job-meta.json", metadata); err != nil {
						t.Fatal(err)
					}
				}
				restorePrivateRecoveryFixture(t, m, source == "directory")
				j, ok := m.Get(id)
				if !ok || j.MailAPIURL != before.MailAPIURL || j.HasPassword || j.HasTOTPKey || j.CurrentPhone != "" || j.SMSServiceLabel != "" || j.AutoRepairBackend != "" || j.Operation == "relogin" || len(m.pending) != 0 {
					t.Fatal("obsolete fields activated on a current record")
				}
				input, _ := m.InputCopy(id)
				if input["mailApiUrl"] != nil || input["mailRequestBody"] != nil || vault.saves != 0 {
					t.Fatal("old mailbox supplied runtime input or was written to the credential store")
				}
				if data, err := os.ReadFile(st.Path("job-meta.json")); err != nil || strings.Contains(string(data), "retired-canary") {
					t.Fatal("retired inputs leaked into current metadata")
				}
			})
		}
	}
}
