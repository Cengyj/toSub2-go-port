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
				now := time.Now().UTC()
				rows := make([]map[string]any, size)
				for i := range rows {
					if target == "cpa" {
						rows[i] = cpaFile(i + 1)
					} else {
						rows[i] = subRow(i+1, now)
						// Match the reviewed 2.24.1 DTO, including token presence
						// flags and the distinct runtime admission records.
						rows[i]["group_rate_multiplier"] = 1
						rows[i]["credentials_status"] = map[string]bool{"has_access_token": true, "has_refresh_token": true}
						delete(mapping(rows[i]["credentials"]), "access_token")
						delete(mapping(rows[i]["credentials"]), "refresh_token")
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
							switch r.URL.Path {
							case "/api/v1/admin/ops/ai/policy":
								sendJSON(w, map[string]any{"code": 0, "data": map[string]any{"accounts": []any{}}})
								return
							case "/api/v1/admin/accounts/performance":
								var req struct {
									IDs []int64 `json:"account_ids"`
								}
								if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.IDs) < 1 || len(req.IDs) > 100 {
									w.WriteHeader(http.StatusBadRequest)
									return
								}
								data := make(map[int64]any, len(req.IDs))
								for _, id := range req.IDs {
									data[id] = map[string]any{"account_id": id, "paused": false}
								}
								sendJSON(w, map[string]any{"code": 0, "data": data})
								return
							}
							p, _ := strconv.Atoi(r.URL.Query().Get("page"))
							start, end := min(size, (p-1)*100), min(size, p*100)
							sendJSON(w, map[string]any{"code": 0, "data": map[string]any{"page": p, "pages": (size + 99) / 100, "page_size": 100, "total": size, "items": rows[start:end]}})
						}))
						var a Adapter
						if target == "cpa" {
							a, _ = NewCPA(cpa.Config{BaseURL: s.URL, APIKey: "synthetic"})
						} else {
							a, _ = NewSub2API(sub2api.Config{BaseURL: s.URL, APIKey: "synthetic"}, sub2api.UploadOptions{})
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
							if r.State != Normal || r.Short.RemainingBP != 8000 || r.Week.RemainingBP != 2000 {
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
