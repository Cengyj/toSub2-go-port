package replenish

import (
	"bytes"
	"time"

	"github.com/klauspost/compress/s2"
)

// One byte per traversal position during a rebuild, never per file on a
// warm page. Reuse the walk's partition instead of hashing filenames again.
func (w *runWalk) positionsByGroup() []byte {
	groups := make([]byte, w.total)
	offset := 0
	for i, stamp := range w.stamps {
		for j := range stamp.count {
			groups[offset+j] = byte(i)
		}
		offset += stamp.count
	}
	return groups
}

// Ordered by full filename, unchanged groups retain the same subsequence
// even after another group gains or loses files. Only numeric group tags
// and exact time deltas enter the block. Use the normal representation for
// high-entropy data or when the saving would be small.
func (w *runWalk) packTimes(lexical []runSortKey) []byte {
	n := len(lexical)
	// At least one byte per timestamp, plus two bytes per dense rank.
	limit := n
	if n <= maxIndexedRuns {
		limit += 2 * n
	}
	if n < runHeadSize || n > runTimeBudget/2 || limit < 4096 {
		return nil
	}
	groups := w.positionsByGroup()
	data := make([]byte, n, 3*n)
	var previous int64
	for i, k := range lexical {
		data[i] = groups[k.position]
		data = appendRunTime(data, previous, k.at)
		previous = k.at.Unix()
	}
	block := s2.Encode(nil, data)
	// Include enough space for the head positions and their exact instants.
	if len(block) > runTimeBudget || len(block)+2*runHeadSize*(8+14) > limit*3/4 {
		return nil
	}
	return bytes.Clone(block)
}

// Rehydrate just the immutable instants. Group membership and order are
// authenticated by the old seal and this walk's per-file observations.
// Changed groups always supply their own complete set of fresh values.
func (w *runWalk) restoreTimes(keys []runSortKey, idx *runIndex) error {
	n := 0
	var remaining [runGroups]int
	for i, g := range idx.groups {
		if w.groups[i].loaded == nil && g.count != w.stamps[i].count {
			return errRunRetry
		}
		remaining[i] = g.count
		n += g.count
	}
	raw := idx.large.packed
	size, err := s2.DecodedLen(raw)
	if err != nil || n < runHeadSize || n > runTimeBudget/2 || size < 2*n || size > 15*n {
		return errRunRetry
	}
	data, err := s2.Decode(nil, raw)
	if err != nil {
		return errRunRetry
	}
	// Removing the changed groups from both full-name orders leaves
	// exactly the same sequence. Consume old deltas even for removed
	// names, but assign instants only to matching unchanged positions.
	groups := w.positionsByGroup()
	pos := 0
	skipChanged := func() {
		for pos < len(keys) && w.groups[groups[keys[pos].position]].loaded != nil {
			pos++
		}
	}
	reader := runTimeReader{data: data[n:]}
	for _, g := range data[:n] {
		at, ok := reader.next()
		if !ok || int(g) >= runGroups || remaining[g] == 0 {
			return errRunRetry
		}
		remaining[g]--
		if w.groups[g].loaded != nil {
			continue
		}
		skipChanged()
		if pos == len(keys) || groups[keys[pos].position] != g {
			return errRunRetry
		}
		keys[pos].at = at
		pos++
	}
	skipChanged()
	if len(reader.data) != 0 || pos != len(keys) {
		return errRunRetry
	}
	return nil
}

// Time streams outside the compressed representation are stored in walk
// order. Rebuild this temporary order only when a large block does not fit.
func (idx *runIndex) storeGroupTimes(keys []runSortKey) {
	ordered := make([]time.Time, len(keys))
	for _, k := range keys {
		ordered[k.position] = k.at
	}
	idx.packGroupInstants(ordered)
}
