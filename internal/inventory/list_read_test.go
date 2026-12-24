package inventory

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

// Cold readers share the repository, never a mutable input buffer. Long
// strings and short escaped fields must outlive the next decode and page.
func TestPublicInventoryListOwnsMixedSizeRows(t *testing.T) {
	r := publicListFixture(t, 10)
	ctx := t.Context()
	want := make(map[string]string)
	for i, size := range []int{1, 4, 701, 9, 8193, 0, 65537, 1, 20} {
		id := fmt.Sprintf("%064x", i+2)
		path := r.itemPath(id)
		var saved record
		if _, err := r.readRecord(ctx, path, &saved); err != nil {
			t.Fatal(err)
		}
		text := fmt.Sprintf("public %d\n", i) + strings.Repeat("s", size) + "记录"
		want[id] = text
		saved.Item.Source, saved.Item.History[0].Code = text, text
		if err := r.writeRecord(ctx, path, saved); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			<-start
			for range 3 {
				page, err := r.List(ctx, Query{})
				if err != nil || len(page.Items) != len(want) || page.Total != len(want) {
					t.Error("incomplete page", err)
					return
				}
				seen := make(map[string]bool)
				for _, row := range page.Items {
					if seen[row.ID] || row.Source != want[row.ID] || row.Source == "" ||
						row.History != nil || len(row.Compatible) != 2 || row.Compatible[0] != "cpa" {
						t.Error("mixed size or shared row")
						return
					}
					seen[row.ID] = true
					row.Compatible[0] = "caller"
				}
			}
		})
	}
	close(start)
	group.Wait()
	for id, text := range want {
		detail, err := r.Get(ctx, id)
		if err != nil || detail.Source != text || len(detail.History) != 1 ||
			detail.History[0].Code != text || len(detail.Compatible) != 2 || detail.Compatible[0] != "cpa" {
			t.Fatal("later decodes or callers changed an earlier detail", err)
		}
	}
}

func TestPublicInventoryListReadLimitAndRecovery(t *testing.T) {
	r := publicListFixture(t, 10)
	ctx := t.Context()
	path := r.itemPath(fmt.Sprintf("%064x", 2))
	var saved record
	if _, err := r.readRecord(ctx, path, &saved); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	const limit = 4 << 20
	// Valid trailing whitespace distinguishes length rejection from a
	// syntax failure. A much shorter corrupt row follows the largest row.
	padded := append(bytes.Clone(body), bytes.Repeat([]byte{' '}, limit-len(body)+1)...)
	check := func(data []byte, valid bool) {
		t.Helper()
		if err := privatefile.Write(ctx, path, data); err != nil {
			t.Fatal(err)
		}
		page, err := r.List(ctx, Query{})
		if valid {
			if err != nil || len(page.Items) != 9 || page.Total != 9 {
				t.Fatal("valid public list unavailable", err)
			}
		} else if err != ErrUnavailable || page.Items != nil || page.Total != 0 {
			t.Fatal("partial or stale list for invalid row", err)
		}
	}
	check(padded[:limit], true)
	check(padded, false)
	check(body, true)
	check([]byte("{"), false)
	check(body, true)
}
