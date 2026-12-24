package replenish

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

// The probe's merged case has the same 8193/8192 split and compares all 15
// records outside the timer. Test the actual empty-target route, not a pair
// of public calls. Additional distributions use the same deterministic IDs.
func BenchmarkRunHistoryCapacity(b *testing.B) {
	for _, tc := range []struct {
		name     string
		n, every int
	}{
		{"split", 16385, 2}, {"skew", 16385, 100}, {"empty", 16385, 0},
		{"split", 32768, 2}, {"skew", 32768, 100}, {"split", 65537, 2},
	} {
		b.Run(fmt.Sprintf("rows-%d/%s", tc.n, tc.name), func(b *testing.B) {
			s := historyService(b, b.TempDir())
			for _, target := range []string{"cpa", "sub2api"} {
				if err := os.MkdirAll(s.runDir(target), 0700); err != nil {
					b.Fatal(err)
				}
			}
			row := func(i int) Run {
				r := historyRun(i)
				if tc.every != 0 && i%tc.every == 0 {
					r.Target = "cpa"
				}
				return r
			}
			for i := range tc.n {
				r := row(i)
				data, err := json.Marshal(r)
				if err != nil {
					b.Fatal(err)
				}
				if err := os.WriteFile(s.runPath(r.Target, r.OperationID), data, 0600); err != nil {
					b.Fatal(err)
				}
			}
			want := make([]Run, 15)
			for i := range want {
				want[i] = row(tc.n - 1 - i)
			}
			read := func() int64 {
				start := time.Now()
				got, n, err := s.Runs("", "", 1, len(want))
				elapsed := time.Since(start).Nanoseconds()
				if err != nil || n != tc.n || !reflect.DeepEqual(got, want) {
					b.Fatalf("mismatched page or count: %d, %v", n, err)
				}
				return elapsed
			}
			cold := read()
			var samples []int64
			b.ReportAllocs()
			for b.Loop() {
				samples = append(samples, read())
			}
			b.ReportMetric(float64(cold), "cold-ns")
			historyQuantiles(b, samples, "")
		})
	}
}

// Force a range of updates above the old capacity cut-off, including
// membership changes which need fresh keys for every untouched group.
func BenchmarkRunHistoryCapacityWrite(b *testing.B) {
	const n = 16385
	for _, mode := range []string{"off-page", "reorder", "append"} {
		b.Run(mode, func(b *testing.B) {
			_, s := seedHistoryPaths(b, n)
			read := func(want, total int) int64 {
				start := time.Now()
				got, count, err := s.Runs("sub2api", "", 1, 15)
				elapsed := time.Since(start).Nanoseconds()
				if err != nil || count != total || len(got) != 15 || got[0].OperationID != historyRun(want).OperationID {
					b.Fatal("write not visible", count, err)
				}
				return elapsed
			}
			read(n-1, n)
			var samples, writes []int64
			i := 0
			for b.Loop() {
				i++
				r := historyRun(11)
				r.Planned = i
				first, total := n-1, n
				switch mode {
				case "append":
					first, total = n-1+i, n+i
					r = historyRun(first)
				case "reorder":
					if i%2 != 0 {
						r.At = historyRun(n + i).At
						first = 11
					}
				}
				data, err := json.Marshal(r)
				if err != nil {
					b.Fatal(err)
				}
				start := time.Now()
				if err := privatefile.Write(b.Context(), s.runPath(r.Target, r.OperationID), data); err != nil {
					b.Fatal(err)
				}
				writes = append(writes, time.Since(start).Nanoseconds())
				samples = append(samples, read(first, total))
			}
			historyQuantiles(b, samples, "")
			historyQuantiles(b, writes, "write-")
		})
	}
}

// A valid hint and a missing hint have different costs. Never substitute
// completion ordering for the fixed history page benchmark.
func BenchmarkRunHistoryCompletion(b *testing.B) {
	for _, mode := range []string{"hint", "missing"} {
		b.Run(mode, func(b *testing.B) {
			_, s := seedHistoryPaths(b, 10000)
			s.deps.Connection = func(string) Connection { return Connection{} }
			latest := historyRun(9999)
			if mode == "hint" {
				if err := commit(b.Context(), s.path("sub2api", "last"), latest); err != nil {
					b.Fatal(err)
				}
			}
			read := func() int64 {
				start := time.Now()
				state, err := s.Status("sub2api")
				ns := time.Since(start).Nanoseconds()
				if err != nil || state.LastRun == nil || !reflect.DeepEqual(latest, *state.LastRun) {
					b.Fatal("wrong completion", err)
				}
				return ns
			}
			cold := read()
			var samples []int64
			b.ReportAllocs()
			for b.Loop() {
				samples = append(samples, read())
			}
			b.ReportMetric(float64(cold), "cold-ns")
			historyQuantiles(b, samples, "")
		})
	}
}
