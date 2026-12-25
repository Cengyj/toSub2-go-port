//go:build darwin || linux

package replenish

import (
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"
)

// Compare the previous due-check path with the unified controller's veto using
// identical saved, disabled policies. Both perform zero remote requests and
// preserve the due clock. One operation checks both targets without ticker sleep.
// Run each sub-benchmark in a separate process when comparing peak RSS.
func BenchmarkUnifiedInactiveTick(b *testing.B) {
	for _, variant := range []string{"standalone-disabled", "unified-inactive"} {
		b.Run(variant, func(b *testing.B) {
			ctx := b.Context()
			deps := Dependencies{Connection: func(string) Connection {
				b.Fatal("inactive tick reached a connection")
				return Connection{}
			}}
			if variant == "unified-inactive" {
				deps.AutomaticAllowed = func(string) bool { return false }
				deps.UnifiedPolicy = func(string) (Policy, bool, error) {
					b.Fatal("inactive tick read a unified policy")
					return Policy{}, false, nil
				}
				deps.UnifiedTarget = func() (AutomaticTarget, bool, error) {
					b.Fatal("inactive tick read a unified target")
					return AutomaticTarget{}, false, nil
				}
			}
			s, err := New(b.TempDir(), nil, deps)
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close(ctx)
			for _, target := range historyTargets {
				if err := commit(ctx, s.path(target, "policy"), storedPolicy{policySchema, DefaultPolicyForTarget(target)}); err != nil {
					b.Fatal(err)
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
			usage := func() syscall.Rusage {
				var u syscall.Rusage
				if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
					b.Fatal(err)
				}
				return u
			}
			cpu := func(u syscall.Rusage) int64 { return u.Utime.Nano() + u.Stime.Nano() }
			runtime.GC()
			b.ReportAllocs()
			before := usage()
			b.ResetTimer()
			for i := range b.N {
				start := time.Now()
				tick()
				samples[i] = time.Since(start).Nanoseconds()
			}
			b.StopTimer()
			after := usage()
			b.ReportMetric(float64(cpu(after)-cpu(before))/float64(b.N), "cpu-ns/op")
			slices.Sort(samples)
			b.ReportMetric(float64(samples[(b.N-1)/2]), "p50-ns")
			b.ReportMetric(float64(samples[(95*b.N-1)/100]), "p95-ns")
			rss := after.Maxrss
			if runtime.GOOS == "linux" {
				rss *= 1024
			}
			b.ReportMetric(float64(rss)/1048576, "peak-MiB")
			if s.Activity() != 0 || clocks != [2]targetSchedule{} {
				b.Fatal("inactive tick changed state")
			}
		})
	}
}
