package inventory

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func TestPublicInventoryListPartitionWindows(t *testing.T) {
	const n = 2053
	ordered := make([]*record, n)
	for i := range ordered {
		ordered[i] = &record{Item: Item{ID: fmt.Sprintf("%064x", i+1)}}
	}
	random := rand.New(rand.NewPCG(89, 13))
	for _, group := range []int{1, 7, n} {
		for i, row := range ordered {
			row.Item.ImportedAt = time.Unix(1800000000-int64(i/group), 0).UTC()
		}
		for _, layout := range []string{"sorted", "reversed", "shuffled", "bad-pivots"} {
			input := slices.Clone(ordered)
			switch layout {
			case "reversed":
				slices.Reverse(input)
			case "shuffled":
				random.Shuffle(n, func(i, j int) { input[i], input[j] = input[j], input[i] })
			case "bad-pivots":
				// Undo four single-row partitions in reverse. Each pivot
				// is the current minimum, exhausting the scan budget.
				slices.Reverse(input[4:])
				for i := 3; i >= 0; i-- {
					pivot := i + (n-i)/2
					input[i], input[pivot] = input[pivot], input[i]
				}
			}
			for _, size := range []int{1, 2, 25, 100, 200} {
				mid := n / 2
				for _, start := range []int{0, n/4 - size - 1, n/4 - size, mid - size, mid - size/2, mid, n - n/4, n - n/4 + 1, n - 1} {
					end := min(start+size, n)
					got := orderedPage(slices.Clone(input), start, end)
					if !slices.Equal(got, ordered[start:end]) {
						t.Fatalf("group %d layout %s page %d:%d", group, layout, start, end)
					}
				}
			}
		}
	}
}

// Repeated references also exercise equal comparisons on either side
// of the pivot. Every cut must preserve the input multiset and progress.
func TestPublicInventoryListPartitionCut(t *testing.T) {
	var keys [3]record
	for i := range keys {
		keys[i].Item.ID = fmt.Sprintf("%064x", i)
	}
	var input [7]*record
	for n, limit := 2, 9; n <= len(input); n, limit = n+1, limit*3 {
		for pattern := range limit {
			rows := input[:n]
			for i, v := 0, pattern; i < n; i, v = i+1, v/3 {
				rows[i] = &keys[v%3]
			}
			want := slices.Clone(rows)
			slices.SortFunc(want, compareRows)
			cut := partitionRows(rows)
			if cut < 1 || cut >= n {
				t.Fatalf("invalid cut %d for length %d", cut, n)
			}
			slices.SortFunc(rows[:cut], compareRows)
			slices.SortFunc(rows[cut:], compareRows)
			if !slices.Equal(rows, want) {
				t.Fatalf("wrong partition for length %d pattern %d", n, pattern)
			}
		}
	}
}
