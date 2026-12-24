//go:build ignore

// Darwin diagnostic only. Give parallel relative stat calls an optimistic
// workload: known names, one open directory, no discovery of new members,
// no page read and no ordering. This cannot be used as a history reader.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

type version struct {
	device   int32
	inode    uint64
	mode     uint16
	size     int64
	modified unix.Timespec
	changed  unix.Timespec
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func observe(fd int, name string) version {
	var st unix.Stat_t
	must(unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW))
	return version{st.Dev, st.Ino, st.Mode, st.Size, st.Mtim, st.Ctim}
}

func compare(fd int, names []string, want []version, workers int) {
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			for j := i * len(names) / workers; j < (i+1)*len(names)/workers; j++ {
				if got := observe(fd, names[j]); got != want[j] {
					panic("unexpected version change")
				}
			}
		})
	}
	wg.Wait()
}

func cpuMicros() int64 {
	var usage unix.Rusage
	must(unix.Getrusage(unix.RUSAGE_SELF, &usage))
	return (usage.Utime.Sec+usage.Stime.Sec)*1e6 + int64(usage.Utime.Usec) + int64(usage.Stime.Usec)
}

func main() {
	const n, reads = 10000, 40
	dir, err := os.MkdirTemp("", "local-stat-")
	must(err)
	defer os.RemoveAll(dir)
	f, err := os.Open(dir)
	must(err)
	defer f.Close()
	fd := int(f.Fd())
	names, want := make([]string, n), make([]version, n)
	body := make([]byte, 304)
	for i := range names {
		names[i] = fmt.Sprintf("local-%08d.json", i)
		must(os.WriteFile(filepath.Join(dir, names[i]), body, 0600))
		want[i] = observe(fd, names[i])
	}
	// The last entry is outside the first page when visited by name.
	last, file := names[n-1], filepath.Join(dir, names[n-1])
	before := want[n-1]
	stamp := time.Unix(before.modified.Sec, before.modified.Nsec)
	body[0]++
	must(os.WriteFile(file, body, 0600))
	must(os.Chtimes(file, stamp, stamp))
	same := observe(fd, last)
	if same == before || same.inode != before.inode || same.size != before.size || same.modified != before.modified {
		panic("same-name same-size rewrite with restored mtime was not distinguished")
	}
	must(os.Chmod(file, 0400))
	if observe(fd, last).mode == same.mode {
		panic("permission change missed")
	}
	tmp := filepath.Join(dir, "replacement")
	must(os.WriteFile(tmp, body, 0600))
	must(os.Chtimes(tmp, stamp, stamp))
	must(os.Rename(tmp, file))
	want[n-1] = observe(fd, last)
	if want[n-1].inode == same.inode {
		panic("replacement missed")
	}
	fmt.Println("same_size_restored_mtime=detected chmod=detected replacement=detected")
	fmt.Println("round,workers,entries,reads,p50_ns,p95_ns,cpu_us_total,allocated_bytes_total,allocations_total")
	counts := []int{1, 2, 4, 8, 12}
	for round := range len(counts) {
		for _, workers := range counts {
			compare(fd, names, want, workers)
			var samples [reads]int64
			var a, b runtime.MemStats
			runtime.ReadMemStats(&a)
			cpu := cpuMicros()
			for i := range samples {
				start := time.Now()
				compare(fd, names, want, workers)
				samples[i] = time.Since(start).Nanoseconds()
			}
			cpu = cpuMicros() - cpu
			runtime.ReadMemStats(&b)
			slices.Sort(samples[:])
			fmt.Printf("%d,%d,%d,%d,%d,%d,%d,%d,%d\n", round+1, workers, n, reads, samples[reads/2],
				samples[(reads-1)*95/100], cpu, b.TotalAlloc-a.TotalAlloc, b.Mallocs-a.Mallocs)
		}
		counts = append(counts[1:], counts[0])
	}
}
