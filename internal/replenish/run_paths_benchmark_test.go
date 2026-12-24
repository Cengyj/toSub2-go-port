package replenish

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

func seedHistoryPaths(t testing.TB, n int) (string, *Service) {
	t.Helper()
	root := t.TempDir()
	s := historyService(t, root)
	if err := os.MkdirAll(s.runDir("sub2api"), 0700); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		r := historyRun(i)
		if i == 0 {
			r.Results = []UploadResult{{ID: "fixture", OperationID: "child-synthetic", Code: "plan_ready"}}
		}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		path := s.runPath(r.Target, r.OperationID)
		if runtime.GOOS == "windows" {
			err = privatefile.Write(t.Context(), path, raw)
		} else {
			err = os.WriteFile(path, raw, 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return root, s
}

func historyQuantiles(b *testing.B, samples []int64, prefix string) {
	if len(samples) == 0 {
		return
	}
	slices.Sort(samples)
	b.ReportMetric(float64(samples[len(samples)/2]), prefix+"p50-ns")
	b.ReportMetric(float64(samples[(len(samples)-1)*95/100]), prefix+"p95-ns")
}

// One synthetic child on the oldest row distinguishes a true lookup from a
// negative scan. Cold means a new Service on the same disk, not a flushed OS
// page cache. Writes use the normal durable journal publication path.
func BenchmarkRunHistoryPaths(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("rows-%d", n), func(b *testing.B) {
			root, s := seedHistoryPaths(b, n)
			for _, mode := range []string{"restart", "deep", "direct", "child", "miss", "write", "after-write", "concurrent"} {
				b.Run(mode, func(b *testing.B) {
					const target = "sub2api"
					page, id, total, first, count := 1, "", n, n-1, 15
					switch mode {
					case "deep":
						page = (n + 14) / 15
						first = n - 1 - 15*(page-1)
						count = first + 1
					case "direct":
						id, total, count = historyRun(n-1).OperationID, 1, 1
					case "child":
						id, total, first, count = "child-synthetic", 1, 0, 1
					case "miss":
						id, total, count = "absent-synthetic", 0, 0
					}
					want := make([]string, count)
					for i := range want {
						want[i] = historyRun(first - i).OperationID
					}
					read := func(s *Service) (int64, int, error) {
						start := time.Now()
						rows, got, err := s.Runs(target, id, page, 15)
						ns := time.Since(start).Nanoseconds()
						if err != nil || got != total || rows == nil || len(rows) != count {
							return ns, 0, fmt.Errorf("total %d, length %d, err %v", got, len(rows), err)
						}
						for i, row := range rows {
							if row.OperationID != want[i] || row.Target != target || row.Code != "plan_ready" {
								return ns, 0, fmt.Errorf("wrong row %d", i)
							}
						}
						if count == 0 {
							return ns, 0, nil
						}
						return ns, rows[0].Planned, nil
					}
					_, prior, err := read(s)
					if err != nil {
						b.Fatal(err)
					}
					r := historyRun(n - 1)
					r.Planned = prior
					write := func() (int64, error) {
						r.Planned++
						start := time.Now()
						err := commit(b.Context(), s.runPath(target, r.OperationID), r)
						return time.Since(start).Nanoseconds(), err
					}
					var samples, writes, initTimes, closes []int64
					b.ReportAllocs()
					for b.Loop() {
						switch mode {
						case "restart":
							start := time.Now()
							fresh, err := New(root, nil, Dependencies{})
							if err != nil {
								b.Fatal(err)
							}
							initTimes = append(initTimes, time.Since(start).Nanoseconds())
							ns, _, err := read(fresh)
							start = time.Now()
							if closeErr := fresh.Close(b.Context()); closeErr != nil || err != nil {
								b.Fatal(err, closeErr)
							}
							closes = append(closes, time.Since(start).Nanoseconds())
							samples = append(samples, ns)
						case "concurrent":
							const readers = 4
							var group sync.WaitGroup
							var ready sync.WaitGroup
							ready.Add(readers)
							start := make(chan struct{})
							var elapsed [readers]int64
							var versions [readers]int
							var failures [readers]error
							for i := range readers {
								group.Go(func() { ready.Done(); <-start; elapsed[i], versions[i], failures[i] = read(s) })
							}
							ready.Wait()
							close(start)
							ns, err := write()
							group.Wait()
							if err != nil {
								b.Fatal(err)
							}
							for i, v := range versions {
								if failures[i] != nil || v != r.Planned && v != r.Planned-1 {
									b.Fatalf("stale or partial concurrent publication: version=%d epoch=%d err=%v", v, r.Planned, failures[i])
								}
							}
							writes = append(writes, ns)
							samples = append(samples, elapsed[:]...)
						default:
							if mode == "write" || mode == "after-write" {
								ns, err := write()
								if err != nil {
									b.Fatal(err)
								}
								if mode == "write" {
									samples = append(samples, ns)
									continue
								}
								writes = append(writes, ns)
							}
							ns, version, err := read(s)
							if err != nil || mode == "after-write" && version != r.Planned {
								b.Fatal("read after publication", version, r.Planned, err)
							}
							samples = append(samples, ns)
						}
					}
					if mode == "write" || mode == "concurrent" {
						if _, version, err := read(s); err != nil || version != r.Planned {
							b.Fatal("latest write missing", version, r.Planned, err)
						}
					}
					historyQuantiles(b, samples, "")
					historyQuantiles(b, writes, "write-")
					historyQuantiles(b, initTimes, "init-")
					historyQuantiles(b, closes, "close-")
				})
			}
		})
	}
}

