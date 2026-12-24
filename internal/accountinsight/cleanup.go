package accountinsight

import (
	"context"
	"errors"
	"os"
	"strings"

	"tosub2-go-port/internal/privatefile"
)

var ErrCacheCleanup = errors.New("账号查询缓存未完全清理，请检查数据目录后重试")

// PruneDeleted removes only verifiable snapshots for IDs no longer retained.
// Inactive retained accounts lose query admission, but keep their observations.
// It never touches credentials, account output, settings or unrecognized files,
// and never releases a running query transport lease.
func (s *Service) PruneDeleted(ctx context.Context) error {
	return s.pruneDeleted(ctx, os.Remove)
}

// The removal seam keeps filesystem-failure tests independent of OS privileges.
func (s *Service) pruneDeleted(ctx context.Context, remove func(string) error) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(ErrCacheCleanup, err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		warnings := strings.Split(s.lastError, "；")
		kept := warnings[:0]
		for _, warning := range warnings {
			if warning != "" && warning != ErrCacheCleanup.Error() {
				kept = append(kept, warning)
			}
		}
		if err != nil {
			kept = append(kept, ErrCacheCleanup.Error())
		}
		s.lastError = strings.Join(kept, "；")
	}()
	if err := ctx.Err(); err != nil {
		return errors.Join(ErrCacheCleanup, err)
	}
	accounts, listErr := s.listAccounts()
	if listErr != nil {
		return errors.Join(ErrCacheCleanup, listErr)
	}
	current := accountMap(accounts)
	retained, retentionErr := s.retainedAccountIDs(current)
	if retentionErr != nil {
		return errors.Join(ErrCacheCleanup, retentionErr)
	}
	currentFiles := make(map[string]bool, len(retained))
	for id := range retained {
		currentFiles[snapshotFile(id)] = true
	}
	s.mu.Lock()
	changed := false
	for id, t := range s.flights {
		if _, exists := current[id]; exists {
			continue
		}
		if t.cancel != nil {
			t.cancel()
			// Keep transport ownership until its runner releases the lease.
			// A permanent purge must still see this account as busy.
		} else {
			s.finishQueuedLocked(t, "账号已移出活动列表，查询已取消")
		}
		changed = true
	}
	pending := s.pending[:0]
	for _, t := range s.pending {
		if _, exists := current[t.id]; exists {
			pending = append(pending, t)
		} else {
			changed = true
		}
	}
	clear(s.pending[len(pending):])
	s.pending = pending
	if changed {
		s.version++
	}
	s.mu.Unlock()
	if changed {
		s.notify()
	}
	root, rootErr := os.Lstat(s.disk.Root)
	if rootErr != nil || !root.IsDir() {
		return ErrCacheCleanup
	}
	entries, readErr := os.ReadDir(s.disk.Root)
	if readErr != nil {
		return ErrCacheCleanup
	}
	incomplete, removed := false, false
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return errors.Join(ErrCacheCleanup, err)
		}
		name := entry.Name()
		if currentFiles[name] || len(name) != 69 || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := s.disk.Path(name)
		before, statErr := os.Lstat(path)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			incomplete = true
			continue
		}
		if !before.Mode().IsRegular() {
			continue
		}
		var row storedSnapshot
		if readErr := s.read(name, &row); readErr != nil {
			// Unknown JSON is not ours to delete. An I/O or permission failure
			// cannot be described as a successful privacy cleanup either.
			var pathErr *os.PathError
			if errors.Is(readErr, privatefile.ErrPermissions) || errors.As(readErr, &pathErr) && !errors.Is(readErr, os.ErrNotExist) {
				incomplete = true
			}
			continue
		}
		if row.SchemaVersion != 1 || row.Snapshot.ID == "" || snapshotFile(row.Snapshot.ID) != name {
			continue
		}
		keep, retentionErr := s.retainedAccountID(row.Snapshot.ID)
		if retentionErr != nil {
			return errors.Join(ErrCacheCleanup, retentionErr)
		}
		if keep {
			continue
		}
		latestRoot, rootErr := os.Lstat(s.disk.Root)
		latest, statErr := os.Lstat(path)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if rootErr != nil || !latestRoot.IsDir() || !os.SameFile(root, latestRoot) || statErr != nil || !latest.Mode().IsRegular() || !os.SameFile(before, latest) {
			incomplete = true
			continue
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(ErrCacheCleanup, err)
		}
		if removeErr := remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			incomplete = true
		} else {
			removed = true
			if _, removeErr := s.removeSnapshotPending(ctx, row.Snapshot.ID, root, remove, true); removeErr != nil {
				incomplete = true
			}
		}
	}
	// Retry verified journals left by a previous partial cleanup. A journal
	// without a main result is never restored, but still contains private history.
	for _, entry := range entries {
		name := entry.Name()
		if len(name) != 77 || !strings.HasSuffix(name, ".json.pending") || currentFiles[strings.TrimSuffix(name, ".pending")] {
			continue
		}
		var pending snapshotPending
		if readErr := s.read(name, &pending); errors.Is(readErr, os.ErrNotExist) {
			continue
		} else if readErr != nil || !validSnapshotPending(pending, pending.ID) || pendingSnapshotFile(pending.ID) != name {
			incomplete = true
			continue
		}
		keep, retentionErr := s.retainedAccountID(pending.ID)
		if retentionErr != nil {
			return errors.Join(ErrCacheCleanup, retentionErr)
		}
		if keep {
			continue
		}
		if _, statErr := os.Lstat(s.disk.Path(snapshotFile(pending.ID))); !errors.Is(statErr, os.ErrNotExist) {
			// A main result that failed removal or could not be identified stays
			// protected by its journal until a later successful cleanup.
			incomplete = true
			continue
		}
		journalRemoved, removeErr := s.removeSnapshotPending(ctx, pending.ID, root, remove, true)
		removed = removed || journalRemoved
		if removeErr != nil {
			incomplete = true
		}
	}
	if removed && s.syncSnapshotDirectory(root) != nil {
		incomplete = true
	}
	if incomplete {
		return ErrCacheCleanup
	}
	// Remove memory-only orphans only after every inventory read succeeded.
	// A transient outage during the file pass must preserve cached history.
	accounts, listErr = s.listAccounts()
	if listErr != nil {
		return errors.Join(ErrCacheCleanup, listErr)
	}
	retained, retentionErr = s.retainedAccountIDs(accountMap(accounts))
	if retentionErr != nil {
		return errors.Join(ErrCacheCleanup, retentionErr)
	}
	s.mu.Lock()
	for id := range s.snapshots {
		if !retained[id] {
			delete(s.snapshots, id)
			s.version++
		}
	}
	s.mu.Unlock()
	return nil
}

// A missing retention provider preserves the previous active-inventory policy.
// Always include active accounts even if the optional retention inventory lags.
func (s *Service) retainedAccountIDs(active map[string]Account) (map[string]bool, error) {
	ids := make(map[string]bool, len(active))
	for id := range active {
		ids[id] = true
	}
	var retained []string
	if s.provider.ListRetainedIDs != nil {
		var err error
		retained, err = s.provider.ListRetainedIDs()
		if err != nil {
			return nil, ErrAccountsUnavailable
		}
	} else if s.provider.RetainedIDs != nil {
		retained = s.provider.RetainedIDs()
	}
	for _, id := range retained {
		if id != "" {
			ids[id] = true
		}
	}
	return ids, nil
}

func (s *Service) retainedAccountID(id string) (bool, error) {
	_, active, err := s.lookupAccount(id)
	if err != nil || active {
		return active, err
	}
	retained, err := s.retainedAccountIDs(map[string]Account{})
	return retained[id], err
}
