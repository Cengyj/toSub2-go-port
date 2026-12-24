package replenish

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"
)

func BenchmarkLocalRunHistoryPage(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("rows-%d", n), func(b *testing.B) {
			s, err := New(b.TempDir(), nil, Dependencies{})
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close(context.Background())
			const target = "sub2api"
			if err := os.MkdirAll(s.runDir(target), 0700); err != nil {
				b.Fatal(err)
			}
			id := func(i int) string { return fmt.Sprintf("local-%08d", i) }
			for i := range n {
				at := time.Unix(1700000000+int64(i), 0).UTC()
				r := Run{Schema: 1, Target: target, OperationID: id(i), At: at,
					FinishedAt: at.Add(time.Second), Action: "preview", Code: "plan_ready"}
				data, err := json.Marshal(r)
				if err != nil {
					b.Fatal(err)
				}
				if err := os.WriteFile(s.runPath(target, r.OperationID), data, 0600); err != nil {
					b.Fatal(err)
				}
			}
			var want [15]string
			for i := range want {
				want[i] = id(n - 1 - i)
			}
			read := func() {
				rows, total, err := s.Runs(target, "", 1, len(want))
				if err != nil || total != n || len(rows) != len(want) {
					b.Fatal(total, len(rows), err)
				}
				for i, row := range rows {
					if row.OperationID != want[i] || row.Target != target || row.Code != "plan_ready" {
						b.Fatal(i)
					}
				}
			}
			read()
			var samples []int64
			b.ReportAllocs()
			for b.Loop() {
				start := time.Now()
				read()
				samples = append(samples, time.Since(start).Nanoseconds())
			}
			slices.Sort(samples)
			b.ReportMetric(float64(samples[len(samples)/2]), "p50-ns")
			b.ReportMetric(float64(samples[(len(samples)-1)*95/100]), "p95-ns")
		})
	}
}
