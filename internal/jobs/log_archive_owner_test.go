package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/store"
)

// Keep a unique older record outside both identical summaries. Admitting the
// current tail alone must never authorize a different archive.
func TestLogArchiveOwnershipSurvivesMoveAndRestart(t *testing.T) {
	for _, mode := range []string{"before-move", "during-pause", "mixed-text", "subset", "same-text", "same-events", "no-summary", "no-directory", "identified", "hook", "unchanged"} {
		t.Run(mode, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			m.SetAccountOperationLease(availableTrashLease)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			identified := mode == "identified" || mode == "hook"
			var groups []string
			before := mode == "before-move" || mode == "during-pause"
			for _, id := range []string{"a", "b"} {
				_, err := m.Submit(Spec{ID: id, Email: id + "@example.test", ImportOnly: true})
				must(err)
				if identified {
					must(os.MkdirAll(disk.Path(id), 0700))
					discoveryFixture(t, disk.Root, id, id+"@example.test", StatusImported, false, false)
				}
				m.mu.Lock()
				job := m.jobs[id]
				if id == "b" {
					older := *job
					older.Logs, older.LogEntries = []string{"retained only by B"}, nil
					err = m.archiveRetainedLogsLocked(&older)
				}
				job.LogEntries = nil
				job.Logs = []string{"shared"}
				switch mode {
				case "mixed-text":
					job.LogEntries = []LogEntry{{Message: "shared"}}
					job.Logs = []string{"different " + id}
				case "subset":
					if id == "b" {
						job.Logs = append(job.Logs, "only b")
					}
				case "same-events":
					job.Logs = nil
					job.LogEntries = []LogEntry{{Message: "shared"}}
				case "no-summary", "no-directory":
					job.Logs = nil
				}
				m.mu.Unlock()
				must(err)
				if mode == "no-summary" {
					must(os.MkdirAll(filepath.Join(disk.Path(id), "operation-logs"), 0700))
				}
				if id == "b" || !before {
					groups = append(groups, trashOne(t, m, id).ID)
				}
			}
			pathA, pathB := disk.Path("a"), disk.Path("b")
			if identified {
				pathA, pathB = filepath.Join(pathA, "operation-logs"), filepath.Join(pathB, "operation-logs")
			}
			original := filepath.Join(t.TempDir(), "saved")
			exists := !before && mode != "no-directory"
			swap := func() {
				if exists {
					must(os.Rename(pathA, original))
				}
				must(os.Rename(pathB, pathA))
			}
			undo := func() {
				must(os.Rename(pathA, pathB))
				if exists {
					must(os.Rename(original, pathA))
				}
			}
			if mode == "during-pause" {
				m.SetTrashPauseHook(func(context.Context, []*Job) error { swap(); return nil })
			} else if mode != "unchanged" && mode != "hook" {
				swap()
			}
			if before {
				if n, err := m.TrashAccounts(t.Context(), []string{"a"}); n != 0 || !errors.Is(err, ErrTrashConflict) {
					t.Errorf("foreign archive acquired on move: %d %v", n, err)
				}
				if _, ok := m.Get("a"); !ok {
					t.Fatal("move committed")
				}
				undo()
				m.SetTrashPauseHook(nil)
				trashOne(t, m, "a")
				return
			}
			fresh := NewManager(t.Context(), 1, disk, nil)
			defer fresh.cancel()
			fresh.SetAccountOperationLease(availableTrashLease)
			must(fresh.Restore(t.Context()))
			a, ok := fresh.GetTrash(groups[0])
			if !ok || !fresh.MatchesTrashJob(a.ID, a.Jobs[0]) || fresh.MatchesTrashJob(groups[1], a.Jobs[0]) || fresh.MatchesTrashJob(a.ID, nil) {
				t.Fatal("group identity lost")
			}
			hooks := 0
			fresh.SetTrashPurgeHook(func(context.Context, *TrashEntry) error {
				hooks++
				if mode == "hook" && hooks == 1 {
					swap()
				}
				return nil
			})
			if mode == "unchanged" {
				if n, err := fresh.PurgeTrash(t.Context(), groups); n != 2 || err != nil || hooks != 2 {
					t.Fatal("equal summaries rejected", n, err, hooks)
				}
				return
			}
			wantHooks := 0
			if mode == "hook" {
				wantHooks = 1
			} else {
				if page, err := fresh.ReadLogPage(t.Context(), a.Jobs[0], ""); err == nil || strings.Contains(page.Logs, "retained only by B") {
					t.Error("foreign history released")
				}
				if n, err := fresh.RestoreTrash(t.Context(), groups[:1]); n != 0 || !errors.Is(err, ErrTrashConflict) {
					t.Fatalf("foreign restore: %d %v", n, err)
				}
			}
			if n, err := fresh.PurgeTrash(t.Context(), groups[:1]); n != 0 || !errors.Is(err, ErrTrashConflict) || hooks != wantHooks {
				t.Fatalf("foreign removal: %d %v hooks=%d", n, err, hooks)
			}
			undo()
			b, ok := fresh.GetTrash(groups[1])
			if !ok {
				t.Fatal("lost group B")
			}
			page, err := fresh.ReadLogPage(t.Context(), b.Jobs[0], "")
			if err != nil || !strings.Contains(page.Logs, "retained only by B") {
				t.Fatal("original B history unavailable", err)
			}
			if n, err := fresh.PurgeTrash(t.Context(), groups); n != 2 || err != nil || hooks != wantHooks+2 {
				t.Fatal("after release", n, err, hooks)
			}
		})
	}
}

