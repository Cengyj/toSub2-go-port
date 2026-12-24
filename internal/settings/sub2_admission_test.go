package settings

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/privatestate"
)

func assertSub2Blocked(t *testing.T, r *Repository, revision int64) {
	t.Helper()
	if raw, err := r.LoadOptional(t.Context(), Sub2API); !errors.Is(err, ErrUncertain) || raw != nil {
		t.Fatal("optional connection used an unconfirmed revision or fell back to defaults", err)
	}
	if _, release, err := r.HoldRevision(t.Context(), Sub2API, revision); !errors.Is(err, ErrUncertain) || release != nil {
		if release != nil {
			_ = release()
		}
		t.Fatal("application acquired an unconfirmed revision", err)
	}
}

func TestSub2AdmissionWaitsForExplicitLocalConfirmation(t *testing.T) {
	for _, failure := range []string{"directory", "readback"} {
		t.Run(failure, func(t *testing.T) {
			r, _ := fixture(t)
			ctx := t.Context()
			if _, err := r.Save(ctx, Sub2API, 0, json.RawMessage(`{"group":1}`)); err != nil {
				t.Fatal(err)
			}
			write, read := r.write, r.read
			r.write = func(ctx context.Context, path, purpose, identity, operation string, value any) error {
				if err := write(ctx, path, purpose, identity, operation, value); err != nil {
					return err
				}
				if failure == "directory" {
					return privatefile.ErrDurabilityUncertain
				}
				r.read = func(context.Context, string, string, int64) ([]byte, privatestate.Binding, error) {
					return nil, privatestate.Binding{}, errors.New("synthetic readback failure")
				}
				return nil
			}
			saved, err := r.Save(ctx, Sub2API, 1, json.RawMessage(`{"group":2}`))
			if !errors.Is(err, ErrUncertain) || saved.Revision != 2 {
				t.Fatal("missing uncertain save", err)
			}
			r.write, r.read = write, read
			if recovery, err := r.Load(ctx, Sub2API); err != nil || !equal(recovery, saved) {
				t.Fatal("private recovery view unavailable", err)
			}
			if pending, replace := r.Sub2Review(saved.Revision); !pending || replace {
				t.Fatal("pending publication was invisible to the next private reader")
			}
			assertSub2Blocked(t, r, 2)
			r.syncDir = func(string) error { return errors.New("synthetic directory failure") }
			if _, err := r.Confirm(ctx, Sub2API, 2); !errors.Is(err, ErrUncertain) {
				t.Fatal("failed confirmation lost uncertainty", err)
			}
			r.syncDir = privatefile.SyncDirectory
			assertSub2Blocked(t, r, 2)
			if failure == "directory" {
				saved, err = r.Confirm(ctx, Sub2API, 2)
			} else {
				saved, err = r.Save(ctx, Sub2API, 2, json.RawMessage(`{"group":3}`))
			}
			if err != nil {
				t.Fatal(err)
			}
			if pending, replace := r.Sub2Review(saved.Revision); pending || replace {
				t.Fatal("successful confirmation or replacement retained an old barrier")
			}
			if raw, err := r.LoadOptional(ctx, Sub2API); err != nil || !json.Valid(raw) {
				t.Fatal("confirmed revision was not available", err)
			}
			_, release, err := r.HoldRevision(ctx, Sub2API, saved.Revision)
			if err != nil {
				t.Fatal(err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSub2AdmissionConfirmsEachExternalPublication(t *testing.T) {
	writer, p := fixture(t)
	reader := New(writer.root, p)
	ctx := t.Context()
	if raw, err := reader.LoadOptional(ctx, Sub2API); err != nil || raw != nil {
		t.Fatal("legacy installation lost defaults", err)
	}
	for rev := int64(1); rev <= 2; rev++ {
		saved, err := writer.Save(ctx, Sub2API, rev-1, json.RawMessage(`{"group":7}`))
		if err != nil {
			t.Fatal(err)
		}
		reader.syncDir = func(string) error { return errors.New("synthetic directory failure") }
		assertSub2Blocked(t, reader, rev)
		if pending, replace := reader.Sub2Review(rev); pending || replace {
			t.Fatal("first use of an external publication was mistaken for an unconfirmed local save")
		}
		syncs := 0
		reader.syncDir = func(path string) error {
			syncs++
			return privatefile.SyncDirectory(path)
		}
		var readers sync.WaitGroup
		for range 4 {
			readers.Go(func() {
				if raw, err := reader.LoadOptional(ctx, Sub2API); err != nil || string(raw) != string(saved.Config) {
					t.Error("concurrent confirmation failed", err)
				}
			})
		}
		readers.Wait()
		if syncs == 0 || reader.sub2.file.Inode != 0 && syncs != 1 {
			t.Fatal("missing or duplicate durable confirmation", syncs)
		}
	}
	// Even an identical protected document in a different inode needs a
	// new publication proof. Losing it cannot restore a legacy connection.
	path := writer.path(Sub2API)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Write(ctx, path, data); err != nil {
		t.Fatal(err)
	}
	reader.syncDir = func(string) error { return errors.New("synthetic directory failure") }
	assertSub2Blocked(t, reader, 2)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if raw, err := reader.LoadOptional(ctx, Sub2API); !errors.Is(err, ErrUncertain) || raw != nil {
		t.Fatal("lost protected file restored defaults", err)
	}
}

func TestSub2AdmissionRollbackRequiresNewSave(t *testing.T) {
	writer, p := fixture(t)
	reader := New(writer.root, p)
	ctx := t.Context()
	path := writer.path(Sub2API)
	if _, err := writer.Save(ctx, Sub2API, 0, json.RawMessage(`{"group":1}`)); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Save(ctx, Sub2API, 1, json.RawMessage(`{"group":2}`)); err != nil {
		t.Fatal(err)
	}
	private := New(writer.root, p)
	if view, err := private.Load(ctx, Sub2API); err != nil || view.Revision != 2 {
		t.Fatal("private view did not observe the newer connection", err)
	}
	// A replacement during first-use confirmation cannot inherit the
	// publication receipt for the file opened by the private reader.
	reader.syncDir = func(string) error {
		return privatefile.Write(ctx, path, old)
	}
	if raw, err := reader.LoadOptional(ctx, Sub2API); !errors.Is(err, ErrUncertain) || raw != nil {
		t.Fatal("confirmed a replaced file", err)
	}
	reader.syncDir = privatefile.SyncDirectory
	for _, repo := range []*Repository{reader, private} {
		assertSub2Blocked(t, repo, 1)
		if pending, replace := repo.Sub2Review(1); pending || !replace {
			t.Fatal("a restored version cannot be recovered by confirmation")
		}
		if _, err := repo.Confirm(ctx, Sub2API, 1); !errors.Is(err, ErrConflict) {
			t.Fatal("confirmation authorized a rollback", err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if raw, err := reader.LoadOptional(ctx, Sub2API); !errors.Is(err, ErrUncertain) || raw != nil {
		t.Fatal("missing document restored defaults", err)
	}
	saved, err := reader.Save(ctx, Sub2API, 0, json.RawMessage(`{"group":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := reader.LoadOptional(ctx, Sub2API); err != nil || string(raw) != string(saved.Config) {
		t.Fatal("explicit replacement failed to recover", err)
	}
}

func TestSub2AdmissionLossAfterPrivateOrFailedRead(t *testing.T) {
	for _, name := range []string{"wrong-key", "no-protector", "private-view", "private-unavailable"} {
		t.Run(name, func(t *testing.T) {
			writer, p := fixture(t)
			ctx := t.Context()
			if _, err := writer.Save(ctx, Sub2API, 0, json.RawMessage(`{"groupIds":[7]}`)); err != nil {
				t.Fatal(err)
			}
			var reader *Repository
			switch name {
			case "wrong-key":
				wrong, err := credentials.NewMemoryStateProtector()
				if err != nil {
					t.Fatal(err)
				}
				reader = New(writer.root, wrong)
			case "no-protector", "private-unavailable":
				reader = New(writer.root, nil)
			case "private-view":
				reader = New(writer.root, p)
			}
			if name == "private-view" {
				if view, err := reader.Load(ctx, Sub2API); err != nil || view.Revision != 1 {
					t.Fatal("fixture private read failed")
				}
			} else if name == "private-unavailable" {
				if _, err := reader.Load(ctx, Sub2API); !errors.Is(err, ErrUnavailable) {
					t.Fatal("private view unexpectedly available")
				}
			} else if raw, err := reader.LoadOptional(ctx, Sub2API); err == nil || raw != nil {
				t.Fatal("fixture unexpectedly readable")
			}
			if err := os.Remove(writer.path(Sub2API)); err != nil {
				t.Fatal(err)
			}
			if raw, err := reader.LoadOptional(ctx, Sub2API); err == nil || raw != nil {
				t.Error("previously observed protected settings disappeared, silently restored legacy fallback")
			}
		})
	}
}
