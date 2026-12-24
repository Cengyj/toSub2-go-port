package credentials

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

func TestPlaintextCredentialsSurviveRestartWithoutSystemKeys(t *testing.T) {
	root := filepath.Join(t.TempDir(), "credentials")
	store, err := NewSecureFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	const email = "owner@example.invalid"
	if _, err := store.Load(email); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("new account was not empty", err)
	}
	want := Credentials{Password: "synthetic-plain-password", TOTPSecret: "SYNTHETICPLAINSEED", MailHeaders: map[string]string{"Authorization": "synthetic-mail-token"}}
	if err := store.Save(email, want); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(store.path(email))
	if err != nil || !bytes.Contains(raw, []byte(want.Password)) || !bytes.Contains(raw, []byte(want.TOTPSecret)) || !bytes.Contains(raw, []byte(want.MailHeaders["Authorization"])) {
		t.Fatal("credentials are not readable JSON", err)
	}
	file, err := os.Open(store.path(email))
	if err != nil {
		t.Fatal(err)
	}
	verifyErr := privatefile.Verify(file)
	file.Close()
	if verifyErr != nil {
		t.Fatal(verifyErr)
	}
	restarted, err := NewSecureFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := restarted.Load(" Owner@Example.Invalid ")
	if err != nil || !EqualReadback(got, want) {
		t.Fatal("credentials did not survive restart", err)
	}
	if err := restarted.Delete(email); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Load(email); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("deleted account remains readable", err)
	}
}

func TestPlaintextStateBindingAndRestart(t *testing.T) {
	store, err := NewSecureFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte(`{"token":"synthetic-plain-recovery"}`)
	aad := []byte(`{"purpose":"recovery","path":"operation.json"}`)
	encoded, err := store.SealContext(t.Context(), "identity@example.invalid", plain, aad)
	if err != nil || !bytes.Contains(encoded, []byte("synthetic-plain-recovery")) || !bytes.Contains(encoded, []byte("operation.json")) {
		t.Fatal("state payload or binding was obscured", err)
	}
	restarted := &SecureFileStore{Root: store.Root}
	got, err := restarted.OpenContext(t.Context(), "identity@example.invalid", encoded, aad)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatal("new JSON state failed readback", err)
	}
	if _, err := store.OpenContext(t.Context(), "another@example.invalid", encoded, aad); err == nil {
		t.Fatal("state accepted another identity")
	}
	if _, err := store.OpenContext(t.Context(), "identity@example.invalid", encoded, []byte(`{"path":"other.json"}`)); err == nil {
		t.Fatal("state accepted another path")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := store.OpenContext(canceled, "identity@example.invalid", encoded, aad); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled state read succeeded", err)
	}
	if err := store.Save("identity@example.invalid", Credentials{Password: "synthetic-private-password"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("identity@example.invalid"); err != nil {
		t.Fatal(err)
	}
	if got, err := restarted.OpenContext(t.Context(), "identity@example.invalid", encoded, aad); err != nil || !bytes.Equal(got, plain) {
		t.Fatal("deleting credentials prevented independent operation-state recovery", err)
	}
}

func TestPlaintextStorePreservesUnreadableAndMismatchedRecords(t *testing.T) {
	store, err := NewSecureFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const email = "owner@example.invalid"
	bad := []byte(`{"version":1,"type":"unreadable-legacy-record"}`)
	if err := privatefile.Write(t.Context(), store.path(email), bad); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(email, Credentials{Password: "replacement"}); err == nil {
		t.Fatal("unreadable record was overwritten")
	}
	if raw, _ := os.ReadFile(store.path(email)); !bytes.Equal(raw, bad) {
		t.Fatal("unreadable original changed")
	}
	if err := privatefile.Remove(t.Context(), store.path(email)); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(email, Credentials{Password: "synthetic-original"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(store.path(email))
	if err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Write(t.Context(), store.path("another@example.invalid"), raw); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("another@example.invalid"); err == nil {
		t.Fatal("cross-account plaintext record accepted")
	}
}

func TestPlaintextStorePreservesMissingOrInvalidCredentialPayload(t *testing.T) {
	const email = "incomplete@example.invalid"
	for _, payload := range []string{"", `,"credentials":null`, `,"credentials":[]`, `,"credentials":"invalid"`} {
		t.Run(payload, func(t *testing.T) {
			store, err := NewSecureFileStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			before := []byte(`{"version":1,"type":"` + plaintextCredentialType + `","identity":"` + credentialID(email) + `"` + payload + `}`)
			if err := privatefile.Write(t.Context(), store.path(email), before); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Load(email); err == nil {
				t.Fatal("missing or invalid payload was read as an empty credential")
			}
			if err := store.Save(email, Credentials{Password: "synthetic-replacement"}); err == nil {
				t.Fatal("missing or invalid payload was overwritten")
			}
			after, err := os.ReadFile(store.path(email))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("invalid record changed", err)
			}
		})
	}
}

func TestPlaintextStoreRejectsCiphertextFormats(t *testing.T) {
	for _, document := range []string{
		`{"version":1,"type":"file-key-credentials+aes-256-gcm","nonce":"AA==","data":"AA=="}`,
		`{"version":1,"type":"dpapi-current-user+aes-256-gcm","protected_key":"AA==","payload":{}}`,
		`{"version":1,"iv":"AA==","tag":"AA==","data":"AA=="}`,
		`not-current-json-format`,
	} {
		store, err := NewSecureFileStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		const email = "ciphertext@example.invalid"
		before := []byte(document)
		if err := privatefile.Write(t.Context(), store.path(email), before); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Load(email); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatal("ciphertext was accepted or treated as missing", err)
		}
		if err := store.Save(email, Credentials{Password: "synthetic-replacement"}); err == nil {
			t.Fatal("unsupported ciphertext was overwritten")
		}
		after, err := os.ReadFile(store.path(email))
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("unsupported ciphertext changed", err)
		}
		if _, err := store.OpenContext(t.Context(), email, before, nil); err == nil {
			t.Fatal("ciphertext was accepted as plaintext state")
		}
	}
}

func TestPlaintextStoreRejectsOversizedSaveWithoutChangingRecord(t *testing.T) {
	store, err := NewSecureFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const email = "large@example.invalid"
	want := Credentials{Password: "synthetic-original"}
	if err := store.Save(email, want); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store.path(email))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(email, Credentials{MailBody: strings.Repeat("x", maxCredentialBytes)}); err == nil {
		t.Fatal("oversized record was accepted")
	}
	after, err := os.ReadFile(store.path(email))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("oversized save changed the original record", err)
	}
	got, err := store.Load(email)
	if err != nil || !EqualReadback(got, want) {
		t.Fatal("original record was not readable after oversized save", err)
	}
	if err := store.Save("new-large@example.invalid", Credentials{MailBody: strings.Repeat("x", maxCredentialBytes)}); err == nil {
		t.Fatal("oversized new record was accepted")
	}
	if _, err := os.Lstat(store.path("new-large@example.invalid")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("oversized new save created a file", err)
	}
}