func TestLogPageCannotMergeReusedID(t *testing.T) {
	for _, email := range []string{"first@example.test", "other@example.test"} {
		t.Run(email, func(t *testing.T) {
			m, _, _ := trashManager(t)
			defer m.cancel()
			m.SetAccountOperationLease(availableTrashLease)
			move := func(address, text string, at time.Time) *TrashEntry {
				if _, err := m.Submit(Spec{ID: "same", Email: address, ImportOnly: true}); err != nil {
					t.Fatal(err)
				}
				m.mu.Lock()
				job := m.jobs["same"]
				job.Logs, job.LogEntries, job.CreatedAt = []string{text}, nil, at
				m.mu.Unlock()
				return trashOne(t, m, "same")
			}
			at := time.Unix(12, 123).UTC()
			a := move("first@example.test", "first page", at)
			if n, err := m.PurgeTrash(t.Context(), []string{a.ID}); n != 1 || err != nil {
				t.Fatal(n, err)
			}
			b := move(email, "other page", at.Add(time.Nanosecond))
			if m.MatchesTrashJob(a.ID, a.Jobs[0]) || m.MatchesTrashJob(b.ID, a.Jobs[0]) {
				t.Fatal("reused identity accepted")
			}
			page, err := m.ReadLogPage(t.Context(), a.Jobs[0], "")
			if err == nil || strings.Contains(page.Logs, "other page") {
				t.Fatal("read selected a new archive")
			}
			page, err = m.ReadLogPage(t.Context(), b.Jobs[0], "")
			if err != nil || !strings.Contains(page.Logs, "other page") || strings.Contains(page.Logs, "first page") {
				t.Fatal("current history lost")
			}
		})
	}
}

