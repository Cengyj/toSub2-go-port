package credentials

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

func TestCredentialLookupRejectsLinkedAndNonregularFiles(t *testing.T) {
	for _, kind := range []string{"symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			store, err := NewSecureFileStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			const email = "fixture@example.invalid"
			outside := filepath.Join(t.TempDir(), "outside.cred")
			before := []byte("synthetic-outside-data")
			if err := os.WriteFile(outside, before, 0600); err != nil {
				t.Fatal(err)
			}
			path := store.path(email)
			if kind == "symlink" {
				if err := os.Symlink(outside, path); err != nil {
					t.Skip("symlink fixture unavailable")
				}
			} else if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Load(email); err == nil {
				t.Fatal("unsafe path was read")
			}
			if err := store.Save(email, Credentials{Password: "replacement"}); err == nil {
				t.Fatal("unsafe path was replaced")
			}
			if err := store.Delete(email); err == nil {
				t.Fatal("unsafe path was removed")
			}
			after, err := os.ReadFile(outside)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("outside file changed", err)
			}
		})
	}
}

func TestCredentialRootRejectsSymlink(t *testing.T) {
	outside := t.TempDir()
	root := filepath.Join(t.TempDir(), "linked-root")
	if err := os.Symlink(outside, root); err != nil {
		t.Skip("symlink fixture unavailable")
	}
	if _, err := NewSecureFileStore(root); err == nil {
		t.Fatal("constructor accepted linked root")
	}
	store := &SecureFileStore{Root: root}
	if err := store.Save("fixture@example.invalid", Credentials{Password: "replacement"}); err == nil {
		t.Fatal("save followed linked root")
	}
	if _, err := store.Load("fixture@example.invalid"); err == nil {
		t.Fatal("load followed linked root")
	}
	if err := store.Delete("fixture@example.invalid"); err == nil {
		t.Fatal("delete followed linked root")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatal("linked destination was changed", err)
	}
}

func TestCredentialContextCancellationPreservesRecord(t *testing.T) {
	store, err := NewSecureFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const email = "fixture@example.invalid"
	if err := store.Save(email, Credentials{Password: "synthetic-original"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store.path(email))
	if err != nil {
		t.Fatal(err)
	}
	if err := lockCredentialStore(t.Context()); err != nil {
		t.Fatal(err)
	}
	blocked, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	_, err = store.LoadContext(blocked, email)
	unlockCredentialStore()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("blocked read ignored context deadline", err)
	}
	canceled, cancelNow := context.WithCancel(t.Context())
	cancelNow()
	if err := store.SaveContext(canceled, email, Credentials{Password: "replacement"}); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled save succeeded", err)
	}
	if err := store.DeleteContext(canceled, email); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled delete succeeded", err)
	}
	if _, err := store.LoadContext(canceled, email); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled load succeeded", err)
	}
	if _, err := store.SealContext(canceled, email, []byte(`{}`), nil); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled state write succeeded", err)
	}
	after, err := os.ReadFile(store.path(email))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("cancellation changed the record", err)
	}
}

func TestCredentialPrivatePermissionsRequired(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission mode fixture")
	}
	store, err := NewSecureFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const email = "fixture@example.invalid"
	if err := store.Save(email, Credentials{Password: "synthetic-original"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store.path(email))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(store.path(email), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(email); err == nil {
		t.Fatal("nonprivate credential was read")
	}
	if err := store.Save(email, Credentials{Password: "replacement"}); err == nil {
		t.Fatal("nonprivate credential was overwritten")
	}
	after, err := os.ReadFile(store.path(email))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("nonprivate file changed", err)
	}
}

func TestCredentialConcurrentWritesRetainCompletePrivateJSON(t *testing.T) {
	store, err := NewSecureFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const email = "fixture@example.invalid"
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			if err := store.Save(email, Credentials{Password: "synthetic-concurrent", TOTPSecret: "SYNTHETICSEED"}); err != nil {
				t.Error(err)
			}
		})
	}
	workers.Wait()
	got, err := store.Load(email)
	if err != nil || got.Password != "synthetic-concurrent" || got.TOTPSecret != "SYNTHETICSEED" {
		t.Fatal("concurrent writes lost a complete record", err)
	}
	file, err := os.Open(store.path(email))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := privatefile.Verify(file); err != nil {
		t.Fatal(err)
	}
}
