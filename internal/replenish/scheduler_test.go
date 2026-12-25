package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/cpa"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

type blockingScheduledCreate struct {
	*fixtureRemote
	started, release chan struct{}
	active, peak     atomic.Int32
}

func (f *blockingScheduledCreate) Create(ctx context.Context, d remote.Dispatch) (string, error) {
	active := f.active.Add(1)
	defer f.active.Add(-1)
	for peak := f.peak.Load(); active > peak && !f.peak.CompareAndSwap(peak, active); peak = f.peak.Load() {
	}
	close(f.started)
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-f.release:
		return f.fixtureRemote.Create(ctx, d)
	}
}

func TestScheduledLongCreateDoesNotQueueTicksOrPeerRounds(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := setup(t)
				x.add(t, 1, true)
				p, err := x.svc.policy(target)
				if err != nil {
					t.Fatal(err)
				}
				p.Enabled, p.CountEnabled, p.QuotaEnabled = true, true, false
				p.TargetCount, p.IntervalMinutes, p.RoundLimit, p.CooldownMinutes = 1, 1, 1, 0
				p.ConfigRevision = x.c.Revision
				p, err = x.svc.Save(t.Context(), target, p)
				if err != nil {
					t.Fatal(err)
				}
				adapter := &blockingScheduledCreate{fixtureRemote: x.f, started: make(chan struct{}), release: make(chan struct{})}
				x.c.Adapter = adapter
				peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
				if err != nil {
					t.Fatal(err)
				}
				defer peer.Close(t.Context())
				done := make(chan struct{})
				go func() {
					defer close(done)
					x.svc.runScheduled(t.Context(), target, &targetSchedule{})
				}()
				<-adapter.started
				for range 3 {
					time.Sleep(30 * time.Second)
					x.svc.runScheduled(t.Context(), target, &targetSchedule{})
					peer.runScheduled(t.Context(), target, &targetSchedule{})
					if _, err := peer.Act(t.Context(), target, "execute", newID(), p.Revision, x.c.Revision); !errors.Is(err, ErrBusy) {
						t.Fatal("manual execution overlapped the slow creation", err)
					}
				}
				close(adapter.release)
				<-done
				first, total, err := peer.Runs(target, "", 1, 10)
				if err != nil || total != 1 || first[0].FinishedAt.Sub(first[0].At) != 90*time.Second ||
					first[0].Accepted != 1 || first[0].Dispatched != 1 || adapter.peak.Load() != 1 || x.f.creates != 1 {
					t.Fatal("slow creation lost its exclusive cycle", first, total, adapter.peak.Load(), x.f.creates, err)
				}
				peer.runScheduled(t.Context(), target, &targetSchedule{})
				restarted, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
				if err != nil {
					t.Fatal(err)
				}
				defer restarted.Close(t.Context())
				time.Sleep(time.Minute - time.Nanosecond)
				restarted.runScheduled(t.Context(), target, &targetSchedule{})
				if _, total, err := restarted.Runs(target, "", 1, 10); err != nil || total != 1 {
					t.Fatal("ticks accumulated or restart shortened the completion interval", total, err)
				}
				time.Sleep(time.Nanosecond)
				restarted.runScheduled(t.Context(), target, &targetSchedule{})
				peer.runScheduled(t.Context(), target, &targetSchedule{})
				last, total, err := restarted.Runs(target, "", 1, 10)
				if err != nil || total != 2 || !last[0].At.Equal(first[0].NextInspectionAt) || x.f.creates != 1 || x.f.deletes != 0 {
					t.Fatal("due cycle did not execute exactly once", total, x.f.creates, x.f.deletes, err)
				}
			})
		})
	}
}

func TestStatusShowsManualPolicySendBeforeResumingInspectionCountdown(t *testing.T) {
	x := setup(t)
	x.p.TargetCount, x.p.QuotaEnabled = 1, false
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	x.svc.runScheduled(t.Context(), "cpa", &targetSchedule{})
	before, err := x.svc.Status("cpa")
	if err != nil || before.NextInspectionAt.IsZero() {
		t.Fatal("missing previous completed inspection", before, err)
	}
	x.add(t, 1, true)
	adapter := &blockingScheduledCreate{fixtureRemote: x.f, started: make(chan struct{}), release: make(chan struct{})}
	x.c.Adapter = adapter
	op := newID()
	done := make(chan Run, 1)
	go func() {
		run, err := x.svc.Act(t.Context(), "cpa", "execute", op, x.p.Revision, x.c.Revision)
		if err != nil {
			t.Error(err)
		}
		done <- run
	}()
	<-adapter.started
	active, err := x.svc.Status("cpa")
	close(adapter.release)
	run := <-done
	if err != nil || !active.Running || active.ActiveInspection == nil || active.ActiveInspection.OperationID != op ||
		active.ActiveInspection.ReviewProgress != nil || !active.NextInspectionAt.IsZero() {
		t.Fatal("manual send hid its active journal or displayed the old countdown", active, err)
	}
	after, err := x.svc.Status("cpa")
	if err != nil || run.Accepted != 1 || after.Running || after.ActiveInspection != nil || !after.NextInspectionAt.Equal(before.NextInspectionAt) {
		t.Fatal("manual completion changed the automatic inspection clock", after, run, err)
	}
}