func TestLogArchiveCannotBeClaimedThroughAnotherEntryPoint(t *testing.T) {
	for _, mode := range []string{"submit", "import", "legacy-delete", "append"} {
		t.Run(mode, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			spec := Spec{ID: "active", Email: "retained@example.test", ImportOnly: true}
			var original *Job
			var err error
			if mode == "legacy-delete" || mode == "append" {
				original, err = m.Submit(spec)
				if err != nil {
					t.Fatal(err)
				}
			}
			other := &Job{ID: "different", Email: spec.Email, CreatedAt: time.Unix(10, 22).UTC(), Logs: []string{"other history"}}
			if err := m.archiveRetainedLogsLocked(other); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(disk.Path(other.ID), disk.Path(spec.ID)); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "submit", "import":
				spec.ImportOnly = mode == "import"
				if _, err := m.Submit(spec); err == nil {
					t.Error("reclaimed an existing archive on admission")
				}
			case "legacy-delete":
				if n, err := m.DeleteAccounts(t.Context(), []string{spec.ID}); n != 0 || !errors.Is(err, ErrTrashConflict) {
					t.Fatal("legacy delete discarded a different archive", n, err)
				}
			case "append":
				original.Logs = []string{"current history"}
				if err := m.archiveRetainedLogsLocked(original); !errors.Is(err, ErrTrashConflict) {
					t.Error("appended to foreign log directory", err)
				}
			}
			if err := os.Rename(disk.Path(spec.ID), disk.Path(other.ID)); err != nil {
				t.Fatal(err)
			}
			page, err := m.ReadLogPage(t.Context(), other, "")
			if err != nil || page.Logs != "other history" {
				t.Fatal("foreign history changed", err)
			}
		})
	}
}

// Neither matching log text nor a separately identified parent can confer
// ownership of a nonempty directory which lacks its own witness.
func TestLogArchiveUnmarkedContentsNeverEstablishOwnership(t *testing.T) {
	for _, mode := range []string{"read", "append", "identified-parent", "move", "delete", "submit", "import", "other-file"} {
		t.Run(mode, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			m.SetAccountOperationLease(availableTrashLease)
			spec := Spec{ID: "unbound", Email: "owner@example.test", ImportOnly: true}
			var job *Job
			if mode != "submit" && mode != "import" {
				var err error
				job, err = m.Submit(spec)
				if err != nil {
					t.Fatal(err)
				}
			}
			archive := filepath.Join(disk.Path(spec.ID), "operation-logs")
			if err := os.MkdirAll(archive, 0700); err != nil {
				t.Fatal(err)
			}
			rec := archivedLogRecord{Text: "unclaimed history"}
			switch mode {
			case "append", "move":
				for _, candidate := range logRecords(job) {
					rec = candidate
					break
				}
			case "identified-parent":
				discoveryFixture(t, disk.Root, spec.ID, spec.Email, StatusImported, false, false)
			}
			name := logName(rec)
			if mode == "other-file" {
				name = "unrelated"
			}
			if err := (&store.Store{Root: archive}).WriteJSON(t.Context(), name, rec); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "read", "other-file":
				if page, err := m.ReadLogPage(t.Context(), job, ""); !errors.Is(err, ErrTrashConflict) || page.Logs != "" || len(page.Entries) > 0 {
					t.Errorf("unclaimed directory admitted on read: %v", err)
				}
			case "append", "identified-parent":
				if err := m.archiveRetainedLogsLocked(job); !errors.Is(err, ErrTrashConflict) || job.logArchiveOrigin != nil {
					t.Errorf("unclaimed directory admitted on append: %v", err)
				}
			case "move":
				paused := false
				m.SetTrashPauseHook(func(context.Context, []*Job) error { paused = true; return nil })
				if n, err := m.TrashAccounts(t.Context(), []string{spec.ID}); n != 0 || !errors.Is(err, ErrTrashConflict) || paused {
					t.Errorf("unclaimed directory admitted before move: %v", err)
				}
			case "delete":
				if n, err := m.DeleteAccounts(t.Context(), []string{spec.ID}); n != 0 || !errors.Is(err, ErrTrashConflict) {
					t.Errorf("unclaimed directory admitted on delete: %v", err)
				}
			case "submit", "import":
				spec.ImportOnly = mode == "import"
				if _, err := m.Submit(spec); err == nil {
					t.Error("new account inherited an unclaimed directory")
				}
			}
			files, err := os.ReadDir(archive)
			if err != nil || len(files) != 1 || files[0].Name() != name {
				t.Error("unclaimed directory was changed")
			}
		})
	}
}

