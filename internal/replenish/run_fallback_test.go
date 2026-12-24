package replenish

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// Publish A first and B second at successive read boundaries. A0+B1
// never existed. Its apparent latest completion (A0) never existed either:
// before the replacements B0 was latest, after the first one A1 was.
func TestRunHistoryFallbackObservesOnePublication(t *testing.T) {
	for _, scope := range []string{"single", "combined", "completion"} {
		t.Run(scope, func(t *testing.T) {
			root := t.TempDir()
			s, peer := historyService(t, root), historyService(t, root)
			a, b := historyRun(1), historyRun(2)
			target := b.Target
			if scope == "combined" {
				a.Target = "cpa"
				target = ""
			}
			a1, b1 := a, b
			a1.Planned, b1.Planned = 1, 1
			a1.FinishedAt = b.FinishedAt.Add(time.Second)
			b1.FinishedAt = a.FinishedAt.Add(-time.Second)
			injections := 0
			for when := 1; when <= 9; when++ {
				writeHistoryRun(t, peer, a)
				writeHistoryRun(t, peer, b)
				ctx := &historyBudget{t.Context(), when, func() {
					injections++
					writeHistoryRun(t, peer, a1)
					writeHistoryRun(t, peer, b1)
					// Make the interval observable even with coarse directory clocks.
					stamp := time.Unix(123456789, 0)
					if err := os.Chtimes(peer.runDir(b.Target), stamp, stamp); err != nil {
						t.Fatal(err)
					}
				}}
				if scope == "completion" {
					got, err := s.scanCompletions(ctx, target)
					if err != nil || !(got.OperationID == a1.OperationID && got.Planned == 1 || got.OperationID == b.OperationID && got.Planned == 0) {
						t.Fatalf("impossible completion at boundary %d: %s v%d, err=%v", when, got.OperationID, got.Planned, err)
					}
				} else {
					rows, n, err := s.scanRuns(ctx, target, "", 1, 15)
					if err != nil || n != 2 || len(rows) != 2 || rows[1].OperationID != a.OperationID || rows[0].OperationID != b.OperationID {
						t.Fatal("fallback page", n, err)
					}
					if rows[1].Planned < rows[0].Planned {
						t.Fatalf("impossible page at boundary %d: A%d B%d", when, rows[1].Planned, rows[0].Planned)
					}
				}
				if s.history != nil {
					t.Fatal("fallback published an index")
				}
			}
			if injections < 2 {
				t.Fatal("no read-boundary replacements")
			}
		})
	}
}

func TestRunHistoryFallbackWaitCancellation(t *testing.T) {
	s := historyService(t, t.TempDir())
	if s.historyWalk[1] == nil {
		t.Fatal("missing fallback permit")
	}
	s.historyWalk[1] <- struct{}{}
	defer func() { <-s.historyWalk[1] }()
	parent, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ctx := &cancelSecondWalk{parent, 0, cancel}
	rows, n, err := s.scanRuns(ctx, "", "", 1, 15)
	if !errors.Is(err, context.Canceled) || rows != nil || n != 0 || ctx.calls != 2 || len(s.historyWalk[0]) != 0 {
		t.Fatal("fallback failed to release first permit", n, err, ctx.calls)
	}
}

func TestRunHistoryFallbackRejectsContinuousChanges(t *testing.T) {
	s := historyService(t, t.TempDir())
	writeHistoryRun(t, s, historyRun(1))
	var calls int
	err := s.withRunScan(t.Context(), "sub2api", func() error {
		calls++
		stamp := time.Unix(123456789+int64(calls), 0)
		return os.Chtimes(s.runDir("sub2api"), stamp, stamp)
	})
	if !errors.Is(err, ErrStorage) || calls != 3 || s.history != nil || len(s.historyWalk[1]) != 0 {
		t.Fatal("unstable fallback", err, calls)
	}
	if rows, n, err := s.scanRuns(t.Context(), "sub2api", "", 1, 15); err != nil || n != 1 || len(rows) != 1 {
		t.Fatal("subsequent stable read", n, err)
	}
}

// Restoring the directory mtime after an atomic replacement cannot make a
// read taken across both publications safe. Native change times distinguish
// these observations from a stable directory even during a full scan.
func TestRunHistoryFallbackRestoredDirectoryTime(t *testing.T) {
	if !historyVersions {
		t.Skip("no native directory change metadata")
	}
	root := t.TempDir()
	s, peer := historyService(t, root), historyService(t, root)
	a, b := historyRun(1), historyRun(2)
	for when := 1; when <= 7; when++ {
		writeHistoryRun(t, peer, a)
		writeHistoryRun(t, peer, b)
		info, err := os.Stat(s.runDir(a.Target))
		if err != nil {
			t.Fatal(err)
		}
		ctx := &historyBudget{t.Context(), when, func() {
			for _, r := range []Run{a, b} {
				r.Planned = 1
				writeHistoryRun(t, peer, r)
			}
			if err := os.Chtimes(s.runDir(a.Target), info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		}}
		rows, n, err := s.scanRuns(ctx, a.Target, "", 1, 15)
		if err != nil || n != 2 || len(rows) != 2 {
			t.Fatal("unstable page", n, err)
		}
		if rows[1].Planned < rows[0].Planned {
			t.Fatalf("restored mtime hid a torn page at boundary %d", when)
		}
	}
}
