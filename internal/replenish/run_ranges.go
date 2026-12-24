package replenish

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"sort"
	"time"
)

// For groups whose exact time streams do not fit, keep high bits of the
// time range at each traversal position. Ranges never depend on the page
// requested. At most 128 * 512 B of assignments fit alongside the existing
// exact time streams and owner hints within the 352 KiB target budget.
const (
	runRangeBits  = 6
	runRangeCount = 1 << runRangeBits
	runRangeBytes = 512
)

type runRanges struct {
	byGroup [runGroups]runRangeIDs
	spans   [runRangeCount]runSpan
}

type runRangeIDs struct {
	data         []byte
	width, extra uint32 // the first extra positions have width+1 bits
}

// A group with a complete time stream does not need approximate labels.
// Otherwise divide the fixed budget evenly and use leftover bits to
// refine the first few positions. One byte pads the last 16-bit window.
// If one bit per row does not fit, keep the full-group fallback.
func runRangeShape(n int, stream []byte) (width, extra uint32, size int) {
	const capacity = (runRangeBytes - 1) * 8
	if len(stream) != 0 || n <= 0 || n > capacity {
		return 0, 0, 0
	}
	bits := min(n*runRangeBits, capacity)
	return uint32(bits / n), uint32(bits % n), (bits+7)/8 + 1
}

func newRunRangeIDs(n int, stream []byte) runRangeIDs {
	width, extra, size := runRangeShape(n, stream)
	return runRangeIDs{make([]byte, size), width, extra}
}

func (ids runRangeIDs) slot(i int) (bit, width int) {
	width = int(ids.width)
	if i < int(ids.extra) {
		return i * (width + 1), width + 1
	}
	return i*width + int(ids.extra), width
}

// The half-open range includes every span sharing the stored high bits.
func (ids runRangeIDs) get(i int) (int, int) {
	bit, width := ids.slot(i)
	if width == 0 {
		return 0, runRangeCount
	}
	value := int(binary.LittleEndian.Uint16(ids.data[bit/8:]) >> (bit % 8))
	step := 1 << (runRangeBits - width)
	lo := (value & (1<<width - 1)) * step
	return lo, lo + step
}

func (ids runRangeIDs) put(i, id int) {
	bit, width := ids.slot(i)
	if width == 0 {
		return
	}
	b := ids.data[bit/8:]
	value := uint16(id >> (runRangeBits - width))
	binary.LittleEndian.PutUint16(b, binary.LittleEndian.Uint16(b)|value<<(bit%8))
}

type runInstant [12]byte

func (t runInstant) time() time.Time {
	return time.Unix(int64(binary.LittleEndian.Uint64(t[:])), int64(binary.LittleEndian.Uint32(t[8:]))).UTC()
}

type runSpan struct {
	first, last runInstant
	count       int
	digest      [sha256.Size]byte
}

// Fold from oldest to newest so a proven new leader only affects span 0.
// The digest commits to all ordered names and exact instants in a span.
func (b *runSpan) prepend(key runSortKey) {
	appendRunInstant(b.first[:0], key.at)
	if b.count == 0 {
		b.last = b.first
	}
	b.count++
	var buf [sha256.Size + 2 + 101 + 12]byte
	data := append(buf[:0], b.digest[:]...)
	b.digest = sha256.Sum256(appendRunOrder(data, key.name, key.at))
}

func (w *runWalk) buildRanges(order *runGroupTimes, keys []runSortKey) *runRanges {
	if order.byGroup == nil {
		return nil
	}
	// Preserve the sorted intervals even before the first stream
	// overflows. A later prepend can populate just the changed group.
	ranges := new(runRanges)
	var starts [runGroups]int
	pos := 0
	singleOnly := true
	for i, g := range w.stamps {
		starts[i], pos = pos, pos+g.count
		ranges.byGroup[i] = newRunRangeIDs(g.count, order.byGroup[i])
		if ranges.byGroup[i].width != 0 {
			singleOnly = false
		}
	}
	groups := w.positionsByGroup()
	for i := len(keys) - 1; i >= 0; i-- {
		k := keys[i]
		if i > 0 && k.at.Equal(keys[i-1].at) {
			return nil // unstable legacy tie order
		}
		span := int(uint64(i) * runRangeCount / uint64(len(keys)))
		g := groups[k.position]
		ranges.byGroup[g].put(k.position-starts[g], span)
		ranges.spans[span].prepend(k)
	}
	order.singleOnly = singleOnly
	return ranges
}