// Missing ownership must block access even before the aggregate contains
// an archive origin. Repair requires a valid witness for the same record.
func TestLogArchiveBindingCannotDowngradeAfterRestart(t *testing.T) {
	for _, mode := range []string{"missing", "damaged", "symlink", "unmarked-legacy", "incomplete-legacy", "bound-zero-created"} {
		t.Run(mode, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			m.SetAccountOperationLease(availableTrashLease)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const id = "retained"
			var group string
			var marker []byte
			dir := filepath.Join(disk.Path(id), "operation-logs")
			owner := filepath.Join(dir, logOwnerName)
			legacy := strings.HasSuffix(mode, "-legacy")
			if legacy {
				must(disk.WriteBytes(t.Context(), "job-meta.json", trashStateDocument(2, `"state":"trashed"`)))
				must(os.MkdirAll(dir, 0700))
				rec := archivedLogRecord{Text: "older record"}
				must((&store.Store{Root: dir}).WriteJSON(t.Context(), logName(rec), rec))
				if mode == "incomplete-legacy" {
					must(os.WriteFile(filepath.Join(dir, logName(rec)), []byte("{"), 0600))
				}
				group = "group"
			} else {
				_, err := m.Submit(Spec{ID: id, Email: "original@example.test", ImportOnly: true})
				must(err)
				if mode == "bound-zero-created" {
					m.mu.Lock()
					m.jobs[id].CreatedAt = time.Time{}
					m.mu.Unlock()
				}
				group = trashOne(t, m, id).ID
				marker, err = os.ReadFile(owner)
				must(err)
				if strings.Contains(string(marker), "original@example.test") {
					t.Fatal("owner included raw identity")
				}
				if mode != "bound-zero-created" {
					must(os.Remove(owner))
					switch mode {
					case "symlink":
						original := filepath.Join(t.TempDir(), "preserved")
						must(os.WriteFile(original, marker, 0600))
						if err := os.Symlink(original, owner); err != nil {
							t.Skip("symlink unavailable")
						}
					case "damaged":
						must(os.WriteFile(owner, marker[:7], 0600))
					}
				}
			}
			fresh := NewManager(t.Context(), 1, disk, nil)
			defer fresh.cancel()
			fresh.SetAccountOperationLease(availableTrashLease)
			must(fresh.Restore(t.Context()))
			e, ok := fresh.GetTrash(group)
			if !ok {
				t.Fatal("lost history")
			}
			hooks := 0
			fresh.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { hooks++; return nil })
			if mode != "bound-zero-created" {
				if _, err := fresh.ReadLogPage(t.Context(), e.Jobs[0], ""); err == nil {
					t.Error("invalid archive read as current")
				}
				for _, action := range []func(context.Context, []string) (int, error){fresh.RestoreTrash, fresh.PurgeTrash} {
					n, err := action(t.Context(), []string{group})
					if n != 0 || err == nil || hooks != 0 {
						t.Fatal("unproven archive accepted", n, err, hooks)
					}
				}
				if legacy {
					if _, err := os.Lstat(owner); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("unmarked logs were claimed during recovery")
					}
					if mode == "incomplete-legacy" {
						rec := archivedLogRecord{Text: "older record"}
						must((&store.Store{Root: dir}).WriteJSON(t.Context(), logName(rec), rec))
					}
					must(createDirectoryWitness(owner, e.Jobs[0].archiveOwner(), nil))
				} else {
					if mode != "missing" {
						must(os.Remove(owner))
					}
					must(os.WriteFile(owner, marker, 0600))
				}
			}
			page, err := fresh.ReadLogPage(t.Context(), e.Jobs[0], "")
			if err != nil || len(page.Entries) == 0 {
				t.Fatal("valid history refused", err)
			}
			if n, err := fresh.PurgeTrash(t.Context(), []string{group}); n != 1 || err != nil || hooks != 1 {
				t.Fatal("repaired archive refused", n, err, hooks)
			}
		})
	}
}

