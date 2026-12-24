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
		return s, nil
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
	if s.info != nil && !s.bound {
		return m.checkLegacyLogArchive(ctx, j, filepath.Join(m.store.Root, j.ID, "operation-logs"), false)
	}
	return nil
}

// A pre-existing unmarked archive cannot be claimed by first appending
// today's summary and then using that summary as its only evidence.
func (m *Manager) checkLegacyLogArchive(ctx context.Context, j *Job, dir string, claiming bool) error {
	var retained map[string]archivedLogRecord
	var matched, other bool
	err := walkDirectoryNames(ctx, dir, func(name string) error {
		if !logRecordName.MatchString(name) {
			if claiming {
				return ErrTrashConflict
			}
			return nil
		}
		if _, err := readLogRecord(ctx, dir, name); err != nil {
			return TrashCleanupFailure(ErrTrashInspection, err)
		}
		if claiming {
			if retained == nil {
				retained = logRecords(j)
			}
			if _, ok := retained[name]; ok {
				matched = true
			} else {
				other = true
			}
		}
		return nil
	})
	if err != nil || !other {
		return err
	}
	owner, err := m.inspectAccountDirectory(j.ID, j.Email, false)
	if err != nil {
		return err
	}
	if owner.identified {
		return nil
	}
	if !matched {
		return ErrTrashConflict
	}
	for name := range retained {
		if _, err := readLogRecord(ctx, dir, name); errors.Is(err, os.ErrNotExist) {
			return ErrTrashConflict
		} else if err != nil {
			return TrashCleanupFailure(ErrTrashInspection, err)
		}
	}
	return nil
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
	if err := m.checkLegacyLogArchive(ctx, j, dir, true); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if moving {
		if err := archive.verifyDirectory(dir); err != nil {
			return err
		}
	}
	if err := createDirectoryWitness(path, j.archiveOwner(), nil); err != nil {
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

// Legacy archives may have no witness at all. Bind the already verified
// child directory to the same commit as purging. A parent marker alone
// cannot protect against substitution of the child across a restart.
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
		path := filepath.Join(m.store.Root, j.ID, "operation-logs", logOwnerName)
		if archive.bound {
			if err := checkDirectoryWitness(path, j.archiveOwner(), true); err != nil {
				return err
			}
		} else if err := createDirectoryWitness(path, j.archiveOwner(), created); err != nil {
			return err
		}
		archive.bound = true
	}
	j.rememberArchiveOwner()
	dir.verifyArchive = func() error { return archive.verify(m, j) }
	return dir.verifyArchive()
}