// Repeated starts and stops exercise the real disabled scheduler, never a
// configured external connection. Memory samples are kept separate from
// latency benchmarks. Opt in to the larger curve on a dedicated machine.
func TestRunHistoryResourceCycle(t *testing.T) {
	n, cycles, reads := 32, 3, 6
	if os.Getenv("TOSUB2_SYNTHETIC_HISTORY_RESOURCES") == "1" {
		n, cycles, reads = 10000, 5, 40
	}
	root, first := seedHistoryPaths(t, n)
	if err := first.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	fdCount := func() int {
		dir := "/dev/fd"
		if runtime.GOOS == "linux" {
			dir = "/proc/self/fd"
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			return -1
		}
		return len(files)
	}
	sample := func(stage string, cycle int) {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		t.Logf("resource cycle=%d stage=%s heap=%d heap_inuse=%d goroutines=%d fd=%d", cycle, stage, m.HeapAlloc, m.HeapInuse, runtime.NumGoroutine(), fdCount())
	}
	sample("before", 0)
	var peak uint64
	for cycle := range cycles {
		s, err := New(root, nil, Dependencies{})
		if err != nil {
			t.Fatal(err)
		}
		s.Start(t.Context())
		s.Start(t.Context())
		for i := range reads {
			row := historyRun(n - 1)
			row.Planned = cycle*reads + i
			if i%5 == 0 {
				writeHistoryRun(t, s, row)
			}
			got, total, err := s.Runs("sub2api", "", 1, 15)
			if err != nil || total != n || len(got) != 15 || got[0].Planned != row.Planned-i%5 {
				t.Fatal("history under sustained refresh", cycle, i, total, err)
			}
			var mem runtime.MemStats
			runtime.ReadMemStats(&mem)
			peak = max(peak, mem.HeapAlloc)
			if i == 0 {
				sample("warm", cycle)
			}
		}
		sample("steady", cycle)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		start := time.Now()
		for range 3 {
			if err := s.Close(ctx); err != nil {
				cancel()
				t.Fatal(err)
			}
		}
		cancel()
		t.Logf("resource cycle=%d closed_ns=%d", cycle, time.Since(start).Nanoseconds())
		sample("stopped", cycle)
		runtime.KeepAlive(s)
	}
	t.Logf("resource peak_sampled_heap=%d cycles=%d reads=%d", peak, cycles, cycles*reads)
}

// BenchmarkRunHistoryPublication covers both a new name and an existing
// off-page receipt. The read must see the latest publication immediately.
// Writes have their own timing. Allocations cover the write and the read.
func BenchmarkRunHistoryPublication(b *testing.B) {
	const n = 10000
	for _, mode := range []string{"append", "off-page", "reorder"} {
		b.Run(mode, func(b *testing.B) {
			_, s := seedHistoryPaths(b, n)
			const target = "sub2api"
			read := func(total, first, second int) int64 {
				start := time.Now()
				rows, count, err := s.Runs(target, "", 1, 15)
				elapsed := time.Since(start).Nanoseconds()
				if err != nil || count != total || len(rows) != 15 {
					b.Fatal("publication lost", count, err)
				}
				for i, row := range rows {
					want := second - i + 1
					if i == 0 {
						want = first
					}
					if row.OperationID != historyRun(want).OperationID || row.Target != target || row.Code != "plan_ready" {
						b.Fatal("unexpected rank", i)
					}
				}
				return elapsed
			}
			read(n, n-1, n-2)
			var samples, writes []int64
			iteration := 0
			b.ReportAllocs()
			for b.Loop() {
				iteration++
				item := historyRun(1)
				total, first, second := n, n-1, n-2
				switch mode {
				case "append":
					item = historyRun(n + iteration - 1)
					total, first, second = n+iteration, n+iteration-1, n+iteration-2
				case "off-page":
					item.Planned = iteration
				case "reorder":
					if iteration%2 != 0 {
						item.At = historyRun(n + iteration).At
						first, second = 1, n-1
					}
				}
				begin := time.Now()
				err := commit(b.Context(), s.runPath(target, item.OperationID), item)
				writes = append(writes, time.Since(begin).Nanoseconds())
				if err != nil {
					b.Fatal(err)
				}
				samples = append(samples, read(total, first, second))
			}
			historyQuantiles(b, samples, "")
			historyQuantiles(b, writes, "write-")
		})
	}
}