// The parent purge marker cannot bind a child directory after a restart.
// The only directory that can legitimately predate its own witness is empty.
func TestEmptyArchiveBindingAtPurgeCommit(t *testing.T) {
	for _, mode := range []string{"swap-after-busy", "swap-in-hook", "unchanged", "commit-rejected", "commit-uncertain"} {
		t.Run(mode, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			m.SetAccountOperationLease(availableTrashLease)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(disk.WriteBytes(t.Context(), "job-meta.json", trashStateDocument(2, `"state":"trashed"`)))
			archive := filepath.Join(disk.Path("retained"), "operation-logs")
			create := func(label string) string {
				must(os.MkdirAll(archive, 0700))
				d := &store.Store{Root: archive}
				r := archivedLogRecord{Text: label}
				must(d.WriteJSON(t.Context(), logName(r), r))
				return d.Path(logName(r))
			}
			must(os.MkdirAll(archive, 0700))
			must(m.Restore(t.Context()))
			old := filepath.Join(t.TempDir(), "original")
			var other string
			swap := func() { must(os.Rename(archive, old)); other = create("foreign record") }
			if strings.HasPrefix(mode, "commit-") {
				m.metadataWriter = func(ctx context.Context, name string, v any) error {
					if mode == "commit-rejected" {
						return errors.New("synthetic rejection")
					}
					must(disk.WriteJSON(ctx, name, v))
					return store.ErrDurabilityUncertain
				}
			}
			hooks := 0
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error {
				hooks++
				if mode == "swap-in-hook" {
					swap()
				}
				return ErrTrashBusy
			})
			ids := []string{"group"}
			n, err := m.PurgeTrash(t.Context(), ids)
			if n != 0 || err == nil {
				t.Fatal("unexpected first receipt", n, err)
			}
			if mode == "commit-rejected" {
				if !errors.Is(err, ErrTrashPersistence) || hooks != 0 {
					t.Fatal("failure did not roll back", hooks, err)
				}
				e, _ := m.GetTrash("group")
				if e.State != TrashStateTrashed || e.Jobs[0].logArchiveOrigin != nil {
					t.Fatal("candidate binding committed without root")
				}
				if _, err := os.Lstat(filepath.Join(archive, logOwnerName)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("rejected witness retained")
				}
			} else if mode == "commit-uncertain" {
				if !errors.Is(err, ErrTrashUncertain) || hooks != 0 {
					t.Fatal("unverified root entered cleanup", hooks, err)
				}
				swap()
			} else {
				if !errors.Is(err, ErrTrashBusy) || hooks != 1 {
					t.Fatal("busy gate", err, hooks)
				}
				if mode == "swap-after-busy" {
					swap()
				}
			}
			fresh := NewManager(t.Context(), 1, disk, nil)
			defer fresh.cancel()
			fresh.SetAccountOperationLease(availableTrashLease)
			must(fresh.Restore(t.Context()))
			e, _ := fresh.GetTrash("group")
			hooks = 0
			fresh.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { hooks++; return nil })
			if other != "" {
				if page, err := fresh.ReadLogPage(t.Context(), e.Jobs[0], ""); err == nil || strings.Contains(page.Logs, "foreign record") {
					t.Error("restarted history mixed owners")
				}
				if n, err := fresh.PurgeTrash(t.Context(), ids); n != 0 || !errors.Is(err, ErrTrashConflict) || hooks != 0 {
					t.Fatal("restarted removal of foreign child", n, err, hooks)
				}
				_, err := os.Lstat(other)
				must(err)
				must(os.Rename(archive, filepath.Join(t.TempDir(), "preserved")))
				must(os.Rename(old, archive))
			}
			if n, err := fresh.PurgeTrash(t.Context(), ids); n != 1 || err != nil || hooks != 1 {
				t.Fatal("original archive stayed blocked", n, err, hooks)
			}
		})
	}
}

