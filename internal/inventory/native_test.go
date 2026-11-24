package inventory

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatestate"
	"tosub2-go-port/internal/protocol"
)

// This opt-in test uses the running OS's actual key service and a fresh
// subprocess. macOS creates and removes a single synthetic generic-password
// key in a random isolated service namespace.
func TestInventoryNativeStoreRestart(t *testing.T) {
	if os.Getenv("TOSUB2_INVENTORY_NATIVE") != "1" {
		t.Skip("opt-in native protected inventory exercise")
	}
	root := t.TempDir()
	vaultRoot := filepath.Join(root, "credentials")
	email := account(11)["credentials"].(map[string]any)["email"].(string)
	id := IdentityID(protocol.DefaultCodexClientID, "user-11", "shared-workspace", email)
	switch runtime.GOOS {
	case "darwin":
		var nonce [12]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			t.Fatal(err)
		}
		svc := "com.local.chatgpt-onboarding.credentials.local.inventory-" + hex.EncodeToString(nonce[:])
		t.Setenv("TOSUB2_MAC_KEYCHAIN_SERVICE", svc)
		t.Setenv("TOSUB2_MAC_CREDENTIAL_ROOT", vaultRoot)
		t.Cleanup(func() {
			account := fmt.Sprintf("%x", sha256.Sum256([]byte(privatestate.Identity(id))))
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if e := exec.CommandContext(ctx, "security", "delete-generic-password", "-a", account, "-s", svc+".recovery-state-v1").Run(); e != nil {
				if exit, ok := e.(*exec.ExitError); !ok || exit.ExitCode() != 44 {
					t.Errorf("remove isolated fixture key: %v", e)
				}
			}
		})
	case "linux":
		key := filepath.Join(root, "keys", "inventory-fixture.key")
		if err := credentials.InitializeFileKey(key, vaultRoot); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TOSUB2_CREDENTIAL_KEY_FILE", key)
	case "windows":
	default:
		t.Skip("unsupported native vault")
	}
	vault, err := credentials.NewSecureFileStore(vaultRoot)
	if err != nil {
		t.Fatal(err)
	}
	r := New(root, vault)
	i := importItem(t, r, 11)
	if i.ID != id {
		t.Fatal("fixture identity mismatch")
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestInventoryNativeStoreHelper$", "-test.timeout=45s")
	cmd.Env = append(os.Environ(), "TOSUB2_INVENTORY_NATIVE_ROOT="+root, "TOSUB2_INVENTORY_NATIVE_ID="+id)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fresh OS process could not open synthetic material: %v\n%s", err, out)
	}
}
func TestInventoryNativeStoreHelper(t *testing.T) {
	root, id := os.Getenv("TOSUB2_INVENTORY_NATIVE_ROOT"), os.Getenv("TOSUB2_INVENTORY_NATIVE_ID")
	if root == "" || !validID(id) {
		t.Skip("subprocess entry")
	}
	vault, err := credentials.NewSecureFileStore(filepath.Join(root, "credentials"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(root, vault).Material(t.Context(), id, 1)
	if err != nil {
		t.Fatal(err)
	}
	a, err := m.Account()
	if err != nil || a["credentials"].(map[string]any)["refresh_token"] != "private-synthetic-refresh-0011" {
		t.Fatal("native readback mismatch")
	}
}
