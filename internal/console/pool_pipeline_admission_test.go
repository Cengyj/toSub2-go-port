package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/privatefile"
)

func (f *pipelineFixture) checkSnapshot() poolCheckSnapshot {
	return poolCheckSnapshot{Revision: f.cfg.Revision, Target: f.cfg.Target, ConfigRevision: f.cfg.ConfigRevision,
		RepairOnly: f.cfg.RepairOnly, PipelineRevision: f.p.Status().Revision}
}

func TestPoolPipelinePausedSchedulerDoesNotReopenDrainedMaintenance(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setPaused := func(enabled bool) {
		t.Helper()
		if err := s.maintenance.Change(t.Context(), enabled, s.maintenance.Status().Revision); err != nil {
			t.Fatal(err)
		}
		s.applyMaintenance()
	}
	setPaused(true)
	if !s.maintenanceStatus().Drained {
		t.Fatal("idle fixture did not drain")
	}
	p := s.poolPipeline
	previous := p.deps.Configuration
	reads := 0
	p.deps.Configuration = func(ctx context.Context) (poolPipelineConfiguration, error) {
		reads++
		if s.maintenance.Status().Enabled {
			t.Error("paused scheduler sampled configuration while drained")
		}
		return previous(ctx)
	}
	if err := p.Tick(t.Context()); err != nil || reads != 0 || !s.maintenanceStatus().Drained {
		t.Fatal("scheduled work reopened a drained backup", reads, err)
	}
	setPaused(false)
	if err := p.Tick(t.Context()); err != nil || reads != 1 {
		t.Fatal("scheduler did not resume after maintenance", reads, err)
	}
}

func TestPoolPipelineCheckAdmissionIsBoundToObservedPolicy(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"replaced", "conflict"}, {"new-connection", "conflict"}, {"another-owner", "busy"}, {"maintenance", "busy"}, {"waiting-child", "busy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newPoolV3LegacyFixture(t, 2, "inventory", "cpa").server
			view := applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
			f := newPipelineFixture(t, true)
			f.cfg.Revision = view.Revision
			f.cfg.ConfigRevision = view.InventoryPolicies["cpa"].ConfigRevision
			p := s.poolPipeline
			p.deps = f.p.deps
			// Keep the actual HTTP handler and leader. Inject the state
			// observed after the initial HTTP-level revision check.
			switch tc.name {
			case "replaced":
				f.cfg.Revision++
				f.cfg.Target = "sub2api"
			case "new-connection":
				f.cfg.ConfigRevision = "new-connection"
			case "another-owner":
				unlock, err := p.leader()
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
			case "maintenance":
				owner := maintenance.New(p.dataRoot)
				defer owner.Close()
				if err := owner.Change(t.Context(), true, owner.Status().Revision); err != nil {
					t.Fatal(err)
				}
			case "waiting-child":
				original := f.p
				f.p = p
				if err := p.Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
				f.p = original
			}
			calls, order := f.manuals.Load(), len(f.order)
			p.deps.Guard = func(context.Context, poolPipelineConfiguration) (func(), error) {
				return nil, errors.New("unexpected guard admission")
			}
			w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", map[string]any{
				"revision": view.Revision, "target": "cpa", "configRevision": view.InventoryPolicies["cpa"].ConfigRevision, "pipelineRevision": 0,
			}, s.token)
			var got struct {
				Outcome, Code string
				Pipeline      poolPipelineStatus
			}
			if json.Unmarshal(w.Body.Bytes(), &got) != nil || w.Code != http.StatusConflict || got.Code != tc.code || got.Outcome != "failed" {
				t.Fatalf("wanted conflict before admission (%s), HTTP %d outcome=%q code=%q", tc.code, w.Code, got.Outcome, got.Code)
			}
			if !got.Pipeline.Available || f.manuals.Load() != calls || len(f.order) != order {
				t.Fatal("a refused check affected another operation or the journal status")
			}
		})
	}
}