func TestDiscoveredArchiveRetainsOriginAcrossPurgeRetry(t *testing.T) {
	for _, mode := range []string{"created", "zero", "changed"} {
		t.Run(mode, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			m.SetAccountOperationLease(availableTrashLease)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const email = "owner@example.test"
			_, err := m.Submit(Spec{ID: "first", Email: email, ImportOnly: true})
			must(err)
			e := trashOne(t, m, "first")
			j := &Job{ID: "additional", Email: email, Logs: []string{"same history"}}
			if mode != "zero" {
				j.CreatedAt = time.Unix(1234, 99).UTC()
			}
			must(m.archiveRetainedLogsLocked(j))
			d := &store.Store{Root: disk.Path(j.ID)}
			if mode == "changed" {
				j.CreatedAt = j.CreatedAt.Add(time.Nanosecond)
				j.logArchiveOrigin = nil
			}
			must(d.WriteJSON(t.Context(), "job-meta.json", jobMetadataFixture(jobMetadata(j))))
			hooks := 0
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { hooks++; return ErrTrashBusy })
			ids := []string{e.ID}
			n, err := m.PurgeTrash(t.Context(), ids)
			if mode == "changed" {
				if n != 0 || hooks != 0 || !errors.Is(err, ErrTrashConflict) {
					t.Fatal("changed ownership adopted", n, hooks, err)
				}
				return
			}
			if n != 0 || hooks != 1 || !errors.Is(err, ErrTrashBusy) {
				t.Fatal("matching bound archive refused", n, hooks, err)
			}
			fresh := NewManager(t.Context(), 1, disk, nil)
			defer fresh.cancel()
			fresh.SetAccountOperationLease(availableTrashLease)
			must(fresh.Restore(t.Context()))
			if !fresh.MatchesTrashJob(e.ID, j) {
				t.Fatal("additional archive origin not persisted")
			}
			if n, err = fresh.PurgeTrash(t.Context(), ids); n != 1 || err != nil {
				t.Fatal("matching additional history was not resumable", n, err)
			}
		})
	}
}

