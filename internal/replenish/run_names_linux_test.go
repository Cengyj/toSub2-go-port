package replenish

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLinuxRunNameOrder(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"z1234567.json", "a1234567_.json", "a1234567-.json", "a1234567.json", "A1234567.json", ".private-tmp", "short.json", "ABC12345.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("A1234567.json", filepath.Join(root, "X1234567.json")); err != nil {
		t.Fatal(err)
	}
	names := func(walk func(context.Context, string, visitRunFile) error) []string {
		var got []string
		if err := walk(t.Context(), root, func(name []byte, version runVersion) error {
			got = append(got, string(name))
			i, err := os.Lstat(filepath.Join(root, string(name)))
			if err != nil || version != journalVersion(i) {
				t.Fatal("metadata differs", string(name), err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if old, now := names(walkRunFilesPortable), names(walkRunFiles); len(old) != 6 || !slices.Equal(now, old) {
		t.Fatal("order or filter changed", old, now)
	}
	ctx, cancel := context.WithCancel(t.Context())
	count := 0
	defer cancel()
	err := walkRunFiles(ctx, root, func([]byte, runVersion) error { count++; cancel(); return nil })
	if !errors.Is(err, context.Canceled) || count != 1 {
		t.Fatal("cancel", err, count)
	}
}
