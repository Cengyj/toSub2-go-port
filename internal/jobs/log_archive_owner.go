package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// The witness travels with the archive. A directory name, a parent result
// and a set of identical log messages cannot identify the archive's owner.
const logOwnerName = "owner-v1"

// A history with an empty summary can still have archived events. Remember
// the expected owner even when no directory exists at the time of the move.
func (m *Manager) archiveTrashHistoryLocked(ctx context.Context, j *Job) error {
	if m.store == nil {
		return nil
	}
	if len(j.Logs)+len(j.LogEntries) != 0 {
		return m.archiveRetainedLogsLocked(j, ctx)
	}
	dir, err := m.logDirectory(j.ID, false)
	if errors.Is(err, os.ErrNotExist) {
		if m.trashArchives[j.ID].info != nil {
			return ErrTrashConflict
		}
		j.rememberArchiveOwner()
		return nil
	}
	if err != nil {
		return err
	}
	return m.bindLogArchive(ctx, j, dir, false)
}

func (j *Job) archiveOwner() string {
	created := j.CreatedAt
	if j.logArchiveOrigin != nil {
		created = *j.logArchiveOrigin
	}
	return "tosub2 log archive v1\n" + j.recordVersionAt(created) + "\n"
}

func (j *Job) rememberArchiveOwner() {
	if j.logArchiveOrigin == nil {
		at := j.CreatedAt.UTC()
		j.logArchiveOrigin = &at
	}
}

// A crash may leave a durable archive witness before the purging transaction
// has published its origin. Preserve the verified time (including zero) on
// the restore candidate only. A later active restart may fill in CreatedAt.
func (m *Manager) restoredArchiveJob(j *Job) (*Job, error) {
	if j.logArchiveOrigin != nil {
		return j, nil
	}
	s, err := m.inspectLogArchive(j)
	if err != nil || !s.bound {
		return j, err
	}
	path := filepath.Join(m.store.Root, j.ID, "operation-logs", logOwnerName)
	if err := checkDirectoryWitness(path, j.archiveOwner(), true); err != nil {
		return nil, err
	}
	candidate := *j
	candidate.rememberArchiveOwner()
	return &candidate, nil
}

// Capture both the directory itself and the binding. In particular a hook
// can replace just operation-logs while leaving a correctly identified
// parent directory intact.
type logArchiveSnapshot struct {
	info  os.FileInfo
	bound bool
}

func (m *Manager) inspectLogArchive(j *Job) (logArchiveSnapshot, error) {
	var s logArchiveSnapshot
	dir, err := m.logDirectory(j.ID, false)
	if errors.Is(err, os.ErrNotExist) || err == nil && dir == "" {
		return s, nil
	}
	if err != nil {
		return s, TrashCleanupFailure(ErrTrashInspection, err)
	}
	s.info, err = os.Lstat(dir)
	if err != nil {
		return s, TrashCleanupFailure(ErrTrashInspection, err)
	}
	if !s.info.IsDir() || s.info.Mode()&os.ModeSymlink != 0 {
		return s, ErrTrashConflict
	}
	path := filepath.Join(dir, logOwnerName)
	_, err = os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && j.logArchiveOrigin == nil {
		if err := checkEmptyLogArchive(context.Background(), dir); err != nil {
			return s, err
		}
		return s, s.verifyDirectory(dir)
	}
	if err = checkDirectoryWitness(path, j.archiveOwner(), false); err != nil {
		return s, err
	}
	s.bound = true
	return s, nil
}

func (s logArchiveSnapshot) verify(m *Manager, job *Job) error {
	current, err := m.inspectLogArchive(job)
	if err != nil {
		return err
	}
	if !s.same(current) {
		return ErrTrashConflict
	}
	return nil
}

func (s logArchiveSnapshot) verifyDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return TrashCleanupFailure(ErrTrashInspection, err)
	}
	if err != nil || s.info == nil || !os.SameFile(s.info, info) {
		return ErrTrashConflict
	}
	return nil
}