func TestMoveRetainsEmptyArchiveAcrossPause(t *testing.T) {
	for _, mode := range []string{
		"swapped", "appeared", "swapped-worker", "appeared-worker", "removed-worker",
		"swapped-cancel", "appeared-cancel", "worker-then-swapped", "created-by-worker", "bound-by-worker", "unchanged",
	} {
		t.Run(mode, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			m.SetAccountOperationLease(availableTrashLease)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const id = "active"
			const email = "selected@example.test"
			_, err := m.Submit(Spec{ID: id, Email: email, ImportOnly: true})
			must(err)
			must(os.MkdirAll(disk.Path(id), 0700))
			discoveryFixture(t, disk.Root, id, email, StatusImported, false, false)
			archive := filepath.Join(disk.Path(id), "operation-logs")
			before := filepath.Join(t.TempDir(), "original")
			write := func(text string) {
				must(os.MkdirAll(archive, 0700))
				rec := archivedLogRecord{Text: text}
				must((&store.Store{Root: archive}).WriteJSON(t.Context(), logName(rec), rec))
			}
			swapped := strings.HasPrefix(mode, "swapped") || mode == "worker-then-swapped"
			appeared := strings.HasPrefix(mode, "appeared")
			canceled := strings.HasSuffix(mode, "-cancel")
			if swapped || mode == "removed-worker" || mode == "unchanged" || mode == "bound-by-worker" {
				must(os.MkdirAll(archive, 0700))
			}
			if canceled {
				// Appending the cancellation would also archive an overflow
				// through a copy of the job, before the final move check.
				m.mu.Lock()
				job := m.jobs[id]
				job.Status, job.Logs, job.LogEntries = StatusQueued, nil, make([]LogEntry, 200)
				for i := range job.LogEntries {
					job.LogEntries[i] = LogEntry{At: time.Unix(100, int64(i)).UTC(), Message: "earlier event"}
				}
				m.mu.Unlock()
			}
			worker := func() error {
				m.mu.Lock()
				defer m.mu.Unlock()
				return m.archiveRetainedLogsLocked(m.jobs[id])
			}
			m.SetTrashPauseHook(func(context.Context, []*Job) error {
				if mode == "created-by-worker" || mode == "bound-by-worker" || mode == "worker-then-swapped" {
					must(worker())
				}
				if swapped || mode == "removed-worker" {
					must(os.Rename(archive, before))
				}
				if swapped || appeared {
					write("older B")
				}
				if mode == "worker-then-swapped" {
					// A matching binding on a different directory must not
					// bypass the identity already observed by the worker.
					b, err := os.ReadFile(filepath.Join(before, logOwnerName))
					must(err)
					must(os.WriteFile(filepath.Join(archive, logOwnerName), b, 0600))
				}
				if mode == "swapped-worker" || mode == "appeared-worker" || mode == "removed-worker" {
					if workerErr := worker(); !errors.Is(workerErr, ErrTrashConflict) {
						t.Errorf("worker archived to a changed directory: %v", workerErr)
					}
				}
				return nil
			})
			n, err := m.TrashAccounts(t.Context(), []string{id})
			if swapped || appeared || mode == "removed-worker" {
				if n != 0 || !errors.Is(err, ErrTrashConflict) {
					t.Error("unowned archive moved", n, err)
				}
				if mode == "removed-worker" {
					if _, err := os.Lstat(archive); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("missing original was recreated")
					}
				} else {
					files, err := os.ReadDir(archive)
					must(err)
					want := 1
					if mode == "worker-then-swapped" {
						want++
					}
					if len(files) != want || files[0].Name() != logName(archivedLogRecord{Text: "older B"}) {
						t.Fatalf("foreign archive changed, %d files", len(files))
					}
					must(os.Rename(archive, filepath.Join(t.TempDir(), "preserved")))
				}
				if job, ok := m.Get(id); !ok || canceled && (job.Status != StatusQueued || len(job.LogEntries) != 200) {
					t.Fatal("changed directory did not prevent cancellation")
				}
				if swapped || mode == "removed-worker" {
					must(os.Rename(before, archive))
				}
				m.SetTrashPauseHook(nil)
				n, err = m.TrashAccounts(t.Context(), []string{id})
			}
			if n != 1 || err != nil {
				t.Fatal("correct owner blocked", n, err)
			}
		})
	}
}

