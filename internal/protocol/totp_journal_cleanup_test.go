package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatestate"
	"tosub2-go-port/internal/transport"
)

type operationJournalProtector struct {
	credentials.StateProtector
	beforeWrite func(map[string]any) error
}

func (p *operationJournalProtector) SealContext(ctx context.Context, identity string, raw, aad []byte) ([]byte, error) {
	var out map[string]any
	if json.Unmarshal(raw, &out) == nil && out["reset_totp_requested"] == true && p.beforeWrite != nil {
		if err := p.beforeWrite(out); err != nil {
			return nil, err
		}
	}
	return p.StateProtector.SealContext(ctx, identity, raw, aad)
}
func journalWriteHook(t *testing.T, x *resetFixture, hook func(map[string]any) error) {
	t.Helper()
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	if err := privatestate.Register(filepath.Dir(x.path), &operationJournalProtector{StateProtector: protector, beforeWrite: hook}); err != nil {
		t.Fatal(err)
	}
}

func TestResetJournalContainsOnlyOperationEvidence(t *testing.T) {
	x := newResetFixture(t, false)
	x.flow.Client.Jar.Set(transport.Cookie{Name: "journal-cookie-canary", Value: "MUST-NOT-BE-IN-OPERATION-JOURNAL", Domain: "chat.example", Path: "/"})
	out, err := x.flow.ResetTOTP(t.Context(), x.path)
	if err != nil {
		t.Fatal(err)
	}
	if out["operation_scope"] != "current_session" {
		t.Fatal("missing operation scope")
	}
	stored, err := ReadTOTPResetCompletion(x.path, x.flow.Options.Email)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"recovery_schema", "recovery_checkpoint", "preparation_checkpoint", "previous_session_ref", "session_ref", "cookie_state", "cookies", "initial_login_progress"} {
		if _, exists := stored[key]; exists {
			t.Fatalf("obsolete session field %s persisted", key)
		}
	}
	raw, _ := json.Marshal(stored)
	if strings.Contains(string(raw), "MUST-NOT-BE-IN-OPERATION-JOURNAL") {
		t.Fatal("cookie copied into operation evidence")
	}
	if !reflect.DeepEqual(x.calls, []string{"page", "session", "info1", "disable", "enroll", "activate"}) {
		t.Fatalf("unexpected calls %v", x.calls)
	}
}

func TestResetUnknownOperationCannotBeRestartedOrCompletedLocally(t *testing.T) {
	x := newResetFixture(t, false)
	x.override = func(step string, _ transport.Request) (*transport.Response, error, bool) {
		if step == "disable" {
			return nil, errors.New("synthetic lost response"), true
		}
		return nil, nil, false
	}
	if _, err := x.flow.ResetTOTP(t.Context(), x.path); err == nil {
		t.Fatal("unknown removal accepted")
	}
	before := len(x.calls)
	if _, err := ReadTOTPResetCompletion(x.path, x.flow.Options.Email); err == nil {
		t.Fatal("unknown operation authorized local completion")
	}
	if _, err := x.flow.ResetTOTP(t.Context(), x.path); err == nil || len(x.calls) != before {
		t.Fatal("unknown operation restarted")
	}
	if countResetSteps(x.calls, "disable") != 1 || countResetSteps(x.calls, "enroll") != 0 || countResetSteps(x.calls, "activate") != 0 {
		t.Fatal("unknown operation replayed mutation")
	}
}

func TestLegacyIncompleteJournalCannotAuthorizeFreshReset(t *testing.T) {
	x := newResetFixture(t, false)
	legacy := map[string]any{"version": 1, "recovery_schema": 1, "reset_totp_requested": true, "email": x.flow.Options.Email, "operation_id": "legacy-operation", "reset_totp_phase": "initial", "activation_succeeded": false, "activation_verified": false, "old_factor_invalidated": false, "credential_persisted": false}
	if err := WritePrivateJSON(x.path, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := x.flow.ResetTOTP(t.Context(), x.path); err == nil || len(x.calls) != 0 {
		t.Fatal("legacy state authenticated or mutated")
	}
}

func TestLegacyResetSessionGuardRejectsWithoutWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-checkpoint.json")
	for _, stage := range []string{"totp_reset_recovery", "email_verified"} {
		if err := WriteCheckpoint(path, map[string]any{"stage": stage, "operation_id": "legacy-reset"}); !errors.Is(err, ErrLoginPersistenceRemoved) {
			t.Fatal("legacy session published", err)
		}
	}

	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("legacy rejection wrote a checkpoint", err)
	}
}

