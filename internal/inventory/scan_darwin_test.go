package inventory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

func TestDirectoryItemNeedsMatchingPrivateFile(t *testing.T) {
	r := publicListFixture(t, 2)
	id := fmt.Sprintf("%064x", 2)
	path := r.itemPath(id)
	root := filepath.Dir(path)
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	version := func() privatefile.Version {
		t.Helper()
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		return privatefile.VersionOf(info)
	}
	var buf []byte
	read := func(ctx context.Context, v privatefile.Version, want error) {
		t.Helper()
		row, err := r.readDirectoryItem(ctx, dir, filepath.Base(path), id, v, &buf)
		if !errors.Is(err, want) || err == nil && (row == nil || row.Item.ID != id) || err != nil && row != nil {
			t.Fatalf("expected %v, got %v", want, err)
		}
	}
	ctx := t.Context()
	original := version()
	if original.Inode == 0 {
		t.Skip("no reusable per-file version on test filesystem")
	}
	read(ctx, original, nil)
	canceled, stop := context.WithCancel(ctx)
	stop()
	read(canceled, original, context.Canceled)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Write(ctx, path, data); err != nil {
		t.Fatal(err)
	}
	read(ctx, original, privatefile.ErrBulkUnsupported)
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	read(ctx, version(), ErrUnavailable)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	updated := version()
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	read(ctx, updated, privatefile.ErrBulkUnsupported)
	if err := os.Symlink(path+".moved", path); err != nil {
		t.Fatal(err)
	}
	read(ctx, versionOfTarget(t, path), privatefile.ErrBulkUnsupported)
	if _, err := r.Get(ctx, id); !errors.Is(err, ErrUnavailable) {
		t.Fatal("detail followed a link", err)
	}
}

func versionOfTarget(t *testing.T, path string) privatefile.Version {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return privatefile.VersionOf(info)
}
