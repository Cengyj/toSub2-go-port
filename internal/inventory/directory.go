package inventory

import "context"

// DirectorySnapshot joins public inventory identities to another local read
// model. Counts and totals come from the same scan. Items exclude removed
// tombstones and history; protected material is never opened. The ordering is
// unspecified so a caller can paginate a combined directory without sorting
// or fetching every inventory page first.
type DirectorySnapshot struct {
	Items    []Item         `json:"items"`
	Total    int            `json:"total"`
	TotalAll int            `json:"totalAll"`
	Counts   map[string]int `json:"counts"`
}

// DirectoryCount is the navigation summary when rows are hidden. It validates
// the same complete inventory as a directory read without copying any items,
// capabilities or history into a presentation slice.
func (r *Repository) DirectoryCount(ctx context.Context) (int, error) {
	all, err := r.scanRecords(ctx)
	if err != nil {
		return 0, err
	}
	var total int
	for _, row := range all {
		if row.Item.RemovedAt.IsZero() {
			total++
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return total, nil
}

// DirectorySnapshot applies Query's Search, State, Source and BatchID filters.
// Page and PageSize are intentionally unused: the owner of a combined directory
// performs one pagination pass. Returned items are detached public projections,
// not operation authority; commands still check their live revisions and states.
func (r *Repository) DirectorySnapshot(ctx context.Context, q Query) (DirectorySnapshot, error) {
	all, err := r.scanRecords(ctx)
	if err != nil {
		return DirectorySnapshot{}, err
	}
	filtered, counts, total, err := filterListRecords(ctx, all, q)
	if err != nil {
		return DirectorySnapshot{}, err
	}
	items := publicItems(filtered, false)
	if err := ctx.Err(); err != nil {
		return DirectorySnapshot{}, err
	}
	return DirectorySnapshot{Items: items, Total: len(items), TotalAll: total, Counts: counts}, nil
}
