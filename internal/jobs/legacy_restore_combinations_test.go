package jobs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/store"
)

// Restored login intent requires explicit user admission even when the
// interrupted operation had not reached the network.
func TestRestoreArtifactAndOperationCombinations(t *testing.T) {
	cases := []struct {
		name, status, operation, result, want string
		output, checkpoint                    bool
	}{
		{name: "old_output_failed_login", status: StatusFailed, operation: "relogin", output: true, want: StatusFailed},
		{name: "old_output_interrupted_login", status: "email_otp", operation: "relogin", output: true, want: StatusFailed},
		{name: "old_output_interrupted_refresh", status: "refreshing", operation: "refresh", output: true, want: StatusFailed},
		{name: "old_output_checkpoint_interrupted_login", status: "phone_otp", operation: "relogin", output: true, checkpoint: true, want: StatusFailed},
		{name: "old_output_no_metadata_state", output: true, checkpoint: true, want: StatusSucceeded},
		{name: "old_output_queued_refresh", status: StatusQueued, operation: "refresh", output: true, want: StatusFailed},
		{name: "old_output_interrupted_password", status: "password_add_starting", operation: "add-password", output: true, want: StatusSucceeded},
		{name: "old_output_password_result", status: "password_add_starting", operation: "add-password", result: "password", output: true, want: StatusSucceeded},
		{name: "old_output_totp_result", status: "totp_starting", operation: "setup-2fa", result: "totp", output: true, want: StatusSucceeded},
		{name: "checkpoint_password_result", status: "password_add_starting", operation: "add-password", result: "password", checkpoint: true, want: StatusFailed},
		{name: "checkpoint_totp_result", status: "totp_starting", operation: "setup-2fa", result: "totp", checkpoint: true, want: StatusFailed},
		{name: "checkpoint_failed_private_result", status: StatusFailed, operation: "setup-2fa", result: "totp", checkpoint: true, want: StatusFailed},
		{name: "checkpoint_queued_login", status: StatusQueued, checkpoint: true, want: StatusFailed},
		{name: "checkpoint_old_totp_stage", status: "totp_starting", checkpoint: true, want: StatusFailed},
		{name: "checkpoint_failed_login", status: StatusFailed, checkpoint: true, want: StatusFailed},
		{name: "checkpoint_canceled_login", status: StatusCanceled, checkpoint: true, want: StatusCanceled},
		{name: "no_checkpoint_interrupted_otp", status: "email_otp", want: StatusFailed},
		{name: "no_checkpoint_old_password_stage", status: "password_add_starting", want: StatusFailed},
		{name: "no_checkpoint_queued_login", status: StatusQueued, want: StatusFailed},
		{name: "no_checkpoint_starting_login", status: "starting", want: StatusFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, err := store.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir, err := store.New(filepath.Join(root.Root, tc.name))
			if err != nil {
				t.Fatal(err)
			}
			email := tc.name + "@example.test"
			write := func(name string, v any) {
				t.Helper()
				if err := dir.WriteJSON(context.Background(), name, v); err != nil {
					t.Fatal(err)
				}
			}
			write("job-meta.json", jobMetadataFixture(map[string]any{"id": tc.name, "email": email, "status": tc.status, "operation": tc.operation, "last_operation_type": tc.operation, "prompt": "old prompt", "last_error": "old safe error"}))
			if tc.output {
				// An export is evidence of a result, not proof of current usability.
				write("sub2api-import-oauth.json", map[string]any{"type": "sub2api-data", "version": 1, "accounts": []any{map[string]any{"name": "oauth---" + email, "credentials": map[string]any{"email": email}}}})
			}
			if tc.checkpoint {
				write("login-checkpoint.json", map[string]any{"version": 1, "email": email, "stage": "email_verified", "oauth": map[string]any{"phone": "+12025550171"}})
			}
			vault := credentials.NewMemoryStore()
			if tc.result == "password" {
				const candidate = "Synthetic-Password9!"
				if err := vault.Save(email, credentials.Credentials{PendingPassword: candidate}); err != nil {
					t.Fatal(err)
				}
				writePasswordResultFixture(t, dir.Path("password-add-result.json"), email, candidate)
			}
			if tc.result == "totp" {
				var candidate credentials.Credentials
				writeSetupResultFixture(t, dir.Path("totp-setup-result.json"), email, "JBSWY3DPEHPK3PXP", &candidate)
				if err := vault.Save(email, candidate); err != nil {
					t.Fatal(err)
				}
			}
			m := NewManager(context.Background(), 1, root, nil)
			m.SetCredentialStore(vault)
			if err := m.Restore(context.Background()); err != nil {
				t.Fatal(err)
			}
			j, ok := m.Get(tc.name)
			if !ok {
				t.Fatal("CLI record missing")
			}
			if j.Status != tc.want || j.ResultSaved != tc.output {
				t.Fatalf("got present=%v status=%s downloadable=%v, want %s/%v", ok, j.Status, j.ResultSaved, tc.want, tc.output)
			}
			if len(m.pending) != 0 {
				t.Fatal("restoration would replay consumed or interrupted work")
			}
			if tc.result != "" {
				c, err := vault.Load(email)
				if err != nil {
					t.Fatal(err)
				}
				if tc.result == "password" && (c.Password != "Synthetic-Password9!" || !j.HasPassword) {
					t.Fatal("password result lost")
				}
				if tc.result == "totp" && (c.TOTPSecret != "JBSWY3DPEHPK3PXP" || !j.HasTOTPKey) {
					t.Fatal("TOTP result lost")
				}
			}
		})
	}
}

func TestRestorePreservesOperationTimestampAndArtifactTimes(t *testing.T) {
	root, _ := store.New(t.TempDir())
	dir, _ := store.New(filepath.Join(root.Root, "historical"))
	completed := time.Date(2026, 8, 12, 8, 0, 0, 0, time.UTC)
	operation := completed.Add(time.Hour)
	updated := operation.Add(time.Minute)
	if err := dir.WriteJSON(context.Background(), "job-meta.json", jobMetadataFixture(map[string]any{"id": "historical", "email": "historical@example.test", "status": StatusFailed, "updated_at": updated, "last_operation_at": operation, "operation": "relogin", "last_operation_type": "relogin"})); err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteJSON(context.Background(), "sub2api-import-oauth.json", map[string]any{"type": "sub2api-data", "version": 1, "accounts": []any{map[string]any{"credentials": map[string]any{"email": "historical@example.test"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir.Path("sub2api-import-oauth.json"), completed, completed); err != nil {
		t.Fatal(err)
	}
	m := NewManager(context.Background(), 1, root, nil)
	if err := m.Restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	j, _ := m.Get("historical")
	metadata := jobMetadata(j)
	data, _ := json.Marshal(metadata)
	var decoded map[string]any
	_ = json.Unmarshal(data, &decoded)
	if decoded["last_operation_at"] != operation.Format(time.RFC3339) {
		t.Fatal("restoration discarded independent operation timestamp")
	}
	if !j.CreatedAt.Equal(completed) || j.FinishedAt == nil || !j.FinishedAt.Equal(completed) || !j.UpdatedAt.Equal(updated) {
		t.Fatal("restoration replaced historical artifact times with server restart time")
	}
}
