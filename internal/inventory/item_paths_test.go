package inventory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Even a warmed selection must recheck every ancestor and the item path.
// Redirecting a directory back to exactly the same inode cannot be trusted.
func TestStateReadRechecksEveryAncestor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges")
	}
	r := publicListFixture(t, 3)
	id := fmt.Sprintf("%064x", 2)
	ctx := t.Context()
	read := func(want error) {
		t.Helper()
		item, err := r.GetState(ctx, id)
		if !errors.Is(err, want) || (err == nil) != (item.ID == id) || len(item.History) != 0 {
			t.Fatalf("read state: got %v, want %v", err, want)
		}
	}
	path := r.itemPath(id)
	read(nil)
	for name := path; ; name = filepath.Dir(name) {
		backup := name + "-moved"
		if err := os.Rename(name, backup); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(backup, name); err != nil {
			t.Fatal(err)
		}
		read(ErrUnavailable)
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		read(ErrNotFound)
		if err := os.Rename(backup, name); err != nil {
			t.Fatal(err)
		}
		read(nil)
		if name == filepath.Dir(filepath.Dir(r.root)) {
			break
		}
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	read(ErrUnavailable)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	read(nil)
	writer := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
	rec, err := writer.load(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	rec.Item.State = "paused"
	rec.Item.Revision++
	if err := writer.writeRecord(ctx, path, rec); err != nil {
		t.Fatal(err)
	}
	if got, err := r.GetState(ctx, id); err != nil || got.State != rec.Item.State || got.Revision != rec.Item.Revision {
		t.Fatal("independent commit was not observed", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.GetState(cancelled, id); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled read", err)
	}
}

func TestStateReadChecksRemovalDurabilityPerItem(t *testing.T) {
	r := publicListFixture(t, 12)
	directory := filepath.Dir(r.itemPath("x"))
	calls := 0
	r.syncDirectory = func(dir string) error {
		if dir != directory {
			t.Fatalf("sync went to the wrong directory")
		}
		calls++
		if calls == 2 {
			return os.ErrPermission
		}
		return nil
	}
	for n, selected := range []int{1, 2, 11, 11, 1} {
		item, err := r.GetState(t.Context(), fmt.Sprintf("%064x", selected))
		if n == 2 {
			if !errors.Is(err, ErrUncertain) || item.ID != "" {
				t.Fatal("unconfirmed cleanup became visible", err)
			}
		} else if err != nil || (selected == 2) != item.RemovedAt.IsZero() {
			t.Fatal("adjacent item lost its state", err)
		}
	}
	if calls != 4 {
		t.Fatalf("directory barriers %d, want 4", calls)
	}
}
