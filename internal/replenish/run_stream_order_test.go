package replenish

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/klauspost/compress/s2"
)

// Unchanged groups form one subsequence of the old *and* new lexical
// orders, even when insertions and deletions occur at both ends or inside.
func TestRunHistoryStreamOrder(t *testing.T) {
	const n = 17133
	rng := rand.New(rand.NewPCG(1729, 20261216))
	seed := rng.Perm(n)
	prepare := func(ids []int, revision int) (*runWalk, []runSortKey) {
		t.Helper()
		w := new(runWalk)
		for _, id := range ids {
			w.add(nil, 1, []byte(fmt.Sprintf("row-%08d.json", id)), runVersion{})
		}
		for i, stamp := range w.stamps {
			g := &w.groups[i]
			w.stamps[i].volatile = false
			g.loaded = make([]runSortKey, 0, stamp.count)
			for j, name := range g.entries {
				var v int
				if _, err := fmt.Sscanf(name.file(), "row-%d.json", &v); err != nil {
					t.Fatal(err)
				}
				at := time.Unix(int64(v)-4096, 0).UTC()
				if revision != 0 && i%11 == 0 {
					at = at.Add(time.Duration(j+revision) * time.Millisecond)
				}
				g.loaded = append(g.loaded, runSortKey{name: name, at: at})
			}
		}
		keys, err := w.lexicalKeys(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return w, keys
	}
	w, before := prepare(seed, 0)
	block := w.packTimes(before)
	if block == nil {
		t.Fatal("missing compact fixture")
	}
	index := &runIndex{groups: w.stamps, large: &runGroupTimes{packed: block}}
	for pass := 1; pass <= 9; pass++ {
		ids := slices.DeleteFunc(slices.Clone(seed), func(i int) bool { return i == 0 || i == n-1 || i%(1973+pass) == 0 })
		ids = append(ids, n+pass, n+pass+100, n+pass+200)
		next, want := prepare(ids, pass)
		var changed int
		for g := range w.groups {
			if reflect.DeepEqual(next.groups[g].loaded, w.groups[g].loaded) {
				next.groups[g].loaded = nil
			} else {
				changed++
			}
		}
		if changed < 3 || changed >= runGroups {
			t.Fatal("need changed and unchanged groups")
		}
		got, err := next.lexicalKeys(t.Context(), index)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("mixed subsequence changed", pass, changed, err)
		}
	}
	// The outer seal guards stored data. Also verify the replay helper
	// rejects a different order even when each group's count is preserved.
	for i := range w.groups {
		w.groups[i].loaded = nil
	}
	raw, err := s2.Decode(nil, block)
	if err != nil {
		t.Fatal(err)
	}
	other := slices.IndexFunc(raw[:n], func(g byte) bool { return g != raw[0] })
	if other < 1 {
		t.Fatal("invalid fixture")
	}
	raw[0], raw[other] = raw[other], raw[0]
	index.large.packed = s2.Encode(nil, raw)
	if _, err := w.lexicalKeys(t.Context(), index); !errors.Is(err, errRunRetry) {
		t.Fatal("inconsistent group order accepted")
	}
}
