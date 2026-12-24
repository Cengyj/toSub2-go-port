package replenish

import "crypto/sha256"

// The legacy time sort is unstable. Inserting even one run can permute
// ties anywhere in the input. Both retained edges and their first omitted
// neighbors must be strictly ordered before moving a head or tail rank.
func strictRunEdges(keys []runSortKey) bool {
	for i := 1; i <= runHeadSize; i++ {
		j := len(keys) - i
		if keys[i-1].at.Equal(keys[i].at) || keys[j].at.Equal(keys[j-1].at) {
			return false
		}
	}
	return true
}

// A single new leader is the normal publication after a completed round.
// Identify it by time, then prove that removing it gives the *entire* old
// order input in each group. A rename, second insertion, clock reversal,
// or changed timestamp in the same publication falls back to a full sort.
func (w *runWalk) prependRun(old *runIndex) *runIndex {
	if old == nil || old.large == nil || !old.large.strictEdges {
		return nil
	}
	group, offset, budget := -1, 0, runTimeBudget
	for i, before := range old.groups {
		after := w.stamps[i]
		if before.order != after.order {
			if group >= 0 || after.count != before.count+1 {
				return nil
			}
			group = i
		} else {
			if group < 0 {
				offset += after.count
			}
			budget -= cap(old.large.byGroup[i])
		}
	}
	if group < 0 {
		return nil
	}
	head := old.readTimes(0, runHeadSize)
	if head == nil {
		return nil
	}
	entries := w.groups[group].loaded
	extra := -1
	order := make([]byte, 0, w.stamps[group].bytes+8*len(entries))
	for i, key := range entries {
		if runBefore(key.at, head[0]) {
			if extra >= 0 {
				return nil
			}
			extra = i
		} else {
			order = appendRunOrder(order, key.name, key.at)
		}
	}
	if extra < 0 || sha256.Sum256(order) != old.groups[group].order {
		return nil
	}
	// A torn directory walk can yield the same name twice. Preserve
	// sortRunNames' uniqueness check even if the second open saw a newer
	// timestamp for it. Identical names always hash to the same group.
	for i, key := range entries {
		if i != extra && key.name.file() == entries[extra].name.file() {
			return nil
		}
	}
	// Only the inserted group needs a new stream. Never mutate the
	// currently published index, even if the read is canceled before its
	// closing directory check.
	large := *old.large
	streams := *large.byGroup
	streams[group] = nil
	if len(entries) <= budget {
		data := encodeRunEdge(entries, nil)
		if len(data) <= budget {
			streams[group] = make([]byte, len(data))
			copy(streams[group], data)
		}
	}
	large.byGroup = &streams
	large.ranges = large.ranges.prepend(group, extra, entries, streams[group])
	if old.large.ranges != nil && large.ranges == nil {
		return nil
	}
	// Positions are traversal offsets, independent of time rank. Inserting
	// at p shifts every old traversal position >= p in both retained edges.
	p := offset + extra
	shifted := func(pos int) int {
		if pos >= p {
			return pos + 1
		}
		return pos
	}
	var next [runHeadSize]runSortKey
	next[0].position, next[0].at = p, entries[extra].at
	for i := 1; i < runHeadSize; i++ {
		next[i].position, next[i].at = shifted(old.large.head[i-1]), head[i-1]
	}
	for i, pos := range old.large.tail {
		large.tail[i] = shifted(pos)
	}
	return &runIndex{groups: w.stamps, owners: w.owners, large: &large, times: encodeRunEdge(next[:], large.head[:])}
}
