package replenish

import (
	"context"
	"slices"
	"time"
)

func (v *runTargetView) pageKeys(ctx context.Context, start, end int) ([]runSortKey, error) {
	if v.sorted != nil {
		return v.sorted[start:end], nil
	}
	if v.index.large != nil && end > runHeadSize && start < v.walk.total-runHeadSize {
		if v.index.large.ranges != nil {
			keys, skip, err := v.rangeKeys(ctx, nil, 0, start, end)
			if err != nil {
				return nil, err
			}
			return keys[start-skip : end-skip], nil
		}
		keys, err := v.walk.lexicalKeys(ctx, v.index)
		if err != nil {
			return nil, err
		}
		if err := sortRunTimes(ctx, keys); err != nil {
			return nil, err
		}
		return keys[start:end], nil
	}
	keys := v.walk.samePage(v.index, start, end)
	if keys == nil {
		return nil, errRunRetry
	}
	return keys, nil
}

// Consume the two validated time streams, including one successor outside
// the requested range. Any tie that could affect the page requires the exact
// original sort over all inputs. Comparisons alone cannot reconstruct the
// old unstable permutation of a tie. No per-target page bodies are loaded.
func globalRunPage(ctx context.Context, views *[len(historyTargets)]runTargetView, start, end int) ([]runSortKey, error) {
	if start == end {
		return nil, nil
	}
	if views[0].walk == nil || views[0].walk.total == 0 {
		return views[1].pageKeys(ctx, start, end)
	}
	if views[1].walk == nil || views[1].walk.total == 0 {
		return views[0].pageKeys(ctx, start, end)
	}
	// Choose the nearer end of the same validated order. From the back,
	// compare in reverse and inspect one extra predecessor for boundary
	// ties. Replay in the original direction if either proof is incomplete.
	total := views[0].walk.total + views[1].walk.total
	reverse := total-start < end && total-start < runHeadSize
	low, high := start, end
	if reverse {
		low, high = total-end, total-start
	}
	var times [2][]time.Time
	for i, v := range views {
		n := min(high+1, v.walk.total)
		if v.index.large != nil && n > runHeadSize {
			return interiorRunPage(ctx, views, start, end)
		}
		if reverse {
			if v.index.large != nil {
				times[i] = decodeRunTimes(v.index.large.tailTimes, runHeadSize-n, runHeadSize)
			} else {
				times[i] = v.index.readTimes(v.walk.total-n, v.walk.total)
			}
			slices.Reverse(times[i])
		} else {
			times[i] = v.index.readTimes(0, n)
		}
		if times[i] == nil {
			return nil, errRunRetry
		}
	}
	var from, pos [2]int
	var previous time.Time
	for rank := 0; rank <= high; rank++ {
		if rank == low {
			from = pos
		}
		if pos[0] == len(times[0]) && pos[1] == len(times[1]) {
			break
		}
		t := 0
		if pos[0] == len(times[0]) {
			t = 1
		} else if pos[1] < len(times[1]) {
			a, b := times[1][pos[1]], times[0][pos[0]]
			if reverse {
				a, b = b, a
			}
			if runBefore(a, b) {
				t = 1
			}
		}
		at := times[t][pos[t]]
		if rank > 0 && at.Equal(previous) {
			return replayRunOrder(ctx, views, start, end)
		}
		if rank == high {
			break
		}
		previous = at
		pos[t]++
	}
	keys := make([]runSortKey, 0, end-start)
	for i := range views {
		if from[i] == pos[i] {
			continue
		}
		if reverse {
			n := views[i].walk.total
			from[i], pos[i] = n-pos[i], n-from[i]
		}
		part, err := views[i].pageKeys(ctx, from[i], pos[i])
		if err != nil {
			return nil, err
		}
		keys = append(keys, part...)
	}
	if err := sortRunTimes(ctx, keys); err != nil {
		return nil, err
	}
	return keys, nil
}

func replayRunOrder(ctx context.Context, views *[len(historyTargets)]runTargetView, start, end int) ([]runSortKey, error) {
	keys := make([]runSortKey, 0, views[0].walk.total+views[1].walk.total)
	for _, v := range views {
		part := v.sorted
		// If rebuilt, put this time-sorted target back in lexical order.
		// Appending the two lexical sequences restores the full scan input.
		if part != nil {
			if err := sortRunNames(ctx, part); err != nil {
				return nil, err
			}
		} else {
			var err error
			part, err = v.walk.lexicalKeys(ctx, v.index)
			if err != nil {
				return nil, err
			}
		}
		keys = append(keys, part...)
	}
	if err := sortRunTimes(ctx, keys); err != nil {
		return nil, err
	}
	return keys[start:end], nil
}

// Large targets with verified range hints only need a band around the
// requested global page. Without hints, a peer supplies its complete order.
// Equal times may depend on the input that was skipped: replay them exactly.
func interiorRunPage(ctx context.Context, views *[len(historyTargets)]runTargetView, start, end int) ([]runSortKey, error) {
	var ranges [2]*runRanges
	for i, v := range views {
		// A cross-target tie requires full replay. Do not start opening
		// extra candidates just because a prepend lost the first stream.
		if v.index.large != nil && !v.index.large.singleOnly {
			ranges[i] = v.index.large.ranges
		}
	}
	if ranges[0] == nil && ranges[1] == nil {
		return replayRunOrder(ctx, views, start, end)
	}
	var keys []runSortKey
	skip := 0
	for i, v := range views {
		var part []runSortKey
		var err error
		if ranges[i] != nil {
			var n int
			part, n, err = v.rangeKeys(ctx, ranges[1-i], views[1-i].walk.total, start, end)
			skip += n
		} else if v.sorted != nil {
			part = v.sorted
		} else {
			part, err = v.walk.lexicalKeys(ctx, v.index)
		}
		if err != nil {
			return nil, err
		}
		keys = append(keys, part...)
	}
	if skip > start || end-skip > len(keys) {
		return nil, errRunRetry
	}
	if err := sortRunTimes(ctx, keys); err != nil {
		return nil, err
	}
	for i := max(start-skip, 1); i <= end-skip && i < len(keys); i++ {
		if keys[i].at.Equal(keys[i-1].at) {
			return replayRunOrder(ctx, views, start, end)
		}
	}
	return keys[start-skip : end-skip], nil
}
