package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"reflect"
	"runtime"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

// Force a narrow time budget on small real files. Leave exact streams in
// half of the groups and demand a replay for a cross-target boundary tie.
func TestRunHistoryRangePages(t *testing.T) {
	if !historyVersions {
		t.Skip("no versioned directory walk")
	}
	s := historyService(t, t.TempDir())
	var views [len(historyTargets)]runTargetView
	var dense, complete runTargetView
	for i, target := range historyTargets {
		if err := os.MkdirAll(s.runDir(target), 0700); err != nil {
			t.Fatal(err)
		}
		n := 620 - 111*i
		for j := range n {
			r := historyRun(j*2 + i)
			if i == 1 && j == 183 {
				r.At = historyRun(j * 2).At
			}
			r.Target = target
			raw, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(s.runPath(target, r.OperationID), raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if runtime.GOOS == "linux" {
		// The test replays a single walk. Let Linux change timestamps
		// become trustworthy before sampling any of its versions.
		time.Sleep(time.Second)
	}
	for i, target := range historyTargets {
		view, err := s.observeRunTarget(t.Context(), i, new(runWalk))
		if errors.Is(err, errRunWalkUnsupported) {
			t.Skip("unsupported walk")
		}
		if err != nil {
			t.Fatal(err)
		}
		n := view.walk.total
		keys, idx, err := view.walk.sortPage(t.Context(), nil, 0, n)
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			dense = runTargetView{walk: view.walk, index: idx}
		}
		partial := *idx
		partial.ranks = nil
		partial.storeGroupTimes(keys)
		partial.times = encodeRunEdge(keys[:runHeadSize], partial.large.head[:])
		partial.large.tailTimes = encodeRunEdge(keys[n-runHeadSize:], partial.large.tail[:])
		partial.large.strictEdges = strictRunEdges(keys)
		if i == 0 {
			complete = checkFirstRangeLoss(t, view.walk, partial, keys)
		}
		for g := range view.walk.groups {
			if g%2 == 0 {
				partial.large.byGroup[g] = nil
			}
			view.walk.groups[g].loaded = nil
		}
		partial.large.ranges = view.walk.buildRanges(partial.large, keys)
		if partial.large.ranges == nil || partial.large.singleOnly {
			t.Fatal("missing cross-target ranges")
		}
		for i, stream := range partial.large.byGroup {
			if len(stream) > 0 && cap(partial.large.ranges.byGroup[i].data) > 0 {
				t.Fatal("labels duplicate an exact time stream")
			}
		}
		partial.seal = partial.checksum(target)
		views[i] = runTargetView{walk: view.walk, index: &partial}
	}
	combined := fullHistory(t, s, "", "")
	exercise := func(pair [len(historyTargets)]runTargetView, target string, starts ...int) {
		t.Helper()
		want := combined
		if target != "" {
			want = fullHistory(t, s, target, "")
		}
		if len(starts) == 0 {
			starts = []int{0, 100, 101, 149, 305, 498, 661, 746, 760, 761, 762, len(want) - 111, len(want) - 100, len(want) - 1}
		}
		for _, size := range []int{1, 15, 100} {
			for _, start := range starts {
				if start >= len(want) {
					continue
				}
				end := min(start+size, len(want))
				part, err := globalRunPage(t.Context(), &pair, start, end)
				if err != nil {
					t.Fatalf("page %d:%d: %v", start, end, err)
				}
				rows, count, err := s.loadRunPage(t.Context(), "", part, len(want))
				if err != nil || count != len(want) || !reflect.DeepEqual(rows, want[start:end]) {
					t.Fatalf("target=%s page=%d:%d count=%d err=%v", target, start, end, count, err)
				}
			}
		}
	}
	// The tie at ranks 761/762 must follow the original two-target sort.
	exercise([2]runTargetView{complete, dense}, "", 761, 762)
	exercise(views, "")
	exercise([2]runTargetView{views[0], dense}, "")
	exercise([2]runTargetView{views[0], {}}, "cpa")
	now := views[0]
	if now.index.seal != now.index.checksum("cpa") {
		t.Fatal("read mutated the index")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := now.pageKeys(ctx, 181, 196); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled page returned keys", err)
	}
	// The order proof must reject changed instants even after enumeration.
	// Corrupt a packet in the omitted half of the fixture at a known rank.
	ranges := now.index.large.ranges
	for i, g := range now.walk.groups {
		if i%2 != 0 || len(ranges.byGroup[i].data) <= 1 {
			continue
		}
		for j, name := range g.entries {
			span, _ := ranges.byGroup[i].get(j)
			// Keep the same interior quartile when the span count changes.
			if span < runRangeCount/4 || span > runRangeCount/2 {
				continue
			}
			run, err := s.loadRun(name.target(), name.id())
			if err != nil {
				t.Fatal(err)
			}
			run.At = historyRun(50000).At
			writeHistoryRun(t, s, run)
			rank := (span*now.walk.total + runRangeCount - 1) / runRangeCount
			if rank < runHeadSize || rank >= now.walk.total-runHeadSize {
				t.Fatal("fixture did not reach the interior range", span, rank)
			}
			if _, err := now.pageKeys(t.Context(), rank, rank+1); !errors.Is(err, errRunRetry) {
				t.Fatal("accepted stale range", err)
			}
			return
		}
	}
	t.Fatal("fixture did not exercise a missing time")
}

// Keep a complete copy for the cross-target tie. Reserve the spare stream
// capacity in a different group to force a first loss with one new leader.
func checkFirstRangeLoss(t *testing.T, w *runWalk, idx runIndex, keys []runSortKey) runTargetView {
	t.Helper()
	large, streams := *idx.large, *idx.large.byGroup
	idx.large, large.byGroup = &large, &streams
	large.ranges = w.buildRanges(&large, keys)
	if large.ranges == nil || !large.singleOnly {
		t.Fatal("complete streams need single-target ranges")
	}
	const name = runName("\x00\x0d\x00\x00\x00\x00append00.json")
	group := int(crc32.ChecksumIEEE([]byte(name.file())) % runGroups)
	spare := runTimeBudget
	for i, stream := range streams {
		if len(stream) > 0 && cap(large.ranges.byGroup[i].data) != 0 {
			t.Fatal("unexpected labels on an exact stream")
		}
		spare -= cap(stream)
	}
	other := (group + 1) % runGroups
	data := streams[other]
	streams[other] = make([]byte, len(data), cap(data)+spare)
	copy(streams[other], data)
	idx.seal = idx.checksum("cpa")

	next := &runWalk{stamps: w.stamps}
	next.stamps[group].count++
	next.stamps[group].order[0] ^= 1
	leader := runSortKey{name: name, at: keys[0].at.Add(time.Second)}
	next.groups[group].loaded = append([]runSortKey{leader}, w.groups[group].loaded...)
	got := next.prependRun(&idx)
	if got == nil || !got.large.singleOnly || got.large.ranges == nil || len(got.large.byGroup[group]) != 0 ||
		got.large.ranges.byGroup[group].width == 0 || len(streams[group]) == 0 || idx.seal != idx.checksum("cpa") {
		t.Fatal("first loss discarded its ranges or mutated the prior order")
	}
	return runTargetView{walk: w, index: &idx}
}

// Cover every bit alignment, a full owner filter and the largest retained
// exact streams, including headers and allocation capacities.
func TestRunHistoryRangeFootprint(t *testing.T) {
	const target = "sub2api"
	idx := &runIndex{large: &runGroupTimes{byGroup: new([runGroups][]byte), strictEdges: true, ranges: new(runRanges)}, owners: new(runOwnerHints)}
	idx.times = make([]byte, 14*runHeadSize)
	idx.large.tailTimes = make([]byte, 14*runHeadSize)
	used := 0
	for i := range idx.groups {
		const n = (runRangeBytes - 1) * 8 / runRangeBits
		idx.groups[i].count = n
		idx.groups[i].positions = &runPositionMasks{open: runPositionMask{1}, accounts: runPositionMask{1}}
		idx.owners[i] = make([]byte, ownerGroupBytes)
		if i == 0 {
			idx.groups[i].count = 24576
			idx.large.byGroup[i] = make([]byte, runTimeBudget)
			continue
		}
		ids := newRunRangeIDs(n, nil)
		for j := range n {
			ids.put(j, (j*7+i)%runRangeCount)
		}
		for j := range n {
			if lo, hi := ids.get(j); lo != (j*7+i)%runRangeCount || hi != lo+1 {
				t.Fatal("misaligned range id", i, j)
			}
		}
		idx.large.ranges.byGroup[i] = ids
		used += cap(ids.data)
	}
	if used != (runGroups-1)*runRangeBytes || historyFootprint(t, idx) > 352<<10 {
		t.Fatal("range metadata exceeds budget", used, historyFootprint(t, idx))
	}
	idx.seal = idx.checksum(target)
	if !idx.valid(target) {
		t.Fatal("invalid worst-case shape")
	}
	idx.large.singleOnly = true
	if idx.valid(target) {
		t.Fatal("range policy missing from seal")
	}
	idx.large.singleOnly = false
	idx.large.byGroup[1] = make([]byte, idx.groups[1].count)
	full := idx.large.byGroup[0]
	idx.large.byGroup[0] = full[: len(full)-idx.groups[1].count : len(full)-idx.groups[1].count]
	idx.seal = idx.checksum(target)
	if idx.valid(target) {
		t.Fatal("redundant labels accepted")
	}
	idx.large.byGroup[0], idx.large.byGroup[1] = full, nil
	idx.seal = idx.checksum(target)
	idx.large.ranges.byGroup[1].extra++
	if idx.valid(target) {
		t.Fatal("corrupt prefix length")
	}
	idx.large.ranges.byGroup[1].extra--
	idx.large.ranges.byGroup[1].data[9]++
	if idx.valid(target) {
		t.Fatal("corrupt assignment")
	}
	idx.large.ranges.byGroup[1].data[9]--
	idx.large.ranges.spans[0].digest[14]++
	if idx.valid(target) {
		t.Fatal("corrupt span proof")
	}
	t.Logf("positionBytes=%d totalIndexBytes=%d", used, historyFootprint(t, idx))
}

// Check every change of minimum width, including loss of all labels.
func TestRunHistoryRangeDensityTransitions(t *testing.T) {
	for width := runRangeBits; width > 0; width-- {
		n := (runRangeBytes - 1) * 8 / width
		for _, count := range []int{n, n + 1} {
			ids := newRunRangeIDs(count, nil)
			if int(ids.width) != width-(count-n) || cap(ids.data) > runRangeBytes {
				t.Fatal("invalid width", width, count)
			}
			for i := range count {
				ids.put(i, (i*11)%runRangeCount)
			}
			for i := range count {
				id := i * 11 % runRangeCount
				if lo, hi := ids.get(i); lo > id || hi <= id {
					t.Fatal("lost candidate", width, i, id, lo)
				}
			}
		}
	}
}

// Concentrate synthetic names in a few groups to exercise every density
// without creating a huge fixture. Adjacent ranges share the same prefix
// in the coarse groups, but only exact instants belong in the result.
func TestRunHistoryRangeMixedDensities(t *testing.T) {
	w := new(runWalk)
	want := []int{4089, 2060, 1450, 1220, 920, 710, 300}
	total := 0
	for _, n := range want {
		total += n
	}
	for id := 0; w.total < total; id++ {
		name := []byte(fmt.Sprintf("order-%08d.json", id))
		g := int(crc32.ChecksumIEEE(name) % runGroups)
		if g < len(want) && w.stamps[g].count < want[g] {
			w.add(nil, 1, name, runVersion{Version: privatefile.Version{Inode: uint64(id + 1)}})
		}
	}
	pos := 0
	for i := range w.groups {
		g := &w.groups[i]
		g.loaded = make([]runSortKey, 0, w.stamps[i].count)
		for _, name := range g.entries {
			// Interleave fast and slow groups through all 64 spans.
			at := time.Unix(int64(pos*7919%total), int64(pos+1)).UTC()
			g.loaded = append(g.loaded, runSortKey{name: name, at: at})
			pos++
		}
	}
	union, idx, err := w.sortPage(t.Context(), nil, 0, total)
	if err != nil {
		t.Fatal(err)
	}
	idx.ranks = nil
	idx.large = &runGroupTimes{byGroup: new([runGroups][]byte)}
	idx.large.ranges = w.buildRanges(idx.large, union)
	if idx.large.ranges == nil {
		t.Fatal("missing mixed-density ranges")
	}
	// Loaded groups bypass the labels on page reads. Check the initial
	// packed high bits in traversal order, independently of slot and get.
	spans := make([]int, total)
	for rank, key := range union {
		spans[key.position] = rank * runRangeCount / total
	}
	for g, n := range want {
		ids := idx.large.ranges.byGroup[g]
		extra := 0
		if g > 0 && g < runRangeBits {
			extra = (runRangeBytes - 1) * 8 % n
		}
		if int(ids.width) != g || int(ids.extra) != extra || g == 0 && len(ids.data) != 0 {
			t.Fatalf("group %d has unexpected layout: width %d, extra %d, bytes %d", g, ids.width, ids.extra, len(ids.data))
		}
		bit := 0
		for j, span := range spans[:n] {
			width := g
			if j < extra {
				width++
			}
			for b := runRangeBits - width; b < runRangeBits; b++ {
				if ids.data[bit/8]>>(bit%8)&1 != byte(span>>b)&1 {
					t.Fatalf("group %d row %d packed bit %d disagrees with span %d", g, j, bit, span)
				}
				bit++
			}
		}
		spans = spans[n:]
	}
	v := runTargetView{walk: w, index: idx}
	for start := runHeadSize; start < total-runHeadSize; start += 185 {
		got, err := v.pageKeys(t.Context(), start, start+100)
		if err != nil || len(got) != 100 {
			t.Fatal("incomplete coarse range", start, err)
		}
		for j, k := range got {
			if k.name != union[start+j].name || !k.at.Equal(union[start+j].at) {
				t.Fatal("wrong surviving range", start, j)
			}
		}
	}
}

// Exercise actual insertions at both ends, the prefix boundary and interior
// slots. Group 0 alternately loses and regains its exact time stream.
func TestRunHistoryRangePrefixInsertions(t *testing.T) {
	const bits = (runRangeBytes - 1) * 8
	const name = runName("\x00\x0d\x00\x00\x00\x00append00.json")
	key := func(rank int) runSortKey {
		return runSortKey{name: name, at: time.Unix(1700000000-int64(rank), 1).UTC()}
	}
	for _, start := range []int{0, 677, 780, 813, 1016, 1358, 1562, 2038, 4082} {
		r := new(runRanges)
		// Each span includes both boundary instants.
		for i := range r.spans {
			r.spans[i].prepend(key(2*i + 1))
			r.spans[i].prepend(key(2 * i))
		}
		if r.prepend(0, 0, []runSortKey{key(-1), key(2 * runRangeCount)}, nil) != nil {
			t.Fatal("accepted an instant outside the retained order")
		}
		entries := make([]runSortKey, start)
		labels := make([]int, start)
		for i := range entries {
			rank := (i*29 + 13) % (2 * runRangeCount)
			entries[i], labels[i] = key(rank), rank/2
		}
		for add := 0; add < 24; add++ {
			n := len(entries)
			pos := (add*193 + 37) % (n + 1)
			switch add % 5 {
			case 0:
				pos = 0
			case 1:
				pos = n
			case 2:
				pos = int(r.byGroup[0].extra)
			case 3:
				pos = max(0, int(r.byGroup[0].extra)-1)
			}
			entries = append(entries, runSortKey{})
			copy(entries[pos+1:], entries[pos:])
			entries[pos] = key(-1 - add)
			labels = append(labels, 0)
			copy(labels[pos+1:], labels[pos:])
			labels[pos] = 0
			n++
			var stream []byte
			if add%4 == 2 {
				stream = encodeRunEdge(entries, nil)
			}
			old := &runIndex{large: &runGroupTimes{ranges: r}}
			before := old.checksum("cpa")
			next := r.prepend(0, pos, entries, stream)
			if next == nil || old.checksum("cpa") != before {
				t.Fatal("missing ranges or mutated prior order")
			}
			ids := next.byGroup[0]
			width := min(runRangeBits, bits/n)
			if stream != nil {
				width = 0
			}
			extra := 0
			if width > 0 && width < runRangeBits {
				extra = bits % n
			}
			if int(ids.width) != width || int(ids.extra) != extra || cap(ids.data) > runRangeBytes || width == 0 && cap(ids.data) != 0 {
				t.Fatal("unexpected shape", n, ids.width, ids.extra, cap(ids.data))
			}
			for i, id := range labels {
				w := width
				if i < extra {
					w++
				}
				step := runRangeCount >> w
				if lo, hi := ids.get(i); lo != id/step*step || hi != lo+step {
					t.Fatal("incorrect interval", n, pos, i, id, lo, hi)
				}
			}
			r = next
		}
	}
}

func TestRunHistoryRangeOversizedGroups(t *testing.T) {
	for _, n := range []int{0, 4089, 1 << 30} {
		ids := newRunRangeIDs(n, nil)
		if ids.width != 0 || ids.extra != 0 || cap(ids.data) != 0 {
			t.Fatal("unexpected allocation for empty or oversized group", n)
		}
		if n != 0 {
			ids.put(n-1, 51)
			if lo, hi := ids.get(n - 1); lo != 0 || hi != runRangeCount {
				t.Fatal("oversized group narrowed", n)
			}
		}
	}
}
