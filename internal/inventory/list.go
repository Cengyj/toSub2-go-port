package inventory

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"unicode/utf8"
)

func (r *Repository) List(ctx context.Context, q Query) (Page, error) {
	if q.Page < 0 || q.PageSize < 0 || q.PageSize > 200 || q.Page > 10000000 {
		return Page{}, ErrInvalid
	}
	if q.Page == 0 {
		q.Page = 1
	}
	if q.PageSize == 0 {
		q.PageSize = 25
	}
	all, err := r.scanRecords(ctx)
	if err != nil {
		return Page{}, err
	}
	filtered, counts, _, err := filterListRecords(ctx, all, q)
	if err != nil {
		return Page{}, err
	}
	out := Page{Page: q.Page, PageSize: q.PageSize, Counts: counts, Items: []Item{}, Total: len(filtered)}
	start := (q.Page - 1) * q.PageSize
	if start < len(filtered) {
		page := orderedPage(filtered, start, min(start+q.PageSize, len(filtered)))
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		out.Items = publicItems(page, false)
	}
	return out, nil
}

// Filter the request-owned reference slice once. Both page and directory reads
// count every nonremoved item before applying the same search and field filters.
func filterListRecords(ctx context.Context, all []*record, q Query) ([]*record, map[string]int, int, error) {
	counts := map[string]int{}
	var total int
	match := []byte(strings.ToLower(strings.TrimSpace(q.Search)))
	cross := bytes.IndexByte(match, ' ') >= 0
	var scratch []byte
	filtered := all[:0]
	for _, row := range all {
		i := &row.Item
		if !i.RemovedAt.IsZero() {
			continue
		}
		counts[i.State]++
		total++
		if q.State != "" && i.State != q.State || q.Source != "" && i.Source != q.Source || q.BatchID != "" && i.BatchID != q.BatchID {
			continue
		}
		if len(match) != 0 && !matchesSearch(i, match, cross, &scratch) {
			continue
		}
		filtered = append(filtered, row)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, 0, err
	}
	return filtered, counts, total, nil
}

// Reuse one request-local buffer. A term without a space cannot span
// fields, so allow an early match without building the rest of the row.
func matchesSearch(i *Item, match []byte, cross bool, scratch *[]byte) bool {
	buf := (*scratch)[:0]
	for n, field := range [...]string{i.Email, i.ID, i.UserID, i.Workspace, i.BatchID, i.RemoteID} {
		if !cross {
			buf = buf[:0]
		} else if n > 0 {
			buf = append(buf, ' ') // Preserve separators even around empty fields.
		}
		start := len(buf)
		buf = append(buf, field...)
		for k, c := range buf[start:] {
			if c >= utf8.RuneSelf {
				// Unicode lowercasing can change the encoded length.
				buf = append(buf[:start+k], strings.ToLower(field[k:])...)
				break
			}
			if 'A' <= c && c <= 'Z' {
				buf[start+k] = c + ('a' - 'A')
			}
		}
		if !cross && bytes.Contains(buf, match) {
			*scratch = buf
			return true
		}
	}
	*scratch = buf
	return cross && bytes.Contains(buf, match)
}

func compareRows(a, b *record) int {
	if order := b.Item.ImportedAt.Compare(a.Item.ImportedAt); order != 0 {
		return order
	}
	return strings.Compare(a.Item.ID, b.Item.ID)
}

// Keep the existing short edge paths. In the middle, discard only
// partitions whose entire rank interval is outside the requested page.
func orderedPage(rows []*record, start, end int) []*record {
	n := len(rows)
	if end < n/4 {
		return leadingRows(rows, end, compareRows)[start:end]
	}
	oldestFirst := func(a, b *record) int { return compareRows(b, a) }
	if n-start < n/4 {
		oldest := leadingRows(rows, n-start, oldestFirst)
		page := oldest[n-end : n-start]
		slices.Reverse(page)
		return page
	}

	// Preserve linear work on already ordered input in either direction.
	limit := max(128, 4*(end-start))
	if n > limit {
		if slices.IsSortedFunc(rows, compareRows) {
			return rows[start:end]
		}
		if slices.IsSortedFunc(rows, oldestFirst) {
			page := rows[n-end : n-start]
			slices.Reverse(page)
			return page
		}
	}

	// Discard whole partitions only. Sort the remaining window when the
	// page straddles a cut, or after at most four input lengths of scans.
	for budget := 4 * n; len(rows) > limit && len(rows) <= budget; {
		budget -= len(rows)
		cut := partitionRows(rows)
		if end <= cut {
			rows = rows[:cut]
		} else if start >= cut {
			rows = rows[cut:]
			start, end = start-cut, end-cut
		} else {
			break
		}
	}
	slices.SortFunc(rows, compareRows)
	return rows[start:end]
}

// The middle element stops both initial scans. After each swap the two
// exchanged elements stop the next scans. Each side is nonempty for n >= 2
// and no element on the left compares after any element on the right.
func partitionRows(rows []*record) int {
	pivot := rows[len(rows)/2]
	i, j := 0, len(rows)-1
	for {
		for compareRows(rows[i], pivot) < 0 {
			i++
		}
		for compareRows(rows[j], pivot) > 0 {
			j--
		}
		if i >= j {
			return i
		}
		rows[i], rows[j] = rows[j], rows[i]
		i++
		j--
	}
}

// Keep the best k references seen so far and at most k contenders in the
// already visited part of the input. The kth boundary can only improve, so
// rejected rows cannot re-enter. Sorting batches bounds even reversed input
// to O(N log k) work and needs no second array.
func leadingRows(rows []*record, k int, compare func(a, b *record) int) []*record {
	best := rows[:k]
	slices.SortFunc(best, compare)
	for _, row := range rows[k:] {
		if compare(row, best[k-1]) >= 0 {
			continue
		}
		best = append(best, row)
		if len(best) == 2*k {
			slices.SortFunc(best, compare)
			best = best[:k]
		}
	}
	if len(best) > k {
		slices.SortFunc(best, compare)
	}
	return best[:k]
}
