package jobs

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatestate"
	"tosub2-go-port/internal/protocol"
)

func setupBindingRecoveryRecord(t *testing.T) map[string]any {
	t.Helper()
	return setupResultFixture(t, "private-result@example.test", "JBSWY3DPEHPK3PXP")
}

func writeSetupResultFixture(t *testing.T, path, email, secret string, candidate *credentials.Credentials) {
	t.Helper()
	registerCompletionFixture(t, filepath.Dir(filepath.Dir(path)))
	record := setupResultFixture(t, email, secret)
	candidate.PendingTOTPSecret = secret
	candidate.PendingTOTPURI = resultString(record, "otpauth_uri")
	candidate.PendingTOTPFactorID = resultString(record, "new_totp_factor_id")
	if err := writeResetJournalFixture(t.Context(), path, email, record); err != nil {
		t.Fatal(err)
	}
}

func setupResultFixture(t *testing.T, email, secret string) map[string]any {
	t.Helper()
	uri, err := protocol.BuildTOTPURI(email, secret)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"version": 1, "email": email, "secret": secret, "otpauth_uri": uri,
		"setup_evidence_schema": 1, "activation_mode": "automatic", "seed_verified": true,
		"operation_id": "setup-operation", "session_id": "setup-session", "activation_succeeded": true,
		"already_enabled": false, "account_id": "setup-account", "activated_at": "2026-11-01T01:02:03Z",
		"enrollment_dispatch": "may_have_been_sent", "activation_dispatch": "may_have_been_sent", "activation_confirmation_source": "business_receipt",
		"new_totp_factor_id": "new-factor", "enrollment_factor": map[string]any{"id": "new-factor", "factor_type": "totp", "is_recovery": false},
	}
}

func TestSetupRecoveryPromotesMatchingPendingFactorBinding(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(map[bool]string{false: "startup", true: "discovery"}[live], func(t *testing.T) {
			m, vault, id, path := privateRecoveryReadbackFixture(t, "setup-2fa", StatusFailed, false)
			record := setupBindingRecoveryRecord(t)
			before, _ := vault.memoryVault.Load("private-result@example.test")
			before.TOTPSecret, before.TOTPFactorID = "SYNTHETICOLDSEED", "old-factor"
			before.PendingTOTPSecret, before.PendingTOTPURI, before.PendingTOTPFactorID = resultString(record, "secret"), resultString(record, "otpauth_uri"), "new-factor"
			if err := vault.memoryVault.Save("private-result@example.test", before); err != nil {
				t.Fatal(err)
			}
			if err := privatestate.WriteJSON(t.Context(), path, "totp-reset", "private-result@example.test", "setup-operation", record); err != nil {
				t.Fatal(err)
			}
			restorePrivateRecoveryFixture(t, m, live)
			after, err := vault.memoryVault.Load("private-result@example.test")
			want := before
			want.TOTPSecret, want.TOTPFactorID = before.PendingTOTPSecret, "new-factor"
			want.PendingTOTPSecret, want.PendingTOTPURI, want.PendingTOTPFactorID = "", "", ""
			job, ok := m.Get(id)
			if err != nil || !reflect.DeepEqual(after, want) || !ok || job.OperationStatus != "succeeded" || !job.HasTOTPKey {
				t.Fatal("interrupted setup lost its matching factor binding or unrelated credentials", err)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("committed setup recovery retained already promoted artifact", err)
			}
		})
	}
}