func (m *Manager) retainLogArchive(ctx context.Context, j *Job, dir *accountDirectory) error {
	if dir.info == nil {
		return nil
	}
	s, err := m.inspectLogArchive(j)
	if err != nil {
		return err
	}
	dir.verifyArchive = func() error { return s.verify(m, j) }
	return ctx.Err()
}

// A crash between Mkdir and the exclusive owner write can leave an empty
// directory. Every record must follow that write, even when a copy of the
// same event is still in the account summary.
func checkEmptyLogArchive(ctx context.Context, dir string) error {
	return walkDirectoryNames(ctx, dir, func(string) error { return ErrTrashConflict })
}

// Check again at first publication. The caller may have released its lock
// since inspection, or the directory may have appeared during a trash hook.
func (s logArchiveSnapshot) createOwner(ctx context.Context, dir string, j *Job, created *[]createdPurgeMarker) error {
	if s.info == nil {
		info, err := os.Lstat(dir)
		if err != nil {
			return TrashCleanupFailure(ErrTrashInspection, err)
		}
		if !info.IsDir() {
			return ErrTrashConflict
		}
		s.info = info
	}
	if err := checkEmptyLogArchive(ctx, dir); err != nil {
		return err
	}
	if err := s.verifyDirectory(dir); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return createDirectoryWitness(filepath.Join(dir, logOwnerName), j.archiveOwner(), created)
}

func (m *Manager) bindLogArchive(ctx context.Context, j *Job, dir string, created bool) error {
	archive, moving := m.trashArchives[j.ID]
	if moving {
		if created {
			// Only the successful exclusive creator may establish the
			// identity of a directory that was absent on admission.
			info, err := os.Lstat(dir)
			if err != nil {
				return TrashCleanupFailure(ErrTrashInspection, err)
			}
			if archive.info != nil || !info.IsDir() {
				return ErrTrashConflict
			}
			archive.info = info
		} else if err := archive.verify(m, j); err != nil {
			return err
		}
	}
	path := filepath.Join(dir, logOwnerName)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if moving && !archive.bound {
			return ErrTrashConflict
		}
		// A previous create can have stopped before its sync or before
		// publication of the aggregate. Reconfirm it without overwriting it.
		if err := checkDirectoryWitness(path, j.archiveOwner(), j.logArchiveOrigin == nil); err != nil {
			return err
		}
		j.rememberArchiveOwner()
		return nil
	}
	if !created && (j.logArchiveOrigin != nil || archive.bound) {
		return ErrTrashConflict
	}
	if err := archive.createOwner(ctx, dir, j, nil); err != nil {
		return err
	}
	j.rememberArchiveOwner()
	if moving {
		archive.bound = true
		m.trashArchives[j.ID] = archive
		return archive.verify(m, j)
	}
	return nil
}

func (s logArchiveSnapshot) same(other logArchiveSnapshot) bool {
	return s.bound == other.bound && (s.info == nil && other.info == nil ||
		s.info != nil && other.info != nil && os.SameFile(s.info, other.info))
}

// Confirm the verified child directory before committing a purge. A new
// witness is only valid for an empty directory left by an interrupted create.
// The parent marker alone cannot identify the archive across a restart.
func (m *Manager) sealRetainedArchive(ctx context.Context, j *Job, dir *accountDirectory, created *[]createdPurgeMarker) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if dir.info == nil {
		j.rememberArchiveOwner()
		return nil
	}
	if dir.verifyArchive == nil {
		return ErrTrashConflict
	}
	if err := dir.verifyArchive(); err != nil {
		return err
	}
	archive, err := m.inspectLogArchive(j)
	if err != nil {
		return err
	}
	if archive.info != nil {
		archiveDir := filepath.Join(m.store.Root, j.ID, "operation-logs")
		if archive.bound {
			if err := checkDirectoryWitness(filepath.Join(archiveDir, logOwnerName), j.archiveOwner(), true); err != nil {
				return err
			}
		} else if err := archive.createOwner(ctx, archiveDir, j, created); err != nil {
			return err
		}
		archive.bound = true
	}
	j.rememberArchiveOwner()
	dir.verifyArchive = func() error { return archive.verify(m, j) }
	return dir.verifyArchive()
}
