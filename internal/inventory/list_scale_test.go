package inventory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

func publicListFixture(t testing.TB, n int) *Repository {
	t.Helper()
	r := NewMetadata(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(r.itemPath("x")), 0700); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		id := fmt.Sprintf("%064x", i+1)
		item := Item{ID: id, Revision: 1, Generation: 1, State: "available", Email: fmt.Sprintf("row-%05d@example.test", i), BatchID: fmt.Sprintf("batch-%d", i%2), Source: "public", ImportedAt: time.Unix(int64(i/2), 0).UTC(), Compatible: []string{"cpa", "sub2api"}, History: []Event{{State: "available", Code: "synthetic"}}}
		row := record{Schema: 1, Item: item, MaterialOp: "synthetic", Fingerprint: id}
		if i%10 == 0 {
			row.Schema = 3
			row.Item.State = "removed"
			row.Item.RemovalRequestedAt = item.ImportedAt
			row.Item.RemovedAt = item.ImportedAt
		}
		data, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "windows" {
			err = privatefile.Write(t.Context(), r.itemPath(id), data)
		} else {
			err = os.WriteFile(r.itemPath(id), data, 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestPublicInventoryListKeepsCountsOrderAndDetails(t *testing.T) {
	r := publicListFixture(t, 100)
	for _, q := range []Query{{}, {Page: 4}, {Page: 5}, {Source: "other"}, {BatchID: "batch-1", Search: "EXAMPLE.TEST", State: "available"}} {
		got, err := r.List(t.Context(), q)
		if err != nil || got.PageSize != 25 || got.Items == nil || len(got.Counts) != 1 || got.Counts["available"] != 90 {
			t.Fatal("counts or defaults changed", got.Counts, err)
		}
		var want []string
		for pair := 49; pair >= 0; pair-- {
			for _, i := range []int{pair * 2, pair*2 + 1} {
				if i%10 == 0 || q.Source == "other" || q.BatchID != "" && i%2 == 0 {
					continue
				}
				want = append(want, fmt.Sprintf("%064x", i+1))
			}
		}
		start := min(len(want), (max(q.Page, 1)-1)*25)
		if got.Total != len(want) || len(got.Items) != min(25, len(want)-start) {
			t.Fatal(q, got.Total, len(got.Items))
		}
		for i, row := range got.Items {
			if row.ID != want[start+i] || row.History != nil || !slices.Equal(row.Compatible, []string{"cpa", "sub2api"}) {
				t.Fatal("wrong list projection", q, i)
			}
			row.Compatible[0] = "changed by caller"
			detail, err := r.Get(t.Context(), row.ID)
			if err != nil || len(detail.History) != 1 || detail.Compatible[0] != "cpa" {
				t.Fatal("list mutated cached detail", err)
			}
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := r.List(ctx, Query{}); err != context.Canceled {
		t.Fatal("cancellation was lost", err)
	}
}

func BenchmarkPublicInventoryList(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		r := publicListFixture(b, n)
		if _, err := r.List(b.Context(), Query{}); err != nil {
			b.Fatal(err)
		}
		for _, mode := range []string{"directory", "cached-scan", "list", "filtered"} {
			b.Run(fmt.Sprintf("rows-%d/%s", n, mode), func(b *testing.B) {
				dir := filepath.Dir(r.itemPath("x"))
				q := Query{}
				if mode == "filtered" {
					q.Search = "ROW-00001@"
				}
				var values []int64
				b.ReportAllocs()
				for b.Loop() {
					start := time.Now()
					switch mode {
					case "directory":
						files, err := os.ReadDir(dir)
						if err != nil || len(files) != n {
							b.Fatal(err)
						}
					case "cached-scan":
						items, err := r.scan(b.Context(), false)
						if err != nil || len(items) != n {
							b.Fatal(err)
						}
					default:
						p, err := r.List(b.Context(), q)
						if err != nil || p.Counts["available"] != n-n/10 || mode == "list" && (p.Total != n-n/10 || len(p.Items) != 25) || mode == "filtered" && p.Total != 1 {
							b.Fatal(p.Total, err)
						}
					}
					values = append(values, time.Since(start).Nanoseconds())
				}
				slices.Sort(values)
				b.ReportMetric(float64(values[len(values)/2]), "p50-ns")
				b.ReportMetric(float64(values[(len(values)-1)*95/100]), "p95-ns")
			})
		}
	}
}

func TestPublicInventoryListRejectsDamagedCachedRecord(t *testing.T) {
	r := publicListFixture(t, 32)
	if _, err := r.List(t.Context(), Query{}); err != nil {
		t.Fatal(err)
	}
	file := r.itemPath(fmt.Sprintf("%064x", 2))
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	data[0] = '!'
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, err = r.List(t.Context(), Query{}); err != ErrUnavailable {
		t.Fatalf("same-size damage hidden by warm cache: %v", err)
	}
}
