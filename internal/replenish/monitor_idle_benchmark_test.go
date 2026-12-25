//go:build darwin || linux

package replenish

import (
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"
)

// One sample is both targets' due checks with all switches disabled. There
// is no ticker sleep, remote connection, work item or recovery in this test.
// Compatible with the previous implementation for exact A/B runs.
func BenchmarkMonitorIdleTick(b *testing.B) {
	for _, name := range []string{"empty", "saved"} {
		b.Run(name, func(b *testing.B) {
			ctx := b.Context()
			s, err := New(b.TempDir(), nil, Dependencies{Connection: func(string) Connection {
				b.Fatal("idle check reached a connection")
				return Connection{}
			}})
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close(ctx)
			if name == "saved" {
				for _, target := range historyTargets {
					if err := commit(ctx, s.path(target, "policy"), storedPolicy{policySchema, DefaultPolicyForTarget(target)}); err != nil {
						b.Fatal(err)
					}
				}
			}
			var clocks [2]targetSchedule
			tick := func() {
				for i, target := range historyTargets {
					s.runScheduled(ctx, target, &clocks[i])
				}
			}
			tick()
			samples := make([]int64, b.N)
			cpu := func() int64 {
				var u syscall.Rusage
				if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
					b.Fatal(err)
				}
				return u.Utime.Nano() + u.Stime.Nano()
			}
			runtime.GC()
			b.ReportAllocs()
			before := cpu()
			b.ResetTimer()
			for i := range b.N {
				start := time.Now()
				tick()
				samples[i] = time.Since(start).Nanoseconds()
			}
			b.StopTimer()
			b.ReportMetric(float64(cpu()-before)/float64(b.N), "cpu-ns/op")
			slices.Sort(samples)
			b.ReportMetric(float64(samples[(b.N-1)/2]), "p50-ns")
			b.ReportMetric(float64(samples[(95*b.N-1)/100]), "p95-ns")
			if s.Activity() != 0 || clocks != [2]targetSchedule{} {
				b.Fatal("idle tick changed state")
			}
		})
	}
}