func TestPoolPipelineUncertainPolicyCanBeRepairedAfterTick(t *testing.T) {
	s := newPoolV3LegacyFixture(t, 2, "inventory", "cpa").server
	s.poolMonitorWrite = func(ctx context.Context, path string, data []byte) error {
		if err := privatefile.Write(ctx, path, data); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "cpa", false), s.token)
	if w.Code != http.StatusServiceUnavailable || !s.poolMonitorUncertain {
		t.Fatal("expected a visible but unconfirmed policy")
	}
	if err := s.poolPipeline.Tick(t.Context()); err == nil {
		t.Fatal("uncertain policy admitted work")
	}
	state := s.publicPoolMonitorState()
	st := state["pipeline"].(poolPipelineStatus)
	if !st.Available || st.SaveBlocked || st.NeedsReview || state["uncertain"] != true {
		t.Fatal("policy uncertainty falsely invalidated the idle journal", st)
	}
	s.poolMonitorWrite = nil
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
	if s.poolMonitorUncertain {
		t.Fatal("explicit repair stayed paused")
	}
	path := filepath.Join(s.poolPipeline.root, "state.json")
	if err := privatefile.Write(t.Context(), path, []byte("null")); err != nil {
		t.Fatal(err)
	}
	if err := s.poolPipeline.Tick(t.Context()); err == nil || !s.poolPipeline.Status().SaveBlocked || s.poolPipeline.Status().Available {
		t.Fatal("damaged journal failed open")
	}
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "cpa", false), s.token)
	if w.Code == http.StatusOK {
		t.Fatal("damaged journal allowed a policy save")
	}
}

func TestPoolPipelineScheduleBelongsToSelectedTarget(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.cfg.AutoReloginEnabled = false
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	last := f.p.Status()
	f.cfg.Revision++
	f.cfg.Target = "sub2api"
	f.legacy = poolPipelineMaintenance{OperationID: "previous-inspection", Found: true, Settled: true, NextAt: f.clock.Add(2 * time.Hour)}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	st := f.p.Status()
	if st.Target != "sub2api" || !st.NextInspectionAt.Equal(f.legacy.NextAt) || st.CycleID != "" || !st.FinishedAt.IsZero() {
		t.Fatal("unrelated completion replaced the selected target schedule", st)
	}
	f.cfg.Revision++
	f.cfg.Target = "cpa"
	f.legacy = poolPipelineMaintenance{}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st = f.p.Status(); st.CycleID != last.CycleID || !st.NextInspectionAt.Equal(last.NextInspectionAt) {
		t.Fatal("browsing displaced the original completion")
	}
}

func TestPoolPipelineChildRetriesOnlyTemporaryPolicyContention(t *testing.T) {
	s := newPoolV3LegacyFixture(t, 2, "inventory", "cpa").server
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
	cfg, err := s.pipelineConfiguration(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ref := jobs.AutomationRef{CycleID: "original-cycle", ChildID: "original-child", Target: cfg.Target, Purpose: jobs.AutomaticPurposeRepair401, PolicyRevision: cfg.Revision, ConfigRevision: cfg.ConfigRevision}
	release, err := accountlock.Acquire("https://pool-monitor-interlock.invalid", s.poolPipeline.identity)
	if err != nil {
		t.Fatal(err)
	}
	end, err := s.guardPoolPipelineChild(t.Context(), ref)
	_ = release()
	if end != nil || !errors.Is(err, jobs.ErrAutomaticAdmissionBusy) {
		t.Fatal("temporary conflict permanently rejected a queued worker", err)
	}
	if end, err = s.guardPoolPipelineChild(t.Context(), ref); end != nil || !errors.Is(err, jobs.ErrAutomaticChildChanged) || errors.Is(err, jobs.ErrAutomaticAdmissionBusy) {
		t.Fatal("missing parent was allowed or retried indefinitely", err)
	}
}

func TestPoolPipelineManualCheckHasNoUnrelatedContinuation(t *testing.T) {
	s := newPoolV3LegacyFixture(t, 2, "inventory", "cpa").server
	view := applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
	f := newPipelineFixture(t, false)
	f.cfg.Revision = view.Revision
	f.cfg.ConfigRevision = view.InventoryPolicies["cpa"].ConfigRevision
	f.cfg.AutoReloginEnabled = false
	s.poolPipeline.deps = f.p.deps
	s.poolPipeline.now = f.p.now
	original := f.p
	f.p = s.poolPipeline
	defer func() { f.p = original }()
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", map[string]any{
		"revision": view.Revision, "target": "cpa", "configRevision": view.InventoryPolicies["cpa"].ConfigRevision, "pipelineRevision": 0,
	}, s.token)
	if w.Code != http.StatusOK || f.manuals.Load() != 0 || len(f.order) != 1 || f.order[0] != "maintain" {
		t.Fatal("explicit check advanced unrelated waits or did not inspect", w.Code, f.manuals.Load(), f.order)
	}
	if err := s.poolPipeline.Tick(t.Context()); err != nil || f.manuals.Load() != 1 || len(f.order) != 1 {
		t.Fatal("timer failed to continue accepted work independently", err)
	}
	if _, err := os.Stat(filepath.Join(f.p.root, "state.json")); err != nil {
		t.Fatal(err)
	}
}