func TestScheduledSub2CountAndSwitchesUseTheSavedTargetPolicy(t *testing.T) {
	synctest.Test(t, checkScheduledSub2PolicySwitches)
}

func checkScheduledSub2PolicySwitches(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	x.c.Adapter = sub2QuotaFixture{x.f}
	stock := x.add(t, 1, true)[0]
	save := func(target string, p Policy) Policy {
		t.Helper()
		p, err := x.svc.Save(ctx, target, p)
		if err != nil {
			t.Fatal(target, err)
		}
		return p
	}
	tick := func(wantTotal int) Run {
		t.Helper()
		var schedule targetSchedule
		x.svc.runScheduled(ctx, "sub2api", &schedule)
		runs, total, err := x.svc.Runs("sub2api", "", 1, 1)
		if err != nil || total != wantTotal || len(runs) != 1 {
			t.Fatalf("expected %d scheduled runs, got %d: %v", wantTotal, total, err)
		}
		return runs[0]
	}

	cpa := x.p
	cpa.TargetCount = 7
	cpa = save("cpa", cpa)
	sub := DefaultPolicy()
	sub.TargetCount, sub.Enabled, sub.CleanupEnabled, sub.ConfigRevision = 1, true, true, x.c.Revision
	sub = save("sub2api", sub)
	x.f.rows = []remote.Record{record("1", 10), record("2", 10)}
	full := tick(1)
	if full.Observation == nil || full.Observation.policyCount() != 2 || full.PolicySnapshot == nil || full.PolicySnapshot.TargetCount != 1 || full.PolicySnapshot.QuotaEnabled ||
		full.ReplenishStage == nil || full.ReplenishStage.Code != "satisfied" || full.Dispatched != 0 || x.f.creates != 0 {
		t.Fatal("two eligible accounts already satisfy the saved count-only target", full)
	}

	sub.Enabled = false
	sub = save("sub2api", sub)
	x.f.rows = nil // Replenishment would have a deficit and a claimable local credential.
	// A policy edit cannot shorten a cycle's recorded interval.
	if same := tick(1); same.OperationID != full.OperationID {
		t.Fatal("policy edit started an early cycle", same.OperationID)
	}
	time.Sleep(time.Duration(sub.IntervalMinutes) * time.Minute)
	cleanupOnly := tick(2)
	if cleanupOnly.Observation == nil || !cleanupOnly.Observation.CountLow ||
		cleanupOnly.CleanupStage == nil || cleanupOnly.CleanupStage.Code != "cleanup_complete" ||
		cleanupOnly.ReplenishStage == nil || cleanupOnly.ReplenishStage.Code != "automatic_disabled" || cleanupOnly.Dispatched != 0 || x.f.creates != 0 {
		t.Fatal("cleanup-only policy admitted replenishment", cleanupOnly)
	}
	sub.CleanupEnabled = false
	save("sub2api", sub)
	if last := tick(2); last.OperationID != cleanupOnly.OperationID {
		t.Fatal("a fully disabled target published another cycle", last)
	}
	if state, err := x.svc.Status("cpa"); err != nil || !state.Policy.Enabled || state.Policy != cpa {
		t.Fatal("Sub2API policy changes overwrote the CPA settings", state.Policy, err)
	}
	if item, err := x.repo.Get(ctx, stock.ID); err != nil || item.Revision != stock.Revision || x.f.creates != 0 {
		t.Fatal("a scheduled cycle consumed the local credential", item.State, err)
	}
}

func TestSchedulerReadsEachTargetPolicyBeforeAdmission(t *testing.T) {
	for _, damaged := range []string{"cpa", "sub2api"} {
		t.Run(damaged, func(t *testing.T) {
			x := setup(t)
			other := DefaultPolicy()
			other.Enabled, other.ConfigRevision = true, x.c.Revision
			if _, err := x.svc.Save(t.Context(), "sub2api", other); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(x.svc.path(damaged, "policy"), []byte(`{"policy":{"enabled":true`), 0600); err != nil {
				t.Fatal(err)
			}
			done := make(chan Run, 2)
			var lookups atomic.Int32
			deps := x.svc.deps
			deps.Completed = func(run Run) { done <- run }
			connection := deps.Connection
			deps.Connection = func(target string) Connection {
				if target == damaged {
					lookups.Add(1)
				}
				return connection(target)
			}
			restarted, err := New(x.svc.dataRoot, x.repo, deps)
			if err != nil {
				t.Fatal(err)
			}
			restarted.Start(t.Context())
			select {
			case run := <-done:
				if run.Target == damaged || run.Action != "auto-maintain" || run.ReplenishStage == nil || run.ReplenishStage.Code != "inventory_empty" {
					t.Error("expected a completed automatic check for the healthy target", run.Target, run.Action, run.Code)
				}
			case <-time.After(5 * time.Second):
				t.Error("healthy target did not run its enabled policy")
			}
			if err := restarted.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, total, err := restarted.Runs(damaged, "", 1, 1)
			if err != nil || total != 0 || lookups.Load() != 0 {
				t.Fatal("unreadable policy reached scheduling or connection lookup", total, lookups.Load(), err)
			}
		})
	}
}

