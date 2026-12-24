package console

import (
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
)

// No workers or remote service. The helper holds a conflicting OS lease and
// exits without running cleanup. The parent only tests refusal / release.
func TestMonitorInterlockAcrossProcesses(t *testing.T) {
	const child = "TOSUB2_TEST_MONITOR_LEASE_MODE"
	if mode := os.Getenv(child); mode != "" && os.Getenv("TOSUB2_TEST_MONITOR_LEASE_ID") != "" {
		acquire := accountlock.Acquire
		name := "https://pool-monitor-interlock.invalid"
		switch mode {
		case "shared":
			acquire = accountlock.AcquireShared
		case "exclusive":
		case "writer":
			name = "https://pool-monitor-policy.invalid"
		default:
			t.Fatal("bad fixture")
		}
		held, err := acquire(name, os.Getenv("TOSUB2_TEST_MONITOR_LEASE_ID"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stdout.Write([]byte("R")); err != nil {
			t.Fatal(err)
		}
		var end [1]byte
		if _, err := io.ReadFull(os.Stdin, end[:]); err != nil {
			t.Fatal(err)
		}
		runtime.KeepAlive(held)
		os.Exit(0)
	}
	for _, mode := range []string{"shared", "exclusive", "writer"} {
		t.Run(mode, func(t *testing.T) {
			s := localReadConsole(t, 0, 0)
			id, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "exclusive" {
				p := s.poolMonitor.clone()
				p.Enabled = true
				writeSafetyDocument(t, s.poolMonitorFile(), p)
				s.initializePoolMonitor()
			} else if mode == "shared" {
				safetyInventoryPolicy(t, s, "sub2api", false, true)
			}
			// The writer case checks the separate file commit lock; neither
			// of the other cases performs a save or calls a runner.
			check := func() bool {
				if mode == "writer" {
					return s.writePoolMonitor(t.Context(), s.poolMonitor.clone(), false) == nil
				}
				end, err := s.guardMonitor(t.Context(), "sub2api", mode == "shared")
				if err != nil {
					return false
				}
				end()
				return true
			}
			if !check() {
				t.Fatal("setup not valid before contention")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			c := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMonitorInterlockAcrossProcesses$", "-test.count=1")
			c.Env = append(os.Environ(), child+"="+mode, "TOSUB2_TEST_MONITOR_LEASE_ID="+id)
			signal, err := c.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer signal.Close()
			reply, err := c.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			var ready [1]byte
			_, err = io.ReadFull(reply, ready[:])
			if err != nil || ready[0] != 'R' {
				cancel()
				_ = c.Wait()
				t.Fatal("missing lease")
			}
			denied := 0
			for range 5 {
				if !check() {
					denied++
				}
			}
			_, signalErr := signal.Write([]byte("X"))
			_ = signal.Close()
			if err := c.Wait(); err != nil || signalErr != nil {
				t.Fatal("holder failed to exit", err, signalErr)
			}
			if denied != 5 || !check() {
				t.Fatal("conflict or exit handling", denied)
			}
		})
	}
}
