package inventory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Run explicitly because this uses thousands of real fsyncs. Every batch has
// unique synthetic identities and an authenticated test-only AES-GCM key.
func TestInventoryScale(t *testing.T) {
	if os.Getenv("TOSUB2_INVENTORY_SCALE") != "1" {
		t.Skip("opt-in durable inventory scale exercise")
	}
	for _, size := range []int{100, 1000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			r, p := setup(t)
			var writes atomic.Int64
			write := r.writeFile
			r.writeFile = func(ctx context.Context, path string, data []byte) error {
				writes.Add(1)
				return write(ctx, path, data)
			}
			start := time.Now()
			const workers = 4
			groups := make(chan int, size/10)
			for i := 0; i < size/10; i++ {
				groups <- i
			}
			close(groups)
			var wg sync.WaitGroup
			var latencies []time.Duration
			var collect sync.Mutex
			for range workers {
				wg.Go(func() {
					for group := range groups {
						a := make([]map[string]any, 10)
						for i := range a {
							a[i] = account(10*group + i)
						}
						begin := time.Now()
						batch, e := r.Import(t.Context(), fmt.Sprintf("batch-%d", group), []File{wrapped(a...)})
						if e != nil || batch.Status != "complete" {
							t.Errorf("fixture batch %d: %v %s", group, e, batch.Status)
							return
						}
						collect.Lock()
						latencies = append(latencies, time.Since(begin))
						collect.Unlock()
					}
				})
			}
			wg.Wait()
			if t.Failed() {
				t.FailNow()
			}
			storeTime := time.Since(start)
			storeCount := writes.Load() + p.sealCalls.Load()
			reads := p.openCalls.Load()
			page, e := r.List(t.Context(), Query{PageSize: 25})
			if e != nil || page.Total != size {
				t.Fatal("size", page.Total, e)
			}
			var list, filter, locks, busyLocks []time.Duration
			for i := range 40 {
				begin := time.Now()
				page, e = r.List(t.Context(), Query{Page: 1 + i%4, PageSize: 25})
				if e != nil {
					t.Fatal(e)
				}
				list = append(list, time.Since(begin))
				begin = time.Now()
				_, e = r.List(t.Context(), Query{Search: "fixture-001", PageSize: 25})
				if e != nil {
					t.Fatal(e)
				}
				filter = append(filter, time.Since(begin))
				begin = time.Now()
				unlock, e := r.lock("scale-timing")
				if e != nil {
					t.Fatal(e)
				}
				locks = append(locks, time.Since(begin))
				begin = time.Now()
				_, e = r.lock("scale-timing")
				busyLocks = append(busyLocks, time.Since(begin))
				_ = unlock()
				if !errors.Is(e, ErrConflict) {
					t.Fatal("contended lock admitted")
				}
			}
			if reads != p.openCalls.Load() {
				t.Fatal("list polling opened protected material")
			}
			stat := func(values []time.Duration) string {
				slices.Sort(values)
				rank := func(percent int) time.Duration { return values[(len(values)*percent+99)/100-1].Round(time.Microsecond) }
				return fmt.Sprintf("%s/%s", rank(50), rank(95))
			}
			var mem runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&mem)
			t.Logf("%s/%s %s CPUs=%d workers=%d n=%d import_wall=%s batch10_p50/p95=%s durable_commits=%d material_opens=%d list_p50/p95=%s filter_p50/p95=%s uncontended_lock_p50/p95=%s busy_lock_p50/p95=%s heap_after_gc=%d heap_sys=%d",
				runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.NumCPU(), workers, size, storeTime.Round(time.Millisecond), stat(latencies), storeCount, reads, stat(list), stat(filter), stat(locks), stat(busyLocks), mem.HeapAlloc, mem.HeapSys)
			runtime.KeepAlive(r)
		})
	}
}
