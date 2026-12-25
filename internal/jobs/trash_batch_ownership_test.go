package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"tosub2-go-port/internal/store"
)

func TestTrashPurgeKeepsFirstDirectoryCheckAcrossGroups(t *testing.T) {
	for _, tc := range []struct {
		phase, original  string
		committed, hooks int
	}{
		{"unchanged", "identified", 2, 2},
		{"unchanged", "logs", 2, 2},
		{"lease", "identified", 1, 1},
		{"first-completed", "identified", 1, 1},
		{"first-completed", "logs", 1, 1},
		{"first-busy", "identified", 0, 1},
		{"first-busy", "logs", 0, 1},
		{"first-canceled", "identified", 0, 1},
		{"first-canceled", "logs", 0, 1},
		{"first-final-rejected", "logs", 0, 1},
		{"first-final-unknown", "logs", 0, 1},
		{"same-group", "identified", 1, 2},
	} {
		t.Run(tc.phase+"/"+tc.original, func(t *testing.T) {
			m, disk, vault := trashManager(t)
			defer m.cancel()
			var groups []string
			for _, id := range []string{"first", "later"} {
				if _, err := m.Submit(Spec{ID: id, Email: id + "@example.test", ImportOnly: true}); err != nil {
					t.Fatal(err)
				}
				if id == "first" || tc.original == "identified" {
					discoveryFixture(t, disk.Root, id, id+"@example.test", StatusImported, false, false)
				}
				groups = append(groups, trashOne(t, m, id).ID)
			}
			original := filepath.Join(t.TempDir(), "original")
			var check func()
			replace := func() {
				t.Helper()
				if err := os.Rename(disk.Path("later"), original); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(disk.Path("later"), 0700); err != nil {
					t.Fatal(err)
				}
				check = putDirectorySentinel(t, filepath.Join(disk.Path("later"), "unrelated"))
			}
			m.SetAccountOperationLease(func(email string) (func() error, error) {
				if tc.phase == "lease" && email == "later@example.test" {
					replace()
				}
				return func() error { return nil }, nil
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			finalErr := map[string]error{"first-final-rejected": ErrTrashPersistence, "first-final-unknown": ErrTrashUncertain}[tc.phase]
			if finalErr != nil {
				m.metadataWriter = func(ctx context.Context, name string, value any) error {
					if len(m.trash) == 1 && finalErr == ErrTrashPersistence {
						return errors.New("synthetic metadata write rejected")
					}
					if err := disk.WriteJSON(ctx, name, value); err != nil {
						return err
					}
					if len(m.trash) == 1 {
						return store.ErrDurabilityUncertain
					}
					return nil
				}
			}
			var hooks []string
			m.SetTrashPurgeHook(func(_ context.Context, e *TrashEntry) error {
				hooks = append(hooks, e.ID)
				if e.ID == groups[0] {
					switch tc.phase {
					case "first-completed", "first-final-rejected", "first-final-unknown":
						replace()
					case "first-busy":
						replace()
						return ErrTrashBusy
					case "first-canceled":
						replace()
						cancel()
					}
				} else if tc.phase == "same-group" {
					replace()
				}
				return nil
			})
			result, err := m.PurgeTrashWithResult(ctx, groups)
			if result.Count != tc.committed || !slices.Equal(result.AffectedIDs, []string{"first", "later"}[:tc.committed]) ||
				!slices.Equal(hooks, groups[:tc.hooks]) || result.PurgePending != (tc.committed < 2) {
				t.Errorf("completed=%d, histories=%d, hooks=%d, pending=%t", result.Count, len(result.AffectedIDs), len(hooks), result.PurgePending)
			}
			if tc.phase == "unchanged" {
				if err != nil || len(m.ListTrash()) != 0 {
					t.Fatal("unchanged batch blocked", err)
				}
				return
			}
			if check == nil || err == nil {
				t.Fatal("replacement admitted")
			}
			check()
			if tc.phase == "first-canceled" && !errors.Is(err, context.Canceled) ||
				tc.phase == "first-busy" && !errors.Is(err, ErrTrashBusy) {
				t.Fatal("original failure lost", err)
			}
			if finalErr != nil && !errors.Is(err, finalErr) {
				t.Fatal("first final commit error lost", err)
			}
			if finalErr == nil && !errors.Is(err, ErrTrashConflict) {
				t.Error("replacement did not stop cleanup with an ownership conflict", err)
			}
			restarted := NewManager(t.Context(), 1, disk, nil)
			defer restarted.cancel()
			restarted.SetCredentialStore(vault)
			if err := restarted.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			restarted.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
			retries := 0
			restarted.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { retries++; return nil })
			if n, err := restarted.RestoreTrash(t.Context(), groups[1:]); n != 0 || !errors.Is(err, ErrTrashPurging) {
				t.Fatal("later group was no longer irreversible")
			}
			if n, err := restarted.PurgeTrash(t.Context(), groups[1:]); n != 0 || !errors.Is(err, ErrTrashConflict) || retries != 0 {
				t.Fatal("replacement became eligible on restart", n, retries, err)
			}
			check()
			// Move the unrelated directory out of scope. Returning the
			// original directory should also work for retained logs alone.
			if err := os.Rename(disk.Path("later"), filepath.Join(t.TempDir(), "kept")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(original, disk.Path("later")); err != nil {
				t.Fatal(err)
			}
			if n, err := restarted.PurgeTrash(t.Context(), groups[1:]); n != 1 || err != nil || retries != 1 {
				t.Fatal("restored ownership remained blocked", n, retries, err)
			}
		})
	}
}

func TestTrashPurgeRestartUsesOwnershipAtMarkerCommit(t *testing.T) {
	for _, original := range []string{"identified", "missing", "logs", "replaced-logs"} {
		t.Run(original, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			if err := disk.WriteBytes(t.Context(), "job-meta.json", trashStateDocument(2, `"state":"trashed"`)); err != nil {
				t.Fatal(err)
			}
			dir := disk.Path("retained")
			switch original {
			case "identified":
				discoveryFixture(t, disk.Root, "retained", "retained@example.test", StatusImported, false, false)
			case "logs", "replaced-logs":
				if err := os.MkdirAll(filepath.Join(dir, "operation-logs"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			m.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
			var marker []byte
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error {
				var err error
				marker, err = os.ReadFile(disk.Path("job-meta.json"))
				if err != nil {
					t.Fatal(err)
				}
				return ErrTrashBusy
			})
			group := []string{"group"}
			if n, err := m.PurgeTrash(t.Context(), group); n != 0 || !errors.Is(err, ErrTrashBusy) || len(marker) == 0 {
				t.Fatal("failed to capture an irreversible purge", err)
			}
			// Restart from the committed marker alone, before any failure
			// report had a chance to publish additional review evidence.
			if err := disk.WriteBytes(t.Context(), "job-meta.json", marker); err != nil {
				t.Fatal(err)
			}
			var check func()
			if original != "logs" {
				if original != "missing" {
					if err := os.Rename(dir, filepath.Join(t.TempDir(), "original")); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				check = putDirectorySentinel(t, filepath.Join(dir, "unrelated"))
			}
			restarted := NewManager(t.Context(), 1, disk, nil)
			defer restarted.cancel()
			restarted.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
			if err := restarted.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			n, err := restarted.PurgeTrash(t.Context(), group)
			if original == "logs" {
				if n != 1 || err != nil {
					t.Fatal("unchanged log-only history became unrecoverable", err)
				}
				return
			}
			check()
			if n != 0 || !errors.Is(err, ErrTrashConflict) {
				t.Fatal("unproved replacement cleared on restart", n, err)
			}
			if err := os.Rename(dir, filepath.Join(t.TempDir(), "kept")); err != nil {
				t.Fatal(err)
			}
			if n, err := restarted.PurgeTrash(t.Context(), group); n != 1 || err != nil {
				t.Fatal("absent directory blocked retry", err)
			}
		})
	}
}

func TestTrashRestorePausesSynchronization(t *testing.T) {
	const version = 2
	for _, tc := range []struct{ name, flags string }{
		{"omitted", ""},
		{"false", `,"recovery_paused":false,"auto_repair_sync_paused":false`},
		{"true", `,"recovery_paused":true,"auto_repair_sync_paused":true`},
	} {
		t.Run(fmt.Sprintf("v%d/%s", version, tc.name), func(t *testing.T) {
			m, disk, vault := trashManager(t)
			defer m.cancel()
			raw := fmt.Appendf(nil, `{"version":%d,"jobs":[],"trash":[{
					"id":"group","email":"retained@example.test","deletedAt":"2026-11-01T00:00:00Z","state":"trashed",
					"jobs":[{"id":"retained","email":"retained@example.test","status":"completed","operation":"relogin",
						"last_operation_type":"automatic_relogin","result_saved":true,"auto_repair_pending_account_ids":[42],"auto_repair_backend":"local-fixture"%s}]
				}]}`, version, tc.flags)
			if err := disk.WriteBytes(t.Context(), "job-meta.json", raw); err != nil {
				t.Fatal(err)
			}
			if err := m.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			if n, err := m.RestoreTrash(t.Context(), []string{"group"}); n != 1 || err != nil {
				t.Fatal("expected successful restore", err)
			}
			check := func(m *Manager) {
				t.Helper()
				job, ok := m.Get("retained")
				if !ok || !job.ResultSaved || !slices.Equal(job.AutoRepairPendingAccountIDs, []int{42}) || m.QueuePosition(job.ID) != 0 {
					t.Fatal("restored history or pending receipt was lost or replayed")
				}
				if !errors.Is(m.CheckAutoRepair(job), ErrAutoRepairSuperseded) || !job.RecoveryPaused || !job.AutoRepairSyncPaused {
					t.Fatal("the old transfer remained eligible after restoration")
				}
			}
			check(m)
			restarted := NewManager(t.Context(), 1, disk, nil)
			defer restarted.cancel()
			restarted.SetCredentialStore(vault)
			if err := restarted.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			check(restarted)
			job, err := restarted.QueueOperation("retained", "relogin", nil)
			if err != nil || job.RecoveryPaused || job.AutoRepairSyncPaused || restarted.QueuePosition("retained") != 1 {
				t.Fatal("new explicit operation did not release the pause", err)
			}
		})
	}
}

func TestTrashLogOnlyDirectoryRequiresOriginalEvidenceBeforeAction(t *testing.T) {
	for _, action := range []string{"restore", "purge"} {
		for _, replacement := range []string{"anonymous", "different-logs", "shared-legacy", "legacy-only", "unchanged"} {
			t.Run(action+"/"+replacement, func(t *testing.T) {
				m, disk, _ := trashManager(t)
				defer m.cancel()
				const id = "original"
				if _, err := m.Submit(Spec{ID: id, Email: id + "@example.test", ImportOnly: true}); err != nil {
					t.Fatal(err)
				}
				const common = "synthetic historical message"
				m.mu.Lock()
				if replacement == "legacy-only" {
					m.jobs[id].LogEntries, m.jobs[id].Logs = nil, nil
				}
				m.jobs[id].Logs = append(m.jobs[id].Logs, common)
				m.mu.Unlock()
				e := trashOne(t, m, id)
				archive := filepath.Join(disk.Path(id), "operation-logs")
				if files, err := os.ReadDir(archive); err != nil || len(files) == 0 || len(e.Jobs[0].Logs)+len(e.Jobs[0].LogEntries) == 0 {
					t.Fatal("fixture must have archived retained logs", err)
				}
				var check func()
				original := filepath.Join(t.TempDir(), "original")
				if replacement != "unchanged" && replacement != "legacy-only" {
					if err := os.Rename(disk.Path(id), original); err != nil {
						t.Fatal(err)
					}
					dir := disk.Path(id)
					if replacement == "different-logs" || replacement == "shared-legacy" {
						dir = archive
					}
					if err := os.MkdirAll(dir, 0700); err != nil {
						t.Fatal(err)
					}
					if replacement == "shared-legacy" {
						if len(e.Jobs[0].LogEntries) == 0 {
							t.Fatal("missing structured evidence")
						}
						name := logName(archivedLogRecord{Text: common})
						if err := os.Rename(filepath.Join(original, "operation-logs", name), filepath.Join(dir, name)); err != nil {
							t.Fatal(err)
						}
					}
					check = putDirectorySentinel(t, filepath.Join(dir, "other"))
				}
				restarted := NewManager(t.Context(), 1, disk, nil)
				defer restarted.cancel()
				if err := restarted.Restore(t.Context()); err != nil {
					t.Fatal(err)
				}
				calls := 0
				restarted.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { calls++; return nil })
				restarted.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
				run := restarted.RestoreTrash
				if action == "purge" {
					run = restarted.PurgeTrash
				}
				ids := []string{e.ID}
				if check != nil {
					n, err := run(t.Context(), ids)
					check()
					if n != 0 || !errors.Is(err, ErrTrashConflict) || calls != 0 {
						t.Fatal("unknown ownership admitted", n, err, calls)
					}
					if row, ok := restarted.GetTrash(e.ID); !ok || row.State != TrashStateTrashed || row.PurgeStartedAt != nil {
						t.Fatal("rejected action became irreversible")
					}
					displaced := filepath.Join(t.TempDir(), "other")
					if err := os.Rename(disk.Path(id), displaced); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(original, disk.Path(id)); err != nil {
						t.Fatal(err)
					}
					if replacement == "shared-legacy" {
						// The structured events and owner are back, but this
						// unpaired legacy line is still in the other archive.
						if n, err := run(t.Context(), ids); n != 0 || !errors.Is(err, ErrTrashConflict) || calls != 0 {
							t.Fatal("missing legacy line was ignored", n, err, calls)
						}
						name := logName(archivedLogRecord{Text: common})
						if err := os.Rename(filepath.Join(displaced, "operation-logs", name), filepath.Join(archive, name)); err != nil {
							t.Fatal(err)
						}
					}
				}
				if n, err := run(t.Context(), ids); n != 1 || err != nil || calls != map[string]int{"restore": 0, "purge": 1}[action] {
					t.Fatal("original logs blocked", n, err, calls)
				}
			})
		}
	}
}

func TestTrashMarkerPublicationAndInterruptedRemoval(t *testing.T) {
	for _, phase := range []string{"rejected", "unconfirmed", "removed", "removed-in-hook", "damaged"} {
		t.Run(phase, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			if err := disk.WriteBytes(t.Context(), "job-meta.json", trashStateDocument(2, `"state":"trashed"`)); err != nil {
				t.Fatal(err)
			}
			dir := disk.Path("retained")
			if err := os.MkdirAll(filepath.Join(dir, "operation-logs"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := m.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			entry, ok := m.GetTrash("group")
			if !ok || len(entry.Jobs) != 1 {
				t.Fatal("missing retained job")
			}
			if err := createDirectoryWitness(filepath.Join(dir, "operation-logs", logOwnerName), entry.Jobs[0].archiveOwner(), nil); err != nil {
				t.Fatal(err)
			}
			check := putDirectorySentinel(t, filepath.Join(dir, "operation-logs", "history"))
			m.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
			var marker string
			writes, hooks := 0, 0
			m.metadataWriter = func(ctx context.Context, name string, value any) error {
				writes++
				if writes == 1 {
					marker = purgeMarkerPath(disk.Root, m.trash["group"], "retained")
					info, err := os.Lstat(marker)
					if err != nil || info.Size() != int64(len(purgeMarkerContents)) || !info.Mode().IsRegular() {
						t.Fatal("missing private proof before publishing purge", err)
					}
					if phase == "rejected" {
						return errors.New("synthetic rejection")
					}
				}
				if err := disk.WriteJSON(ctx, name, value); err != nil {
					return err
				}
				if writes == 1 && phase == "unconfirmed" {
					return store.ErrDurabilityUncertain
				}
				return nil
			}
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error {
				hooks++
				if phase == "removed-in-hook" {
					if err := os.Remove(marker); err != nil {
						t.Fatal(err)
					}
					return nil
				}
				return ErrTrashBusy
			})
			ids := []string{"group"}
			n, err := m.PurgeTrash(t.Context(), ids)
			if n != 0 || err == nil || marker == "" {
				t.Fatal("unexpected completion", n, err)
			}
			check()
			switch phase {
			case "rejected":
				if hooks != 0 || writes != 1 || !errors.Is(err, ErrTrashPersistence) {
					t.Fatal("rejected marker started cleanup", hooks, writes, err)
				}
				if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("rejected marker left a witness", err)
				}
				m.metadataWriter = nil
				if n, err := m.RestoreTrash(t.Context(), ids); n != 1 || err != nil {
					t.Fatal("rejected marker blocked restoration", err)
				}
				return
			case "unconfirmed":
				if hooks != 0 || writes != 1 || !errors.Is(err, ErrTrashUncertain) {
					t.Fatal("uncertain marker started cleanup", hooks, writes, err)
				}
			case "removed":
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
			case "removed-in-hook":
				if !errors.Is(err, ErrTrashConflict) {
					t.Fatal("missing marker escaped recheck", err)
				}
			case "damaged":
				if err := os.WriteFile(marker, []byte("unexpected"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			restarted := NewManager(t.Context(), 1, disk, nil)
			defer restarted.cancel()
			if err := restarted.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			restarted.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
			retries := 0
			restarted.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { retries++; return nil })
			if _, err := restarted.RestoreTrash(t.Context(), ids); !errors.Is(err, ErrTrashPurging) {
				t.Fatal("irreversible record was restored", err)
			}
			if phase != "unconfirmed" {
				if n, err := restarted.PurgeTrash(t.Context(), ids); n != 0 || !errors.Is(err, ErrTrashConflict) || retries != 0 {
					t.Fatal("damaged or missing marker permitted deletion", n, err, retries)
				}
				check()
				if err := os.Rename(dir, filepath.Join(t.TempDir(), "kept")); err != nil {
					t.Fatal(err)
				}
			}
			if n, err := restarted.PurgeTrash(t.Context(), ids); n != 1 || err != nil || retries != 1 {
				t.Fatal("verified restart could not continue", n, err, retries)
			}
		})
	}
}

func TestTrashLegacyMarkerNeverAdoptsExistingFileOrAnotherGroup(t *testing.T) {
	for _, previous := range []string{"collision", "other-group", "other-id", "other-time"} {
		t.Run(previous, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			fields := `"state":"purging","purgeStartedAt":"2026-11-02T00:00:00Z"`
			if previous != "collision" {
				fields += `,"purgeDirectoryReview":["retained"]`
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
			entry, _ := m.GetTrash("group")
			id := "retained"
			switch previous {
			case "other-group":
				entry.ID = "other"
			case "other-id":
				id = "other"
			case "other-time":
				entry.DeletedAt = entry.DeletedAt.Add(1)
			}
			path := filepath.Join(dir, filepath.Base(purgeMarkerPath(disk.Root, entry, id)))
			data := []byte(purgeMarkerContents)
			if previous == "collision" {
				data = nil
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			m.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
			hooks := 0
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { hooks++; return nil })
			if n, err := m.PurgeTrash(t.Context(), []string{"group"}); n != 0 || err == nil || hooks != 0 {
				t.Fatal("unbound proof admitted", n, err, hooks)
			}
			if after, err := os.Lstat(path); err != nil || !os.SameFile(before, after) {
				t.Fatal("existing proof overwritten", err)
			}
		})
	}
}

func TestTrashPurgeDiscoveryPublicationStopsAtFirstStorageFailure(t *testing.T) {
	for _, phase := range []string{"rejected", "unconfirmed"} {
		t.Run(phase, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			const email = "retained@example.test"
			if _, err := m.Submit(Spec{ID: "retained", Email: email, ImportOnly: true}); err != nil {
				t.Fatal(err)
			}
			group := trashOne(t, m, "retained")
			discoveryFixture(t, disk.Root, "additional", email, StatusImported, false, false)
			m.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
			hooks, writes := 0, 0
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { hooks++; return nil })
			m.metadataWriter = func(ctx context.Context, name string, value any) error {
				writes++
				if writes == 2 && phase == "rejected" {
					return errors.New("synthetic discovery rejection")
				}
				if err := disk.WriteJSON(ctx, name, value); err != nil {
					return err
				}
				if writes == 2 {
					return store.ErrDurabilityUncertain
				}
				return nil
			}
			ids := []string{group.ID}
			result, err := m.PurgeTrashWithResult(t.Context(), ids)
			want := ErrTrashPersistence
			if phase == "unconfirmed" {
				want = ErrTrashUncertain
			}
			if !errors.Is(err, want) || result.Count != 0 || !result.PurgePending || hooks != 0 || writes != 2 {
				t.Fatal("discovery commit replayed or cleanup started", writes, hooks, result.Count, err)
			}
			for _, id := range []string{"retained", "additional"} {
				if _, err := os.Stat(disk.Path(id)); err != nil {
					t.Fatal("discovery deleted unconfirmed data", err)
				}
			}
			restarted := NewManager(t.Context(), 1, disk, nil)
			defer restarted.cancel()
			if err := restarted.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			restarted.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
			restarted.SetTrashPurgeHook(func(_ context.Context, e *TrashEntry) error {
				hooks++
				if len(e.Jobs) != 2 {
					t.Fatal("unindexed history missing on retry")
				}
				return nil
			})
			if n, err := restarted.PurgeTrash(t.Context(), ids); n != 1 || err != nil || hooks != 1 {
				t.Fatal("explicit retry could not finish", n, err, hooks)
			}
		})
	}
}