// A new leader changes only the first span. The checked group may gain
// or lose a time stream. Rebuild its labels from the verified instants,
// never from a previous label that might lack a necessary bit.
func (r *runRanges) prepend(group, pos int, entries []runSortKey, stream []byte) *runRanges {
	if r == nil {
		return nil
	}
	next := *r
	next.spans[0].prepend(entries[pos])
	ids := newRunRangeIDs(len(entries), stream)
	if ids.width > 0 {
		for j, key := range entries {
			span := sort.Search(runRangeCount, func(i int) bool {
				return !runBefore(next.spans[i].last.time(), key.at)
			})
			if span == runRangeCount || runBefore(key.at, next.spans[span].first.time()) {
				return nil
			}
			ids.put(j, span)
		}
	}
	next.byGroup[group] = ids
	return &next
}

func (r *runRanges) seal(write func([]byte)) {
	for _, ids := range r.byGroup {
		write(ids.data)
	}
	var n [8]byte
	for i := range r.spans {
		b := &r.spans[i]
		binary.LittleEndian.PutUint64(n[:], uint64(b.count))
		write(n[:])
		write(b.first[:])
		write(b.last[:])
		write(b.digest[:])
	}
}

// A whole span can be skipped only if the other target cannot push it
// onto the requested page. Strict comparisons include all possible ties.
// For a peer without ranges, assume all of its rows could fall on either side.
func (r *runRanges) window(peer *runRanges, peerRows, start, end int) (lo, hi, skip int) {
	hi = runRangeCount
	preceding := 0
	for i, b := range r.spans {
		before, after := 0, 0
		if peer != nil {
			for _, other := range peer.spans {
				if runBefore(other.last.time(), b.first.time()) {
					before += other.count
				}
				if runBefore(b.last.time(), other.first.time()) {
					after += other.count
				}
			}
		}
		if preceding+before >= end {
			hi = i
			break
		}
		preceding += b.count
		if preceding+peerRows-after <= start {
			skip = preceding
			lo = i + 1
		}
	}
	return
}

func (v *runTargetView) rangeKeys(ctx context.Context, peer *runRanges, peerRows, start, end int) ([]runSortKey, int, error) {
	idx, w := v.index, v.walk
	r := idx.large.ranges
	lo, hi, skip := r.window(peer, peerRows, start, end)
	count := 0
	for _, span := range r.spans[lo:hi] {
		count += span.count
	}
	if count == 0 {
		return nil, skip, nil
	}
	if v.sorted != nil {
		return v.sorted[skip : skip+count], skip, nil
	}
	keys := make([]runSortKey, 0, count)
	first, last := r.spans[lo].first.time(), r.spans[hi-1].last.time()
	for i := range w.groups {
		g, ids := &w.groups[i], r.byGroup[i]
		times := runTimeReader{data: idx.large.byGroup[i]}
		for j, name := range g.entries {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			key := runSortKey{name: name}
			switch {
			case g.loaded != nil:
				key = g.loaded[j]
			case len(idx.large.byGroup[i]) > 0:
				at, ok := times.next()
				if !ok {
					return nil, 0, errRunRetry
				}
				key.at = at
			default:
				from, until := ids.get(j)
				if until <= lo || from >= hi {
					continue
				}
				run, err := w.service.loadRun(name.target(), name.id())
				if err != nil {
					return nil, 0, ErrStorage
				}
				if run.Code == "started" {
					return nil, 0, errRunRetry
				}
				key.at = run.At
			}
			// An approximate range may also include adjacent spans.
			if !runBefore(key.at, first) && !runBefore(last, key.at) {
				keys = append(keys, key)
			}
		}
	}
	if len(keys) != count {
		return nil, 0, errRunRetry
	}
	if err := sortRunTimes(ctx, keys); err != nil {
		return nil, 0, err
	}
	offset := 0
	for _, expected := range r.spans[lo:hi] {
		var got runSpan
		for i := offset + expected.count - 1; i >= offset; i-- {
			got.prepend(keys[i])
		}
		if got != expected {
			return nil, 0, errRunRetry
		}
		offset += expected.count
	}
	return keys, skip, nil
}
