package replenish

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// A short burst can intersect all three consecutive full scans. Moving
// only the final attempt out of the burst must never waive its fence.
func TestRunHistoryBurst(t *testing.T) {
	for _, mode := range []string{"short", "continuous", "cancel", "stable", "late-change"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := historyService(t, t.TempDir())
				writeHistoryRun(t, s, historyRun(1))
				dir := s.runDir("sub2api")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := time.Now()
				var scans int
				var changes atomic.Int32
				change := func() {
					writes := changes.Add(1)
					when := time.Unix(1200000000+int64(writes), 0)
					if err := os.Chtimes(dir, when, when); err != nil {
						t.Error(err)
					}
				}
				if mode != "stable" {
					done := make(chan struct{})
					defer close(done)
					go func() {
						ticker := time.NewTicker(5 * time.Millisecond)
						defer ticker.Stop()
						for mode == "continuous" || changes.Load() < 11 {
							select {
							case <-done:
								return
							case <-ticker.C:
								change()
							}
						}
					}()
					synctest.Wait()
				}
				if mode == "cancel" {
					stop := time.AfterFunc(18*time.Millisecond, cancel)
					defer stop.Stop()
				}
				err := s.withRunScan(ctx, "", func() error {
					scans++
					time.Sleep(8 * time.Millisecond)
					if mode == "late-change" && scans == 3 {
						synctest.Wait()
						change()
					}
					return nil
				})
				synctest.Wait()
				elapsed := time.Since(start)
				switch mode {
				case "short":
					if err != nil || scans != 3 || changes.Load() != 11 || elapsed > 140*time.Millisecond {
						t.Errorf("exhausted a finite burst, scans=%d writes=%d elapsed=%v err=%v", scans, changes.Load(), elapsed, err)
					}
				case "continuous", "late-change":
					if !errors.Is(err, ErrStorage) || scans != 3 || elapsed > 450*time.Millisecond {
						t.Errorf("last fence was waived or unbounded, scans=%d elapsed=%v err=%v", scans, elapsed, err)
					}
				case "cancel":
					if !errors.Is(err, context.Canceled) || scans != 2 || elapsed != 18*time.Millisecond {
						t.Errorf("cancellation did not stop the wait, scans=%d elapsed=%v err=%v", scans, elapsed, err)
					}
				case "stable":
					if err != nil || scans != 1 || elapsed != 8*time.Millisecond {
						t.Errorf("stable read was delayed, scans=%d elapsed=%v err=%v", scans, elapsed, err)
					}
				}
				if len(s.historyWalk[0])+len(s.historyWalk[1])+len(s.history) != 0 {
					t.Fatal("fallback retained a gate or an index")
				}
			})
		})
	}
}
