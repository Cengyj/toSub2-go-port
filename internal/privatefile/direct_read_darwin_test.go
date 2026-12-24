package privatefile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadVersionAt(t *testing.T) {
	base := t.TempDir()
	d, e := os.Open(base)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	const name = "staged.json"
	f := filepath.Join(base, name)
	put := func(x string) {
		if err := os.WriteFile(f, []byte(x), 0600); err != nil {
			t.Fatal(err)
		}
	}
	version := func() Version {
		fi, err := os.Lstat(f)
		if err != nil {
			t.Fatal(err)
		}
		return VersionOf(fi)
	}
	put("old")
	v := version()
	if v.Inode == 0 {
		t.Skip("no trusted per-file version")
	}
	var scratch []byte
	called := 0
	check := func(name string, v Version, expected error, change bool) {
		t.Helper()
		got, err := ReadVersionAt(d, name, &v, 20, &scratch, func(data []byte) error {
			called++
			if !bytes.Equal(data, []byte("old")) {
				t.Fatal("wrong bytes")
			}
			if change {
				put("new")
				stamp := time.Unix(1200000000, 1)
				if err := os.Chtimes(f, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			return nil
		})
		if !errors.Is(err, expected) || err == nil && !v.Matches(got) || err != nil && got.Inode != 0 {
			t.Fatal(err, expected)
		}
	}
	if got, err := ReadVersionAt(d, name, nil, 20, nil, func(data []byte) error {
		if !bytes.Equal(data, []byte("old")) {
			t.Fatal("wrong independent read")
		}
		return nil
	}); err != nil || !got.Matches(v) {
		t.Fatal("missing independent version", err)
	}
	check(name, v, nil, false)
	check(name, v, ErrBulkUnsupported, true)
	check(name, v, ErrBulkUnsupported, false)
	if err := os.Chmod(f, 0644); err != nil {
		t.Fatal(err)
	}
	check(name, version(), ErrPermissions, false)
	check("../staged.json", v, ErrPermissions, false)
	if called != 2 {
		t.Fatal("published unverified bytes", called)
	}
}

func TestReadVersionAtRejectsUntrustedEntries(t *testing.T) {
	root := t.TempDir()
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	path := filepath.Join(root, "file")
	if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	v := VersionOf(info)
	if v.Inode == 0 {
		t.Skip("filesystem lacks a trusted version")
	}
	denied := func([]byte) error { t.Fatal("decoded untrusted entry"); return nil }
	for _, name := range []string{"link", "pipe", "missing"} {
		if got, err := ReadVersionAt(dir, name, nil, 20, nil, denied); !errors.Is(err, ErrBulkUnsupported) || got.Inode != 0 {
			t.Fatal(name, err)
		}
	}
	if _, err := ReadVersionAt(dir, "file", &Version{}, 20, nil, denied); !errors.Is(err, ErrBulkUnsupported) {
		t.Fatal("invalid expectation accepted", err)
	}
	if _, err := ReadVersionAt(dir, "file", nil, 3, nil, denied); !errors.Is(err, errSizeChanged) {
		t.Fatal("size limit not enforced", err)
	}
	failed := errors.New("decode failed")
	if got, err := ReadVersionAt(dir, "file", nil, 4, nil, func([]byte) error { return failed }); err != failed || got.Inode != 0 {
		t.Fatal("decode failure published", got, err)
	}
}