func TestSetupRecoveryRetainsConflictingCredentialAndEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*credentials.Credentials, map[string]any)
	}{
		{"newer-active-without-pending", func(c *credentials.Credentials, _ map[string]any) {
			c.PendingTOTPSecret, c.PendingTOTPURI, c.PendingTOTPFactorID = "", "", ""
		}},
		{"different-pending-seed", func(c *credentials.Credentials, _ map[string]any) { c.PendingTOTPSecret = "OTHERPENDINGSEED" }},
		{"different-pending-uri", func(c *credentials.Credentials, _ map[string]any) { c.PendingTOTPURI = "other-uri" }},
		{"different-pending-factor", func(c *credentials.Credentials, _ map[string]any) { c.PendingTOTPFactorID = "other-factor" }},
		{"missing-pending-factor", func(c *credentials.Credentials, _ map[string]any) { c.PendingTOTPFactorID = "" }},
		{"missing-journal-factor", func(_ *credentials.Credentials, record map[string]any) {
			delete(record, "new_totp_factor_id")
			delete(record, "enrollment_factor")
		}},
		{"unversioned", func(_ *credentials.Credentials, record map[string]any) { delete(record, "version") }},
		{"missing-uri-without-factor", func(c *credentials.Credentials, record map[string]any) {
			delete(record, "new_totp_factor_id")
			delete(record, "enrollment_factor")
			delete(record, "otpauth_uri")
			c.PendingTOTPFactorID = ""
		}},
		{"same-seed-different-active-factor", func(c *credentials.Credentials, record map[string]any) { c.TOTPSecret = resultString(record, "secret") }},
		{"orphan-pending-factor", func(c *credentials.Credentials, _ map[string]any) { c.PendingTOTPSecret, c.PendingTOTPURI = "", "" }},
		{"missing-session", func(_ *credentials.Credentials, record map[string]any) { delete(record, "session_id") }},
		{"missing-operation", func(_ *credentials.Credentials, record map[string]any) { delete(record, "operation_id") }},
		{"partial-factor-material", func(_ *credentials.Credentials, record map[string]any) { delete(record, "enrollment_factor") }},
		{"legacy-stale-artifact", func(c *credentials.Credentials, record map[string]any) {
			c.PendingTOTPSecret, c.PendingTOTPURI, c.PendingTOTPFactorID = "", "", ""
			delete(record, "new_totp_factor_id")
			delete(record, "enrollment_factor")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, vault, id, path := privateRecoveryReadbackFixture(t, "setup-2fa", StatusFailed, false)
			record := setupBindingRecoveryRecord(t)
			before, _ := vault.memoryVault.Load("private-result@example.test")
			before.TOTPSecret, before.TOTPFactorID = "NEWERACTIVESEED", "active-factor"
			before.PendingTOTPSecret, before.PendingTOTPURI, before.PendingTOTPFactorID = resultString(record, "secret"), resultString(record, "otpauth_uri"), "new-factor"
			tc.change(&before, record)
			if err := vault.memoryVault.Save("private-result@example.test", before); err != nil {
				t.Fatal(err)
			}
			if err := privatestate.WriteJSON(t.Context(), path, "totp-reset", "private-result@example.test", "setup-operation", record); err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			restorePrivateRecoveryFixture(t, m, false)
			after, err := vault.memoryVault.Load("private-result@example.test")
			job, ok := m.Get(id)
			retained, readErr := os.ReadFile(path)
			if err != nil || !reflect.DeepEqual(before, after) || vault.saves != 0 || !ok || job.OperationStatus != "failed" || job.totpSetupCleanup || readErr != nil || !bytes.Equal(original, retained) {
				t.Fatal("conflicting setup overwrote credentials, reported success, or lost evidence", err, readErr)
			}
			if tc.name == "missing-operation" {
				// The envelope and payload disagree before the setup reader runs.
				if !job.TOTPRecoveryPending || !job.TOTPCredentialInvalidated {
					t.Fatal("unbound setup journal escaped quarantine")
				}
			} else if job.TOTPSetupError == "" {
				t.Fatal("conflicting setup was not reported")
			}
		})
	}
}

func TestSetupRecoveryRequiresVerifiedBinding(t *testing.T) {
	for _, tc := range []struct {
		name       string
		legacy     bool
		activeSame bool
		pending    bool
		activeID   string
		pendingID  string
		wantID     string
		conflict   bool
	}{
		{name: "committed-binding", activeSame: true, activeID: "new-factor", wantID: "new-factor"},
		{name: "missing-committed-binding", activeSame: true, conflict: true},
		{name: "missing-local-credential", conflict: true},
		{name: "pending-binding", pending: true, activeID: "old-factor", pendingID: "new-factor", wantID: "new-factor"},
		{name: "unverified-committed-binding", legacy: true, activeSame: true, activeID: "saved-factor", conflict: true},
		{name: "unverified-new-seed", legacy: true, pending: true, activeID: "old-factor", pendingID: "new-factor", conflict: true},
		{name: "unverified-empty-vault", legacy: true, conflict: true},
		{name: "same-seed-conflicting-bindings", activeSame: true, pending: true, activeID: "saved-factor", pendingID: "other-factor", conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := setupBindingRecoveryRecord(t)
			if tc.legacy {
				delete(record, "setup_evidence_schema")
				delete(record, "activation_mode")
				delete(record, "seed_verified")
				delete(record, "new_totp_factor_id")
				delete(record, "enrollment_factor")
				delete(record, "otpauth_uri")
			}
			before := credentials.Credentials{TOTPFactorID: tc.activeID}
			if tc.activeSame {
				before.TOTPSecret = resultString(record, "secret")
			} else if tc.activeID != "" {
				before.TOTPSecret = "DIFFERENTOLDSEED"
			}
			if tc.pending {
				before.PendingTOTPSecret, before.PendingTOTPURI, before.PendingTOTPFactorID = resultString(record, "secret"), resultString(record, "otpauth_uri"), tc.pendingID
			}
			after, err := recoverSetupTOTPCredentials(before, record)
			if tc.conflict {
				if err == nil || !reflect.DeepEqual(before, after) {
					t.Fatal("conflicting binding was overwritten")
				}
				return
			}
			if err != nil || after.TOTPSecret != resultString(record, "secret") || after.TOTPFactorID != tc.wantID || after.PendingTOTPSecret != "" || after.PendingTOTPURI != "" || after.PendingTOTPFactorID != "" {
				t.Fatal("verified setup lost material or transferred an unrelated factor ID", err)
			}
		})
	}
}

