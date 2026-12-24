package privatestate

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
)

func plaintextStore(t *testing.T, root string) *credentials.SecureFileStore {
	t.Helper()
	t.Setenv("TOSUB2_CREDENTIAL_KEY_FILE", "")
	t.Setenv("TOSUB2_MAC_CREDENTIAL_ROOT", "")
	t.Setenv("TOSUB2_MAC_KEYCHAIN_SERVICE", "")
	store, err := credentials.NewSecureFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestPlaintextStateRoundTripRestartAndBinding(t *testing.T) {
	ctx, root, credentialRoot := context.Background(), t.TempDir(), t.TempDir()
	r := NewRegistry()
	if err := r.Register(root, plaintextStore(t, credentialRoot)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "operations", "state.json")
	value := map[string]string{"secret": "PLAINTEXT-STATE-CANARY", "operation_id": "op-1"}
	if err := r.WriteJSON(ctx, path, "test-state", "fixture@example.test", "op-1", value); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields["payload"]) == 0 || len(fields["ciphertext"]) != 0 || !bytes.Contains(raw, []byte(value["secret"])) {
		t.Fatal("production state did not save readable JSON")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Verify(file); err != nil {
		file.Close()
		t.Fatal(err)
	}
	file.Close()

	restarted := NewRegistry()
	if err := restarted.Register(root, plaintextStore(t, credentialRoot)); err != nil {
		t.Fatal(err)
	}
	plain, binding, err := restarted.ReadJSONWithBinding(ctx, path, "test-state", 4096)
	if err != nil || binding.Identity != Identity("fixture@example.test") || binding.Operation != "op-1" || !bytes.Contains(plain, []byte(value["secret"])) {
		t.Fatalf("readable state did not survive restart: %+v %v", binding, err)
	}
	if _, err := restarted.ReadJSON(ctx, path, "different-purpose", 4096); err == nil {
		t.Fatal("readable state accepted a different purpose")
	}
	otherPath := filepath.Join(root, "operations", "other.json")
	if err := privatefile.Write(ctx, otherPath, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.ReadJSON(ctx, otherPath, "test-state", 4096); err == nil {
		t.Fatal("readable state accepted a different path")
	}
	if err := restarted.WriteJSON(ctx, path, "test-state", "other@example.test", "op-2", value); err == nil {
		t.Fatal("readable state was assigned to a different identity")
	}
	if _, err := restarted.ReadJSON(ctx, path, "test-state", 8); err == nil {
		t.Fatal("readable state bypassed the decoded size limit")
	}

	for _, change := range []string{"missing-marker", "dual-payload", "operation"} {
		t.Run(change, func(t *testing.T) {
			var modified map[string]json.RawMessage
			if err := json.Unmarshal(raw, &modified); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "missing-marker":
				delete(modified, "private_state")
			case "dual-payload":
				modified["ciphertext"] = json.RawMessage(`"AA=="`)
			case "operation":
				modified["operation"] = json.RawMessage(`"different-operation"`)
			}
			damaged, err := json.Marshal(modified)
			if err != nil {
				t.Fatal(err)
			}
			if err := privatefile.Write(ctx, path, damaged); err != nil {
				t.Fatal(err)
			}
			if _, err := restarted.ReadJSON(ctx, path, "test-state", 4096); err == nil {
				t.Fatal("invalid readable envelope was accepted")
			}
			if err := restarted.WriteJSON(ctx, path, "test-state", "fixture@example.test", "op-1", value); err == nil {
				t.Fatal("unreadable existing state was overwritten")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(after, damaged) {
				t.Fatal("failed save modified existing state")
			}
		})
	}
}

func TestEncryptedStateIsUnsupportedAndPreserved(t *testing.T) {
	r, root, _ := testRegistry(t)
	ctx, path := context.Background(), filepath.Join(root, "state.json")
	value := map[string]string{"secret": "OLD-ENCRYPTED-STATE-CANARY"}
	if err := r.WriteJSON(ctx, path, "test-state", "fixture", "op-1", value); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	// Recreate the removed outer format using a synthetic memory ciphertext.
	// Even the same still-available test protector must not open this format.
	fields["ciphertext"], err = json.Marshal([]byte(fields["payload"]))
	if err != nil {
		t.Fatal(err)
	}
	delete(fields, "payload")
	for _, registered := range []bool{false, true} {
		t.Run(map[bool]string{false: "original-protector", true: "production-store"}[registered], func(t *testing.T) {
			if registered {
				if err := r.Register(root, plaintextStore(t, t.TempDir())); err != nil {
					t.Fatal(err)
				}
			}
			old, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if err := privatefile.Write(ctx, path, old); err != nil {
				t.Fatal(err)
			}
			if _, _, err := r.ReadJSONWithBinding(ctx, path, "test-state", 4096); err == nil {
				t.Fatal("old ciphertext format was accepted")
			}
			if err := r.WriteJSON(ctx, path, "test-state", "fixture", "op-2", value); err == nil {
				t.Fatal("unsupported encrypted state was overwritten")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(old, after) {
				t.Fatal("unsupported encrypted state was modified")
			}
		})
	}
}
