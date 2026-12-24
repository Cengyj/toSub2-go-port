package inventory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Each request gets its own order over immutable projections. Validate the
// whole directory, including off-page rows, before answering any query.
func (r *Repository) scanRecords(ctx context.Context) ([]*record, error) {
	if r == nil || r.root == "" {
		return nil, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := filepath.Dir(r.itemPath("x"))
	if err := r.checkPath(dir); err != nil {
		return nil, err
	}
	rows, err := r.scanDirectory(ctx, dir)
	if err == nil {
		r.trimPublicCache(rows)
	}
	return rows, err
}

// Normal removals retain their tombstones. After an external directory
// replacement, drop entries absent from a successful scan. Only eviction
// is allowed here: a scan racing a writer can at most cause a later reread.
func (r *Repository) trimPublicCache(rows []*record) {
	r.cacheMu.RLock()
	excess := len(r.cache) > len(rows)
	r.cacheMu.RUnlock()
	if !excess {
		return
	}
	r.cacheMu.Lock()
	defer r.cacheMu.Unlock()
	if len(r.cache) <= len(rows) {
		return
	}
	live := make(map[string]cachedRecord, len(rows))
	for _, row := range rows {
		if entry, ok := r.cache[row.Item.ID]; ok {
			live[row.Item.ID] = entry
		}
	}
	r.cache = live
}

func scannedID(name string) (string, error) {
	if strings.HasPrefix(name, ".private-") && strings.HasSuffix(name, ".tmp") {
		return "", nil
	}
	id, ok := strings.CutSuffix(name, ".json")
	if !ok {
		return "", ErrUnavailable
	}
	if !validID(id) {
		return "", ErrInvalid
	}
	return id, nil
}

// A fresh handle also starts from the beginning after an unsupported or
// interrupted bulk walk. Callers sort only if their result requires it.
func (r *Repository) portableRecords(ctx context.Context, dir string) ([]*record, error) {
	f, err := os.Open(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []*record{}, nil
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return nil, ErrUnavailable
	}
	rows := make([]*record, 0, len(names))
	var buf []byte
	for _, name := range names {
		id, err := scannedID(name)
		if err != nil {
			return nil, err
		}
		if id == "" {
			continue
		}
		row, err := r.cachedRecord(ctx, id, &buf)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, ctx.Err()
}

func publicItems(records []*record, includeHistory bool) []Item {
	items := make([]Item, len(records))
	for n, saved := range records {
		item := saved.Item
		if !includeHistory {
			// save always appends events, including when the state returns to
			// its prior value. Only saveDisplayMetadata advances the revision
			// without appending. The entire record is limited to 4 MiB.
			item.OperationEvents = uint32(len(item.History))
			item.History = nil
		}
		item.Actions = item.ActionsForLocalMaterial()
		items[n] = copyItem(item)
	}
	return items
}

func (r *Repository) scan(ctx context.Context, includeHistory bool) ([]Item, error) {
	records, err := r.scanRecords(ctx)
	if err != nil {
		return nil, err
	}
	return orderedItems(ctx, records, includeHistory)
}

func orderedItems(ctx context.Context, records []*record, includeHistory bool) ([]Item, error) {
	// Snapshot callers rely on the original os.ReadDir ordering.
	slices.SortFunc(records, func(a, b *record) int { return strings.Compare(a.Item.ID, b.Item.ID) })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return publicItems(records, includeHistory), nil
}

// Snapshot reads every public projection once. No protected material is opened.
// Any later mutation must still compare the live item's revision or operation.
func (r *Repository) Snapshot(ctx context.Context) ([]Item, error) {
	return r.scan(ctx, true)
}

func (i *Item) hasTargetHistory(target, instance string) bool {
	for n := range i.History {
		if i.History[n].matchesTarget(target, instance) {
			return true
		}
	}
	return false
}

// TargetActivity is for observation, membership and receipt checks that never
// choose candidates. Return the unfiltered count for the configuration fence.
func (r *Repository) TargetActivity(ctx context.Context, target, instance string) ([]Item, int, error) {
	stock, err := r.TargetStock(ctx, target, instance)
	return stock.Activity, stock.Len(), err
}

// TargetStock owns the rows that can change during receipt reconciliation.
// Other rows remain private and immutable even when they enter the queue.
type TargetStock struct {
	Activity []Item
	local    []*record
}

func (s TargetStock) Len() int { return len(s.Activity) + len(s.local) }

func (r *Repository) TargetStock(ctx context.Context, target, instance string) (TargetStock, error) {
	all, err := r.scanRecords(ctx)
	if err != nil {
		return TargetStock{}, err
	}
	// Every current or historical association participates, including
	// tombstones and grants that have since been assigned to a different target.
	n := 0
	for k, saved := range all {
		i := &saved.Item
		if i.Target == target && (instance == "" || i.Instance == instance) || i.hasTargetHistory(target, instance) {
			all[n], all[k] = saved, all[n]
			n++
		}
	}
	items, err := orderedItems(ctx, all[:n], true)
	if err != nil {
		return TargetStock{}, err
	}
	clear(all[:n])
	return TargetStock{Activity: items, local: all[n:]}, nil
}