func TestPoolPipelineRecoveryBlocksNewWorkUntilRechecked(t *testing.T) {
	for _, step := range []string{"timer-contention", "check-contention", "check-without-contention"} {
		t.Run(step, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			ctx, p := t.Context(), f.p
			// A user check deliberately does not own unrelated manual waits.
			// It cannot clear a failed recovery by skipping it, either.
			calls := 0
			p.deps.ContinuePendingManual = func(context.Context) error {
				calls++
				if calls == 1 || step == "check-without-contention" {
					return errors.New("unavailable recovery receipt")
				}
				return nil
			}
			if err := p.Tick(ctx); !errors.Is(err, errPoolRecovery) || !errors.Is(p.SaveBarrier(ctx), errPoolPipelineBusy) {
				t.Fatal("missing initial recovery veto", err)
			}
			guard := p.deps.Guard
			if step != "check-without-contention" {
				p.deps.Guard = func(context.Context, poolPipelineConfiguration) (func(), error) { return nil, accountlock.ErrBusy }
			}
			var err error
			if step == "timer-contention" {
				err = p.Tick(ctx)
			} else {
				err = p.CheckNow(ctx, f.checkSnapshot())
			}
			if !errors.Is(err, errPoolPipelineBusy) || len(f.order) != 0 || f.writes.Load() != 0 || step != "timer-contention" && calls != 1 {
				t.Fatal("unconfirmed work admitted a new cycle or an unrelated manual continuation", calls, err)
			}
			if st := p.Status(); !st.SaveBlocked || st.Reason != "recovery_unconfirmed" || !errors.Is(p.SaveBarrier(ctx), errPoolPipelineBusy) {
				t.Fatal("an incomplete scheduler pass cleared the recovery barrier", st.Reason)
			}
			p.deps.Guard = guard
			p.deps.ContinuePendingManual = func(context.Context) error { return nil }
			f.legacy = poolPipelineMaintenance{Found: true, Settled: true, NextAt: f.clock.Add(time.Hour)}
			if err := p.Tick(ctx); err != nil || p.SaveBarrier(ctx) != nil || p.Status().SaveBlocked || len(f.order) != 0 {
				t.Fatal("verified idle recovery retained the veto", err)
			}
		})
	}
}

func TestPoolPipelineDistinguishesServiceFaultsFromParentCorruption(t *testing.T) {
	failure := errors.New("synthetic service failure")
	for _, source := range []string{"legacy", "pending-manual", "schedule", "live-parent"} {
		t.Run(source, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			wantReason := "recovery_unconfirmed"
			if source == "live-parent" {
				f.p.deps.DispatchRepair = func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
					return jobs.AutomaticChildState{}, failure
				}
				if err := f.p.Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			switch source {
			case "legacy":
				f.cfg.Version = 2
				f.p.deps.LegacyTick = func(context.Context) error { return failure }
				wantReason = "legacy_check_failed"
			case "schedule":
				f.p.deps.Schedule = func(context.Context, string) (poolPipelineMaintenance, error) {
					return poolPipelineMaintenance{}, failure
				}
			default:
				f.p.deps.ContinuePendingManual = func(context.Context) error { return failure }
			}
			before, writes, calls := f.p.Status(), f.writes.Load(), len(f.order)
			if err := f.p.Tick(t.Context()); !errors.Is(err, failure) {
				t.Fatal("original fault was discarded", err)
			}
			got := f.p.Status()
			if !got.Available || got.Reason != wantReason || got.CycleID != before.CycleID || got.Revision != before.Revision ||
				(got.SaveBlocked != (source != "legacy")) || f.writes.Load() != writes || len(f.order) != calls {
				t.Fatal("independent failure erased or modified confirmed parent", got.Available, got.SaveBlocked, got.Reason)
			}
			if source == "live-parent" {
				if !got.NeedsReview || len(got.Children) != 1 || got.Children[0] != before.Children[0] {
					t.Fatal("independent recovery failure masked the original child")
				}
				if err := f.p.Resolve(t.Context(), got.CycleID, got.Revision); err != nil {
					t.Fatal("verified parent could no longer be explicitly resolved", err)
				}
				if st := f.p.Status(); !st.SaveBlocked || st.Reason != "recovery_unconfirmed" ||
					!errors.Is(f.p.CheckNow(t.Context(), f.checkSnapshot()), errPoolPipelineBusy) {
					t.Fatal("ending a parent cleared unrelated recovery", st.Reason)
				}
			}
		})
	}
}

