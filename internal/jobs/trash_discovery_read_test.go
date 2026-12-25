package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/privatestate"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

const discoveryHistoryEmail = "archive@example.test"

func writeDiscoveryHistory(t *testing.T, path string) {
	t.Helper()
	var err error
	switch filepath.Base(path) {
	case "job-meta.json":
		err = os.WriteFile(path, []byte(`{"version":2,"trash":[],"jobs":[{"id":"unindexed","email":"archive@example.test"}]}`), 0600)
	case "sub2api-import-oauth.json":
		err = os.WriteFile(path, []byte(`{"type":"sub2api-data","accounts":[{"name":"oauth---archive@example.test"}]}`), 0600)
	case "oauth-grant.json":
		err = protocol.WriteSavedOAuthGrant(path, issuedGrantFixture(discoveryHistoryEmail, "chatgpt"))
	case "totp-setup-result.json":
		err = os.WriteFile(path, []byte(`{"version":1,"email":"archive@example.test","reset_totp_requested":true,"phase":"disable_intent"}`), 0600)
	default:
		t.Fatal("unexpected fixture")
	}
	if err != nil {
		t.Fatal(err)
	}
}

// A temporary read failure cannot turn a recoverable, unindexed history into
// an absent one. Otherwise restoring permissions after a successful purge
// would let startup rediscover the same account.
func TestTrashPurgePreservesUnreadableDiscoveryEvidence(t *testing.T) {
	for _, name := range []string{"job-meta.json", "sub2api-import-oauth.json", "oauth-grant.json", "totp-setup-result.json"} {
		t.Run(name, func(t *testing.T) {
			m, disk, vault := trashManager(t)
			defer m.cancel()
			m.SetAccountOperationLease(availableTrashLease)
			const id = "unindexed"
			if _, err := m.Submit(Spec{ID: "known", Email: discoveryHistoryEmail, ImportOnly: true}); err != nil {
				t.Fatal(err)
			}
			entry := trashOne(t, m, "known")
			if err := os.Mkdir(disk.Path(id), 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(disk.Path(id), name)
			writeDiscoveryHistory(t, path)
			if err := os.Chmod(path, 0); err != nil {
				t.Skip("file permissions cannot be restricted on this filesystem")
			}
			if _, err := os.ReadFile(path); !errors.Is(err, os.ErrPermission) {
				t.Skip("file permissions do not deny reads to this user")
			}
			hooks := 0
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { hooks++; return nil })
			n, err := m.PurgeTrash(t.Context(), []string{entry.ID})
			if n != 0 || hooks != 0 || !errors.Is(err, ErrTrashInspection) || !errors.Is(err, os.ErrPermission) {
				t.Errorf("missing inspection failure: n=%d hooks=%d err=%v", n, hooks, err)
			}
			if err := os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
			fresh := NewManager(t.Context(), 1, disk, nil)
			defer fresh.cancel()
			fresh.SetCredentialStore(vault)
			fresh.SetAccountOperationLease(availableTrashLease)
			if err := fresh.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			retained, ok := fresh.GetTrash(entry.ID)
			if !ok || retained.State != TrashStatePurging || retained.LastError != ErrTrashInspection.Error() || len(fresh.List()) != 0 {
				t.Fatal("recovered file revived the account or lost its pending purge")
			}
			fresh.SetTrashPurgeHook(func(_ context.Context, e *TrashEntry) error {
				hooks++
				if len(e.Jobs) != 2 {
					t.Error("retry missed newly readable history")
				}
				return nil
			})
			if n, err := fresh.PurgeTrash(t.Context(), []string{entry.ID}); err != nil || n != 1 || hooks != 1 {
				t.Fatalf("retry: n=%d hooks=%d err=%v", n, hooks, err)
			}
			if _, err := os.Lstat(disk.Path(id)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("discovered account still present after retry")
			}
		})
	}
}

// This failure also runs where filesystem permissions cannot deny test reads.
func TestTrashPurgeCannotIgnoreUnavailableJournalStorage(t *testing.T) {
	m, disk, _ := trashManager(t)
	defer m.cancel()
	m.SetAccountOperationLease(availableTrashLease)
	if _, err := m.Submit(Spec{ID: "known", Email: discoveryHistoryEmail, ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	entry := trashOne(t, m, "known")
	dir, err := store.New(disk.Path("other"))
	if err != nil {
		t.Fatal(err)
	}
	const file = "totp-setup-result.json"
	if err := dir.WriteJSON(t.Context(), file, map[string]any{
		"private_state": privatestate.Format, "schema": privatestate.Schema, "purpose": "totp-reset",
		"identity": privatestate.Identity(discoveryHistoryEmail), "operation": "synthetic", "payload": map[string]any{},
	}); err != nil {
		t.Fatal(err)
	}
	hooks := 0
	m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { hooks++; return nil })
	n, err := m.PurgeTrash(t.Context(), []string{entry.ID})
	if n != 0 || hooks != 0 || !errors.Is(err, ErrTrashInspection) || !errors.Is(err, privatestate.ErrProtectionRequired) {
		t.Fatal("unreadable journal did not stop cleanup", n, hooks, err)
	}
	// Once the document can be read, a different owner does not block cleanup.
	if err := dir.WriteJSON(t.Context(), file, map[string]any{"email": "other@example.test", "reset_totp_requested": true}); err != nil {
		t.Fatal(err)
	}
	if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 1 || hooks != 1 || err != nil {
		t.Fatal("other account blocked cleanup", n, hooks, err)
	}
	if _, err := os.Lstat(dir.Path(file)); err != nil {
		t.Fatal("other account lost its journal")
	}
}

func TestTrashPurgeIgnoresLinkedDiscoveryArtifacts(t *testing.T) {
	m, disk, _ := trashManager(t)
	defer m.cancel()
	m.SetAccountOperationLease(availableTrashLease)
	if _, err := m.Submit(Spec{ID: "known", Email: discoveryHistoryEmail, ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	entry := trashOne(t, m, "known")
	dir := disk.Path("unclaimed")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sub2api-import-oauth.json", "oauth-grant.json"} {
		path := filepath.Join(t.TempDir(), name)
		writeDiscoveryHistory(t, path)
		if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
			t.Skip("symlinks unavailable")
		}
	}
	if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 1 || err != nil {
		t.Fatal("unowned links interfered with cleanup", n, err)
	}
	if discoverDirectoryJob(t.Context(), disk.Root, "unclaimed", true) != nil {
		t.Fatal("restart discovery followed a linked artifact")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
		t.Fatal("links in an unowned directory were removed", err)
	}
}
