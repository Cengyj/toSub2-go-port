package inventory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
)

func plaintextInventoryVault(t *testing.T, root string) *credentials.SecureFileStore {
	t.Helper()
	vault, err := credentials.NewSecureFileStore(filepath.Join(root, "credentials"))
	if err != nil {
		t.Fatal(err)
	}
	if !vault.PlaintextStorage() {
		t.Fatal("production inventory store did not select plaintext persistence")
	}
	return vault
}

func withoutInventoryKeyServices(t *testing.T) {
	t.Helper()
	t.Setenv("TOSUB2_CREDENTIAL_KEY_FILE", filepath.Join(t.TempDir(), "missing.key"))
	t.Setenv("TOSUB2_MAC_CREDENTIAL_ROOT", filepath.Join(t.TempDir(), "ignored-legacy-root"))
	t.Setenv("TOSUB2_MAC_KEYCHAIN_SERVICE", "invalid-legacy-service")
	// A fresh inventory must not invoke an OS key service, including on macOS.
	t.Setenv("PATH", t.TempDir())
}

func assertPlaintextInventoryFile(t *testing.T, path, token string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(raw) || !bytes.Contains(raw, []byte(token)) || bytes.Contains(raw, []byte(`"ciphertext"`)) {
		t.Fatal("private inventory file is not readable plaintext JSON")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatal("private inventory file has public permissions")
	}
}

// The production file format survives a fresh process without a key file or
// OS key service. Only temporary directories and synthetic grants are used.
func TestInventoryNativeStoreRestart(t *testing.T) {
	withoutInventoryKeyServices(t)
	root := t.TempDir()
	email := account(11)["credentials"].(map[string]any)["email"].(string)
	id := IdentityID(protocol.DefaultCodexClientID, "user-11", "shared-workspace", email)
	r := New(root, plaintextInventoryVault(t, root))
	i := importItem(t, r, 11)
	if i.ID != id {
		t.Fatal("fixture identity mismatch")
	}
	assertPlaintextInventoryFile(t, r.materialPath(id, 1), "private-synthetic-refresh-0011")
	public, err := r.List(t.Context(), Query{})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw(public), []byte("private-synthetic-refresh")) {
		t.Fatal("public inventory projection exposed a token")
	}
	for _, path := range []string{r.itemPath(id), r.batchPath(i.BatchID)} {
		metadata, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(metadata, []byte("private-synthetic-refresh")) {
			t.Fatal("public inventory metadata exposed a token")
		}
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestInventoryNativeStoreHelper$", "-test.timeout=45s")
	cmd.Env = append(os.Environ(), "TOSUB2_INVENTORY_NATIVE_ROOT="+root, "TOSUB2_INVENTORY_NATIVE_ID="+id)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fresh process could not open synthetic material: %v\n%s", err, out)
	}
}

func TestInventoryNativeStoreHelper(t *testing.T) {
	root, id := os.Getenv("TOSUB2_INVENTORY_NATIVE_ROOT"), os.Getenv("TOSUB2_INVENTORY_NATIVE_ID")
	if root == "" || !validID(id) {
		t.Skip("subprocess entry")
	}
	r := New(root, plaintextInventoryVault(t, root))
	m, err := r.Material(t.Context(), id, 1)
	if err != nil {
		t.Fatal(err)
	}
	a, err := m.Account()
	if err != nil || a["credentials"].(map[string]any)["refresh_token"] != "private-synthetic-refresh-0011" {
		t.Fatal("native readback mismatch")
	}
	claimed := take(t, r, "fresh-process-claim")
	if claimed.ID != id || claimed.State != "claimed" {
		t.Fatal("fresh process could not claim restored inventory")
	}
}

func TestInventoryPlaintextRotationReceiptSurvivesRestart(t *testing.T) {
	withoutInventoryKeyServices(t)
	root := t.TempDir()
	r := New(root, plaintextInventoryVault(t, root))
	i := importItem(t, r, 12)
	i = take(t, r, "plaintext-refresh")
	const nextAccess = "synthetic-plaintext-rotated-access"
	const nextRefresh = "synthetic-plaintext-rotated-refresh"
	_, err := r.Refresh(t.Context(), i.ID, i.OperationID, func(Item) (protocol.TokenSet, error) {
		write := r.writeFile
		r.writeFile = func(ctx context.Context, path string, data []byte) error {
			if path == r.itemPath(i.ID) {
				return io.ErrShortWrite
			}
			return write(ctx, path, data)
		}
		return protocol.TokenSet{AccessToken: nextAccess, RefreshToken: nextRefresh, ExpiresIn: 3600}, nil
	})
	if err == nil {
		t.Fatal("injected projection failure silently committed")
	}
	assertPlaintextInventoryFile(t, r.rotationPath(i), nextRefresh)
	restarted := New(root, plaintextInventoryVault(t, root))
	recovered, err := restarted.RecoverRotation(t.Context(), i.ID, i.OperationID)
	if err != nil || recovered.State != "claimed" || recovered.Generation != 2 {
		t.Fatal("could not recover persisted plaintext refresh receipt", err)
	}
	assertPlaintextInventoryFile(t, restarted.materialPath(i.ID, 2), nextRefresh)
	material, err := restarted.Material(t.Context(), i.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	account, err := material.Account()
	if err != nil || account["credentials"].(map[string]any)["access_token"] != nextAccess {
		t.Fatal("recovery lost rotated grant", err)
	}
	if _, err := restarted.Refresh(t.Context(), i.ID, i.OperationID, func(Item) (protocol.TokenSet, error) {
		t.Fatal("local recovery repeated a remote refresh")
		return protocol.TokenSet{}, nil
	}); !errors.Is(err, ErrConflict) {
		t.Fatal("recovered operation did not fence a duplicate refresh", err)
	}
}

// Unsupported encrypted documents remain unreadable and cannot be silently
// replaced with a current material document during a later local save.
func TestInventoryRejectsOldCiphertextWithoutOverwritingMaterial(t *testing.T) {
	withoutInventoryKeyServices(t)
	root := t.TempDir()
	r := New(root, plaintextInventoryVault(t, root))
	i := importItem(t, r, 13)
	material, err := r.Material(t.Context(), i.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	path := r.materialPath(i.ID, 1)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	delete(document, "payload")
	document["ciphertext"] = json.RawMessage(`"unsupported-encrypted-fixture"`)
	unsupported := raw(document)
	if err := privatefile.Write(t.Context(), path, unsupported); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Material(t.Context(), i.ID, 1); !errors.Is(err, ErrMaterialUnreadable) {
		t.Fatal("unsupported encrypted material was accepted", err)
	}
	if err := r.registry.WriteJSON(t.Context(), path, materialPurpose, i.ID, material.OperationID, material); err == nil {
		t.Fatal("a local save silently replaced unsupported encrypted material")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, unsupported) {
		t.Fatal("rejected read or save changed the original material", err)
	}
}
