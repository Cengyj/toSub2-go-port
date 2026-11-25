package inventory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"tosub2-go-port/internal/privatefile"
)

// Remove deletes only the local OAuth material. The public identity tombstone,
// aliases, import receipts and remote ownership evidence remain. A durable
// intent fences all senders before the first material file can disappear.
// Retrying an interrupted removal only finishes these local filesystem writes.
func (r *Repository) Remove(ctx context.Context, selections []Selection) ([]Change, error) {
	if r == nil || r.root == "" {
		return nil, ErrUnavailable
	}
	if len(selections) == 0 || len(selections) > MaxItems {
		return nil, ErrInvalid
	}
	seen := map[string]bool{}
	for _, s := range selections {
		if !validID(s.ID) || s.Revision < 1 || seen[s.ID] {
			return nil, ErrInvalid
		}
		seen[s.ID] = true
	}
	out := make([]Change, 0, len(selections))
	for _, selection := range selections {
		item, code := r.removeOne(ctx, selection)
		out = append(out, Change{ID: selection.ID, State: item.State, Revision: item.Revision, Code: code})
	}
	return out, nil
}

func removalBlocked(i Item) string {
	switch i.State {
	case "claimed", "refreshing", "dispatching", "deleting":
		return "REMOVAL_BUSY"
	case "save_pending", "refresh_unknown", "refresh_save_pending", "upload_unknown", "delete_unknown":
		return "REMOVAL_RECOVERY_REQUIRED"
	case "pending", "paused", "available", "needs_update", "accepted", "quota_pending", "verified", "existing", "deleted":
		return ""
	case "quarantined":
		// A quarantined identity can still hold an unresolved rotation response.
		// Do not remove such evidence simply because the visible state is final.
		if strings.HasPrefix(i.Code, "LEGACY_") || i.CleanupOperationID != "" {
			return "REMOVAL_RECOVERY_REQUIRED"
		}
		for _, event := range i.History {
			if event.Generation >= i.Generation && event.State == "refreshing" ||
				event.OperationID == i.OperationID && event.State == "dispatching" && i.Code != "upload_rejected" {
				return "REMOVAL_RECOVERY_REQUIRED"
			}
		}
		return ""
	default:
		return "REMOVAL_RECOVERY_REQUIRED"
	}
}

func canRestoreRemoved(i Item) bool {
	if i.Generation != 1 || i.OperationID != "" || i.Target != "" || i.Binding != "" || i.RemoteID != "" {
		return false
	}
	for _, event := range i.History {
		switch event.State {
		case "pending", "paused", "available", "needs_update", "save_pending":
		default:
			return false
		}
		if event.OperationID != "" {
			return false
		}
	}
	return true
}

func (r *Repository) removeOne(ctx context.Context, selection Selection) (Item, string) {
	unlock, err := r.lock("item/" + selection.ID)
	if err != nil {
		return Item{}, err.Error()
	}
	defer unlock()
	rec, err := r.load(ctx, selection.ID)
	if err != nil {
		return Item{}, err.Error()
	}
	i := &rec.Item
	if !i.RemovedAt.IsZero() {
		if r.syncDirectory(filepath.Dir(r.itemPath(i.ID))) != nil {
			return *i, ErrUncertain.Error()
		}
		return *i, "LOCAL_REMOVED"
	}
	if i.Revision != selection.Revision {
		return *i, "REVISION_CONFLICT"
	}
	if i.RemovalRequestedAt.IsZero() {
		if reason := removalBlocked(*i); reason != "" {
			return *i, reason
		}
		// Older executables reject schema 3 instead of accidentally using an
		// archived available grant after a binary-only rollback.
		rec.Schema = 3
		i.RemovalRequestedAt = r.clock()
		next, err := r.save(ctx, rec, i.State, "LOCAL_REMOVAL_PENDING")
		if err != nil {
			return Item{}, err.Error()
		}
		rec.Item = next
	} else if r.syncDirectory(filepath.Dir(r.itemPath(i.ID))) != nil {
		return *i, ErrUncertain.Error()
	}
	if err := r.purgeLocalMaterial(ctx, i.ID); err != nil {
		return *i, err.Error()
	}
	i.RemovedAt = r.clock()
	next, err := r.save(ctx, rec, i.State, "LOCAL_REMOVED")
	if err != nil {
		return *i, err.Error()
	}
	return next, "LOCAL_REMOVED"
}

func (r *Repository) purgeLocalMaterial(ctx context.Context, id string) error {
	for _, area := range []string{"materials", "refreshes"} {
		dir := filepath.Join(r.root, area, id)
		if err := r.checkPath(dir); err != nil {
			return err
		}
		files, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return ErrUnavailable
		}
		// Validate the complete directory before removing any entry. Never
		// recurse through unexpected content or follow a source-provided path.
		for _, entry := range files {
			name := entry.Name()
			if !strings.HasSuffix(name, ".json") && !(strings.HasPrefix(name, ".private-") && strings.HasSuffix(name, ".tmp")) {
				return ErrUnavailable
			}
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				return ErrUnavailable
			}
		}
		for _, entry := range files {
			path := filepath.Join(dir, entry.Name())
			if err := r.checkPath(path); err != nil {
				return err
			}
			if err := r.removeFile(ctx, path); err != nil {
				if errors.Is(err, privatefile.ErrDurabilityUncertain) {
					return ErrUncertain
				}
				return ErrUnavailable
			}
		}
		// Empty directories remain as durable evidence that a retried purge
		// has also confirmed deletions from an earlier interrupted request.
		if r.syncDirectory(dir) != nil {
			return ErrUncertain
		}
	}
	return nil
}
