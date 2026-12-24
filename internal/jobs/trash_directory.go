package jobs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"tosub2-go-port/internal/privatefile"
)

// Logs attest only to the archive itself. They cannot establish ownership of
// unrelated siblings or override a marker from another retained history.
func (m *Manager) bindTrashDirectory(ctx context.Context, entry *TrashEntry, job *Job, dir *accountDirectory) error {
	if dir.info == nil {
		return nil
	}
	if !dir.identified && dir.otherFiles {
		return ErrTrashConflict
	}
	if err := m.retainLogArchive(ctx, job, dir); err != nil {
		return err
	}
	id := job.ID
	if dir.marker != "" {
		path := purgeMarkerPath(m.store.Root, entry, id)
		if dir.marker != filepath.Base(path) {
			return ErrTrashConflict
		}
		dir.verify = func() error { return checkPurgeMarker(path, false) }
		return dir.verify()
	}
	if dir.identified {
		return nil
	}
	records := logRecords(job)
	if len(records) == 0 && entry.requiresDirectoryReview(id) {
		return ErrTrashConflict
	}
	// logRecords pairs matching structured and legacy lines once. Unpaired
	// text and repeated occurrences are independent evidence as well.
	names := slices.Sorted(maps.Keys(records))
	// A canceled request still needs an accurate local diagnostic after a
	// failed hook. Cancellation must not turn into a storage inspection error.
	verifyCtx := context.WithoutCancel(ctx)
	verify := func() error {
		archive, err := m.logDirectory(id, false)
		if err == nil {
			for _, name := range names {
				if _, err = readLogRecord(verifyCtx, archive, name); err != nil {
					break
				}
			}
		}
		if errors.Is(err, os.ErrNotExist) {
			return ErrTrashConflict
		}
		if err != nil {
			return TrashCleanupFailure(ErrTrashInspection, err)
		}
		return nil
	}
	// With no summary, only an older operation-logs directory is eligible.
	// It receives a durable witness before the purge is committed.
	if len(names) != 0 {
		dir.verify = verify
	}
	return verify()
}

// The name binds the marker to the original move, even if the first attempt
// stopped before publishing purgeStartedAt. The fixed format distinguishes
// a completed witness from an interrupted or unrelated empty file.
const purgeMarkerContents = "tosub2 recycle directory v1\n"

func purgeMarkerPath(root string, entry *TrashEntry, id string) string {
	binding := fmt.Sprintf("%s\x00%s\x00%s", entry.ID, id, entry.DeletedAt.UTC().Format(time.RFC3339Nano))
	return filepath.Join(root, id, fmt.Sprintf(".purge-%x", sha256.Sum256([]byte(binding))))
}

func checkPurgeMarker(path string, confirm bool) error {
	return checkDirectoryWitness(path, purgeMarkerContents, confirm)
}

func checkDirectoryWitness(path, expected string, confirm bool) error {
	before, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && (!before.Mode().IsRegular() || before.Size() != int64(len(expected))) {
		return ErrTrashConflict
	}
	if err != nil {
		return TrashCleanupFailure(ErrTrashInspection, err)
	}
	mode := os.O_RDONLY
	if confirm {
		mode = os.O_RDWR
	}
	f, err := os.OpenFile(path, mode, 0)
	if err != nil {
		return TrashCleanupFailure(ErrTrashInspection, err)
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) || privatefile.Verify(f) != nil {
		return ErrTrashConflict
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(len(expected)+1)))
	if err != nil {
		return TrashCleanupFailure(ErrTrashInspection, err)
	}
	if string(data) != expected {
		return ErrTrashConflict
	}
	if confirm {
		if err := f.Sync(); err != nil {
			return TrashCleanupFailure(ErrTrashInspection, err)
		}
		if err := privatefile.SyncDirectory(filepath.Dir(path)); err != nil {
			return TrashCleanupFailure(ErrTrashInspection, err)
		}
	}
	return nil
}

type createdPurgeMarker struct {
	path string
	info os.FileInfo
}