func TestSetupRecoveryRequiresCompleteActivation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		key   string
		value any
	}{
		{"old-version", "version", 0},
		{"unknown-version", "version", 2},
		{"already-enabled", "already_enabled", true},
		{"no-account", "account_id", nil},
		{"missing-operation", "operation_id", nil},
		{"blank-session", "session_id", " "},
		{"missing-uri", "otpauth_uri", nil},
		{"incorrect-uri", "otpauth_uri", "other-uri"},
		{"no-enrollment", "enrollment_dispatch", nil},
		{"not-sent", "activation_dispatch", "not_sent"},
		{"invalid-time", "activated_at", "unknown"},
		{"missing-confirmation", "activation_confirmation_source", nil},
		{"missing-read", "activation_confirmation_source", "state_read"},
		{"contradictory-read", "activation_confirmed_by_read", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := setupBindingRecoveryRecord(t)
			delete(record, "new_totp_factor_id")
			delete(record, "enrollment_factor")
			if tc.value == nil {
				delete(record, tc.key)
			} else {
				record[tc.key] = tc.value
			}
			before := credentials.Credentials{PendingTOTPSecret: resultString(record, "secret"), PendingTOTPURI: resultString(record, "otpauth_uri")}
			after, err := recoverSetupTOTPCredentials(before, record)
			if err == nil || !reflect.DeepEqual(before, after) {
				t.Fatal("incomplete activation promoted or changed local enrollment")
			}
		})
	}
}

func TestSetupRecoveryDistinguishesReceiptFromReadConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		withFactor, read, confirmed, wantOK bool
	}{
		{"receipt-without-factor", false, false, false, true},
		{"read-without-factor", false, true, true, false},
		{"read-without-confirmation", true, true, false, false},
		{"confirmed-read", true, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := setupBindingRecoveryRecord(t)
			if !tc.withFactor {
				delete(record, "new_totp_factor_id")
				delete(record, "enrollment_factor")
			}
			if tc.read {
				record["activation_confirmation_source"] = "state_read"
			}
			if tc.confirmed {
				record["activation_confirmed_by_read"] = true
			}
			before := credentials.Credentials{PendingTOTPSecret: resultString(record, "secret"), PendingTOTPURI: resultString(record, "otpauth_uri"), PendingTOTPFactorID: resultString(record, "new_totp_factor_id")}
			after, err := recoverSetupTOTPCredentials(before, record)
			if !tc.wantOK {
				if err == nil || !reflect.DeepEqual(before, after) {
					t.Fatal("invalid state read changed credentials")
				}
				return
			}
			want := credentials.Credentials{TOTPSecret: before.PendingTOTPSecret, TOTPFactorID: before.PendingTOTPFactorID}
			if err != nil || !reflect.DeepEqual(after, want) {
				t.Fatal("valid setup was not promoted with the original factor binding", err)
			}
			if same, err := recoverSetupTOTPCredentials(after, record); err != nil || !reflect.DeepEqual(same, want) {
				t.Fatal("local confirmation was not idempotent", err)
			}
			if !tc.withFactor {
				after.TOTPFactorID = "subsequently-verified"
				if same, err := recoverSetupTOTPCredentials(after, record); err != nil || !reflect.DeepEqual(same, after) {
					t.Fatal("unbound record changed a subsequently verified binding", err)
				}
			}
		})
	}
}

func TestSetupRecoveryRejectsManualOrUnverifiedSeedWithoutChangingCredentials(t *testing.T) {
	for _, field := range []struct {
		name  string
		value any
	}{
		{"setup_evidence_schema", nil},
		{"setup_evidence_schema", 2},
		{"activation_mode", nil},
		{"activation_mode", "manual"},
		{"seed_verified", nil},
		{"seed_verified", false},
		{"recovery_schema", 1},
	} {
		record := setupBindingRecoveryRecord(t)
		if field.value == nil {
			delete(record, field.name)
		} else {
			record[field.name] = field.value
		}
		before := credentials.Credentials{TOTPSecret: "previous-valid-seed", PendingTOTPSecret: resultString(record, "secret"), PendingTOTPURI: resultString(record, "otpauth_uri"), PendingTOTPFactorID: "new-factor"}
		after, err := recoverSetupTOTPCredentials(before, record)
		if !errors.Is(err, ErrTOTPSetupVerificationPending) || !reflect.DeepEqual(before, after) {
			t.Fatalf("invalid %s=%v promoted an unverified seed or discarded recovery evidence: %v", field.name, field.value, err)
		}
	}
}
