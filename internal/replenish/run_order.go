package replenish

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"sort"
	"time"
)

// All shared data is immutable. The seal covers the scope, version stamps
// and all numeric order data, so accidental damage forces a cold read.
type runIndex struct {
	groups [runGroups]runGroupStamp
	ranks  []uint16       // group traversal position -> original time-sort position
	times  []byte         // lossless signed deltas in time-sort order
	large  *runGroupTimes // no complete permutation above maxIndexedRuns
	owners *runOwnerHints
	seal   [sha256.Size]byte
}

// Each target has one representation. Dense ranks cover up to 16,384
// entries. Compact targets retain the two edges and either a lossless
// time block or group streams, retrieving missing instants on demand.
// Even with a full 64 KiB child filter, headers and backing stores fit
// in 352 KiB per target (two targets total).
const (
	// Budget for every group having all masks and a 64-bit pointer.
	// Empty groups need only the pointer, even on a two-target head read.
	runTimeBudget = (192 << 10) - runGroups*(8+(2+runActivityKinds)*len(runPositionMask{}))
	runHeadSize   = 101 // max page size plus one boundary key for a tie check
)

type runGroupTimes struct {
	// These are mutually exclusive. An immutable, lossless block can
	// replace all the group streams only if it fits the same byte budget.
	byGroup     *[runGroups][]byte
	packed      []byte
	head, tail  [runHeadSize]int // traversal positions, not file names
	tailTimes   []byte
	strictEdges bool // both edges and their first omitted neighbors are untied
	singleOnly  bool // no filterable group at the last full sort
	ranges      *runRanges
}

func (idx *runIndex) valid(target string) bool {
	complete := idx.large == nil
	count := 0
	budget := runTimeBudget
	for i, g := range idx.groups {
		if g.last < 0 || g.last > g.count || g.nanos >= 1e9 || g.count < 0 || g.bytes < 0 || g.bytes > (runNamePrefix+255)*g.count {
			return false
		}
		count += g.count
		if !complete && idx.large.byGroup != nil {
			if hints := idx.large.ranges; hints != nil {
				width, extra, size := runRangeShape(g.count, idx.large.byGroup[i])
				ids := hints.byGroup[i]
				if ids.width != width || ids.extra != extra || len(ids.data) != size || cap(ids.data) != size {
					return false
				}
			}
			data := idx.large.byGroup[i]
			budget -= cap(data)
			if budget < 0 || len(data) != 0 && len(data) < g.count {
				return false
			}
		}
		if idx.owners != nil && cap(idx.owners[i]) > ownerGroupBytes {
			return false
		}
	}
	if complete {
		if count != len(idx.ranks) || cap(idx.ranks) > maxIndexedRuns || cap(idx.times) > (binary.MaxVarintLen64+4)*maxIndexedRuns {
			return false
		}
	} else {
		large := idx.large
		packed := large.byGroup == nil
		if packed && large.strictEdges || large.ranges != nil && !large.strictEdges || large.singleOnly && large.ranges == nil {
			return false
		}
		if packed != (len(large.packed) > 0) || cap(large.packed) > runTimeBudget || cap(idx.ranks) != 0 || max(cap(idx.times), cap(large.tailTimes)) > (binary.MaxVarintLen64+4)*runHeadSize {
			return false
		}
		if packed && (count < runHeadSize || count > runTimeBudget/2) || !packed && count <= maxIndexedRuns {
			return false
		}
		for i, pos := range large.head {
			if pos < 0 || pos >= count || large.tail[i] < 0 || large.tail[i] >= count {
				return false
			}
		}
	}
	return idx.checksum(target) == idx.seal
}

