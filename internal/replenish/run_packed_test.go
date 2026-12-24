package replenish

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestRunHistoryTimeBlockEquivalence(t *testing.T) {
	// All inputs and effective traversal positions are independent of the
	// native directory order. Include ties, prefixes and extreme dates.
	const n = 17027
	for _, shape := range []string{"ordered", "opaque", "fraction", "ties"} {
		t.Run(shape, func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(1729, 20261216))
			slots := rnd.Perm(n)
			at := make(map[string]time.Time, n)
			names := make([]string, n)
			for i := range n {
				name := fmt.Sprintf("iso-%08d", i)
				instant := time.Unix(1_700_000_000+int64(i), 0).UTC()
				switch shape {
				case "opaque":
					name = fmt.Sprintf("id-%016x-%08d", rnd.Uint64(), i)
					instant = time.Unix(rnd.Int64N(200_000_000_000), rnd.Int64N(1e9)).UTC()
				case "fraction":
					instant = time.Date(2107, 12, 31, 23, 59, i, 123456789, time.UTC)
				case "ties":
					instant = time.Unix(int64(i/7)-60000, 0).UTC()
				}
				if i == 1 {
					name = names[0] + "-suffix"
					instant = time.Time{}
				}
				if i == 4 {
					instant = time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)
				}
				names[i], at[name] = name, instant
			}
			w := new(runWalk)
			for _, i := range slots {
				w.add(nil, 1, []byte(names[i]+".json"), runVersion{})
			}
			for i := range w.groups {
				w.stamps[i].volatile = false
				g := &w.groups[i]
				for _, name := range g.entries {
					g.loaded = append(g.loaded, runSortKey{name: name, at: at[name.id()]})
				}
			}
			want, err := w.lexicalKeys(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			sorted, index, err := w.sortPage(t.Context(), nil, 0, n)
			if err != nil {
				t.Fatal(err)
			}
			leading := slices.Clone(sorted[:runHeadSize])
			packed := index.large.byGroup == nil
			if shape == "ordered" && !packed || shape == "opaque" && packed {
				t.Fatal("unexpected storage choice", packed)
			}
			index.seal = index.checksum("sub2api")
			if !index.valid("sub2api") || historyFootprint(t, index) > 352<<10 {
				t.Fatal("invalid capacity")
			}
			// The full summary is discarded only when the compact block can
			// reconstruct all instants against the verified group versions.
			if packed {
				for i := range w.groups {
					w.groups[i].loaded = nil
				}
				got, err := w.lexicalKeys(t.Context(), index)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatal("time or input position changed", err)
				}
				page := w.samePage(index, 0, runHeadSize)
				for i := range page {
					if page[i].name != leading[i].name || !page[i].at.Equal(leading[i].at) {
						t.Fatal("first page changed", i)
					}
				}
				// Simulate loss of some old positions and reordered input
				// in one changed group. All other groups still use old times.
				group := runGroups / 2
				byPosition := func(a, b runSortKey) int { return a.position - b.position }
				slices.SortFunc(want, byPosition)
				first := 0
				for i := range group {
					first += w.stamps[i].count
				}
				length := w.stamps[group].count
				if length < 2 {
					t.Fatal("insufficient change fixture")
				}
				one := want[first+length-1]
				one.at = time.Unix(456, 1).UTC()
				w.groups[group].loaded = []runSortKey{one}
				w.total += 1 - length
				w.stamps[group].count = 1
				got, err = w.lexicalKeys(t.Context(), index)
				expected := append(slices.Clone(want[:first]), one)
				expected = append(expected, want[first+length:]...)
				for i := range expected {
					expected[i].position = i
				}
				slices.SortFunc(got, byPosition)
				if err != nil || !reflect.DeepEqual(got, expected) {
					t.Fatal("changed membership", err)
				}
				index.large.packed[1] ^= 1
				if index.valid("sub2api") {
					t.Fatal("damaged compressed time block remained valid")
				}
			}
		})
	}
}
