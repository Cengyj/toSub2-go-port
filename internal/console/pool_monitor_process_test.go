package console

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/replenish"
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
		case "exclusive", "exclusive-inventory":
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
	for _, mode := range []string{"shared", "exclusive", "exclusive-inventory", "writer"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := sharedMonitorFixture(t)
			id, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "exclusive" || mode == "exclusive-inventory" {
				connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
				body := repairAdmissionBody(t, s, "sub2api")
				p := body["inventoryPolicy"].(replenish.Policy)
				p.CleanupEnabled = true
				body["inventoryPolicy"] = p
				applyPoolV3(t, s, body)
			}
			// Workers may coexist under shared leases. A shared holder excludes
			// writers, and an exclusive holder excludes both kinds of worker.
			check := func() bool {
				switch mode {
				case "writer":
					return s.writePoolMonitor(t.Context(), s.poolMonitor.clone(), false) == nil
				case "shared":
					body := pipelinePoolPolicyBody(t, s, "sub2api", false)
					w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
					if w.Code != http.StatusOK && w.Code != http.StatusConflict {
						t.Errorf("unexpected policy response %d", w.Code)
					}
					return w.Code == http.StatusOK
				}
				end, err := s.guardMonitor(t.Context(), "sub2api", mode == "exclusive-inventory")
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