// Both witnesses have to reach their directory before publication. Keep
// the identity of each file we exclusively created for a rejected commit.
func createDirectoryWitness(path, value string, created *[]createdPurgeMarker) error {
	f, err := privatefile.CreateExclusive(path)
	if err != nil {
		return TrashCleanupFailure(ErrTrashInspection, err)
	}
	_, writeErr := f.WriteString(value)
	marker, err := f.Stat()
	if err == nil && created != nil {
		*created = append(*created, createdPurgeMarker{path, marker})
	}
	if err := errors.Join(writeErr, err, f.Sync(), f.Close()); err != nil {
		return TrashCleanupFailure(ErrTrashInspection, err)
	}
	if err := privatefile.SyncDirectory(filepath.Dir(path)); err != nil {
		return TrashCleanupFailure(ErrTrashInspection, err)
	}
	return checkDirectoryWitness(path, value, false)
}

// The group marker must never authorize cleanup before all legacy witnesses
// have been durably created. A rejected publication removes only our files.
func (m *Manager) preparePurgeMarkers(ctx context.Context, entries []*TrashEntry, checked map[string]accountDirectory) ([]createdPurgeMarker, error) {
	var created []createdPurgeMarker
	for _, entry := range entries {
		review := make([]string, 0, len(entry.Jobs))
		// Keep the rollback snapshot untouched until the whole batch commits.
		entry.Jobs = slices.Clone(entry.Jobs)
		for i, job := range entry.Jobs {
			review = append(review, job.ID)
			dir := checked[job.ID]
			if job.logArchiveOrigin == nil {
				bound := *job
				if err := m.sealRetainedArchive(ctx, &bound, &dir, &created); err != nil {
					return created, err
				}
				entry.Jobs[i] = &bound
				checked[job.ID] = dir
			}
			if dir.marker != "" && !entry.requiresDirectoryReview(job.ID) {
				// The previous attempt may have stopped before the aggregate
				// replacement. Reconfirm its witness without replacing the file.
				if err := checkPurgeMarker(purgeMarkerPath(m.store.Root, entry, job.ID), true); err != nil {
					return created, err
				}
			}
			if dir.info == nil || dir.identified || dir.verify != nil {
				continue
			}
			if err := ctx.Err(); err != nil {
				return created, err
			}
			info, err := m.accountDirectoryInfo(job.ID)
			if err != nil {
				return created, err
			}
			if info == nil || !os.SameFile(dir.info, info) {
				return created, ErrTrashConflict
			}
			path := purgeMarkerPath(m.store.Root, entry, job.ID)
			if err := createDirectoryWitness(path, purgeMarkerContents, &created); err != nil {
				return created, err
			}
			dir.marker = filepath.Base(path)
			dir.verify = func() error { return checkPurgeMarker(path, false) }
			checked[job.ID] = dir
			info, err = m.accountDirectoryInfo(job.ID)
			if err != nil {
				return created, err
			}
			if info == nil || !os.SameFile(dir.info, info) {
				return created, ErrTrashConflict
			}
			if err := dir.verify(); err != nil {
				return created, err
			}
		}
		entry.directoryReview = review
	}
	return created, ctx.Err()
}

func discardPurgeMarkers(created []createdPurgeMarker) error {
	var errs []error
	for _, marker := range created {
		info, err := os.Lstat(marker.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil && os.SameFile(marker.info, info) && info.Size() == marker.info.Size() {
			err = privatefile.Remove(context.Background(), marker.path)
		} else if err == nil {
			err = ErrTrashConflict
		}
		if err != nil {
			errs = append(errs, TrashCleanupFailure(ErrTrashInspection, err))
		}
	}
	return errors.Join(errs...)
}

// An interruption can leave a durable directory witness without publishing
// purging. The root then still authorizes restoration. Remove only a verified
// witness from this group, never a foreign or merely same-named file.
func (m *Manager) removeInterruptedPurgeMarkers(ctx context.Context, dirs map[string]accountDirectory) error {
	for _, dir := range dirs {
		info, err := m.accountDirectoryInfo(dir.id)
		if err != nil {
			return err
		}
		if info == nil || dir.pathReplaced(info) {
			return ErrTrashConflict
		}
		if err := dir.verify(); err != nil {
			return err
		}
		if err := privatefile.Remove(ctx, filepath.Join(m.store.Root, dir.id, dir.marker)); err != nil {
			return TrashCleanupFailure(ErrTrashInspection, err)
		}
	}
	return nil
}
