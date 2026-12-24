package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"tosub2-go-port/internal/credentials"
)

func TestProductionSettingsPersistReadableJSONWithoutMasterKey(t *testing.T) {
	t.Setenv("TOSUB2_CREDENTIAL_KEY_FILE", "")
	t.Setenv("TOSUB2_MAC_CREDENTIAL_ROOT", "")
	t.Setenv("TOSUB2_MAC_KEYCHAIN_SERVICE", "")
	root, credentialRoot, ctx := t.TempDir(), t.TempDir(), context.Background()
	store, err := credentials.NewSecureFileStore(credentialRoot)
	if err != nil {
		t.Fatal(err)
	}
	r := New(root, store)
	if !r.Available() {
		t.Fatal("new configuration storage required an encryption key")
	}
	config := json.RawMessage(`{"apiKey":"PLAINTEXT-CONFIG-CANARY","empty":[],"enabled":false,"zero":0}`)
	for _, scope := range []Scope{SMS, Mail, Sub2API, Proxy} {
		t.Run(string(scope), func(t *testing.T) {
			saved, err := r.Save(ctx, scope, 0, config)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(r.path(scope))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(raw, []byte("PLAINTEXT-CONFIG-CANARY")) {
				t.Fatal("production configuration was not saved as readable JSON")
			}
			newStore, err := credentials.NewSecureFileStore(credentialRoot)
			if err != nil {
				t.Fatal(err)
			}
			restarted := New(root, newStore)
			loaded, err := restarted.Load(ctx, scope)
			if err != nil || !equal(saved, loaded) {
				t.Fatalf("configuration did not survive restart: %v", err)
			}
			if _, err := restarted.Save(ctx, scope, 0, json.RawMessage(`{}`)); !errors.Is(err, ErrConflict) {
				t.Fatalf("stale revision replaced readable configuration: %v", err)
			}
			loaded, err = restarted.Load(ctx, scope)
			if err != nil || !equal(saved, loaded) {
				t.Fatal("failed stale save changed the current configuration", err)
			}
		})
	}
}