func TestScheduledChecksRemainDueWhenAdmissionIsSkipped(t *testing.T) {
	for _, reason := range []string{"busy target", "maintenance", "pause during connection lookup", "connection changes during admission", "policy cannot be read at admission", "journal cannot be created"} {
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
			case "maintenance", "pause during connection lookup":
				connection := x.svc.deps.Connection
				if reason == "maintenance" {
					x.svc.Pause(true)
				}
				lookups := 0
				x.svc.deps.Connection = func(target string) Connection {
					lookups++
					x.svc.Pause(true)
					return connection(target)
				}
				release = func() {
					if reason == "maintenance" && lookups != 0 || reason != "maintenance" && lookups != 1 {
						t.Fatalf("unexpected connection reads while pausing: %d", lookups)
					}
					x.svc.deps.Connection = connection
					x.svc.Pause(false)
				}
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
			case "policy cannot be read at admission":
				path := x.svc.path("cpa", "policy")
				saved, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				// The first connection lookup follows the scheduler's policy
				// read. Damage the file before run admission rechecks it.
				connection := x.svc.deps.Connection
				x.svc.deps.Connection = func(target string) Connection {
					if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
						t.Fatal(err)
					}
					return connection(target)
				}
				release = func() {
					x.svc.deps.Connection = connection
					if err := os.WriteFile(path, saved, 0600); err != nil {
						t.Fatal(err)
					}
				}
			case "journal cannot be created":
				path := x.svc.runDir("cpa")
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
				release = func() {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
			}

			var schedule targetSchedule
			x.svc.runScheduled(t.Context(), "cpa", &schedule)
			release()
			if !schedule.due.IsZero() {
				t.Fatalf("skipped checks advanced the schedule: %v", schedule.due)
			}
			x.svc.runScheduled(t.Context(), "cpa", &schedule)
			x.svc.runScheduled(t.Context(), "cpa", &schedule)
			runs, total, err := x.svc.Runs("cpa", "", 1, 10)
			if err != nil || total != 1 || len(runs) != 1 {
				t.Fatalf("expected one combined run for both checks: total %d, err %v", total, err)
			}
			if schedule.due.IsZero() || runs[0].Action != "auto-maintain" || runs[0].CleanupStage == nil || runs[0].CleanupStage.Code != "cleanup_complete" || runs[0].ReplenishStage == nil || runs[0].ReplenishStage.Code != "inventory_empty" {
				t.Fatalf("enabled checks did not share one cycle: %v, %v", schedule.due, runs)
			}
		})
	}
}

func TestScheduledCheckKeepsIntervalAfterRunIndexFailure(t *testing.T) {
	x := setup(t)
	if err := os.Mkdir(x.svc.path("cpa", "last"), 0700); err != nil {
		t.Fatal(err)
	}
	var schedule targetSchedule
	x.svc.runScheduled(t.Context(), "cpa", &schedule)
	restarted, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close(t.Context())
	restarted.runScheduled(t.Context(), "cpa", &targetSchedule{})
	runs, total, err := x.svc.Runs("cpa", "", 1, 10)
	if err != nil || total != 1 || runs[0].ReplenishStage == nil || runs[0].ReplenishStage.Code != "inventory_empty" || schedule.due.IsZero() {
		t.Fatalf("completed operation lost its interval: runs %d, due %v, error %v", total, schedule.due, err)
	}
	status, err := restarted.Status("cpa")
	if err != nil || status.LastRun == nil || status.LastRun.OperationID != runs[0].OperationID || !status.NextInspectionAt.Equal(schedule.due) {
		t.Fatal("recent index failure hid an authoritative closure", status, err)
	}
}

func TestScheduledIntervalSurvivesConcurrentTicksAndRestart(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := setup(t)
				p, err := x.svc.policy(target)
				if err != nil {
					t.Fatal(err)
				}
				p.Enabled, p.CleanupEnabled = false, true
				p.IntervalMinutes, p.ConfigRevision = 1, x.c.Revision
				p, err = x.svc.Save(t.Context(), target, p)
				if err != nil {
					t.Fatal(err)
				}
				other := func() *Service {
					s, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { s.Close(t.Context()) })
					return s
				}
				peer := other()
				started, release := make(chan struct{}), make(chan struct{})
				x.f.started, x.f.release = started, release
				done := make(chan struct{})
				go func() {
					defer close(done)
					x.svc.runScheduled(t.Context(), target, &targetSchedule{})
				}()
				<-started
				active, err := peer.Status(target)
				if err != nil || !active.Running || active.ActiveInspection == nil || active.ActiveInspection.CleanupStage.Code != "started" || !active.NextInspectionAt.IsZero() {
					t.Fatal("second process did not see the active cleanup stage", active, err)
				}
				for range 3 {
					time.Sleep(30 * time.Second)
					x.svc.runScheduled(t.Context(), target, &targetSchedule{})
					peer.runScheduled(t.Context(), target, &targetSchedule{})
				}
				if _, err := peer.Act(t.Context(), target, "execute", newID(), p.Revision, x.c.Revision); !errors.Is(err, ErrBusy) {
					t.Fatal("overlapping manual execution acquired the target", err)
				}
				close(release)
				<-done
				runs, total, err := peer.Runs(target, "", 1, 10)
				if err != nil || total != 1 || runs[0].FinishedAt.Sub(runs[0].At) != 90*time.Second {
					t.Fatal("lost the single long-running cycle", total, err)
				}
				first := runs[0]
				due := first.FinishedAt.Add(time.Minute)
				status, err := peer.Status(target)
				if err != nil || status.ActiveInspection != nil || !status.NextInspectionAt.Equal(due) || !first.NextInspectionAt.Equal(due) {
					t.Fatal("countdown does not match the closed journal", first, status, err)
				}
				for _, action := range []string{"observe", "preview", "cleanup", "execute"} {
					manual, err := peer.Act(t.Context(), target, action, newID(), p.Revision, x.c.Revision)
					if err != nil || !manual.NextInspectionAt.IsZero() {
						t.Fatal("manual operation changed the automatic countdown", action, manual, err)
					}
				}
				if _, _, err := peer.Runs(target, first.OperationID, 1, 1); err != nil {
					t.Fatal(err)
				}
				peer.runScheduled(t.Context(), target, &targetSchedule{})
				restarted := other()
				time.Sleep(time.Minute - time.Nanosecond)
				restarted.runScheduled(t.Context(), target, &targetSchedule{})
				runs, total, err = restarted.Runs(target, "", 1, 10)
				if err != nil || total != 5 {
					t.Fatalf("another scheduler opened a second cycle before closure plus one minute: runs=%d err=%v", total, err)
				}
				status, err = restarted.Status(target)
				if err != nil || !status.NextInspectionAt.Equal(due) {
					t.Fatal("manual actions moved the durable inspection clock", status, err)
				}
				time.Sleep(time.Nanosecond)
				restarted.runScheduled(t.Context(), target, &targetSchedule{})
				peer.runScheduled(t.Context(), target, &targetSchedule{})
				runs, total, err = restarted.Runs(target, "", 1, 10)
				if err != nil || total != 6 || runs[0].Action != "auto-maintain" || !runs[0].At.Equal(due) || x.f.creates != 0 || x.f.deletes != 0 {
					t.Fatal("due inspection did not run exactly once", total, err)
				}
			})
		})
	}
}

