package replenish

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"testing"
	"time"
)

func TestUnifiedControlUpdateHoldsBothTargetLeasesAndReleasesOnFailure(t *testing.T) {
	x := setup(t)
	peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close(t.Context())
	assertAvailable := func() {
		t.Helper()
		for _, target := range historyTargets {
			release, err := peer.lock(target, "run")
			if err != nil {
				t.Fatal("control update leaked a target lease", target, err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
		}
	}
	release, err := x.svc.TryHoldControlUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range historyTargets {
		if unexpected, err := peer.lock(target, "run"); !errors.Is(err, ErrBusy) {
			if unexpected != nil {
				_ = unexpected()
			}
			t.Fatal("a peer entered while the unified configuration was being published", target, err)
		}
	}
	release()
	release() // A deferred and explicit completion may safely share one release.
	assertAvailable()
	second, err := peer.lock("sub2api", "run")
	if err != nil {
		t.Fatal(err)
	}
	if release, err := x.svc.TryHoldControlUpdate(t.Context()); !errors.Is(err, ErrBusy) || release != nil {
		t.Fatal("busy second target accepted a partial control lease", err)
	}
	first, err := peer.lock("cpa", "run")
	if err != nil {
		t.Fatal("busy second target leaked the first lease", err)
	}
	_ = first()
	_ = second()
	assertAvailable()
	for _, at := range []int{1, 2, 3} {
		ctx, cancel := context.WithCancel(t.Context())
		controlled := &controlUpdateCancelContext{Context: ctx, cancel: cancel, at: at}
		if release, err := x.svc.TryHoldControlUpdate(controlled); !errors.Is(err, context.Canceled) || release != nil {
			t.Fatal("canceled update retained an acquired lease", at, err)
		}
		cancel()
		assertAvailable()
	}
}

type controlUpdateCancelContext struct {
	context.Context
	cancel    context.CancelFunc
	calls, at int
}

func (c *controlUpdateCancelContext) Err() error {
	c.calls++
	if c.calls == c.at {
		c.cancel()
	}
	return c.Context.Err()
}

func TestPrepareUnifiedPolicyPreservesLegacyFieldsWithoutPublication(t *testing.T) {
	for _, target := range historyTargets {
		t.Run(target, func(t *testing.T) {
			x := setup(t)
			p, err := x.svc.ExportPolicy(target)
			if err != nil {
				t.Fatal(err)
			}
			p.ConfigRevision = x.c.Revision
			p.SourceScope = SourceProject
			p.AdvanceEnabled, p.LifetimeMinutes, p.LeadMinutes = true, 120, 10
			p.PreUploadReview.Enabled = true
			p.Enabled, p.CleanupEnabled, p.RefreshEnabled = false, true, false
			p, err = x.svc.Save(t.Context(), target, p)
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(x.svc.path(target, "policy"))
			if err != nil {
				t.Fatal(err)
			}
			request := p
			request.TargetCount = 23
			request.SourceScope, request.CPACleanupMode = "", ""
			request.AdvanceVersion, request.AdvanceEnabled = 0, false
			request.LifetimeMinutes, request.LeadMinutes, request.AdvancePercent = 0, 0, 0
			request.PreUploadReview = PreUploadReview{}
			prepared, err := x.svc.PreparePolicy(t.Context(), target, request)
			if err != nil || prepared.Revision != p.Revision+1 || prepared.TargetCount != 23 ||
				prepared.SourceScope != p.SourceScope || prepared.CPACleanupMode != p.CPACleanupMode ||
				prepared.AdvanceVersion != p.AdvanceVersion || prepared.AdvanceEnabled != p.AdvanceEnabled ||
				prepared.LifetimeMinutes != p.LifetimeMinutes || prepared.LeadMinutes != p.LeadMinutes ||
				prepared.AdvancePercent != p.AdvancePercent || prepared.PreUploadReview != p.PreUploadReview ||
				prepared.Enabled != p.Enabled || prepared.CleanupEnabled != p.CleanupEnabled || prepared.RefreshEnabled != p.RefreshEnabled {
				t.Fatalf("prepared policy lost a saved setting: %+v, %v", prepared, err)
			}
			after, err := os.ReadFile(x.svc.path(target, "policy"))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("preparation published a legacy policy", err)
			}
			stillSaved, err := x.svc.ExportPolicy(target)
			if err != nil || stillSaved != p {
				t.Fatal("preparation changed the effective policy", err)
			}
			saved, err := x.svc.Save(t.Context(), target, request)
			if err != nil || saved != prepared {
				t.Fatal("standalone save diverged from unified preparation", err)
			}
			if _, err := x.svc.PreparePolicy(t.Context(), target, request); !errors.Is(err, ErrRevision) {
				t.Fatal("stale edit passed preparation", err)
			}
		})
	}
}

func TestUnifiedPolicyProviderIsAuthoritativeAndFailsClosed(t *testing.T) {
	x := setup(t)
	p := x.p
	p.Revision, p.TargetCount, p.Enabled, p.CleanupEnabled = 8, 41, false, true
	x.svc.deps.UnifiedPolicy = func(target string) (Policy, bool, error) {
		if target != "cpa" {
			return Policy{}, false, nil
		}
		return p, true, nil
	}
	if got, err := x.svc.ExportPolicy("cpa"); err != nil || got != p {
		t.Fatal("unified policy did not replace the legacy policy", got, err)
	}
	if got, err := x.svc.ExportPolicy("sub2api"); err != nil || got != DefaultPolicy() {
		t.Fatal("unhandled policy did not retain legacy defaults", got, err)
	}
	edit := p
	edit.ConfigRevision = x.c.Revision
	edit.CleanupEnabled = false
	prepared, err := x.svc.PreparePolicy(t.Context(), "cpa", edit)
	if err != nil || prepared.Revision != 9 || prepared.Enabled || prepared.CleanupEnabled {
		t.Fatal("unified preparation did not preserve independent disabled switches", prepared, err)
	}
	providerErr := errors.New("synthetic unified file mismatch")
	for _, handled := range []bool{false, true} {
		x.svc.deps.UnifiedPolicy = func(string) (Policy, bool, error) { return Policy{}, handled, providerErr }
		if _, err := x.svc.ExportPolicy("cpa"); !errors.Is(err, ErrPolicyUnreadable) || !errors.Is(err, providerErr) {
			t.Fatal("provider failure fell back to an enabled legacy policy", err)
		}
	}
	for _, mutate := range []func(*Policy){
		func(p *Policy) { p.SourceScope = "" },
		func(p *Policy) { p.QuotaBasis = "" },
		func(p *Policy) { p.CPACleanupMode = "" },
		func(p *Policy) { p.PreUploadReview = PreUploadReview{} },
		func(p *Policy) { p.AdvanceVersion = 0 },
		func(p *Policy) { p.Revision = -1 },
	} {
		invalid := p
		mutate(&invalid)
		x.svc.deps.UnifiedPolicy = func(string) (Policy, bool, error) { return invalid, true, nil }
		if _, err := x.svc.ExportPolicy("cpa"); !errors.Is(err, ErrPolicyUnreadable) {
			t.Fatal("invalid unified snapshot was accepted", err)
		}
	}
	p.Revision = math.MaxInt64
	x.svc.deps.UnifiedPolicy = func(string) (Policy, bool, error) { return p, true, nil }
	if _, err := x.svc.PreparePolicy(t.Context(), "cpa", p); !errors.Is(err, ErrRevision) {
		t.Fatal("policy revision overflow was accepted", err)
	}
}

func TestUnifiedAutomaticTargetPreservesFallbackAndRejectsUnreadableState(t *testing.T) {
	x := setup(t)
	legacy, err := x.svc.SelectAutomaticTarget(t.Context(), "cpa", 0)
	if err != nil {
		t.Fatal(err)
	}
	x.svc.deps.UnifiedTarget = func() (AutomaticTarget, bool, error) { return AutomaticTarget{}, false, nil }
	if got, err := x.svc.AutomaticTarget(); err != nil || got != legacy {
		t.Fatal("unhandled selection lost legacy state", got, err)
	}
	selected := AutomaticTarget{Target: "sub2api", Revision: legacy.Revision + 1}
	x.svc.deps.UnifiedTarget = func() (AutomaticTarget, bool, error) { return selected, true, nil }
	if got, err := x.svc.AutomaticTarget(); err != nil || got != selected {
		t.Fatal("unified selection did not take precedence", got, err)
	}
	for _, invalid := range []AutomaticTarget{{Target: "unknown", Revision: 1}, {Target: "cpa", Revision: -1}, {Revision: 1}} {
		x.svc.deps.UnifiedTarget = func() (AutomaticTarget, bool, error) { return invalid, true, nil }
		if _, err := x.svc.AutomaticTarget(); !errors.Is(err, ErrAutomaticTargetUnreadable) {
			t.Fatal("invalid unified target was accepted", err)
		}
	}
	providerErr := errors.New("synthetic publication unconfirmed")
	for _, handled := range []bool{false, true} {
		x.svc.deps.UnifiedTarget = func() (AutomaticTarget, bool, error) { return AutomaticTarget{}, handled, providerErr }
		if _, err := x.svc.AutomaticTarget(); !errors.Is(err, ErrAutomaticTargetUnreadable) || !errors.Is(err, providerErr) {
			t.Fatal("unconfirmed unified target fell back to the legacy selection", err)
		}
	}
}

func TestUnifiedAutomaticOverviewConfirmsOneSnapshotAndRetainsActivity(t *testing.T) {
	x := setup(t)
	policies := map[string]Policy{"cpa": x.p, "sub2api": DefaultPolicy()}
	selected := AutomaticTarget{Target: "cpa", Revision: 3}
	var calls int
	x.svc.deps.UnifiedOverview = func() (AutomaticTarget, map[string]Policy, bool, error) {
		calls++
		return selected, policies, true, nil
	}
	x.svc.deps.UnifiedPolicy = func(string) (Policy, bool, error) {
		t.Fatal("overview repeated an individual policy confirmation")
		return Policy{}, false, nil
	}
	x.svc.deps.UnifiedTarget = func() (AutomaticTarget, bool, error) {
		t.Fatal("overview repeated an individual target confirmation")
		return AutomaticTarget{}, false, nil
	}
	release, err := x.svc.admit("cpa", "synthetic-active-run")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	view := x.svc.AutomaticOverview()
	enabled, known := view.AutomaticIntent()
	if calls != 1 || view.Selection == nil || *view.Selection != selected || !enabled || !known ||
		!view.Targets["cpa"].Busy || view.Targets["sub2api"].Busy ||
		view.Targets["cpa"].Revision != x.p.Revision || !view.Targets["sub2api"].Saved || !view.Targets["sub2api"].Readable {
		t.Fatal("unified overview lost configuration or activity", calls, view)
	}
	for _, failure := range []struct {
		selection AutomaticTarget
		policies  map[string]Policy
		handled   bool
		err       error
	}{
		{selected, nil, true, nil},
		{selected, map[string]Policy{"cpa": x.p, "sub2api": {}}, true, nil},
		{AutomaticTarget{Target: "unknown"}, policies, true, nil},
		{selected, policies, false, ErrStorage},
		{selected, policies, true, ErrStorage},
	} {
		x.svc.deps.UnifiedOverview = func() (AutomaticTarget, map[string]Policy, bool, error) {
			return failure.selection, failure.policies, failure.handled, failure.err
		}
		view := x.svc.AutomaticOverview()
		if _, known := view.AutomaticIntent(); known || view.SelectionError == nil ||
			view.Targets["cpa"].Readable || view.Targets["sub2api"].Readable || !view.Targets["cpa"].Busy {
			t.Fatal("invalid overview enabled fallback or lost active work", view)
		}
	}
	// An explicitly unhandled, error-free snapshot preserves the standalone
	// policy readers, including the distinction between defaults and saved data.
	x.svc.deps.UnifiedOverview = func() (AutomaticTarget, map[string]Policy, bool, error) {
		return AutomaticTarget{}, nil, false, nil
	}
	x.svc.deps.UnifiedPolicy, x.svc.deps.UnifiedTarget = nil, nil
	view = x.svc.AutomaticOverview()
	if enabled, known := view.AutomaticIntent(); !enabled || !known || !view.Targets["cpa"].Saved || view.Targets["sub2api"].Saved || !view.Targets["cpa"].Busy {
		t.Fatal("unhandled overview changed legacy state", view)
	}
}

func TestUnifiedControlRejectsLegacyWritesWithoutChangingSavedBytes(t *testing.T) {
	x := setup(t)
	selected, err := x.svc.SelectAutomaticTarget(t.Context(), "cpa", 0)
	if err != nil {
		t.Fatal(err)
	}
	before := map[string][]byte{}
	for _, path := range []string{x.svc.path("cpa", "policy"), x.svc.path("", "automatic-target")} {
		before[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	handled := true
	x.svc.deps.UnifiedPolicy = func(string) (Policy, bool, error) { return x.p, handled, nil }
	x.svc.deps.UnifiedTarget = func() (AutomaticTarget, bool, error) { return selected, handled, nil }
	request := x.p
	request.TargetCount++
	if _, err := x.svc.Save(t.Context(), "cpa", request); !errors.Is(err, ErrUnifiedControl) {
		t.Fatal("legacy policy writer accepted an edit after unified adoption", err)
	}
	if _, err := x.svc.SelectAutomaticTarget(t.Context(), "sub2api", selected.Revision); !errors.Is(err, ErrUnifiedControl) {
		t.Fatal("legacy target writer accepted an edit after unified adoption", err)
	}
	for path, original := range before {
		current, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(current, original) {
			t.Fatal("rejected legacy write changed saved bytes", err)
		}
	}
	handled = false
	saved, err := x.svc.Save(t.Context(), "cpa", request)
	if err != nil || saved.TargetCount != request.TargetCount || saved.Revision != request.Revision+1 {
		t.Fatal("unhandled policy no longer supports standalone saving", err)
	}
	got, err := x.svc.SelectAutomaticTarget(t.Context(), "sub2api", selected.Revision)
	if err != nil || got.Target != "sub2api" || got.Revision != selected.Revision+1 {
		t.Fatal("unhandled target no longer supports standalone saving", err)
	}
}

func TestUnifiedSchedulerVetoSkipsProvidersButNeverReplacesAdmission(t *testing.T) {
	x := setup(t)
	var policyReads, targetReads, connections, admissions int
	connection := x.svc.deps.Connection
	x.svc.deps.UnifiedPolicy = func(string) (Policy, bool, error) { policyReads++; return Policy{}, false, nil }
	x.svc.deps.UnifiedTarget = func() (AutomaticTarget, bool, error) { targetReads++; return AutomaticTarget{}, false, nil }
	x.svc.deps.Connection = func(target string) Connection { connections++; return connection(target) }
	x.svc.deps.GuardAutomatic = func(context.Context, string) (func(), error) { admissions++; return nil, ErrPaused }
	x.svc.deps.AutomaticAllowed = func(string) bool { return false }
	var schedule targetSchedule
	for _, target := range historyTargets {
		x.svc.runScheduled(t.Context(), target, &schedule)
	}
	if policyReads != 0 || targetReads != 0 || connections != 0 || admissions != 0 || !schedule.due.IsZero() || x.svc.Activity() != 0 {
		t.Fatal("inactive scheduler performed work", policyReads, targetReads, connections, admissions, schedule)
	}
	x.svc.deps.AutomaticAllowed = func(string) bool { return true }
	x.svc.runScheduled(t.Context(), "cpa", &schedule)
	if admissions != 1 || connections != 0 || !schedule.due.IsZero() || x.svc.Activity() != 0 {
		t.Fatal("cheap permission bypassed the durable admission guard", admissions, connections, schedule)
	}
	if _, err := x.svc.Act(t.Context(), "cpa", "automatic", newID(), x.p.Revision, x.c.Revision); !errors.Is(err, ErrPaused) || admissions != 2 {
		t.Fatal("direct automatic action bypassed admission", err, admissions)
	}
	x.svc.deps.AutomaticAllowed = func(string) bool { return false }
	if _, err := x.svc.Act(t.Context(), "cpa", "observe", newID(), x.p.Revision, x.c.Revision); err != nil || admissions != 2 {
		t.Fatal("inactive mode blocked independent manual observation", err, admissions)
	}
}

func TestUnifiedPausedModeHidesTimerButRetainsRunAndRecovery(t *testing.T) {
	x := setup(t)
	var schedule targetSchedule
	x.svc.runScheduled(t.Context(), "cpa", &schedule)
	active, err := x.svc.StatusContext(t.Context(), "cpa")
	if err != nil || active.NextInspectionAt.IsZero() || active.LastRun == nil {
		t.Fatal("scheduled cycle did not establish its durable clock", err)
	}
	x.svc.deps.AutomaticAllowed = func(string) bool { return false }
	paused, err := x.svc.StatusContext(t.Context(), "cpa")
	if err != nil || !paused.NextInspectionAt.IsZero() || paused.LastRun == nil || paused.LastRun.OperationID != active.LastRun.OperationID || paused.Policy != active.Policy {
		t.Fatal("paused mode lost history or advertised an automatic execution", err)
	}
	interrupted := *active.LastRun
	// An unfinished journal remains available for receipt recovery even while
	// the automatic mode is inactive. No new target operation is admitted.
	interrupted.FinishedAt, interrupted.NextInspectionAt = time.Time{}, time.Time{}
	if err := commit(t.Context(), x.svc.runPath("cpa", interrupted.OperationID), interrupted); err != nil {
		t.Fatal(err)
	}
	paused, err = x.svc.StatusContext(t.Context(), "cpa")
	if err != nil || paused.ScheduleRecoveryOperationID != interrupted.OperationID || !paused.NextInspectionAt.IsZero() {
		t.Fatal("paused mode concealed an unfinished operation", err, paused.ScheduleRecoveryOperationID)
	}
	release, err := x.svc.lock("cpa", "operation/"+interrupted.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	paused, err = x.svc.StatusContext(t.Context(), "cpa")
	if err != nil || !paused.Running || paused.ActiveInspection == nil || paused.ActiveInspection.OperationID != interrupted.OperationID || !paused.NextInspectionAt.IsZero() {
		t.Fatal("paused mode concealed a live operation finishing its receipt", err)
	}
}