func TestResetJournalRejectsOldSessionFieldsWithoutRewriting(t *testing.T) {
	for _, key := range []string{
		"previous_session_ref", "session_ref", "preparation_checkpoint", "recovery_checkpoint",
		"reauthentication_previous_checkpoint", "cookies", "cookie_ref", "cookie_state", "initial_login_progress",
		"legacy_session_read_only", "recovery_schema", "recovery_revision", "recovery_resumed", "retired_material_digests",
		"disable_reauthentication", "enrollment_reauthentication", "reauthentication_session_rejection",
		"reauthentication_renewals", "disable_attempt_history", "enroll_attempt_history",
	} {
		t.Run(key, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "totp-setup-result.json")
			result := activationEvidenceFixture("state_read")
			result["version"], result["operation_scope"], result["reset_totp_requested"] = 1, "current_session", true
			email := str(result["email"])
			if err := WritePrivateJSON(path, result); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadTOTPResetCompletion(path, email); err != nil {
				t.Fatal("valid control rejected", err)
			}
			// One obsolete field is enough to disqualify otherwise valid proof.
			result[key] = "synthetic-session-canary"
			if err := WritePrivateJSON(path, result); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if record, err := ReadTOTPResetCompletion(path, email); !errors.Is(err, errUnsupportedTOTPJournal) || record != nil {
				t.Error("obsolete session field authorized completion")
			}
			if data, err := ReadTOTPResetJournalJSON(path); !errors.Is(err, errUnsupportedTOTPJournal) || data != nil || strings.Contains(err.Error(), "synthetic-session-canary") {
				t.Error("JSON reader exposed an obsolete record")
			}
			if err := MarkTOTPResetCredentialPersisted(path, email, str(result["operation_id"])); !errors.Is(err, errUnsupportedTOTPJournal) {
				t.Error("obsolete journal admitted a local commit")
			}
			if err := writeTOTPJournal(path, result); !errors.Is(err, errUnsupportedTOTPJournal) {
				t.Error("writer accepted obsolete session material")
			}
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
				t.Error("rejection changed the original bytes")
			}
		})
	}
}

func TestResetCompletionRequiresCurrentScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "totp-setup-result.json")
	result := activationEvidenceFixture("business_receipt")
	result["version"], result["reset_totp_requested"] = 1, true
	if err := WritePrivateJSON(path, result); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTOTPResetCompletion(path, str(result["email"])); err == nil {
		t.Fatal("accepted activation without a current operation scope")
	}
}

func TestSetupAlreadyEnabledResultRejectsOldSessionFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "totp-setup-result.json")
	const email = "setup@example.test"
	result := map[string]any{"version": 1, "email": email, "operation_id": "setup-observation", "already_enabled": true}
	if err := WritePrivateJSON(path, result); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTOTPSetupStart(path, email); err != nil {
		t.Fatal("ordinary already-enabled observation was blocked", err)
	}
	result["session_ref"] = nil
	if err := WritePrivateJSON(path, result); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTOTPSetupStart(path, email); err == nil {
		t.Fatal("a session-bearing observation allowed the journal to be replaced")
	}
}

func TestResetPreMutationJournalDoesNotOverrideLegacyProvenance(t *testing.T) {
	x := newResetFixture(t, false)
	prior := map[string]any{
		"version": 1, "operation_scope": "current_session", "email": x.flow.Options.Email, "operation_id": "fixture-op",
		"reset_totp_requested": true, "reset_totp_phase": "initial", "old_factor_invalidated": false, "credential_persisted": false,
		"mutation_schema": 1, "disable_dispatch": "not_sent", "enroll_dispatch": "not_sent", "activation_dispatch": "not_sent",
		"activation_succeeded": false, "activation_verified": false, "activation_attempted": false, "enroll_attempted": false,
	}
	if err := WritePrivateJSON(x.path, prior); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTOTPResetStart(x.path, x.flow.Options.Email); err != nil {
		t.Fatal("ordinary clean pre-mutation record should allow a fresh explicit reset", err)
	}
	prior["recovery_checkpoint"] = nil // Presence alone matters, not a truthy payload.
	if err := WritePrivateJSON(x.path, prior); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(x.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.flow.ResetTOTP(t.Context(), x.path); err == nil || len(x.calls) != 0 {
		t.Error("session-bearing initial record admitted fresh network work")
	}
	if after, err := os.ReadFile(x.path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("preflight changed the legacy evidence")
	}
}
