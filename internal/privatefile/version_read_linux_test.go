package privatefile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLinuxVersionLookupParity(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "public")
	compare := func(path string) Version {
		t.Helper()
		got, regular, err := LstatVersion(path)
		info, wantErr := os.Lstat(path)
		if err != nil || wantErr != nil {
			if !(errors.Is(err, os.ErrNotExist) && errors.Is(wantErr, os.ErrNotExist)) || regular || got != (Version{}) {
				t.Fatal("missing", err, wantErr, got)
			}
			return got
		}
		if want := VersionOf(info); regular != info.Mode().IsRegular() || got != want {
			t.Fatal("version differs", got, want, regular)
		}
		return got
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	compare(root)
	compare(path)
	check(os.WriteFile(path, []byte("abc"), 0600))
	if compare(path).Inode != 0 {
		t.Fatal("recent write reused")
	}
	link := path + "-link"
	check(os.Symlink(path, link))
	compare(link)
	time.Sleep(1100 * time.Millisecond)
	stable := compare(path)
	if !stable.Matches(stable) {
		t.Skip("no stable version from this filesystem")
	}
	check(os.WriteFile(path, []byte("def"), 0600))
	check(os.Chtimes(path, stable.Modified, stable.Modified))
	if stable.Matches(compare(path)) {
		t.Fatal("stale version")
	}
	check(os.Chmod(path, 0644))
	compare(path)
	check(os.Rename(path, path+"-moved"))
	compare(path)
	compare(link)
}