func TestScheduledClockRequiresDurableCompletion(t *testing.T) {
	x := setup(t)
	started, release := make(chan struct{}), make(chan struct{})
	x.f.started, x.f.release = started, release
	var schedule targetSchedule
	done := make(chan struct{})
	go func() {
		defer close(done)
		x.svc.runScheduled(t.Context(), "cpa", &schedule)
	}()
	<-started
	runs, total, err := x.svc.Runs("cpa", "", 1, 1)
	if err != nil || total != 1 {
		t.Fatal(total, err)
	}
	path := x.svc.runPath("cpa", runs[0].OperationID)
	original := filepath.Join(t.TempDir(), "original.json")
	if err := os.Rename(path, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	if !schedule.due.IsZero() {
		t.Fatal("failed authoritative commit started a countdown", schedule.due)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, path); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close(t.Context())
	before, err := restarted.Status("cpa")
	if err != nil || before.Running || before.ActiveInspection != nil || !before.NextInspectionAt.IsZero() || before.ScheduleRecoveryOperationID != runs[0].OperationID {
		t.Fatal("abandoned operation appeared active or complete", before, err)
	}
	restarted.runScheduled(t.Context(), "cpa", &schedule)
	runs, total, err = restarted.Runs("cpa", "", 1, 10)
	if err != nil || total != 1 || runs[0].FinishedAt.IsZero() || runs[0].Code != "interrupted_check_receipts" ||
		schedule.due.IsZero() || x.f.creates != 0 || x.f.deletes != 0 {
		t.Fatal("interrupted journal was not closed locally under its original operation", total, runs, err)
	}
}

func TestSchedulerRechecksDueAfterAcquiringTargetLock(t *testing.T) {
	x := setup(t)
	firstLookup, resume := make(chan struct{}), make(chan struct{})
	deps := x.svc.deps
	var entered atomic.Bool
	deps.Connection = func(target string) Connection {
		if entered.CompareAndSwap(false, true) {
			close(firstLookup)
			<-resume
		}
		return x.svc.deps.Connection(target)
	}
	peer, err := New(x.svc.dataRoot, x.repo, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close(t.Context())
	done := make(chan struct{})
	var delayed targetSchedule
	go func() {
		defer close(done)
		peer.runScheduled(t.Context(), "cpa", &delayed)
	}()
	<-firstLookup
	var onTime targetSchedule
	x.svc.runScheduled(t.Context(), "cpa", &onTime)
	close(resume)
	<-done
	runs, total, err := peer.Runs("cpa", "", 1, 10)
	if err != nil || total != 1 || runs[0].NextInspectionAt.IsZero() || !onTime.due.Equal(delayed.due) || !onTime.due.Equal(runs[0].NextInspectionAt) {
		t.Fatal("a late contender opened a second cycle", total, runs, err)
	}
}

func TestScheduledReceiptPublicationFailureWaitsForLocalRecovery(t *testing.T) {
	for _, outcome := range []string{"saved", "rejected", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			x := setup(t)
			ctx := t.Context()
			stock := x.add(t, 1, true)[0]
			namespace, err := accountlock.DirectoryIdentity(x.svc.dataRoot)
			if err != nil {
				t.Fatal(err)
			}
			held := make(chan func() error, 1)
			var reads, creates, deletes atomic.Int32
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					reads.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": 0, "items": []any{}}})
				case "POST /api/v1/admin/accounts/import/codex-session":
					if creates.Add(1) > 1 {
						t.Error("creation replayed")
						w.WriteHeader(http.StatusConflict)
						return
					}
					item, err := x.repo.Get(ctx, stock.ID)
					if err != nil || item.State != "dispatching" {
						t.Error("missing original local intent", item.State, err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					// Only this operation's receipt publication is unavailable.
					// The run journal and the earlier write intent remain readable.
					key := "/receipt/" + item.ID + "/" + item.OperationID
					if outcome == "unknown" {
						// An unanswered creation has only an intent until the
						// local unknown-outcome transition can be persisted.
						key = "/item/" + item.ID
					}
					release, err := accountlock.Acquire("https://credential-inventory.invalid", namespace+key)
					if err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					held <- release
					if outcome == "rejected" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					if outcome == "unknown" {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"total": 1, "created": 1, "updated": 0, "skipped": 0, "failed": 0, "items": []any{map[string]any{"index": 1, "action": "created", "account_id": 73}}}})
				default:
					if r.Method == http.MethodDelete {
						deletes.Add(1)
					}
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer endpoint.Close()
			x.c.BaseURL = endpoint.URL
			x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: endpoint.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			p := DefaultPolicy()
			p.Enabled, p.TargetCount, p.ConfigRevision = true, 1, x.c.Revision
			if _, err := x.svc.Save(ctx, "sub2api", p); err != nil {
				t.Fatal(err)
			}
			var schedule targetSchedule
			x.svc.runScheduled(ctx, "sub2api", &schedule)
			var release func() error
			select {
			case release = <-held:
			default:
				t.Fatal("target did not receive a creation")
			}
			defer func() {
				if release != nil {
					release()
				}
			}()
			ref, err := x.svc.inspectionReference("sub2api")
			if err != nil || !schedule.due.IsZero() || reads.Load() != 2 || creates.Load() != 1 || deletes.Load() != 0 {
				t.Fatalf("receipt held: reads=%d creates=%d deletes=%d due=%v err=%v", reads.Load(), creates.Load(), deletes.Load(), schedule.due, err)
			}
			if err := x.svc.Close(ctx); err != nil {
				t.Fatal(err)
			}
			peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close(ctx)
			peer.runScheduled(ctx, "sub2api", &schedule)
			pending, err := peer.Status("sub2api")
			if err != nil || pending.ScheduleRecoveryOperationID != ref.OperationID || !pending.NextInspectionAt.IsZero() || !schedule.due.IsZero() {
				t.Fatal("restart closed operation before local repair", pending, err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
			release = nil
			peer.runScheduled(ctx, "sub2api", &schedule)
			r, err := peer.readRun("sub2api", ref.OperationID)
			if err != nil || r.FinishedAt.IsZero() || !schedule.due.Equal(r.FinishedAt.Add(time.Duration(ref.IntervalMinutes)*time.Minute)) ||
				r.Dispatched != 1 || len(r.Results) != 1 || len(r.Claims) != 1 || r.Results[0].Outcome != outcome ||
				r.Results[0].ID != stock.ID || r.Results[0].OperationID != r.Claims[0].OperationID {
				t.Fatal("local recovery lost the original receipt", r, err)
			}
			item, err := x.repo.Get(ctx, stock.ID)
			if err != nil || outcome == "saved" && (r.Accepted != 1 || r.Results[0].RemoteID != "73" || item.State != "accepted" || item.RemoteID != "73" || item.OperationID != r.Claims[0].OperationID) ||
				outcome == "rejected" && (r.Accepted != 0 || r.Results[0].Code != "management_forbidden" || r.Results[0].HTTPStatus != 403 || item.State != "available") ||
				outcome == "unknown" && (r.Accepted != 0 || r.Results[0].HTTPStatus != 502 || item.State != "upload_unknown" || r.UploadReadback == nil || r.UploadReadback.CheckedAt.IsZero() || r.UploadReadback.ClaimRef != r.Claims[0]) {
				t.Fatal("failed to settle the original reply", r.Results[0], item.State, err)
			}
			wantReads := int32(2)
			if outcome == "unknown" {
				wantReads++ // one bounded read after the intent can be recovered
			}
			again, err := peer.Act(ctx, "sub2api", "auto-maintain", r.OperationID, r.PolicyRevision, r.ConfigRevision)
			if err != nil || !again.FinishedAt.Equal(r.FinishedAt) || reads.Load() != wantReads || creates.Load() != 1 || deletes.Load() != 0 {
				t.Fatal("local repair or replay contacted the target", again.Code, reads.Load(), creates.Load(), deletes.Load(), err)
			}
		})
	}
}

func TestSchedulerIgnoresUnmarkedCompletionWithoutRewritingHistory(t *testing.T) {
	x := setup(t)
	now := time.Now().UTC()
	legacy := Run{Schema: 1, OperationID: newID(), Target: "cpa", Action: "auto-maintain", Code: "automatic_complete",
		At: now.Add(-10 * time.Second), FinishedAt: now, PolicyRevision: x.p.Revision, ConfigRevision: x.c.Revision,
		CleanupStage: automaticStage(false), ReplenishStage: &RunStage{Code: "satisfied"}, PolicySnapshot: &RunPolicy{TargetCount: 1}}
	path := x.svc.runPath("cpa", legacy.OperationID)
	if err := commit(t.Context(), path, legacy); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	x.act(t, "preview")
	var schedule targetSchedule
	x.svc.runScheduled(t.Context(), "cpa", &schedule)
	current, err := x.svc.ScheduleState(t.Context(), "cpa")
	if err != nil || !current.IsScheduledMaintenance() || current.OperationID == legacy.OperationID || !current.At.After(now) || current.FinishedAt.IsZero() {
		t.Fatal("adopted an unmarked completion", err)
	}
	due := current.FinishedAt.Add(time.Duration(x.p.IntervalMinutes) * time.Minute)
	if !schedule.due.Equal(due) {
		t.Fatal("current completion did not protect its interval", schedule, due)
	}
	x.act(t, "preview")
	x.p.IntervalMinutes++
	if _, err := x.svc.Save(t.Context(), "cpa", x.p); err != nil {
		t.Fatal(err)
	}
	peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close(t.Context())
	var fresh targetSchedule
	peer.runScheduled(t.Context(), "cpa", &fresh)
	status, err := peer.Status("cpa")
	if err != nil || !fresh.due.Equal(due) || !status.NextInspectionAt.Equal(due) || status.LastRun == nil || status.LastRun.Action != "preview" {
		t.Fatal("restart changed the scheduled due time or the latest manual receipt", status, fresh, err)
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || string(unchanged) != string(original) {
		t.Fatal("scheduling rewrote the historical operation", err)
	}
}

func TestScheduledAdaptersReadAnEmptyTargetOnceAcrossRestart(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			var lists, quotaReads, creates, deletes atomic.Int32
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET /v8/management/credentials":
					lists.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "page_size": 100, "total": 0, "has_more": false, "observed_at": time.Now().UTC(), "files": []any{}})
				case "GET /api/v1/admin/accounts":
					lists.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": 0, "items": []any{}}})
				case "POST /v8/management/requests/api-call":
					quotaReads.Add(1)
					w.WriteHeader(http.StatusBadRequest)
				case "POST /v8/management/credentials", "POST /api/v1/admin/accounts/import/codex-session":
					creates.Add(1)
					w.WriteHeader(http.StatusBadRequest)
				default:
					if r.Method == http.MethodDelete {
						deletes.Add(1)
					}
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer endpoint.Close()
			x := setup(t)
			var err error
			x.c.BaseURL = endpoint.URL
			if target == "cpa" {
				x.c.Adapter, err = remote.NewCPA(cpa.Config{BaseURL: endpoint.URL, APIKey: "fixture-cpa"})
			} else {
				x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: endpoint.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			}
			if err != nil {
				t.Fatal(err)
			}
			p, err := x.svc.policy(target)
			if err != nil {
				t.Fatal(err)
			}
			p.Enabled, p.CleanupEnabled, p.ConfigRevision = false, true, x.c.Revision
			if _, err := x.svc.Save(t.Context(), target, p); err != nil {
				t.Fatal(err)
			}
			x.svc.runScheduled(t.Context(), target, &targetSchedule{})
			peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close(t.Context())
			peer.runScheduled(t.Context(), target, &targetSchedule{})
			runs, total, err := peer.Runs(target, "", 1, 10)
			if err != nil || total != 1 || runs[0].CleanupStage.Code != "cleanup_complete" ||
				lists.Load() != 1 || quotaReads.Load() != 0 || creates.Load() != 0 || deletes.Load() != 0 {
				t.Fatal("unexpected runs or remote requests", runs, lists.Load(), quotaReads.Load(), creates.Load(), deletes.Load(), err)
			}
		})
	}
}

