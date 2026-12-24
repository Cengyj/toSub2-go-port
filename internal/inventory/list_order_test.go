package inventory

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// Compare with the original list semantics, including substrings spanning
// fields, empty fields with adjacent spaces and mixed Unicode case.
func TestPublicInventoryListSearchAndPageParity(t *testing.T) {
	const n = 213
	r := publicListFixture(t, n)
	ctx := t.Context()
	counts := map[string]int{}
	var visible []Item
	random := rand.New(rand.NewPCG(1, 21))
	for k := range n {
		id := fmt.Sprintf("%064x", k+1)
		var rec record
		if _, err := r.readRecord(ctx, r.itemPath(id), &rec); err != nil {
			t.Fatal(err)
		}
		row := &rec.Item
		row.ImportedAt = time.Unix(1700000000+int64(random.IntN(13)), 0).UTC()
		row.Email = fmt.Sprintf("École-%03d@EXAMPLE.invalid", k)
		row.RemoteID = fmt.Sprintf("Server-%03d", k%5)
		if k%3 == 0 {
			row.Workspace = "Área 多 字段"
			row.State = "paused"
		}
		if k%7 == 0 {
			row.UserID = "USER-Ω"
			row.Source = "sub2api"
		}
		if err := os.WriteFile(r.itemPath(id), raw(rec), 0600); err != nil {
			t.Fatal(err)
		}
		if row.RemovedAt.IsZero() {
			counts[row.State]++
			visible = append(visible, *row)
		}
	}
	sort.Slice(visible, func(a, b int) bool {
		if visible[a].ImportedAt.Equal(visible[b].ImportedAt) {
			return visible[a].ID < visible[b].ID
		}
		return visible[a].ImportedAt.After(visible[b].ImportedAt)
	})
	for _, q := range []Query{{}, {Search: "  ÉcoLE-  "}, {Search: "ω ÁreA 多"}, {Search: ".invalid 0000"}, {Search: " 0   BATCH-"}, {Search: "user-Ω", Source: "sub2api", State: "paused", BatchID: "batch-1"}, {Search: "SERVER-004"}, {Search: "not present"}} {
		var want []string
		for _, i := range visible {
			match := strings.ToLower(strings.TrimSpace(q.Search))
			all := strings.ToLower(strings.Join([]string{i.Email, i.ID, i.UserID, i.Workspace, i.BatchID, i.RemoteID}, " "))
			if (q.State == "" || q.State == i.State) && (q.Source == "" || q.Source == i.Source) && (q.BatchID == "" || q.BatchID == i.BatchID) && strings.Contains(all, match) {
				want = append(want, i.ID)
			}
		}
		for _, size := range []int{1, 17, 100, 200} {
			last := max(1, (len(want)+size-1)/size)
			for _, page := range []int{1, max(last/2, 1), last, last + 1, 10000000} {
				q.PageSize, q.Page = size, page
				actual, err := r.List(ctx, q)
				start := min(len(want), size*(page-1))
				end := min(len(want), start+size)
				if err != nil || actual.Page != page || actual.PageSize != size || actual.Total != len(want) || !maps.Equal(actual.Counts, counts) || actual.Items == nil || len(actual.Items) != end-start {
					t.Fatalf("page %+v, total %d, got %d items: %v", q, actual.Total, len(actual.Items), err)
				}
				if !slices.EqualFunc(actual.Items, want[start:end], func(a Item, b string) bool { return a.ID == b && a.History == nil }) {
					t.Fatalf("page order changed: %+v", q)
				}
			}
		}
	}
}

// Include ascending and descending input, which maximize replacement of
// the current edge, and pages on both sides of the full-sort threshold.
func TestPublicInventoryListOrderedWindow(t *testing.T) {
	const n = 337
	ordered := make([]*record, n)
	for i := range ordered {
		ordered[i] = &record{Item: Item{ID: fmt.Sprintf("%064x", i+1), ImportedAt: time.Unix(1800000000-int64(i/8), 0)}}
	}
	random := rand.New(rand.NewPCG(600, 2))
	input := slices.Clone(ordered)
	for pass := range 6 {
		if pass == 1 {
			slices.Reverse(input)
		} else if pass > 1 {
			random.Shuffle(n, func(i, j int) { input[i], input[j] = input[j], input[i] })
		}
		for _, size := range []int{1, 2, 17, 25, 83, 84, 85, 200} {
			for start := 0; start < n; start += size {
				end := min(start+size, n)
				got := orderedPage(slices.Clone(input), start, end)
				if !slices.Equal(got, ordered[start:end]) {
					t.Fatalf("wrong ordering at pass %d offset %d size %d", pass, start, size)
				}
			}
		}
	}
}

// Compare the request-local buffer to the complete legacy joined string.
// Include length-changing Unicode lowercasing and reuse after a very long row.
func TestSearchBufferMatchesFullLowercase(t *testing.T) {
	rng := rand.New(rand.NewPCG(117, 203))
	alphabet := []rune("    aBCDéF3.ΖΧΣ漢字KẞİⱥȺ𐐀🌎")
	field := func() string {
		runes := make([]rune, rng.IntN(34))
		for j := range runes {
			runes[j] = alphabet[rng.IntN(len(alphabet))]
		}
		return string(runes)
	}
	var scratch []byte
	for n := range 2400 {
		item := Item{Email: field(), ID: field(), UserID: field(), Workspace: field(), BatchID: field(), RemoteID: field()}
		if n == 0 {
			item.Email = strings.Repeat("A", 1024) + "Ⱥ"
		}
		if n%11 == 0 {
			item.UserID, item.Workspace = "", ""
		}
		line := strings.ToLower(strings.Join([]string{item.Email, item.ID, item.UserID, item.Workspace, item.BatchID, item.RemoteID}, " "))
		text := []rune(line)
		start := rng.IntN(len(text))
		positive := string(text[start : start+1+rng.IntN(len(text)-start)])
		for _, term := range []string{positive, strings.ToLower(field()), "   ", "ⱥ", "k", "absent"} {
			if term == "" {
				continue
			}
			got := matchesSearch(&item, []byte(term), strings.Contains(term, " "), &scratch)
			if got != strings.Contains(line, term) {
				t.Fatalf("case %d term %q changed", n, term)
			}
		}
	}
}
