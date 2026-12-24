package console

import (
	"context"
	"errors"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

var errMonitorInterlock = errors.New("自动任务冲突、另一模式尚未结束或配置未能确认，本次未启动")

// This guard can only refuse new work. It does not choose an engine,
// change an independent switch, enqueue a job or settle an old receipt.
type monitorSafety struct {
	Reason      string                      `json:"reason,omitempty"`
	SaveBlocked bool                        `json:"saveBlocked,omitempty"`
	Inventory   replenish.AutomaticOverview `json:"inventory"`
}

// Never include a connection address, per-account data or arbitrary error
// text in the inactive target's read-only summary.
func monitorTargetSummary(state map[string]any) map[string]any {
	out := map[string]any{
		"configured": state["configured"], "running": state["running"],
		"lastCheckAt": state["lastCheckAt"], "hasError": state["lastError"] != "",
	}
	switch summary := state["lastResult"].(type) {
	case cpaMonitorSummary:
		out["lastResult"] = summary
	case *sub2api.MonitorSummary:
		if summary != nil {
			out["lastResult"] = map[string]int{
				"checked": summary.Checked, "ineligible": summary.Ineligible,
				"outsideGroups": summary.OutsideGroups, "autoUploadPaused": summary.AutoUploadPaused,
			}
		}
	}
	return out
}

// Called with poolMonitorMu held. Use the same policy readers on admission
// and for display. In particular a closed account gate during a failed save
// must never be treated as permission to start a different engine.
func (s *Server) monitorSafetyLocked(ctx context.Context) monitorSafety {
	result, _ := s.monitorViewLocked(ctx)
	return result
}

func (s *Server) monitorViewLocked(ctx context.Context) (monitorSafety, replenish.AutomaticSnapshot) {
	var view replenish.AutomaticSnapshot
	if s.replenish != nil {
		view = s.replenish.AutomaticSnapshot()
	}
	p := s.poolMonitor
	result := monitorSafety{Inventory: view.AutomaticOverview}
	active, known := result.Inventory.AutomaticIntent()
	if view.Unified {
		// confirmedPoolSnapshot checked the complete file under the same
		// publication lock. A stale or incomplete snapshot cannot authorize
		// fallback to the independent legacy policies.
		snapshot := s.poolSnapshot.Load()
		result.SaveBlocked = view.SelectionError != nil || !s.poolMonitorSchemaKnown || snapshot == nil ||
			snapshot.settings.Version != p.Version || snapshot.digest == nil || s.poolMonitorDigest == nil ||
			*snapshot.digest != *s.poolMonitorDigest
	} else {
		// Recheck v1 after the independent target and policy files. A peer
		// may have migrated the authority while we were reading them.
		result.SaveBlocked = p.Version != 1 || !s.poolMonitorSchemaKnown || !s.poolMonitorFileMatches()
	}
	switch {
	case result.SaveBlocked || s.poolMonitorUncertain || s.poolMonitorError != "" || ctx.Err() != nil:
		result.Reason = "account_unconfirmed"
	case !known && (p.Version == 1 || p.Mode == "inventory"):
		result.Reason = "inventory_unconfirmed"
	case p.Version == 1 && (active && p.Enabled || legacyInventoryConflict(result.Inventory)):
		result.Reason = "mode_conflict"
	case s.maintenance.Status().Enabled:
		result.Reason = "maintenance"
	}
	return result, view
}

func legacyInventoryConflict(o replenish.AutomaticOverview) bool {
	if o.Selection == nil || o.Selection.Target != "" {
		return false
	}
	active := 0
	for _, target := range []string{"sub2api", "cpa"} {
		switches := o.Targets[target]
		if switches.Readable && (switches.Enabled || switches.CleanupEnabled) {
			active++
		}
	}
	return active > 1
}

func (s *Server) monitorSafety(ctx context.Context) monitorSafety {
	s.poolMonitorMu.Lock()
	defer s.poolMonitorMu.Unlock()
	return s.monitorSafetyLocked(ctx)
}

// The old monitor endpoints still report the saved enabled bit. Do not
// advertise a timer as the next execution while the interlock is closed.
func (s *Server) legacyMonitorView(ctx context.Context, state map[string]any) map[string]any {
	if state["enabled"] == true && s.poolMonitorGate.Load() != nil {
		if reason := s.monitorSafety(ctx).Reason; reason != "" {
			state["nextCheckAt"], state["pauseReason"] = nil, reason
		}
	}
	return state
}

func (s *Server) guardAccountMonitor(ctx context.Context, target string) (func(), error) {
	return s.guardMonitor(ctx, target, false)
}

func (s *Server) guardInventoryMonitor(ctx context.Context, target string) (func(), error) {
	return s.guardMonitor(ctx, target, true)
}

// Account inspections can outlive their parent through a queued job. Both
// the parent and each worker take a shared lease. An automatic inventory
// round needs the exclusive lease, even if a policy changed mid-flight.
// The locks do not wait and never cancel a holder. All manual inventory
// operations and reads of already recorded outcomes stay outside this path.
func (s *Server) guardMonitor(ctx context.Context, target string, inventory bool) (func(), error) {
	if s.poolMonitorGate.Load() == nil { // standalone, uncoordinated integration fixtures
		return func() {}, nil
	}
	if ctx.Err() != nil || (target != "cpa" && target != "sub2api") {
		return nil, errMonitorInterlock
	}
	id, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
	if err != nil {
		return nil, errMonitorInterlock
	}
	acquire := accountlock.AcquireShared
	if inventory && !s.poolMonitorGate.Load().Pipeline {
		acquire = accountlock.Acquire
	}
	closeLease, err := acquire("https://pool-monitor-interlock.invalid", id)
	if err != nil {
		if !inventory && errors.Is(err, accountlock.ErrBusy) {
			// A policy transaction temporarily owns the exclusive lease. The
			// worker retries its admission, then checks the published policy;
			// a failed/no-op save must not cancel an otherwise valid queue.
			return nil, errors.Join(errMonitorInterlock, jobs.ErrAutomaticAdmissionBusy)
		}
		return nil, errMonitorInterlock
	}
	release := func() { _ = closeLease() }
	s.poolMonitorMu.Lock()
	state := s.monitorSafetyLocked(ctx)
	account := s.poolMonitor
	// Connection updates also replace the runtime gate under poolMonitorMu.
	// Read the complete admission decision in one critical section so a
	// temporary closed gate cannot be mistaken for a permanent policy veto.
	deny := state.Reason != "" || ctx.Err() != nil
	if account.Version == 3 {
		gate := s.poolMonitorGate.Load()
		deny = deny || gate == nil || !gate.Pipeline || !gate.Enabled || gate.Target != target || !account.Enabled || account.Target != target
		if inventory {
			policy := account.InventoryPolicies[target]
			deny = deny || !policy.Enabled && !policy.CleanupEnabled
		} else {
			deny = deny || !account.AutomationPolicies[target].AutoReloginEnabled
		}
	} else if inventory {
		selected := state.Inventory.Selection
		switches := state.Inventory.Targets[target]
		inactive := account.Version == 1 && account.Enabled || account.Version == 2 && account.Mode != "inventory"
		deny = deny || inactive || !s.inventoryAutomaticAllowed(target) || selected == nil || selected.Target != "" && selected.Target != target ||
			!switches.Readable || (!switches.Enabled && !switches.CleanupEnabled)
	} else {
		deny = deny || account.Version == 2 && account.Mode != "accounts" || !account.Enabled || account.Target != target || !s.poolMonitorAllows(target)
	}
	if !deny && !inventory && target == "sub2api" && account.Version < 3 {
		s.monitorMu.Lock()
		deny = !s.legacySub2ConnectionCurrentLocked()
		s.monitorMu.Unlock()
	}
	if !deny && !inventory && target == "cpa" {
		// A peer can replace the CPA connection without changing the shared
		// policy. Legacy inspections and already queued workers must verify
		// that generation too, while this lease excludes connection writers.
		s.cpaMu.Lock()
		deny = !s.cpaConnectionConfirmedLocked(ctx)
		s.cpaMu.Unlock()
	}
	s.poolMonitorMu.Unlock()
	if deny {
		release()
		return nil, errMonitorInterlock
	}
	return release, nil
}