func TestPoolPipelineRecoverySurvivesUnrelatedConfigurationFailure(t *testing.T) {
	for _, step := range []struct {
		name  string
		cause error
		check bool
	}{
		{"timer", errMonitorInterlock, false},
		{"check", errMonitorInterlock, true},
		{"offline-check", errPoolMonitorInactive, true},
	} {
		t.Run(step.name, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			ctx, p := t.Context(), f.p
			calls := 0
			p.deps.ContinuePendingManual = func(context.Context) error {
				calls++
				return errors.New("unavailable recovery receipt")
			}
			if err := p.Tick(ctx); !errors.Is(err, errPoolRecovery) {
				t.Fatal(err)
			}
			config := p.deps.Configuration
			p.deps.Configuration = func(context.Context) (poolPipelineConfiguration, error) { return f.cfg, step.cause }
			var err error
			if step.check {
				err = p.CheckNow(ctx, f.checkSnapshot())
			} else {
				err = p.Tick(ctx)
			}
			if !errors.Is(err, step.cause) || calls != 1 {
				t.Fatal("unexpected configuration recovery", err, calls)
			}
			p.deps.Configuration = config
			st := p.Status()
			save, resolve := p.SaveBarrier(ctx), p.checkIdle(ctx, false)
			check := p.CheckNow(ctx, f.checkSnapshot())
			if !st.SaveBlocked || st.Reason != "recovery_unconfirmed" || !errors.Is(save, errPoolPipelineBusy) ||
				resolve != nil || !errors.Is(check, errPoolPipelineBusy) || calls != 1 || f.writes.Load() != 0 || len(f.order) != 0 {
				t.Fatal("configuration failure cleared recovery", st.Reason, save, resolve, check, calls, f.writes.Load(), len(f.order))
			}
			p.deps.ContinuePendingManual = func(context.Context) error { return nil }
			f.legacy = poolPipelineMaintenance{Found: true, Settled: true, NextAt: f.clock.Add(time.Hour)}
			if err := p.Tick(ctx); err != nil || p.SaveBarrier(ctx) != nil || p.Status().SaveBlocked || len(f.order) != 0 {
				t.Fatal("recovery veto survived confirmation", err)
			}
		})
	}
}

func TestPoolPipelineRecoveryRequiresItsOwnEvidence(t *testing.T) {
	t.Run("offline-after-schedule-failure", func(t *testing.T) {
		f := newPipelineFixture(t, true)
		ctx, p := t.Context(), f.p
		config, schedule := p.deps.Configuration, p.deps.Schedule
		p.deps.Schedule = func(context.Context, string) (poolPipelineMaintenance, error) {
			return poolPipelineMaintenance{}, errors.New("unavailable schedule")
		}
		if err := p.Tick(ctx); !errors.Is(err, errPoolRecovery) {
			t.Fatal(err)
		}
		// A later failure of the manual pass cannot replace the original
		// schedule veto. An offline pass only rechecks manual operations.
		manual := p.deps.ContinuePendingManual
		p.deps.ContinuePendingManual = func(context.Context) error { return errors.New("unavailable manual receipt") }
		if err := p.Tick(ctx); !errors.Is(err, errPoolRecovery) {
			t.Fatal(err)
		}
		p.deps.ContinuePendingManual = manual
		p.deps.Configuration = func(context.Context) (poolPipelineConfiguration, error) { return f.cfg, errPoolMonitorInactive }
		if err := p.Tick(ctx); !errors.Is(err, errPoolMonitorInactive) || !p.Status().SaveBlocked || !errors.Is(p.SaveBarrier(ctx), errPoolPipelineBusy) {
			t.Fatal("offline target cleared unverified schedule", err, p.Status().Reason)
		}
		p.deps.Configuration, p.deps.Schedule = config, schedule
		f.legacy = poolPipelineMaintenance{Found: true, Settled: true, NextAt: f.clock.Add(time.Hour)}
		if err := p.Tick(ctx); err != nil || p.SaveBarrier(ctx) != nil || p.Status().SaveBlocked || len(f.order) != 0 {
			t.Fatal("confirmed schedule retained a veto", err)
		}
	})
	for _, step := range []string{"offline", "legacy"} {
		t.Run(step+"-after-manual-recovery", func(t *testing.T) {
			f := newPipelineFixture(t, true)
			ctx, p := t.Context(), f.p
			if step == "legacy" {
				f.cfg.Version = 2
				p.deps.LegacyTick = func(context.Context) error { return errors.New("legacy unavailable") }
			}
			manual := p.deps.ContinuePendingManual
			p.deps.ContinuePendingManual = func(context.Context) error { return errors.New("unavailable manual receipt") }
			if err := p.Tick(ctx); !errors.Is(err, errPoolRecovery) {
				t.Fatal(err)
			}
			p.deps.ContinuePendingManual = manual
			want := "legacy_check_failed"
			if step == "offline" {
				p.deps.Configuration = func(context.Context) (poolPipelineConfiguration, error) { return f.cfg, errPoolMonitorInactive }
				want = "configuration_unconfirmed"
			}
			if err := p.Tick(ctx); err == nil || p.Status().SaveBlocked || p.Status().Reason != want || p.SaveBarrier(ctx) != nil || f.manuals.Load() != 1 {
				t.Fatal("manual recovery blocked independent repair", err, p.Status().Reason)
			}
		})
	}
}