func (idx *runIndex) checksum(target string) [sha256.Size]byte {
	// Hash bounded chunks. Copying the complete index into another buffer
	// on every validation would couple hot-read allocation to its capacity.
	h := sha256.New()
	var buf [1024]byte
	write := func(data []byte) {
		binary.LittleEndian.PutUint64(buf[:], uint64(len(data)))
		h.Write(buf[:8])
		h.Write(data)
	}
	write([]byte(target))
	binary.LittleEndian.PutUint64(buf[:], uint64(len(idx.ranks)))
	h.Write(buf[:8])
	chunk := buf[:0]
	for _, rank := range idx.ranks {
		chunk = binary.LittleEndian.AppendUint16(chunk, rank)
		if len(chunk) == len(buf) {
			h.Write(chunk)
			chunk = buf[:0]
		}
	}
	h.Write(chunk)
	for _, g := range idx.groups {
		chunk = append(buf[:0], g.digest[:]...)
		chunk = append(chunk, g.order[:]...)
		if g.positions == nil {
			chunk = append(chunk, 0)
		} else {
			chunk = append(chunk, 1)
			chunk = append(chunk, g.positions.open[:]...)
			chunk = append(chunk, g.positions.accounts[:]...)
			for i := range g.positions.activities {
				chunk = append(chunk, g.positions.activities[i][:]...)
			}
		}
		chunk = binary.LittleEndian.AppendUint64(chunk, uint64(g.count))
		chunk = binary.LittleEndian.AppendUint64(chunk, uint64(g.bytes))
		chunk = binary.LittleEndian.AppendUint64(chunk, uint64(g.last))
		chunk = binary.LittleEndian.AppendUint64(chunk, g.seconds)
		chunk = binary.LittleEndian.AppendUint32(chunk, g.nanos)
		if g.volatile {
			chunk = append(chunk, 1)
		} else {
			chunk = append(chunk, 0)
		}
		if g.checkInventory {
			chunk = append(chunk, 1)
		} else {
			chunk = append(chunk, 0)
		}
		h.Write(chunk)
	}
	write(idx.times)
	if idx.large != nil {
		h.Write([]byte{1})
		flags := byte(0)
		if idx.large.strictEdges {
			flags |= 1
		}
		if idx.large.singleOnly {
			flags |= 2
		}
		h.Write([]byte{flags})
		if idx.large.ranges != nil {
			idx.large.ranges.seal(write)
		}
		write(idx.large.tailTimes)
		for i, pos := range idx.large.head {
			binary.LittleEndian.PutUint64(buf[:], uint64(pos))
			binary.LittleEndian.PutUint64(buf[8:], uint64(idx.large.tail[i]))
			h.Write(buf[:16])
		}
		if idx.large.byGroup == nil {
			write(idx.large.packed)
		} else {
			for _, group := range idx.large.byGroup {
				write(group)
			}
		}
	}
	if idx.owners != nil {
		h.Write([]byte{2})
		for _, bits := range idx.owners {
			write(bits)
		}
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

// UnixNano wraps for old zero timestamps and dates beyond 2262. Keep a
// separate fraction marker and preserve the full JSON time range instead.
func appendRunTime(dst []byte, previous int64, at time.Time) []byte {
	delta := (at.Unix() - previous) << 1
	if at.Nanosecond() != 0 {
		delta |= 1
	}
	dst = binary.AppendVarint(dst, delta)
	if at.Nanosecond() != 0 {
		dst = binary.LittleEndian.AppendUint32(dst, uint32(at.Nanosecond()))
	}
	return dst
}

func (idx *runIndex) readTimes(start, end int) []time.Time {
	return decodeRunTimes(idx.times, start, end)
}

// Use the same decoder for compressed lexical streams and page edges.
type runTimeReader struct {
	data []byte
	sec  int64
}

func (r *runTimeReader) next() (time.Time, bool) {
	delta, n := binary.Varint(r.data)
	if n <= 0 {
		return time.Time{}, false
	}
	r.data = r.data[n:]
	r.sec += delta >> 1
	var fraction uint32
	if delta&1 != 0 {
		if len(r.data) < 4 {
			return time.Time{}, false
		}
		fraction = binary.LittleEndian.Uint32(r.data)
		if fraction >= 1e9 {
			return time.Time{}, false
		}
		r.data = r.data[4:]
	}
	return time.Unix(r.sec, int64(fraction)).UTC(), true
}

func decodeRunTimes(data []byte, start, end int) []time.Time {
	result := make([]time.Time, end-start)
	reader := runTimeReader{data: data}
	for i := range end {
		at, ok := reader.next()
		if !ok {
			return nil
		}
		if i >= start {
			result[i-start] = at
		}
	}
	return result
}

type runSortKey struct {
	name     runName
	at       time.Time
	position int
	first    *Run
}

func (w *runWalk) samePage(old *runIndex, start, end int) []runSortKey {
	keys := make([]runSortKey, end-start)
	if old.large != nil {
		pos, encoded := old.large.head[:], old.times
		if end > runHeadSize {
			base := w.total - runHeadSize
			start, end = start-base, end-base
			pos, encoded = old.large.tail[:], old.large.tailTimes
		}
		if start < 0 || end > len(pos) {
			return nil
		}
		times := decodeRunTimes(encoded, start, end)
		if times == nil {
			return nil
		}
		w.fillHead(pos[start:end], keys, times)
		return keys
	}
	times := old.readTimes(start, end)
	if times == nil {
		return nil
	}
	pos := 0
	for i := range w.groups {
		g := &w.groups[i]
		for j, name := range g.entries {
			rank := int(old.ranks[pos])
			pos++
			if rank >= start && rank < end {
				key := &keys[rank-start]
				key.name, key.at = name, times[rank-start]
				if g.loaded != nil {
					key.first = g.loaded[j].first
				}
			}
		}
	}
	return keys
}

// Each edge of the order retains at most 101 positions. Visit just the
// groups containing them, without a map lookup for every file in the walk.
func (w *runWalk) fillHead(positions []int, keys []runSortKey, times []time.Time) {
	var ranks [runHeadSize]int
	for i := range positions {
		ranks[i] = i
	}
	pending := ranks[:len(positions)]
	slices.SortFunc(pending, func(a, b int) int { return cmp.Compare(positions[a], positions[b]) })
	offset := 0
	for i := range w.groups {
		if len(pending) == 0 {
			return
		}
		g := &w.groups[i]
		end := offset + w.stamps[i].count
		if positions[pending[0]] < end {
			for j, name := range g.entries {
				rank := pending[0]
				if positions[rank] != offset+j {
					continue
				}
				key := &keys[rank]
				key.name, key.at = name, times[rank]
				if g.loaded != nil {
					key.first = g.loaded[j].first
				}
				pending = pending[1:]
				if len(pending) == 0 || positions[pending[0]] >= end {
					break
				}
			}
		}
		offset = end
	}
}

// Recreate the legacy input from unchanged groups and this request's verified
// bodies. A dense rank is only interpreted against the matching old walk.
func (w *runWalk) lexicalKeys(ctx context.Context, old *runIndex) ([]runSortKey, error) {
	var previous []time.Time
	if old != nil && old.large == nil {
		previous = old.readTimes(0, len(old.ranks))
		if previous == nil {
			return nil, errRunRetry
		}
	}
	keys := make([]runSortKey, 0, w.total)
	offset := 0
	for i := range w.groups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		g := &w.groups[i]
		switch {
		case g.loaded != nil:
			keys = append(keys, g.loaded...)
		case old == nil:
			return nil, errRunRetry
		case old.large != nil && old.large.byGroup == nil:
			// Assign the old block's instants after ordering the names.
			for _, name := range g.entries {
				keys = append(keys, runSortKey{name: name})
			}
		case old.large != nil && len(old.large.byGroup[i]) == 0 && w.stamps[i].count > 0:
			// These files already passed the group-version check. The
			// retained index knows the two edges, but not these instants.
			// Reopen only on a full replay, without changing owner hints
			// or appending duplicate query matches.
			err := w.readGroup(ctx, i, func(_ int, name runName, r *Run, _ int64) error {
				if r.Code == "started" {
					return errRunRetry
				}
				keys = append(keys, runSortKey{name: name, at: r.At})
				return nil
			})
			if err != nil {
				return nil, err
			}
		case old.large != nil:
			times := decodeRunTimes(old.large.byGroup[i], 0, w.stamps[i].count)
			if times == nil {
				return nil, errRunRetry
			}
			for j, name := range g.entries {
				keys = append(keys, runSortKey{name: name, at: times[j]})
			}
		default:
			for j, name := range g.entries {
				keys = append(keys, runSortKey{name: name, at: previous[old.ranks[offset+j]]})
			}
		}
		if old != nil {
			offset += old.groups[i].count
		}
	}
	for i := range keys {
		keys[i].position = i
	}
	if err := sortRunNames(ctx, keys); err != nil {
		return nil, err
	}
	if old != nil && old.large != nil && old.large.byGroup == nil {
		if err := w.restoreTimes(keys, old); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

// Keep a single comparator across the authoritative scan, the index,
// and the merged stream. Equal instants deliberately have no tie breaker.
func runBefore(a, b time.Time) bool { return a.After(b) }

// Feed the original time-only unstable sort exactly the same lexical input
// as os.ReadDir, including suffixes and target order. Never add a tie breaker.
func sortRunNames(ctx context.Context, keys []runSortKey) error {
	slices.SortFunc(keys, func(a, b runSortKey) int {
		if a.name[0] != b.name[0] {
			return cmp.Compare(a.name[0], b.name[0])
		}
		return cmp.Compare(a.name.file(), b.name.file())
	})
	if err := ctx.Err(); err != nil {
		return err
	}
	for i := 1; i < len(keys); i++ {
		a, b := keys[i-1].name, keys[i].name
		if a[0] == b[0] && a.file() == b.file() {
			return errRunRetry
		}
	}
	return nil
}

func sortRunTimes(ctx context.Context, keys []runSortKey) error {
	sort.Slice(keys, func(i, j int) bool { return runBefore(keys[i].at, keys[j].at) })
	return ctx.Err()
}

func (idx *runIndex) packGroupInstants(keys []time.Time) {
	idx.large = &runGroupTimes{byGroup: new([runGroups][]byte)}
	budget, offset := runTimeBudget, 0
	var buf []byte
	for i := range idx.groups {
		stamp := &idx.groups[i]
		group := keys[offset : offset+stamp.count]
		offset += stamp.count
		buf = buf[:0]
		var sec int64
		for _, key := range group {
			buf = appendRunTime(buf, sec, key)
			if len(buf) > budget {
				break
			}
			sec = key.Unix()
		}
		if len(buf) > budget {
			// The seal still covers the complete group version and both
			// edges. A nil stream requires reopening it for a full sort.
			continue
		}
		data := make([]byte, len(buf))
		copy(data, buf)
		idx.large.byGroup[i] = data
		budget -= len(buf)
	}
}

func (w *runWalk) sortPage(ctx context.Context, old *runIndex, start, end int) ([]runSortKey, *runIndex, error) {
	keys, err := w.lexicalKeys(ctx, old)
	if err != nil {
		return nil, nil, err
	}
	idx := &runIndex{groups: w.stamps, owners: w.owners}
	var block []byte
	// Preserve the user's dense order across subsequent status reads.
	// This avoids repeatedly switching back on each changed journal.
	dense := old != nil && len(old.ranks) > 0
	if w.total > maxIndexedRuns || !dense && (w.preferCompact || w.completionsOnly) {
		block = w.packTimes(keys)
	}
	switch {
	case block != nil:
		idx.large = &runGroupTimes{packed: block}
	case w.total > maxIndexedRuns:
		idx.storeGroupTimes(keys)
	default:
		idx.ranks = make([]uint16, w.total)
	}
	if err := sortRunTimes(ctx, keys); err != nil {
		return nil, nil, err
	}
	if idx.large != nil {
		idx.large.strictEdges = idx.large.byGroup != nil && strictRunEdges(keys)
		if idx.large.strictEdges {
			idx.large.ranges = w.buildRanges(idx.large, keys)
		}
		idx.times = encodeRunEdge(keys[:runHeadSize], idx.large.head[:])
		idx.large.tailTimes = encodeRunEdge(keys[len(keys)-runHeadSize:], idx.large.tail[:])
	} else {
		for i, k := range keys {
			idx.ranks[k.position] = uint16(i)
		}
		idx.times = encodeRunEdge(keys, nil)
	}
	return keys[start:end], idx, nil
}

func encodeRunEdge(keys []runSortKey, positions []int) []byte {
	data := make([]byte, 0, len(keys)+8)
	var prior int64
	for i, k := range keys {
		if positions != nil {
			positions[i] = k.position
		}
		data = appendRunTime(data, prior, k.at)
		prior = k.at.Unix()
	}
	if cap(data) > (binary.MaxVarintLen64+4)*len(keys) {
		dst := make([]byte, len(data))
		copy(dst, data)
		data = dst
	}
	return data
}
