package accountinsight

import (
	"context"
	"errors"
	"os"
	"runtime"

	"tosub2-go-port/internal/privatefile"
)

type snapshotPending struct {
	SchemaVersion int             `json:"schemaVersion"`
	ID            string          `json:"id"`
	QueryID       string          `json:"queryId"`
	Previous      *storedSnapshot `json:"previous"`
}

func pendingSnapshotFile(id string) string { return snapshotFile(id) + ".pending" }

// The journal is durable before replacing the result file. A failed final
// identity check leaves it in place, so restart never promotes that candidate,
// even when all subsequent storage writes fail.
func (s *Service) beginSnapshotCommit(ctx context.Context, id, queryID string) error {
	// An unreadable pending journal may be the only copy of the prior result.
	// A fresh query cannot erase that recovery evidence.
	var existing snapshotPending
	pendingErr := s.read(pendingSnapshotFile(id), &existing)
	if !errors.Is(pendingErr, os.ErrNotExist) {
		if pendingErr != nil || !validSnapshotPending(existing, id) {
			return errors.New("查询缓存提交状态无法核实，原文件已保留")
		}
	}
	var prior storedSnapshot
	var previous *storedSnapshot
	if pendingErr == nil {
		// A partial purge can leave only its journal. Neither restoration nor a
		// later failed query may make that permanently removed history visible.
		main, mainErr := os.Lstat(s.disk.Path(snapshotFile(id)))
		if mainErr == nil && main.Mode().IsRegular() {
			previous = existing.Previous
		} else if !errors.Is(mainErr, os.ErrNotExist) {
			return errors.New("历史查询缓存暂不可读取，原文件已保留")
		}
	} else {
		err := s.readSnapshot(id, &prior)
		if err == nil && prior.SchemaVersion == 1 && prior.Snapshot.ID == id {
			previous = &prior
		} else {
			var pathErr *os.PathError
			if errors.Is(err, privatefile.ErrPermissions) || errors.As(err, &pathErr) && !errors.Is(err, os.ErrNotExist) {
				return errors.New("历史查询缓存暂不可读取，原文件已保留")
			}
		}
	}
	pending := snapshotPending{SchemaVersion: 1, ID: id, QueryID: queryID, Previous: previous}
	return s.disk.WriteJSON(ctx, pendingSnapshotFile(id), pending)
}

func (s *Service) finishSnapshotCommit(ctx context.Context, id string) error {
	return privatefile.Remove(ctx, s.disk.Path(pendingSnapshotFile(id)))
}

func (s *Service) readSnapshot(id string, out *storedSnapshot) error {
	// A leftover journal without a result cannot resurrect a partly purged
	// account. Permanent cleanup removes the result before its journal.
	info, err := os.Lstat(s.disk.Path(snapshotFile(id)))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("query state is not a regular file")
	}
	var pending snapshotPending
	err = s.read(pendingSnapshotFile(id), &pending)
	if errors.Is(err, os.ErrNotExist) {
		return s.read(snapshotFile(id), out)
	}
	if err != nil || !validSnapshotPending(pending, id) {
		return errors.New("查询缓存提交状态无法核实，原文件已保留")
	}
	var prior storedSnapshot
	if pending.Previous != nil {
		prior = *pending.Previous
	} else {
		var candidate storedSnapshot
		if err := s.read(snapshotFile(id), &candidate); err != nil {
			return err
		}
		prior = storedSnapshot{SchemaVersion: 1, AccountRevision: candidate.AccountRevision,
			Snapshot: Snapshot{ID: id, AuthorizationMethod: candidate.Snapshot.AuthorizationMethod}}
	}
	prior.Snapshot.Stale, prior.Snapshot.Persisted = true, false
	prior.Snapshot.LastAttempt = Attempt{QueryID: pending.QueryID, Status: "failed", ErrorCode: "cache_commit_unconfirmed",
		Message: "上次查询结果未完成最终核实，已保留此前历史；可重新查询"}
	*out = prior
	return nil
}

func validSnapshotPending(pending snapshotPending, id string) bool {
	return pending.SchemaVersion == 1 && pending.ID == id && pending.QueryID != "" &&
		(pending.Previous == nil || pending.Previous.SchemaVersion == 1 && pending.Previous.Snapshot.ID == id)
}

func (s *Service) syncSnapshotDirectory(root os.FileInfo) error {
	latest, err := os.Lstat(s.disk.Root)
	if err != nil || !latest.IsDir() || !os.SameFile(root, latest) {
		return ErrCacheCleanup
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(s.disk.Root)
	if err != nil {
		return ErrCacheCleanup
	}
	opened, statErr := dir.Stat()
	if statErr != nil || !opened.IsDir() || !os.SameFile(root, opened) {
		_ = dir.Close()
		return ErrCacheCleanup
	}
	syncErr, closeErr := dir.Sync(), dir.Close()
	if syncErr != nil || closeErr != nil {
		return ErrCacheCleanup
	}
	return nil
}

// The main result's absence must become durable before its prior journal can
// disappear. Otherwise a crash could restore an unverified candidate alone.
func (s *Service) removeSnapshotPending(ctx context.Context, id string, root os.FileInfo, remove func(string) error, verify bool) (bool, error) {
	path := s.disk.Path(pendingSnapshotFile(id))
	before, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !before.Mode().IsRegular() {
		return false, ErrCacheCleanup
	}
	if verify {
		var pending snapshotPending
		if s.read(pendingSnapshotFile(id), &pending) != nil || !validSnapshotPending(pending, id) {
			return false, ErrCacheCleanup
		}
	}
	if _, err := os.Lstat(s.disk.Path(snapshotFile(id))); !errors.Is(err, os.ErrNotExist) {
		return false, ErrCacheCleanup
	}
	if err := s.syncSnapshotDirectory(root); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, errors.Join(ErrCacheCleanup, err)
	}
	latest, err := os.Lstat(path)
	if err != nil || !latest.Mode().IsRegular() || !os.SameFile(before, latest) {
		return false, ErrCacheCleanup
	}
	if err := remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, ErrCacheCleanup
	}
	return true, nil
}