func TestPoolPipelineCanceledRecoveryMatchesBarrier(t *testing.T) {
	for _, step := range []string{"manual", "schedule"} {
		t.Run(step, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if step == "manual" {
				f.p.deps.ContinuePendingManual = func(ctx context.Context) error {
					cancel()
					return ctx.Err()
				}
			} else {
				f.p.deps.Schedule = func(ctx context.Context, _ string) (poolPipelineMaintenance, error) {
					cancel()
					return poolPipelineMaintenance{}, ctx.Err()
				}
			}
			err := f.p.Tick(ctx)
			st := f.p.Status()
			barrier := f.p.SaveBarrier(t.Context())
			if !errors.Is(err, errPoolRecovery) || !errors.Is(err, context.Canceled) || !errors.Is(barrier, errPoolPipelineBusy) ||
				!st.Available || !st.SaveBlocked || st.Reason != "recovery_unconfirmed" || f.writes.Load() != 0 {
				t.Fatal("canceled recovery disagrees with the gate", st.Reason, st.SaveBlocked, barrier)
			}
		})
	}
}

func TestPoolPipelineLegacyCancellationAfterManualConfirmation(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.cfg.Version = 2
	p := f.p
	manual := p.deps.ContinuePendingManual
	p.deps.ContinuePendingManual = func(context.Context) error { return errors.New("unavailable manual receipt") }
	if err := p.Tick(t.Context()); !errors.Is(err, errPoolRecovery) || !p.Status().SaveBlocked {
		t.Fatal(err)
	}
	p.deps.ContinuePendingManual = manual
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p.deps.LegacyTick = func(ctx context.Context) error { cancel(); return ctx.Err() }
	err := p.Tick(ctx)
	st := p.Status()
	if !errors.Is(err, context.Canceled) || st.SaveBlocked || st.Reason == "recovery_unconfirmed" || p.SaveBarrier(t.Context()) != nil {
		t.Fatal("canceled legacy inspection masked confirmed manual recovery", err, st.Reason)
	}
}

func TestPoolPipelineOfflineCanConfirmRepairedLocalSchedule(t *testing.T) {
	for _, step := range []string{"absent", "settled", "unfinished"} {
		t.Run(step, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			ctx, p := t.Context(), f.p
			calls := 0
			p.deps.Schedule = func(context.Context, string) (poolPipelineMaintenance, error) {
				calls++
				if calls == 1 {
					return poolPipelineMaintenance{}, errors.New("schedule read failed")
				}
				return poolPipelineMaintenance{Found: step != "absent", OperationID: "original-schedule", Settled: step == "settled"}, nil
			}
			if err := p.Tick(ctx); !errors.Is(err, errPoolRecovery) || !errors.Is(p.SaveBarrier(ctx), errPoolPipelineBusy) {
				t.Fatal("expected an unreadable schedule", err)
			}
			p.deps.Configuration = func(context.Context) (poolPipelineConfiguration, error) { return f.cfg, errPoolMonitorInactive }
			if err := p.Tick(ctx); !errors.Is(err, errPoolMonitorInactive) || calls != 2 || f.writes.Load() != 0 || len(f.order) != 0 {
				t.Fatal("offline recovery did not limit itself to a local recheck", err, calls, f.writes.Load(), f.order)
			}
			blocked := step == "unfinished"
			if st := p.Status(); st.SaveBlocked != blocked || (st.Reason == "recovery_unconfirmed") != blocked ||
				errors.Is(p.SaveBarrier(ctx), errPoolPipelineBusy) != blocked {
				t.Fatal("offline repair gate disagreed with the local schedule", st.Reason, st.SaveBlocked)
			}
			if !blocked {
				if err := p.Tick(ctx); !errors.Is(err, errPoolMonitorInactive) || calls != 2 {
					t.Fatal("offline polling reread a confirmed schedule", err, calls)
				}
			}
		})
	}
}

