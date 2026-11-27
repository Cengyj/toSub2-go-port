package replenish

import (
	"testing"
	"time"
)

func TestScheduledChecksRemainDueWhenAdmissionIsSkipped(t *testing.T) {
	for _, reason := range []string{"busy target", "maintenance", "connection changes during admission"} {
		t.Run(reason, func(t *testing.T) {
			x := setup(t)
			x.p.CleanupEnabled = true
			var err error
			x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
			if err != nil {
				t.Fatal(err)
			}
			release := func() {}
			switch reason {
			case "busy target":
				release, err = x.svc.admit("cpa", "concurrent-manual-operation")
				if err != nil {
					t.Fatal(err)
				}
			case "maintenance":
				x.svc.Pause(true)
				release = func() { x.svc.Pause(false) }
			case "connection changes during admission":
				connection := x.svc.deps.Connection
				calls := 0
				x.svc.deps.Connection = func(target string) Connection {
					calls++
					current := connection(target)
					if calls > 1 {
						current.Revision = "other-revision"
					}
					return current
				}
				release = func() { x.svc.deps.Connection = connection }
			}

			due := make(map[string]time.Time)
			x.svc.runScheduled(t.Context(), "cpa", x.p, due)
			release()
			if len(due) != 0 {
				t.Fatalf("skipped checks advanced the schedule: %v", due)
			}
			x.svc.runScheduled(t.Context(), "cpa", x.p, due)
			x.svc.runScheduled(t.Context(), "cpa", x.p, due)
			runs, total, err := x.svc.Runs("cpa", "", 1, 10)
			if err != nil || total != 2 || len(runs) != 2 {
				t.Fatalf("expected one run of each enabled check: total %d, err %v", total, err)
			}
			if due["automatic"].IsZero() || due["auto-cleanup"].IsZero() || runs[0].Action == runs[1].Action {
				t.Fatalf("enabled checks did not run independently: %v, %v", due, runs)
			}
		})
	}
}
