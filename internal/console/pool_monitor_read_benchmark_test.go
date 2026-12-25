//go:build darwin || linux

package console

import (
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"tosub2-go-port/internal/sub2api"
)

// Use a single benchmark per process for independent peak RSS figures.
// The temporary console has no transport, workers or platform key store.
// Baseline and candidate can both run this exact same file.
func BenchmarkMonitorLocalRead(b *testing.B) {
	for _, n := range []int{0, 1000, 10000, 50000} {
		for _, path := range []string{"/api/sub2api/monitor", "/api/pool-monitor"} {
			b.Run(fmt.Sprintf("%d/%s", n, strings.TrimPrefix(path, "/api/")), func(b *testing.B) {
				s := localReadConsole(b, 0, 0)
				s.monitor.State.Cooldowns = make(map[string]sub2api.CooldownEntry, n)
				s.monitor.State.Permanent = make(map[string]string, n)
				for i := range n {
					key := fmt.Sprintf("private-synthetic-%08d", i)
					s.monitor.State.Cooldowns[key] = sub2api.CooldownEntry{Reason: "private-reason"}
					s.monitor.State.Permanent[key] = "private-reason"
				}
				measureMonitorRead(b, s, path)
			})
		}
	}
}

// The full run list and its redacted summary have different response sizes.
func BenchmarkMonitorHistoryRead(b *testing.B) {
	b.Run("full", func(b *testing.B) {
		measureMonitorRead(b, localReadConsole(b, 500, 0), historyReadPath)
	})
	b.Run("summary", func(b *testing.B) {
		measureMonitorRead(b, localReadConsole(b, 500, 0), "/api/inventory/run-summary?target=sub2api&page=1&pageSize=15")
	})
}

func measureMonitorRead(b *testing.B, s *Server, path string) {
	read := func() int {
		reply := frontendRequest(s, http.MethodGet, path, nil, "synthetic-token")
		if reply.Code != http.StatusOK || strings.Contains(reply.Body.String(), "private-") {
			b.Fatal("invalid or unredacted response", reply.Code)
		}
		return reply.Body.Len()
	}
	size := read()
	durations := make([]int64, b.N)
	runtime.GC()
	usage := func() syscall.Rusage {
		var r syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &r); err != nil {
			b.Fatal(err)
		}
		return r
	}
	before := usage()
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		start := time.Now()
		if read() != size {
			b.Fatal("unstable size")
		}
		durations[i] = time.Since(start).Nanoseconds()
	}
	b.StopTimer()
	after := usage()
	slices.Sort(durations)
	b.ReportMetric(float64(durations[(b.N-1)/2]), "p50-ns")
	b.ReportMetric(float64(durations[(b.N*95-1)/100]), "p95-ns")
	b.ReportMetric(float64(size), "body-B")
	cpu := func(r syscall.Rusage) int64 { return r.Utime.Nano() + r.Stime.Nano() }
	b.ReportMetric(float64(cpu(after)-cpu(before))/float64(b.N), "cpu-ns/op")
	b.ReportMetric(float64(after.Nvcsw-before.Nvcsw+after.Nivcsw-before.Nivcsw)*1000/float64(b.N), "cs/1k")
	rss := after.Maxrss
	if runtime.GOOS == "linux" {
		rss *= 1024
	}
	b.ReportMetric(float64(rss)/1048576, "peak-MiB")
}
