package inventoryremote

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/sub2api"
)

// Run explicitly with -bench=BenchmarkInventoryObservation -benchtime=1x.
// A fresh loopback TCP listener per sample keeps OS ephemeral-port recycling
// independent of the number of samples. Test setup is outside the measurements.
func BenchmarkInventoryObservation(b *testing.B) {
	for _, target := range []string{"sub2api", "cpa"} {
		for _, size := range []int{100, 1000} {
			b.Run(fmt.Sprintf("%s/%d", target, size), func(b *testing.B) {
				rows := make([]map[string]any, size)
				for i := range rows {
					if target == "cpa" {
						rows[i] = cpaFile(i + 1)
					} else {
						rows[i] = subRow(i + 1)
					}
				}
				type sample struct {
					elapsed, closed time.Duration
					alloc, heap     uint64
				}
				var samples []sample
				var requestCount, peak int64
				for range b.N {
					for range 20 {
						var active, maxActive, requests atomic.Int64
						s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							requests.Add(1)
							n := active.Add(1)
							defer active.Add(-1)
							for m := maxActive.Load(); n > m; m = maxActive.Load() {
								if maxActive.CompareAndSwap(m, n) {
									break
								}
							}
							if target == "cpa" {
								if r.URL.Path == credentialsPath {
									cpaPage(w, r, rows)
									return
								}
								var req map[string]any
								_ = json.NewDecoder(r.Body).Decode(&req)
								i, _ := strconv.Atoi(strings.TrimPrefix(str(req["auth_index"]), "index-"))
								forward(w, 200, whamBody(i))
								return
							}
							if r.URL.Path == "/api/v1/admin/ops/account-availability" {
								sendJSON(w, subOps(rows, 0))
								return
							}
							subPage(b, w, r, rows)
						}))
						var a Adapter
						if target == "cpa" {
							a, _ = NewCPA(cpa.Config{BaseURL: s.URL, APIKey: "synthetic"})
						} else {
							a, _ = NewSub2API(sub2api.Config{BaseURL: s.URL, APIKey: scopedFixtureKey}, sub2api.UploadOptions{})
						}
						var before, after runtime.MemStats
						runtime.ReadMemStats(&before)
						start := time.Now()
						obs, e := a.Observe(b.Context(), 0)
						elapsed := time.Since(start)
						runtime.ReadMemStats(&after)
						closeAt := time.Now()
						s.Close()
						closed := time.Since(closeAt)
						if e != nil || len(obs.Records) != size {
							b.Fatalf("%s size=%d err=%v", target, len(obs.Records), e)
						}
						for _, r := range obs.Records {
							if target == "sub2api" {
								if r.State != Unknown || r.Short.Status != "unknown" || r.Week.Status != "unknown" {
									b.Fatal("scoped credential identity or quota reported as known")
								}
							} else if r.State != Normal || r.Short.RemainingBP != 8000 || r.Week.RemainingBP != 2000 {
								b.Fatalf("bad observation %s/%s", r.State, r.Reason)
							}
						}
						samples = append(samples, sample{elapsed, closed, after.TotalAlloc - before.TotalAlloc, after.HeapAlloc})
						requestCount = requests.Load()
						peak = max(peak, maxActive.Load())
					}
				}
				times := make([]time.Duration, len(samples))
				shutdown := make([]time.Duration, len(samples))
				allocs := make([]uint64, len(samples))
				heap := make([]uint64, len(samples))
				for i, x := range samples {
					times[i], shutdown[i], allocs[i] = x.elapsed, x.closed, x.alloc
					heap[i] = x.heap
				}
				slices.Sort(times)
				slices.Sort(shutdown)
				slices.Sort(allocs)
				slices.Sort(heap)
				p50 := (len(samples)+1)/2 - 1
				p95 := (95*len(samples)+99)/100 - 1
				b.ReportMetric(float64(times[p50].Microseconds())/1000, "p50-ms")
				b.ReportMetric(float64(times[p95].Microseconds())/1000, "p95-ms")
				b.ReportMetric(float64(heap[p50])/(1<<20), "p50-heap-MiB")
				b.ReportMetric(float64(heap[p95])/(1<<20), "p95-heap-MiB")
				b.ReportMetric(float64(allocs[p50])/(1<<20), "p50-alloc-MiB")
				b.ReportMetric(float64(allocs[p95])/(1<<20), "p95-alloc-MiB")
				b.ReportMetric(float64(shutdown[p50].Microseconds())/1000, "p50-close-ms")
				b.ReportMetric(float64(shutdown[p95].Microseconds())/1000, "p95-close-ms")
				b.ReportMetric(float64(requestCount), "requests/round")
				b.ReportMetric(float64(peak), "max-concurrent")
			})
		}
	}
}
