package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/store"
)

func availableTrashLease(string) (func() error, error) { return func() error { return nil }, nil }

func TestTrashDoesNotInheritOtherGroupsLogDirectory(t *testing.T) {
	for _, source := range []string{"text", "structured", "purge-marker", "ordinary"} {
		for _, action := range []string{"restore", "purge"} {
			t.Run(source+"/"+action, func(t *testing.T) {
				m, disk, _ := trashManager(t)
				defer m.cancel()
				m.SetAccountOperationLease(availableTrashLease)
				var ids []string
				for _, id := range []string{"a", "b"} {
					if _, err := m.Submit(Spec{ID: id, Email: id + "@example.test", ImportOnly: true}); err != nil {
						t.Fatal(err)
					}
					m.mu.Lock()
					switch source {
					case "text":
						m.jobs[id].Logs = []string{"legacy shared", "unique " + id}
						m.jobs[id].LogEntries = nil
					case "structured":
						m.jobs[id].Logs = nil
						m.jobs[id].LogEntries = []LogEntry{{Message: "shared"}, {Message: "unique " + id}}
					case "purge-marker":
						m.jobs[id].Logs, m.jobs[id].LogEntries = nil, nil
					}
					m.mu.Unlock()
					if err := os.MkdirAll(filepath.Join(disk.Path(id), "operation-logs"), 0700); err != nil {
						t.Fatal(err)
					}
					ids = append(ids, trashOne(t, m, id).ID)
				}
				if source == "purge-marker" {
					m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { return ErrTrashBusy })
					if n, err := m.PurgeTrash(t.Context(), ids[1:]); n != 0 || !errors.Is(err, ErrTrashBusy) {
						t.Fatal("missing pending marker", n, err)
					}
				}
				original := filepath.Join(t.TempDir(), "original")
				if err := os.Rename(disk.Path("a"), original); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(disk.Path("b"), disk.Path("a")); err != nil {
					t.Fatal(err)
				}
				// The root contains just operation-logs (and possibly B's marker).
				// A separate file inside the archive makes unwanted removal visible.
				check := putDirectorySentinel(t, filepath.Join(disk.Path("a"), "operation-logs", "retained"))
				fresh := NewManager(t.Context(), 1, disk, nil)
				defer fresh.cancel()
				fresh.SetAccountOperationLease(availableTrashLease)
				if err := fresh.Restore(t.Context()); err != nil {
					t.Fatal(err)
				}
				hooks := 0
				fresh.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { hooks++; return nil })
				run := fresh.RestoreTrash
				if action == "purge" {
					run = fresh.PurgeTrash
				}
				n, err := run(t.Context(), ids[:1])
				check()
				if n != 0 || !errors.Is(err, ErrTrashConflict) || hooks != 0 {
					t.Fatal("foreign directory admitted", n, err, hooks)
				}
				if err := os.Rename(disk.Path("a"), disk.Path("b")); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(original, disk.Path("a")); err != nil {
					t.Fatal(err)
				}
				if n, err := run(t.Context(), ids[:1]); n != 1 || err != nil {
					t.Fatal("original directory rejected", n, err)
				}
				if n, err := fresh.PurgeTrash(t.Context(), ids[1:]); n != 1 || err != nil {
					t.Fatal("second original directory rejected", n, err)
				}
			})
		}
	}
}

