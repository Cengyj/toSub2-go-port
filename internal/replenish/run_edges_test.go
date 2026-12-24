package replenish

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

// Compare both ends, a middle page, and a tie just outside the page with
// the legacy full sort. The directory order is deliberately independent
// of file names. Neither target gets to sort a page of bodies in isolation.
func TestRunHistoryEdgeOrder(t *testing.T) {
	const n = maxIndexedRuns + 137
	for _, shape := range []string{"even", "few", "single", "ties", "boundary", "suffix", "random"} {
		t.Run(shape, func(t *testing.T) {
			rng := rand.New(rand.NewPCG(1729, 20261216))
			var views [len(historyTargets)]runTargetView
			for i := range views {
				views[i].walk = &runWalk{preferCompact: true}
			}
			for _, i := range rng.Perm(n) {
				target := i % 2
				switch shape {
				case "few":
					if i > 13 {
						target = 1
					}
				case "single":
					target = 1
				}
				id := fmt.Sprintf("op-%08d", i)
				if shape == "random" {
					id = fmt.Sprintf("id-%016x-%08d", rng.Uint64(), i)
				}
				if shape == "suffix" && i == 2 {
					id = "op-00000000-suffix"
				}
				views[target].walk.add(nil, target, []byte(id+".json"), runVersion{Version: privatefile.Version{Inode: uint64(i + 1)}})
			}
			var want []runSortKey
			for i, v := range views {
				w := v.walk
				var lexical []runSortKey
				for g := range w.groups {
					// A cold refresh marks empty groups as verified too.
					w.groups[g].loaded = make([]runSortKey, 0, w.stamps[g].count)
					for _, name := range w.groups[g].entries {
						var x int
						if shape == "random" {
							x = rng.IntN(n * 4)
						} else if _, err := fmt.Sscanf(name.id(), "op-%d", &x); err != nil {
							t.Fatal(err)
						}
						switch shape {
						case "ties":
							x /= 7
						case "boundary":
							if x == 15 || x == 100 || x == n-15 || x == n-100 {
								x--
							}
						}
						at := time.Unix(int64(x)-32000, 0).UTC()
						k := runSortKey{name: name, at: at}
						w.groups[g].loaded = append(w.groups[g].loaded, k)
						lexical = append(lexical, k)
					}
				}
				sort.Slice(lexical, func(a, b int) bool { return lexical[a].name.file() < lexical[b].name.file() })
				want = append(want, lexical...)
				_, idx, err := w.sortPage(t.Context(), nil, 0, w.total)
				if err != nil {
					t.Fatal(err)
				}
				idx.seal = idx.checksum(historyTargets[i])
				if !idx.valid(historyTargets[i]) {
					t.Fatal("invalid edge index")
				}
				if idx.large != nil {
					idx.large.tail[2]++
					if idx.valid(historyTargets[i]) {
						t.Fatal("corrupt tail accepted")
					}
					idx.large.tail[2]--
					idx.large.tailTimes[1] ^= 1
					if idx.valid(historyTargets[i]) {
						t.Fatal("corrupt tail time accepted")
					}
					idx.large.tailTimes[1] ^= 1
				}
				views[i].index = idx
				for j := range w.groups {
					w.groups[j].loaded = nil
				}
			}
			sort.Slice(want, func(i, j int) bool { return want[i].at.After(want[j].at) })
			for _, start := range []int{0, 1, 15, 100, n / 2, n - 102, n - 101, n - 100, n - 99, n - 32, n - 15, n - 2, n - 1, n} {
				for _, size := range []int{1, 15, 100} {
					end := min(n, start+size)
					got, err := globalRunPage(t.Context(), &views, start, end)
					same := slices.EqualFunc(got, want[start:end], func(a, b runSortKey) bool { return a.name == b.name && a.at.Equal(b.at) })
					if err != nil || !same {
						t.Fatalf("page %d:%d diverged, err=%v", start, end, err)
					}
				}
			}
		})
	}
}