func TestMoveArchiveGatesKeepOverlappingGroupsIndependent(t *testing.T) {
	m, disk, _ := trashManager(t)
	defer m.cancel()
	for _, id := range []string{"first", "sibling", "other"} {
		email := "selected@example.test"
		if id == "other" {
			email = "other@example.test"
		}
		if _, err := m.Submit(Spec{ID: id, Email: email, ImportOnly: true}); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(disk.Path("sibling"), "operation-logs")
	m.SetTrashPauseHook(func(ctx context.Context, _ []*Job) error {
		// Finish a different move during this pause. Its release must
		// not release the original email's historical jobs.
		m.SetTrashPauseHook(nil)
		if n, err := m.TrashAccounts(ctx, []string{"other"}); n != 1 || err != nil {
			t.Fatal("unrelated move blocked", n, err)
		}
		if err := os.MkdirAll(archive, 0700); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		// A structured overflow archives only the oldest entry via a
		// copy of the job. Both copies must use the original gate.
		overflow := func(id string) error {
			snapshot := *m.jobs[id]
			snapshot.Logs, snapshot.LogEntries = nil, make([]LogEntry, 201)
			for i := range snapshot.LogEntries {
				snapshot.LogEntries[i] = LogEntry{At: time.Unix(100, int64(i)).UTC(), Message: "earlier event"}
			}
			return m.archiveOverflowLogsLocked(&snapshot)
		}
		if err := overflow("first"); err != nil {
			t.Fatal("legitimate worker blocked", err)
		}
		return overflow("sibling")
	})
	if n, err := m.TrashAccounts(t.Context(), []string{"first"}); n != 0 || !errors.Is(err, ErrTrashConflict) {
		t.Fatal("historical job adopted an unowned directory", n, err)
	}
	if files, err := os.ReadDir(archive); err != nil || len(files) != 0 {
		t.Fatal("foreign directory was written", err)
	}
	if err := os.Rename(archive, filepath.Join(t.TempDir(), "preserved")); err != nil {
		t.Fatal(err)
	}
	if n, err := m.TrashAccounts(t.Context(), []string{"sibling"}); n != 1 || err != nil {
		t.Fatal("repaired group remained blocked", n, err)
	}
	if len(m.trashArchives) != 0 {
		t.Fatal("completed groups retained temporary archive checks")
	}
}

func TestRestoreLogOwnerAfterInterruptedPurge(t *testing.T) {
	for _, mode := range []string{"owner", "owner-and-marker", "rejected", "empty"} {
		t.Run(mode, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const id = "retained"
			must(disk.WriteBytes(t.Context(), "job-meta.json", trashStateDocument(2, `"state":"trashed"`)))
			archive := filepath.Join(disk.Path(id), "operation-logs")
			must(os.MkdirAll(archive, 0700))
			rec := archivedLogRecord{Text: "original retained record"}
			must(m.Restore(t.Context()))
			group, ok := m.GetTrash("group")
			if !ok || !group.Jobs[0].CreatedAt.IsZero() || group.Jobs[0].logArchiveOrigin != nil {
				t.Fatal("expected history without a published archive origin")
			}
			// Stop after the witnesses, before publishing purging in the root.
			if mode != "empty" {
				must(createDirectoryWitness(filepath.Join(archive, logOwnerName), group.Jobs[0].archiveOwner(), nil))
				must((&store.Store{Root: archive}).WriteJSON(t.Context(), logName(rec), rec))
			}
			if mode == "owner-and-marker" {
				must(createDirectoryWitness(purgeMarkerPath(disk.Root, group, id), purgeMarkerContents, nil))
			}
			fresh := NewManager(t.Context(), 1, disk, nil)
			defer fresh.cancel()
			must(fresh.Restore(t.Context()))
			if mode == "rejected" {
				fresh.metadataWriter = func(context.Context, string, any) error { return errors.New("synthetic rejection") }
				n, err := fresh.RestoreTrash(t.Context(), []string{group.ID})
				rejected, ok := fresh.GetTrash(group.ID)
				if n != 0 || !errors.Is(err, ErrTrashPersistence) || !ok || rejected.Jobs[0].logArchiveOrigin != nil {
					t.Fatal("uncommitted binding survived rollback", n, err)
				}
				fresh.metadataWriter = nil
			}
			if n, err := fresh.RestoreTrash(t.Context(), []string{group.ID}); n != 1 || err != nil {
				t.Fatal(n, err)
			}
			// Simulate a later explicit resume with no additional archived
			// events. Startup fills a missing CreatedAt on active histories.
			fresh.mu.Lock()
			fresh.jobs[id].RecoveryPaused = false
			err := fresh.persistLocked()
			fresh.mu.Unlock()
			must(err)
			restarted := NewManager(t.Context(), 1, disk, nil)
			defer restarted.cancel()
			must(restarted.Restore(t.Context()))
			j, ok := restarted.Get(id)
			if !ok || j.CreatedAt.IsZero() {
				t.Fatal("expected startup to fill the creation time")
			}
			page, err := restarted.ReadLogPage(t.Context(), j, "")
			if mode == "empty" {
				if j.logArchiveOrigin != nil || err != nil || strings.Contains(page.Logs, rec.Text) {
					t.Fatal("empty directory gained an owner or invented history", err)
				}
			} else if err != nil || !strings.Contains(page.Logs, rec.Text) {
				t.Fatal("lost verified history after restart", err)
			}
		})
	}
}