func TestPoolPipelineOfflineTargetDoesNotOwnIndependentManualWork(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cause     error
		requested bool
		want      int32
	}{
		{"offline-target", errPoolMonitorInactive, false, 1},
		{"explicit-check", errPoolMonitorInactive, true, 0},
		{"unknown-policy", errMonitorInterlock, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			f.p.deps.Configuration = func(context.Context) (poolPipelineConfiguration, error) { return f.cfg, tc.cause }
			var err error
			if tc.requested {
				err = f.p.CheckNow(t.Context(), f.checkSnapshot())
			} else {
				err = f.p.Tick(t.Context())
			}
			got := f.p.Status()
			if !errors.Is(err, tc.cause) || f.manuals.Load() != tc.want || len(f.order) != 0 || f.writes.Load() != 0 ||
				got.Reason != "configuration_unconfirmed" || !got.Available || got.SaveBlocked {
				t.Fatal("offline target authorized automatic work, suppressed independent recovery or blocked repair", err, f.manuals.Load(), got.Reason)
			}
		})
	}
}

func TestPoolPipelineRecoveryChecksOriginalSchedule(t *testing.T) {
	for _, step := range []string{"offline", "other-target", "repair-only", "repair-after-partial-read"} {
		t.Run(step, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			ctx, p := t.Context(), f.p
			calls := 0
			observer := step == "repair-only" || step == "repair-after-partial-read"
			if observer {
				f.cfg.RepairOnly, f.cfg.AutoReloginEnabled = true, false
				f.cfg.Policy.Enabled, f.cfg.Policy.CleanupEnabled = false, false
				p.deps.ObserveRepairOnly = func(context.Context, poolPipelineConfiguration) (cpaMonitorSummary, error) {
					f.order = append(f.order, "observe-only")
					return cpaMonitorSummary{Checked: 1}, nil
				}
			}
			p.deps.Schedule = func(_ context.Context, target string) (poolPipelineMaintenance, error) {
				calls++
				if target != "cpa" {
					t.Fatal("looked up a different target instead of the original schedule")
				}
				previous := poolPipelineMaintenance{Found: true, NeedsReview: true, OperationID: "previous-wait"}
				if calls == 1 && step == "repair-after-partial-read" {
					// Cancellation during the last local proof can return the
					// journal and an error. It establishes no handoff.
					return previous, context.Canceled
				}
				if calls == 1 {
					return poolPipelineMaintenance{}, errors.New("schedule read failed")
				}
				return previous, nil
			}
			if err := p.Tick(ctx); !errors.Is(err, errPoolRecovery) {
				t.Fatal(err)
			}
			if observer {
				if err := p.Tick(ctx); err != nil || calls != 2 || len(f.order) != 1 || f.order[0] != "observe-only" || p.SaveBarrier(ctx) != nil {
					t.Fatal("local recheck prevented independent observation or reclaimed an unrelated wait", err, calls, f.order)
				}
				return
			}
			f.cfg.Target = "sub2api"
			if step == "offline" {
				p.deps.Configuration = func(context.Context) (poolPipelineConfiguration, error) { return f.cfg, errPoolMonitorInactive }
			}
			if err := p.Tick(ctx); !errors.Is(err, errPoolRecovery) || calls != 2 || len(f.order) != 0 ||
				f.writes.Load() != 0 || !p.Status().SaveBlocked || !errors.Is(p.SaveBarrier(ctx), errPoolPipelineBusy) {
				t.Fatal("new target bypassed an unresolved schedule", err, calls, f.order)
			}
		})
	}
}
