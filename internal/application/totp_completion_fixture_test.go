package application

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatestate"
	"tosub2-go-port/internal/protocol"
)

func registerCompletionFixture(t *testing.T, root string) {
	t.Helper()
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	if err := privatestate.Register(root, protector); err != nil {
		t.Fatal(err)
	}
}

// The manager fixtures must provide the same durable protocol evidence as the
// runner. Metadata flags alone are deliberately insufficient for cleanup.
func writeCommittedResetFixture(t *testing.T, root string, m *jobs.Manager, vault credentials.Store, id, operation string) {
	t.Helper()
	j, _ := m.Get(id)
	c, err := vault.Load(j.Email)
	if err != nil {
		t.Fatal(err)
	}
	out := confirmedResetFixture(j.Email, operation, c.TOTPSecret)
	out["logout_all_devices_requested"], out["logout_all_devices_status"] = j.LogoutAllDevicesAfterTOTP, j.LogoutAllDevicesStatus
	path := filepath.Join(root, id, "totp-setup-result.json")
	if err := privatestate.WriteJSON(t.Context(), path, "totp-reset", j.Email, operation, out); err != nil {
		t.Fatal(err)
	}
	if _, err := protocol.ReadTOTPResetCompletion(path, j.Email); err != nil {
		t.Fatal(err)
	}
}

func confirmedResetFixture(email, operation, secret string) map[string]any {
	material, _ := json.Marshal([]string{secret, "fixture-session", "fixture-new"})
	digest := sha256.Sum256(material)
	return map[string]any{
		"version": 1, "operation_scope": "current_session", "email": email, "operation_id": operation, "account_id": "fixture-account",
		"reset_totp_requested": true, "old_factor_invalidated": true, "old_totp_factor_id": "old-factor", "reset_totp_attempted_at": "2026-11-07T00:00:00Z",
		"enroll_attempted": true, "activation_attempted": true, "enrollment_validated": true, "secret": secret, "session_id": "fixture-session", "new_totp_factor_id": "fixture-new",
		"enrollment_factor":    map[string]any{"id": "fixture-new", "factor_type": "totp", "is_recovery": false},
		"activation_succeeded": true, "activation_verified": true, "activation_confirmed_by_read": true, "credential_persisted": true, "reset_totp_phase": "credential_persisted",
		"activation_evidence_schema": 3, "activation_state_checked_at": "2026-11-07T00:00:00Z", "activation_confirmation_source": "state_read", "activation_attempt_id": "fixture-attempt",
		"activation_evidence": map[string]any{
			"operation_id": operation, "account_id": "fixture-account", "email": email,
			"factor_id": "fixture-new", "enrollment_digest": hex.EncodeToString(digest[:]),
			"confirmed_at": "2026-11-07T00:00:00Z", "confirmation_source": "state_read", "state_checked_at": "2026-11-07T00:00:00Z", "attempt_id": "fixture-attempt",
		},
	}
}
