package replenish

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/protocol"
)

// BenchmarkInventoryInspection measures a complete persisted read-only round
// against equally sized source and target projections, then closes both
// scheduler workers. Network adapter latency is measured in inventoryremote.
func BenchmarkInventoryInspection(b *testing.B) {
	for _, size := range []int{100, 1000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			root := b.TempDir()
			p, e := credentials.NewMemoryStateProtector()
			if e != nil {
				b.Fatal(e)
			}
			repo := inventory.New(root, p)
			target := &fixtureRemote{rows: make([]remote.Record, size)}
			rows := make([]map[string]any, size)
			for i := range size {
				id := fmt.Sprintf("bench-%d", i)
				target.rows[i] = record(id, 10000)
				r := target.rows[i]
				rows[i] = map[string]any{"type": "oauth", "platform": "openai", "credentials": map[string]any{"client_id": protocol.DefaultCodexClientID, "access_token": "a-" + id, "refresh_token": "r-" + id, "email": r.Email, "chatgpt_user_id": r.UserID, "chatgpt_account_id": r.AccountID}}
			}
			// Build inventory through the real parser, vault, journal and readback.
			batch, e := json.Marshal(rows)
			if e != nil {
				b.Fatal(e)
			}
			receipt, e := repo.Import(b.Context(), newID(), []inventory.File{{Name: "benchmark.json", Data: batch}})
			if e != nil || receipt.Status != "complete" {
				b.Fatal(e, receipt.Status)
			}
			dep := Dependencies{Origin: "https://fixture.invalid", Connection: func(t string) Connection {
				return Connection{Configured: true, BaseURL: "https://local.invalid", Revision: "fab1", Version: Version("fab1"), Adapter: target}
			}}
			var inspections, closes, allocs []int64
			b.ResetTimer()
			for range b.N {
				for range 20 {
					svc, e := New(root, repo, dep)
					if e != nil {
						b.Fatal(e)
					}
					svc.Start(b.Context())
					var before, after runtime.MemStats
					runtime.ReadMemStats(&before)
					start := time.Now()
					r, e := svc.Act(b.Context(), "cpa", "observe", newID(), 0, "fab1")
					if e != nil || r.Observation == nil || r.Observation.Normal != size {
						b.Fatalf("observation %v %s", e, r.Code)
					}
					inspections = append(inspections, time.Since(start).Nanoseconds())
					runtime.ReadMemStats(&after)
					allocs = append(allocs, int64(after.TotalAlloc-before.TotalAlloc))
					start = time.Now()
					if e := svc.Close(context.Background()); e != nil {
						b.Fatal(e)
					}
					closes = append(closes, time.Since(start).Nanoseconds())
				}
			}
			report := func(values []int64, unit string, divisor float64) {
				slices.Sort(values)
				for _, percent := range []int{50, 95} {
					v := values[(len(values)*percent+99)/100-1]
					b.ReportMetric(float64(v)/divisor, fmt.Sprintf("%s_p%d", unit, percent))
				}
			}
			report(inspections, "inspection_ms", 1e6)
			report(closes, "shutdown_us", 1e3)
			report(allocs, "allocated_MiB", 1<<20)
		})
	}
}
