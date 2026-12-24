package replenish

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

// Force the same missing-stream state on a small real directory. This
// exercises version checks, owners, At ties and FinishedAt independently
// without requiring tens of thousands of disk files for every test run.
func TestRunHistoryPartialOrderQueries(t *testing.T) {
	if !historyVersions {
		t.Skip("no re-usable file versions")
	}
	const n = 310
	const target = "sub2api"
	_, s := seedHistoryPaths(t, n)
	for i := 137; i < 165; i++ {
		r := historyRun(i)
		r.At = historyRun(150).At
		writeHistoryRun(t, s, r)
	}
	if runtime.GOOS == "linux" {
		// Linux does not trust same-tick versions until a full second has passed.
		time.Sleep(time.Second)
	}
	scan := func(old *runIndex, query string) (*runWalk, error) {
		t.Helper()
		w := &runWalk{query: query}
		err := walkRunFilesPortable(t.Context(), s.runDir(target), func(name []byte, v runVersion) error {
			w.add(old, 1, name, v)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = s.refreshRunGroups(t.Context(), w, old)
		return w, err
	}
	cold, err := scan(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	ordered, idx, err := cold.sortPage(t.Context(), nil, 0, n)
	if err != nil {
		t.Fatal(err)
	}
	idx.ranks = nil
	idx.storeGroupTimes(ordered)
	idx.times = encodeRunEdge(ordered[:runHeadSize], idx.large.head[:])
	idx.large.tailTimes = encodeRunEdge(ordered[n-runHeadSize:], idx.large.tail[:])
	// No internal times fit in this synthetic budget. Keep both edge
	// orders and every verified version, completion and ownership hint.
	idx.large.byGroup = new([runGroups][]byte)
	idx.seal = idx.checksum(target)
	warm, err := scan(idx, "")
	if err != nil {
		t.Fatal(err)
	}
	reused := 0
	for i, g := range warm.stamps {
		if g.volatile {
			continue
		}
		if warm.groups[i].loaded != nil {
			t.Fatal("unchanged journal reopened for a missing time")
		}
		reused += g.count
	}
	if reused == 0 {
		t.Skip("no trustworthy timestamps on this volume")
	}
	view := runTargetView{walk: warm, index: idx}
	want := fullHistory(t, s, target, "")
	for _, start := range []int{0, n - 15, 142} {
		keys, err := view.pageKeys(t.Context(), start, start+15)
		if err != nil {
			t.Fatal(err)
		}
		got, total, err := s.loadRunPage(t.Context(), "", keys, n)
		if err != nil || total != n || !reflect.DeepEqual(got, want[start:start+15]) {
			t.Fatal("incorrect partial page", start, total, err)
		}
	}
	latest, _, err := s.readLatestCompletion(t.Context(), warm, nil)
	if err != nil || !reflect.DeepEqual(latest, historyRun(n-1)) {
		t.Fatal("incorrect latest completion", err)
	}
	child, err := scan(idx, "child-synthetic")
	if err != nil || len(child.matches) != 1 || child.matches[0].name.id() != historyRun(0).OperationID {
		t.Fatal("lost ownership", err)
	}
	if idx.checksum(target) != idx.seal {
		t.Fatal("prior index changed during replay")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := view.pageKeys(ctx, 142, 157); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation", err)
	}
	changed := historyRun(66)
	changed.Planned = 93
	writeHistoryRun(t, s, changed)
	if _, err := view.pageKeys(t.Context(), 142, 157); !errors.Is(err, errRunRetry) {
		t.Fatal("replay accepted a different version", err)
	}
	if err := os.WriteFile(s.runPath(target, changed.OperationID), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := scan(idx, "absent-operation"); !errors.Is(err, ErrStorage) {
		t.Fatal("page-external damage went unnoticed", err)
	}
}

// The fixture contains more independently shuffled nanosecond instants
// than fit in the per-target budget. Only changed groups supply new keys.
// Compare both edges, including ranks outside a standard 15-row page.
func TestRunHistoryPartialOrderPrepend(t *testing.T) {
	const n = 32768
	const target = "sub2api"
	rng := rand.New(rand.NewPCG(20261219, 19))
	times := make([]time.Time, n+5)
	for i := range times {
		times[i] = time.Unix(1700000000+int64(i)*300, rng.Int64N(999999999)+1).UTC()
	}
	ranks := rng.Perm(n)
	makeWalk := func(old *runIndex) *runWalk {
		t.Helper()
		w := new(runWalk)
		for _, id := range ranks {
			w.add(old, 1, []byte(fmt.Sprintf("%08d.json", id)), runVersion{Version: privatefile.Version{Inode: uint64(id + 1)}})
		}
		for i := range w.groups {
			g := &w.groups[i]
			var order []byte
			for _, name := range g.entries {
				id, err := strconv.Atoi(name.id())
				if err != nil {
					t.Fatal(err)
				}
				g.loaded = append(g.loaded, runSortKey{name: name, at: times[id]})
				order = appendRunOrder(order, name, times[id])
			}
			w.stamps[i].order = sha256.Sum256(order)
			if old != nil && old.groups[i].order == w.stamps[i].order {
				g.loaded = nil
			}
		}
		return w
	}
	w := makeWalk(nil)
	sorted, idx, err := w.sortPage(t.Context(), nil, 0, n)
	if err != nil || idx.large == nil || !idx.large.strictEdges {
		t.Fatal("missing partial fixture", err)
	}
	var missing int
	for i, data := range idx.large.byGroup {
		if len(data) == 0 {
			missing += idx.groups[i].count
		}
	}
	if missing == 0 {
		t.Fatal("all instants fit unexpectedly")
	}
	idx.seal = idx.checksum(target)
	for _, i := range []int{runHeadSize, n - runHeadSize, n - 1} {
		saved := sorted[i].at
		sorted[i].at = sorted[i-1].at
		if strictRunEdges(sorted) {
			t.Fatal("missed tie at boundary", i)
		}
		sorted[i].at = saved
	}
	for step, pos := range []int{0, n / 2, n + 2, 418, 932} {
		newID := n + step
		ranks = slices.Insert(ranks, pos, newID)
		next := makeWalk(idx)
		view := runTargetView{walk: next, index: idx, updated: true, reorder: true}
		if err := view.finish(t.Context(), target, true); err != nil {
			t.Fatal(err)
		}
		if view.sorted != nil || !idx.valid(target) || !view.index.valid(target) || historyFootprint(t, view.index) > 352<<10 {
			t.Fatal("append corrupted the old view or exceeded the working set")
		}
		for _, start := range []int{0, len(ranks) - runHeadSize} {
			got := next.samePage(view.index, start, start+runHeadSize)
			if len(got) != runHeadSize {
				t.Fatal("incomplete edge", start)
			}
			for j, k := range got {
				id := len(ranks) - 1 - start - j
				if k.name.id() != fmt.Sprintf("%08d", id) || !k.at.Equal(times[id]) {
					t.Fatalf("wrong edge at rank %d", start+j)
				}
			}
		}
		// Recreate omitted disk keys from the independent synthetic input.
		// The retained streams still supply the rest. New and old spans
		// must both verify after each insertion, including the first span.
		if view.index.large.ranges == nil {
			t.Fatal("lost interior order on prepend")
		}
		for i := range next.groups {
			g := &next.groups[i]
			if g.loaded != nil || len(view.index.large.byGroup[i]) > 0 {
				continue
			}
			for _, name := range g.entries {
				id, err := strconv.Atoi(name.id())
				if err != nil {
					t.Fatal(err)
				}
				g.loaded = append(g.loaded, runSortKey{name: name, at: times[id]})
			}
		}
		for _, start := range []int{runHeadSize + 1, n / 2, n - runHeadSize - 200} {
			got, err := view.pageKeys(t.Context(), start, start+100)
			if err != nil || len(got) != 100 {
				t.Fatal("interior replay after prepend", start, err)
			}
			for j, k := range got {
				if !k.at.Equal(times[len(ranks)-1-start-j]) {
					t.Fatal("wrong interior rank", start+j)
				}
			}
		}
		// Candidate with the same timestamp as the former leader.
		for i := range next.groups {
			keys := next.groups[i].loaded
			if keys == nil || idx.groups[i].order == next.stamps[i].order {
				continue
			}
			for j, k := range keys {
				if k.at.Equal(times[newID]) {
					keys[j].at = times[newID-1]
					if next.prependRun(idx) != nil {
						t.Fatal("accepted a tied insertion")
					}
					keys[j].at = k.at
					keys[j].name = keys[(j+1)%len(keys)].name
					if next.prependRun(idx) != nil {
						t.Fatal("accepted a duplicate name from a torn walk")
					}
					keys[j].name = k.name
					break
				}
			}
			j := 0
			if keys[0].at.Equal(times[newID]) {
				j++
			}
			keys[j].at = keys[j].at.Add(-time.Nanosecond)
			if next.prependRun(idx) != nil {
				t.Fatal("accepted simultaneous timestamp change")
			}
		}
		idx = view.index
	}
}
