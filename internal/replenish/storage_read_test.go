package replenish

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

func TestReadWithInfoRetriesAtomicReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "active.json")
	if err := commit(t.Context(), path, map[string]int{"revision": 1}); err != nil {
		t.Fatal(err)
	}
	var opened []*os.File
	var got map[string]int
	info, err := readWithInfoOpen(path, &got, func(path string) (*os.File, error) {
		if len(opened) == 0 {
			// The old inode has already passed Lstat. Publish the next
			// complete journal before the reader opens the path.
			if err := commit(t.Context(), path, map[string]int{"revision": 2}); err != nil {
				t.Fatal(err)
			}
		}
		f, err := os.Open(path)
		if err == nil {
			opened = append(opened, f)
		}
		return f, err
	})
	assertMetadataFilesClosed(t, opened)
	if err != nil || got["revision"] != 2 || len(opened) != 2 {
		t.Fatalf("atomic publication should be retried: value=%v opens=%d err=%v", got, len(opened), err)
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) {
		t.Fatalf("returned metadata did not describe the parsed journal: %v", err)
	}
}

func TestReadWithInfoStopsAfterRepeatedReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "active.json")
	if err := commit(t.Context(), path, map[string]int{"revision": 0}); err != nil {
		t.Fatal(err)
	}
	var opened []*os.File
	var got map[string]int
	info, err := readWithInfoOpen(path, &got, func(path string) (*os.File, error) {
		if err := commit(t.Context(), path, map[string]int{"revision": len(opened) + 1}); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err == nil {
			opened = append(opened, f)
		}
		return f, err
	})
	assertMetadataFilesClosed(t, opened)
	if !errors.Is(err, ErrStorage) || info != nil || got != nil || len(opened) != 3 {
		t.Fatalf("continuous publication must stop without accepting unchecked data: info=%v value=%v opens=%d err=%v", info, got, len(opened), err)
	}
}

func TestReadWithInfoReplacementStillRequiresSafeMetadata(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantOpens int
		replace   func(*testing.T, string)
	}{
		{"symlink", 1, func(t *testing.T, path string) {
			other := filepath.Join(filepath.Dir(path), "other.json")
			if err := commit(t.Context(), other, map[string]int{"revision": 2}); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, path); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink creation unavailable: %v", err)
				}
				t.Fatal(err)
			}
		}},
		{"non-private file", 1, func(t *testing.T, path string) {
			if runtime.GOOS == "windows" {
				t.Skip("POSIX permission boundary")
			}
			if err := commit(t.Context(), path, map[string]int{"revision": 2}); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0644); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory", 1, func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		}},
		{"oversize file", 1, func(t *testing.T, path string) {
			if err := commit(t.Context(), path, map[string]int{"revision": 2}); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(path, maxMetadataSize+1); err != nil {
				t.Fatal(err)
			}
		}},
		{"invalid JSON", 2, func(t *testing.T, path string) {
			if err := privatefile.Write(t.Context(), path, []byte(`{"revision":`)); err != nil {
				t.Fatal(err)
			}
		}},
		{"ambiguous JSON", 2, func(t *testing.T, path string) {
			if err := privatefile.Write(t.Context(), path, []byte(`{"revision":1,"revision":2}`)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "active.json")
			if err := commit(t.Context(), path, map[string]int{"revision": 1}); err != nil {
				t.Fatal(err)
			}
			calls := 0
			var opened []*os.File
			var got map[string]int
			info, err := readWithInfoOpen(path, &got, func(path string) (*os.File, error) {
				calls++
				if calls == 1 {
					tc.replace(t, path)
				}
				f, err := os.Open(path)
				if err == nil {
					opened = append(opened, f)
				}
				return f, err
			})
			assertMetadataFilesClosed(t, opened)
			if !errors.Is(err, ErrStorage) || info != nil || got != nil || calls != tc.wantOpens {
				t.Fatalf("unsafe replacement must be rejected: info=%v value=%v opens=%d err=%v", info, got, calls, err)
			}
		})
	}
}

func TestReadWithInfoDoesNotRetryIOErrors(t *testing.T) {
	for _, failure := range []string{"open", "stat", "read"} {
		t.Run(failure, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "active.json")
			if err := commit(t.Context(), path, map[string]int{"revision": 1}); err != nil {
				t.Fatal(err)
			}
			calls := 0
			var opened []*os.File
			var got map[string]int
			info, err := readWithInfoOpen(path, &got, func(path string) (*os.File, error) {
				calls++
				if failure == "open" {
					return nil, os.ErrPermission
				}
				flags := os.O_RDONLY
				if failure == "read" {
					flags = os.O_WRONLY
				}
				f, err := os.OpenFile(path, flags, 0)
				if err != nil {
					t.Fatal(err)
				}
				opened = append(opened, f)
				if failure == "stat" {
					if err := f.Close(); err != nil {
						t.Fatal(err)
					}
				}
				return f, nil
			})
			assertMetadataFilesClosed(t, opened)
			if !errors.Is(err, ErrStorage) || info != nil || got != nil || calls != 1 {
				t.Fatalf("IO errors must fail immediately: info=%v value=%v opens=%d err=%v", info, got, calls, err)
			}
		})
	}
}

func assertMetadataFilesClosed(t *testing.T, files []*os.File) {
	t.Helper()
	for _, f := range files {
		if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
			_ = f.Close()
			t.Errorf("read retained an open descriptor: %v", err)
		}
	}
}