func TestTrashArchiveCannotClaimUnrelatedSibling(t *testing.T) {
	m, disk, _ := trashManager(t)
	defer m.cancel()
	m.SetAccountOperationLease(availableTrashLease)
	const id = "record"
	if _, err := m.Submit(Spec{ID: id, Email: "retained@example.test", ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(disk.Path(id), "operation-logs"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(disk.Path(id), "unrelated")
	check := putDirectorySentinel(t, path)
	group := trashOne(t, m, id)
	hooks := 0
	m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { hooks++; return nil })
	ids := []string{group.ID}
	n, err := m.PurgeTrash(t.Context(), ids)
	check()
	if n != 0 || !errors.Is(err, ErrTrashConflict) || hooks != 0 {
		t.Fatal("unrelated data inherited current account", n, err, hooks)
	}
	if err := os.Rename(path, filepath.Join(t.TempDir(), "preserved")); err != nil {
		t.Fatal(err)
	}
	if n, err := m.PurgeTrash(t.Context(), ids); err != nil || n != 1 || hooks != 1 {
		t.Fatal("repaired history blocked", n, err, hooks)
	}
}

func TestTrashBusyCannotHideLostDirectoryEvidence(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want error
	}{
		{"lost-marker", ErrTrashConflict}, {"broken-log", ErrTrashInspection}, {"unchanged", ErrTrashBusy},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			m.SetAccountOperationLease(availableTrashLease)
			const id = "record"
			if _, err := m.Submit(Spec{ID: id, Email: "retained@example.test", ImportOnly: true}); err != nil {
				t.Fatal(err)
			}
			logs := filepath.Join(disk.Path(id), "operation-logs")
			if tc.mode == "lost-marker" {
				m.mu.Lock()
				m.jobs[id].Logs, m.jobs[id].LogEntries = nil, nil
				m.mu.Unlock()
				if err := os.MkdirAll(logs, 0700); err != nil {
					t.Fatal(err)
				}
			}
			e := trashOne(t, m, id)
			hooks := 0
			m.SetTrashPurgeHook(func(_ context.Context, entry *TrashEntry) error {
				hooks++
				switch tc.mode {
				case "lost-marker":
					if err := os.Remove(purgeMarkerPath(disk.Root, entry, id)); err != nil {
						t.Fatal(err)
					}
				case "broken-log":
					files, err := os.ReadDir(logs)
					if err != nil || len(files) == 0 {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(logs, files[0].Name()), []byte("{"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				return ErrTrashBusy
			})
			n, err := m.PurgeTrash(t.Context(), []string{e.ID})
			pending, _ := m.GetTrash(e.ID)
			if n != 0 || hooks != 1 || !errors.Is(err, ErrTrashBusy) || TrashCleanupStage(err) != tc.want || pending.LastError != tc.want.Error() {
				t.Fatal("wrong cleanup priority", n, hooks, err, pending.LastError)
			}
		})
	}
}

func TestTrashInterruptedLegacyMarkerCanBeReconciled(t *testing.T) {
	for _, mode := range []string{"purging", "trashed", "restore"} {
		t.Run(mode, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			m.SetAccountOperationLease(availableTrashLease)
			fields := `"state":"trashed"`
			if mode == "purging" {
				fields = `"state":"purging","purgeStartedAt":"2026-11-02T00:00:00Z"`
			}
			if err := disk.WriteBytes(t.Context(), "job-meta.json", trashStateDocument(2, fields)); err != nil {
				t.Fatal(err)
			}
			dir := disk.Path("retained")
			if err := os.MkdirAll(filepath.Join(dir, "operation-logs"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := m.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			var path string
			m.metadataWriter = func(context.Context, string, any) error {
				path = purgeMarkerPath(disk.Root, m.trash["group"], "retained")
				return store.ErrDurabilityUncertain
			}
			ids := []string{"group"}
			if n, err := m.PurgeTrash(t.Context(), ids); n != 0 || !errors.Is(err, ErrTrashUncertain) {
				t.Fatal("expected interrupted marker publication", n, err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal("missing durable witness", err)
			}
			fresh := NewManager(t.Context(), 1, disk, nil)
			defer fresh.cancel()
			fresh.SetAccountOperationLease(availableTrashLease)
			if err := fresh.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			if mode == "restore" {
				if n, err := fresh.RestoreTrash(t.Context(), ids); n != 1 || err != nil {
					t.Fatal("restorable state lost", n, err)
				}
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("old marker survived restoration", err)
				}
				ids = []string{trashOne(t, fresh, "retained").ID}
			}
			if n, err := fresh.PurgeTrash(t.Context(), ids); n != 1 || err != nil {
				t.Fatal("valid witness blocked retry", n, err)
			}
		})
	}
}

func TestTrashMoveChecksForeignPurgeBeforePausingAndBeforeArchiving(t *testing.T) {
	for _, phase := range []string{"before-pause", "during-pause"} {
		t.Run(phase, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			const id = "active"
			for _, name := range []string{id, "independent"} {
				if _, err := m.Submit(Spec{ID: name, Email: name + "@example.test", ImportOnly: true}); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(disk.Path(id), 0700); err != nil {
				t.Fatal(err)
			}
			other := &TrashEntry{ID: "other"}
			marker := purgeMarkerPath(disk.Root, other, id)
			insert := func() {
				if err := os.WriteFile(marker, []byte(purgeMarkerContents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			beforeHook := phase == "before-pause"
			if beforeHook {
				insert()
			}
			writes, hooks := 0, 0
			m.metadataWriter = func(ctx context.Context, name string, value any) error {
				writes++
				return disk.WriteJSON(ctx, name, value)
			}
			m.SetTrashPauseHook(func(context.Context, []*Job) error {
				hooks++
				if !beforeHook {
					insert()
				}
				return nil
			})
			if n, err := m.TrashAccounts(t.Context(), []string{id}); n != 0 || !errors.Is(err, ErrTrashConflict) {
				t.Fatal("foreign marker admitted", n, err)
			}
			if beforeHook && (writes != 0 || hooks != 0) || !beforeHook && hooks != 1 {
				t.Fatal("rejected move crossed pause or storage boundary", hooks, writes)
			}
			if _, err := os.Stat(filepath.Join(disk.Path(id), "operation-logs")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unrelated directory received archived logs", err)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatal("foreign marker was altered", err)
			}
			m.SetTrashPauseHook(nil)
			trashOne(t, m, "independent")
			if err := os.Rename(marker, filepath.Join(t.TempDir(), "preserved")); err != nil {
				t.Fatal(err)
			}
			trashOne(t, m, id)
		})
	}
}

func TestTrashMarkerCannotBeClaimedByAnotherActiveDirectory(t *testing.T) {
	for _, action := range []string{"import", "submit", "legacy-delete"} {
		t.Run(action, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			const id = "active"
			spec := Spec{ID: id, Email: "current@example.test", ImportOnly: action != "submit"}
			if action == "legacy-delete" {
				if _, err := m.Submit(spec); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(disk.Path(id), 0700); err != nil {
				t.Fatal(err)
			}
			marker := purgeMarkerPath(disk.Root, &TrashEntry{ID: "other"}, id)
			if err := os.WriteFile(marker, []byte(purgeMarkerContents), 0600); err != nil {
				t.Fatal(err)
			}
			if action == "legacy-delete" {
				if n, err := m.DeleteAccounts(t.Context(), []string{id}); n != 0 || !errors.Is(err, ErrTrashConflict) {
					t.Fatal("legacy delete adopted a retained path", n, err)
				}
			} else if _, err := m.Submit(spec); err == nil || len(m.List()) != 0 {
				t.Fatal("new active owner assigned to retained path", err)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatal("foreign witness removed", err)
			}
			if err := os.Rename(marker, filepath.Join(t.TempDir(), "preserved")); err != nil {
				t.Fatal(err)
			}
			if action == "legacy-delete" {
				if n, err := m.DeleteAccounts(t.Context(), []string{id}); n != 1 || err != nil {
					t.Fatal("verified history remained blocked", n, err)
				}
			} else if _, err := m.Submit(spec); err != nil {
				t.Fatal("verified active ID remained blocked", err)
			}
		})
	}
}
