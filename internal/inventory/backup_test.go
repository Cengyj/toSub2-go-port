package inventory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/privatefile"
)

func copyBackup(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(to, rel)
		if entry.IsDir() {
			return privatefile.EnsureDir(dest)
		}
		if !entry.Type().IsRegular() {
			return errors.New("unexpected resource in synthetic backup")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return privatefile.Write(t.Context(), dest, data)
	})
	if err != nil {
		t.Fatal(err)
	}
}
func backupChecksums(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	out := map[string][32]byte{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out[rel] = sha256.Sum256(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func backupQuiesced(t *testing.T, root string, c *maintenance.Coordinator) string {
	t.Helper()
	if err := c.Change(t.Context(), true, c.Status().Revision); err != nil {
		t.Fatal(err)
	}
	if !maintenance.New(root).Status().Enabled {
		t.Fatal("durable maintenance missing")
	}
	if drained, e := c.HoldDrained(true); e != nil || !drained {
		t.Fatal("backup still active", drained, e)
	}
	dst := t.TempDir()
	copyBackup(t, root, dst)
	if !reflect.DeepEqual(backupChecksums(t, root), backupChecksums(t, dst)) {
		t.Fatal("incomplete backup")
	}
	if err := c.Change(t.Context(), false, c.Status().Revision); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestInventoryBackupRestoreAcrossInterruptedDispatch(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	withoutInventoryKeyServices(t)
	p := plaintextInventoryVault(t, root)
	var err error
	r := New(root, p)
	c := maintenance.New(root)
	t.Cleanup(func() { _ = c.Close() })
	a := importItem(t, r, 1)
	b := importItem(t, r, 2)
	unused := importItem(t, r, 3)
	for _, i := range []Item{a, b, unused} {
		enableItem(t, r, i)
	}
	old := backupQuiesced(t, root, c)
	// One remote acceptance was received. Interrupt after its local receipt
	// but before updating the public item. Another request lost its response.
	a = take(t, r, "accepted-before-crash")
	a = move(t, r, a, Update{State: "dispatching", Code: "intent", Binding: "bound-a", Digest: hashParts("dispatch-a")})
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if path == r.itemPath(a.ID) {
			return io.ErrShortWrite
		}
		return write(ctx, path, data)
	}
	_, err = r.Transition(ctx, a.ID, a.OperationID, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
	if err == nil {
		t.Fatal("injected interruption silently committed")
	}
	r.writeFile = write
	b = take(t, r, "uncertain-before-crash")
	b = move(t, r, b, Update{State: "dispatching", Code: "intent", Binding: "bound-b", Digest: hashParts("dispatch-b")})
	b = move(t, r, b, Update{State: "upload_unknown", Code: "timeout"})
	current := backupQuiesced(t, root, c)
	if reflect.DeepEqual(backupChecksums(t, old), backupChecksums(t, current)) {
		t.Fatal("backup times did not differ")
	}
	oldState := maintenance.New(old)
	if oldState.Status().Revision == 0 {
		t.Fatal("old maintenance state missing")
	}
	if _, err := maintenance.AcquireTask(old); !errors.Is(err, maintenance.ErrPaused) {
		t.Fatal("stale backup admitted automation", err)
	}
	oldRepo := New(old, p)
	for _, i := range []Item{a, b} {
		previous, err := oldRepo.Get(ctx, i.ID)
		if err != nil || previous.State != "available" {
			t.Fatal("old backup cannot contain later handoff", err, previous)
		}
	}
	// Work on a relocated copy, leaving both time points and the source intact.
	restoredRoot := t.TempDir()
	copyBackup(t, current, restoredRoot)
	before := backupChecksums(t, restoredRoot)
	noStore := New(restoredRoot, nil)
	if _, err = noStore.Material(ctx, unused.ID, 1); !errors.Is(err, ErrUnavailable) {
		t.Fatal("missing storage service was accepted", err)
	}
	// Restore only the data directory, without any original key material.
	// Both absent and stale key settings are irrelevant to the current format.
	t.Setenv("TOSUB2_CREDENTIAL_KEY_FILE", "")
	p = plaintextInventoryVault(t, restoredRoot)
	if _, err := New(restoredRoot, p).Material(ctx, unused.ID, 1); err != nil {
		t.Fatal("data-only restore unexpectedly required a key", err)
	}
	t.Setenv("TOSUB2_CREDENTIAL_KEY_FILE", filepath.Join(t.TempDir(), "stale.key"))
	p = plaintextInventoryVault(t, restoredRoot)
	if !reflect.DeepEqual(before, backupChecksums(t, restoredRoot)) {
		t.Fatal("read-only storage checks changed backup")
	}
	restored := New(restoredRoot, p)
	m, e := restored.Material(ctx, unused.ID, 1)
	if e != nil || !bytes.Contains(m.Source, []byte("private-synthetic-refresh-0003")) {
		t.Fatal("relocated materials failed verification")
	}
	beforeRecover, e := restored.Get(ctx, a.ID)
	if e != nil || beforeRecover.State != "dispatching" {
		t.Fatal("pending dispatch lost", e, beforeRecover)
	}
	recovered, e := restored.RecoverReceipt(ctx, a.ID, a.OperationID)
	if e != nil || recovered.State != "accepted" || recovered.RemoteID != "42" {
		t.Fatal("local-only receipt not restored", e, recovered)
	}
	if _, e = restored.RecoverReceipt(ctx, b.ID, b.OperationID); !errors.Is(e, ErrNotFound) {
		t.Fatal("invented lost reply", e)
	}
	remaining, e := restored.Get(ctx, b.ID)
	if e != nil || remaining.State != "upload_unknown" {
		t.Fatal("unknown ownership lost", e, remaining)
	}
	page, e := restored.List(ctx, Query{})
	if e != nil || page.Counts["available"] != 1 || page.Total != 3 {
		t.Fatal(page, e)
	}
	for _, i := range []Item{a, b, unused} {
		receipt, e := restored.Batch(ctx, i.BatchID)
		if e != nil || receipt.Status != "complete" {
			t.Fatal(receipt, e)
		}
	}
	if !reflect.DeepEqual(before, backupChecksums(t, current)) {
		t.Fatal("local recovery modified archived backup")
	}
}
