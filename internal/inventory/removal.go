package inventory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	if !ValidSelections(selections) {
		return nil, ErrInvalid
	}
	out := make([]Change, 0, len(selections))
	for _, selection := range selections {
		item, code := r.removeOne(ctx, selection)
		out = append(out, Change{ID: selection.ID, State: item.State, Revision: item.Revision, Code: code})
	}
	return out, nil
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
		// A replay can refer to this tombstone, the intent immediately
		// before it or the selection that created that intent. A later
		// reimport and removal must not acknowledge an older request.
		delta := i.Revision - selection.Revision
		if delta < 0 || delta > 2 {
			return *i, "REVISION_CONFLICT"
		}
		state := i.State
		if delta > 0 && selection.ExpectedState != "" {
			// Discarding an interrupted reimport can restore the prior
			// state. Compare the state reviewed before the purge.
			n := len(i.History)
			if n < 2 || i.History[n-2].Code != "LOCAL_REMOVAL_PENDING" || i.History[n-1].Code != "LOCAL_REMOVED" {
				return *i, ErrUnavailable.Error()
			}
			state = i.History[n-2].State
		}
		if !selection.matchesState(state) {
			return *i, "STATE_CONFLICT"
		}
		if r.syncDirectory(filepath.Dir(r.itemPath(i.ID))) != nil {
			return *i, ErrUncertain.Error()
		}
		return *i, "LOCAL_REMOVED"
	}
	if i.Revision != selection.Revision {
		return *i, "REVISION_CONFLICT"
	}
	if !selection.matchesState(i.State) {
		return *i, "STATE_CONFLICT"
	}
	if i.RemovalRequestedAt.IsZero() {
		if actions := i.ActionsForLocalMaterial(); !actions.Remove {
			return *i, actions.RemoveReason
		}
		// Older executables reject schema 3 instead of accidentally using an
		// archived available grant after a binary-only rollback.
		rec.Schema = 3
		i.RemovalRequestedAt = r.clock().UTC()
		if i.RemovalRequestedAt.IsZero() {
			return *i, ErrUnavailable.Error()
		}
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
	// Drop any in-memory refresh receipt along with the local material files.
	r.rotationCache.Delete(r.rotationPath(*i))
	// A clock correction during the purge must not turn a readable intent
	// into a tombstone that every subsequent read will reject. Keep the
	// request fenced and retryable until we can record a real completion.
	finished := r.clock().UTC()
	if finished.IsZero() || finished.Before(i.RemovalRequestedAt) {
		return *i, ErrUncertain.Error()
	}
	i.RemovedAt = finished
	state := i.State
	if state == "save_pending" {
		// An interrupted reimport kept the prior remote state on its previous
		// tombstone. Removing that reservation must keep the same ownership.
		replacing := false
		for _, e := range slices.Backward(i.History) {
			if e.Code == "LOCAL_REPLACEMENT_PENDING" {
				replacing = true
			}
			if e.Code == "LOCAL_REMOVED" {
				state = e.State
				if replacing {
					state = replacementState(state)
				}
				break
			}
		}
	}
	next, err := r.save(ctx, rec, state, "LOCAL_REMOVED")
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