func TestSchedulerClosesInterruptedCreateWithOneReadUnderOriginalOperation(t *testing.T) {
	for _, visible := range []bool{false, true} {
		t.Run(map[bool]string{false: "still unknown", true: "saved"}[visible], func(t *testing.T) {
			x := setup(t)
			x.add(t, 2, true)
			var creates, reads, deletes atomic.Int32
			var intent Run
			var notes string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					reads.Add(1)
					rows := []any{}
					if notes != "" && visible {
						rows = append(rows, map[string]any{"id": 73, "platform": "openai", "type": "oauth", "status": "active", "schedulable": true, "group_ids": []int{}, "notes": notes})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": len(rows), "items": rows}})
				case "POST /api/v1/admin/accounts/import/codex-session":
					creates.Add(1)
					ref, err := x.svc.inspectionReference("sub2api")
					if err != nil {
						t.Error(err)
					}
					if err := read(x.svc.runPath("sub2api", ref.OperationID), &intent); err != nil {
						t.Error(err)
					}
					var body struct{ Notes string }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					notes = body.Notes
					w.WriteHeader(http.StatusBadGateway)
				default:
					if r.Method == http.MethodDelete {
						deletes.Add(1)
					}
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			var err error
			x.c.BaseURL = server.URL
			x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			p := DefaultPolicy()
			p.Enabled, p.TargetCount, p.ConfigRevision = true, 1, x.c.Revision
			p, err = x.svc.Save(t.Context(), "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			x.svc.runScheduled(t.Context(), "sub2api", &targetSchedule{})
			if intent.Code != "started" || len(intent.Claims) != 1 || creates.Load() != 1 {
				t.Fatal("missing original send checkpoint", intent, creates.Load())
			}
			// Restore the process image before the reply. The item intent and
			// outcome remain attached to this operation and material generation.
			if err := commit(t.Context(), x.svc.runPath("sub2api", intent.OperationID), intent); err != nil {
				t.Fatal(err)
			}
			if err := x.svc.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close(t.Context())
			beforeReads := reads.Load()
			var schedule targetSchedule
			peer.runScheduled(t.Context(), "sub2api", &schedule)
			recovered, err := peer.readRun("sub2api", intent.OperationID)
			wantAccepted := 0
			if visible {
				wantAccepted = 1
			}
			if err != nil || recovered.FinishedAt.IsZero() || recovered.Accepted != wantAccepted || recovered.Dispatched != 1 ||
				recovered.UploadReadback == nil || recovered.UploadReadback.ClaimRef != intent.Claims[0] || recovered.UploadReadback.CheckedAt.IsZero() ||
				reads.Load() != beforeReads+1 || creates.Load() != 1 || deletes.Load() != 0 ||
				!schedule.due.Equal(recovered.FinishedAt.Add(time.Duration(p.IntervalMinutes)*time.Minute)) {
				t.Fatalf("interrupted create did not close after one bounded read: run=%+v reads=%d→%d creates=%d deletes=%d err=%v", recovered, beforeReads, reads.Load(), creates.Load(), deletes.Load(), err)
			}
			peer.runScheduled(t.Context(), "sub2api", &targetSchedule{})
			_, err = peer.Act(t.Context(), "sub2api", "auto-maintain", recovered.OperationID, recovered.PolicyRevision, recovered.ConfigRevision)
			if err != nil || reads.Load() != beforeReads+1 || creates.Load() != 1 || deletes.Load() != 0 {
				t.Fatal("completed recovery replayed remote work", err, reads.Load(), creates.Load(), deletes.Load())
			}
		})
	}
}

func TestPolicyExecutePreservesReplyUntilReceiptCanBeSettled(t *testing.T) {
	x := setup(t)
	stock := x.add(t, 1, true)[0]
	namespace, err := accountlock.DirectoryIdentity(x.svc.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	held := make(chan func() error, 1)
	var creates, reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			reads.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": 0, "items": []any{}}})
		case "POST /api/v1/admin/accounts/import/codex-session":
			creates.Add(1)
			item, err := x.repo.Get(t.Context(), stock.ID)
			if err != nil {
				t.Error(err)
			}
			release, err := accountlock.Acquire("https://credential-inventory.invalid", namespace+"/receipt/"+item.ID+"/"+item.OperationID)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			held <- release
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"total": 1, "created": 1, "updated": 0, "skipped": 0, "failed": 0, "items": []any{map[string]any{"index": 1, "action": "created", "account_id": 73}}}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	x.c.BaseURL = server.URL
	x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p := DefaultPolicy()
	p.Enabled, p.TargetCount, p.ConfigRevision = true, 1, x.c.Revision
	p, err = x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	op := newID()
	run, err := x.svc.Act(t.Context(), "sub2api", "execute", op, p.Revision, x.c.Revision)
	var release func() error
	select {
	case release = <-held:
	default:
		t.Fatal("creation did not reach the target", run, err)
	}
	defer func() {
		if release != nil {
			_ = release()
		}
	}()
	if !errors.Is(err, ErrStorage) || !run.FinishedAt.IsZero() || len(run.Results) != 1 ||
		run.Results[0].Outcome != "saved" || run.Results[0].RemoteID != "73" || creates.Load() != 1 || reads.Load() != 2 {
		t.Fatalf("manual policy execution lost its response or closed before local settlement: run=%+v creates=%d reads=%d err=%v", run, creates.Load(), reads.Load(), err)
	}
	if err := x.svc.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close(t.Context())
	if pending, err := peer.Act(t.Context(), "sub2api", "execute", op, p.Revision, x.c.Revision); !errors.Is(err, ErrStorage) || !pending.FinishedAt.IsZero() {
		t.Fatal("replay pretended an unsettled receipt was complete", pending, err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	release = nil
	for range 2 {
		recovered, err := peer.Act(t.Context(), "sub2api", "execute", op, p.Revision, x.c.Revision)
		item, itemErr := x.repo.Get(t.Context(), stock.ID)
		if err != nil || itemErr != nil || recovered.FinishedAt.IsZero() || !recovered.NextInspectionAt.IsZero() ||
			recovered.Accepted != 1 || recovered.Dispatched != 1 || len(recovered.Results) != 1 || recovered.Results[0].RemoteID != "73" ||
			item.State != "accepted" || item.RemoteID != "73" || creates.Load() != 1 || reads.Load() != 2 {
			t.Fatal("local replay lost the reply or repeated remote work", recovered, item, creates.Load(), reads.Load(), err, itemErr)
		}
	}
}

func TestPolicyExecuteRunIndexFailureKeepsAuthoritativeReply(t *testing.T) {
	x := setup(t)
	x.add(t, 1, true)
	x.p.TargetCount, x.p.QuotaEnabled = 1, false
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(x.svc.path("cpa", "last"), 0700); err != nil {
		t.Fatal(err)
	}
	op := newID()
	run, err := x.svc.Act(t.Context(), "cpa", "execute", op, x.p.Revision, x.c.Revision)
	if !errors.Is(err, ErrRunIndex) || run.FinishedAt.IsZero() || run.Accepted != 1 || run.Dispatched != 1 || x.f.creates != 1 {
		t.Fatal("index failure changed the authoritative delivery", run, err)
	}
	peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close(t.Context())
	for range 2 {
		replayed, err := peer.Act(t.Context(), "cpa", "execute", op, x.p.Revision, x.c.Revision)
		if err != nil || replayed.Accepted != 1 || !replayed.FinishedAt.Equal(run.FinishedAt) ||
			len(replayed.Claims) != 1 || replayed.Claims[0] != run.Claims[0] || x.f.creates != 1 || x.f.deletes != 0 {
			t.Fatal("index failure or restart replayed an operation", replayed, err)
		}
	}
	status, err := peer.Status("cpa")
	if err != nil || status.LastRun == nil || status.LastRun.OperationID != op || status.LastRun.Accepted != 1 || x.f.creates != 1 {
		t.Fatal("rebuildable index failure hid the saved policy execution", status, err)
	}
}

func TestStatusRecoversStaleRunIndexWithoutMovingInspectionClock(t *testing.T) {
	x := setup(t)
	x.svc.runScheduled(t.Context(), "cpa", &targetSchedule{})
	before, err := x.svc.Status("cpa")
	if err != nil || before.LastRun == nil || before.NextInspectionAt.IsZero() {
		t.Fatal(before, err)
	}
	index := x.svc.path("cpa", "last")
	older := filepath.Join(t.TempDir(), "previous-index.json")
	if err := os.Rename(index, older); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(index, 0700); err != nil {
		t.Fatal(err)
	}
	x.add(t, 1, true)
	run, err := x.svc.Act(t.Context(), "cpa", "execute", newID(), x.p.Revision, x.c.Revision)
	if !errors.Is(err, ErrRunIndex) || run.Accepted != 1 {
		t.Fatal("expected saved execution with unavailable index", run, err)
	}
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(older, index); err != nil {
		t.Fatal(err)
	}
	peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close(t.Context())
	after, err := peer.Status("cpa")
	if err != nil || after.LastRun == nil || after.LastRun.OperationID != run.OperationID || after.LastRun.Accepted != 1 ||
		!after.NextInspectionAt.Equal(before.NextInspectionAt) || x.f.creates != 1 {
		t.Fatal("stale index hid the saved run or changed the scheduled clock", after, err)
	}
}

func TestStatusRejectsMalformedRunIndexAndReadsOriginalJournal(t *testing.T) {
	for _, damaged := range []string{"empty object", "schema", "target", "operation"} {
		t.Run(damaged, func(t *testing.T) {
			x := setup(t)
			run := x.act(t, "preview")
			bad := run
			switch damaged {
			case "empty object":
				bad = Run{}
			case "schema":
				bad.Schema++
			case "target":
				bad.Target = "sub2api"
			case "operation":
				bad.OperationID = "../invalid"
			}
			if err := commit(t.Context(), x.svc.path("cpa", "last"), bad); err != nil {
				t.Fatal(err)
			}
			status, err := x.svc.Status("cpa")
			if err != nil || status.LastRun == nil || status.LastRun.OperationID != run.OperationID || status.LastRun.Schema != 1 || status.LastRun.Target != "cpa" {
				t.Fatal("parseable damaged index replaced the authoritative run", status, err)
			}
		})
	}
}

func TestActiveStatusDoesNotReadUnrelatedHistoricalJournals(t *testing.T) {
	x := setup(t)
	previous := x.act(t, "preview")
	if err := commit(t.Context(), x.svc.runPath("cpa", newID()), map[string]any{"damaged": true}); err != nil {
		t.Fatal(err)
	}
	x.add(t, 1, true)
	adapter := &blockingScheduledCreate{fixtureRemote: x.f, started: make(chan struct{}), release: make(chan struct{})}
	x.c.Adapter = adapter
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = x.svc.Act(t.Context(), "cpa", "execute", newID(), x.p.Revision, x.c.Revision)
	}()
	<-adapter.started
	status, err := x.svc.Status("cpa")
	close(adapter.release)
	<-done
	if err != nil || !status.Running || status.ActiveInspection == nil || status.LastRun == nil || status.LastRun.OperationID != previous.OperationID {
		t.Fatal("active status scanned unrelated history despite a valid recent index", status, err)
	}
}

func TestRecentRunFallbackDoesNotFinishAnEmptyOrInterruptedHistory(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty", true: "interrupted"}[interrupted], func(t *testing.T) {
			x := setup(t)
			if err := os.MkdirAll(x.svc.runDir("cpa"), 0700); err != nil {
				t.Fatal(err)
			}
			op := newID()
			if interrupted {
				run := Run{Schema: 1, OperationID: op, Target: "cpa", Action: "execute", Code: "started", At: time.Now().UTC()}
				if err := commit(t.Context(), x.svc.runPath("cpa", op), run); err != nil {
					t.Fatal(err)
				}
			}
			status, err := x.svc.Status("cpa")
			if err != nil || status.LastRun != nil || !status.NextInspectionAt.IsZero() {
				t.Fatal("missing recent index invented a completion", status, err)
			}
			if interrupted {
				run, err := x.svc.loadRun("cpa", op)
				if err != nil || run.Code != "started" || !run.FinishedAt.IsZero() {
					t.Fatal("status rewrote the interrupted operation", run, err)
				}
			}
		})
	}
}
