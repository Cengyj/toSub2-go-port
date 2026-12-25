package console

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
)

func legacyCompletedResetFixture(t *testing.T) (*Server, *jobs.Manager, *monitorMemoryVault, string) {
	t.Helper()
	s, _ := newMonitorTestServer(t)
	id, email := "legacy-completed-reset", "legacy-completed-reset@example.test"
	vault := &monitorMemoryVault{values: map[string]credentials.Credentials{
		email: {Password: "Synthetic-reset-password9!", TOTPSecret: resetAPISeed},
	}}
	metadata := map[string]any{
		"version": 2,
		"trash":   []any{},
		"jobs": []any{map[string]any{
			"id": id, "email": email, "operation": "reset-2fa", "status": jobs.StatusSucceeded,
			"operation_status": "succeeded", "stage": "complete", "reset_totp": true,
			"totp_reset_phase": "credential_persisted", "totp_reset_status": "activated",
			"has_totp_key": true, "totp_known_enabled": true,
			"totp_workflow_status": "succeeded", "totp_workflow_step": "upload",
			"logout_all_devices_after_totp": true, "logout_all_devices_status": "succeeded",
			"relogin_after_totp": true, "totp_relogin_status": "succeeded",
			"upload_after_totp": true, "totp_upload_status": "succeeded",
		}},
	}
	b, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.cfg.OutputRoot, "job-meta.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	m := restoreCompletedTOTPFixtureManager(t, s, vault)
	return s, m, vault, id
}

func TestLegacyCompletedTOTPResetCannotStartWithoutCommitEvidence(t *testing.T) {
	for _, batch := range []bool{false, true} {
		t.Run(map[bool]string{false: "single", true: "batch"}[batch], func(t *testing.T) {
			s, m, vault, id := legacyCompletedResetFixture(t)
			before, _ := m.Get(id)
			if s.publicJob(before)["canResetTotp"] != false || before.TOTPResetCommitted || before.TOTPActivationVerified || before.TOTPResetOperationID != "" {
				t.Fatal("completed metadata alone was accepted as a commit")
			}
			key := vault.values[before.Email]
			body := map[string]any{"resetTotp": true, "totpIntentId": "legacy-repeat-intent"}
			path := "/api/jobs/" + id + "/setup-2fa"
			if batch {
				path, body["ids"] = "/api/jobs/setup-2fa-batch", []string{id}
			}
			for attempt := 0; attempt < 2; attempt++ {
				w := currentAccountRequest(s, http.MethodPost, path, body, "test")
				after, _ := m.Get(id)
				if w.Code != http.StatusConflict || m.QueuePosition(id) != 0 || !reflect.DeepEqual(before, after) || !reflect.DeepEqual(key, vault.values[before.Email]) {
					t.Fatalf("request %d admitted or changed a reset without a commit, HTTP %d", attempt, w.Code)
				}
				if batch {
					var result batchSubmissionResult
					if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Skipped != 1 || result.Queued != 0 {
						t.Fatal("batch response did not report an uncommitted reset as skipped")
					}
				}
			}
		})
	}
}

func TestLegacyCompletedTOTPResetDoesNotBypassUnfinishedState(t *testing.T) {
	scenarios := []struct {
		name   string
		change func(*jobs.Job)
	}{
		{"modern-uncommitted", func(j *jobs.Job) { j.TOTPResetOperationID = "current-operation" }},
		{"modern-activation-uncommitted", func(j *jobs.Job) { j.TOTPActivationVerified = true }},
		{"queued", func(j *jobs.Job) { j.Status = jobs.StatusQueued }},
		{"running", func(j *jobs.Job) { j.Status = jobs.StatusRunning }},
		{"unknown", func(j *jobs.Job) { j.TOTPResetStatus = "unknown" }},
		{"workflow-running", func(j *jobs.Job) { j.TOTPWorkflowStatus = "running" }},
		{"missing-key", func(j *jobs.Job) { j.HasTOTPKey = false }},
		{"pending", func(j *jobs.Job) { j.TOTPRecoveryPending = true }},
		{"invalidated", func(j *jobs.Job) { j.TOTPCredentialInvalidated = true }},
		{"logout-unknown", func(j *jobs.Job) { j.LogoutAllDevicesStatus = "unknown" }},
		{"relogin-pending", func(j *jobs.Job) { j.TOTPReloginStatus = "pending" }},
		{"upload-pending", func(j *jobs.Job) { j.TOTPUploadStatus = "pending" }},
		{"save-error", func(j *jobs.Job) { j.TOTPSetupError = "synthetic save failure" }},
	}
	s, m, _, id := legacyCompletedResetFixture(t)
	base, _ := m.Get(id)
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			j := *base
			scenario.change(&j)
			if canRestartCompletedTOTPReset(&j) || s.publicJob(&j)["canResetTotp"] != false {
				t.Fatal("unfinished or contradictory state was accepted as an old completed reset")
			}
		})
	}
	for _, blockedBy := range []string{"private-journal", "vault-pending"} {
		t.Run(blockedBy, func(t *testing.T) {
			s, m, vault, id := legacyCompletedResetFixture(t)
			before, _ := m.Get(id)
			if blockedBy == "private-journal" {
				dir := filepath.Join(s.cfg.OutputRoot, id)
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "totp-setup-result.json"), []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				c := vault.values[before.Email]
				c.TOTPResetPending = true
				vault.values[before.Email] = c
			}
			w := currentAccountRequest(s, http.MethodPost, "/api/jobs/"+id+"/setup-2fa", map[string]any{"resetTotp": true, "totpIntentId": "blocked-legacy-intent"}, "test")
			after, _ := m.Get(id)
			if w.Code != http.StatusConflict || m.QueuePosition(id) != 0 || !reflect.DeepEqual(before, after) {
				t.Fatal("legacy admission bypassed private evidence or changed a blocked account")
			}
		})
	}
}
