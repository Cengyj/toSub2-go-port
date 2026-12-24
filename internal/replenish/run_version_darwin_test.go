package replenish

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRunHistoryDarwinFileVersions(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "synthetic-run.json")
	if err := os.WriteFile(p, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	version := func() runVersion {
		t.Helper()
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		var got runVersion
		err = walkRunFiles(t.Context(), dir, func(n []byte, v runVersion) error {
			if string(n) != filepath.Base(p) {
				t.Fatalf("name = %q", n)
			}
			got = v
			return nil
		})
		if errors.Is(err, errRunWalkUnsupported) {
			t.Skip("volume lacks bulk file versions, full scan required")
		}
		if err != nil || got.Inode == 0 || got.generation == 0 {
			t.Fatal("missing file version", err, got)
		}
		want := journalVersion(info)
		want.generation = got.generation
		if got != want {
			t.Fatalf("bulk metadata differs from the path: %+v want %+v", got, want)
		}
		return got
	}
	before := version()
	if err := os.WriteFile(p, []byte("xyz"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, before.Modified, before.Modified); err != nil {
		t.Fatal(err)
	}
	if after := version(); before == after {
		t.Fatal("same size and restored timestamp hid updated content")
	}
}
