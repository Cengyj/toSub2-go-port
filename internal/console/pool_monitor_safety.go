package console

import (
	"context"
	"errors"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

var errMonitorInterlock = errors.New("自动任务冲突或配置未能确认，本次未启动")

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
	return map[string]any{"configured": state["configured"], "running": state["running"]}
}

func (s *Server) monitorSafety(ctx context.Context) monitorSafety {
	s.poolMonitorMu.Lock()
	defer s.poolMonitorMu.Unlock()
	return s.monitorSafetyLocked(ctx)
}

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
	// The provider verified the full file while holding the publication lock.
	// A stale snapshot or a missing target cannot authorize a new operation.
	snapshot := s.poolSnapshot.Load()
	result.SaveBlocked = !view.Unified || view.SelectionError != nil || view.Selection == nil ||
		!s.poolMonitorSchemaKnown || snapshot == nil || snapshot.settings.Version != p.Version ||
		snapshot.digest == nil || s.poolMonitorDigest == nil || *snapshot.digest != *s.poolMonitorDigest
	switch {
	case result.SaveBlocked || s.poolMonitorUncertain || s.poolMonitorError != "" || ctx.Err() != nil:
		result.Reason = "account_unconfirmed"
	case s.maintenance.Status().Enabled:
		result.Reason = "maintenance"
	}
	return result, view
}

func (s *Server) guardAccountMonitor(ctx context.Context, target string) (func(), error) {
	return s.guardMonitor(ctx, target, false)
}

func (s *Server) guardInventoryMonitor(ctx context.Context, target string) (func(), error) {
	return s.guardMonitor(ctx, target, true)
}

// The parent and its workers share a lease until their last local commit.
// Policy and connection writers require the exclusive lease.
func (s *Server) guardMonitor(ctx context.Context, target string, inventory bool) (func(), error) {
	if ctx.Err() != nil || (target != "cpa" && target != "sub2api") {
		return nil, errMonitorInterlock
	}
	id, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
	if err != nil {
		return nil, errMonitorInterlock
	}
	closeLease, err := accountlock.AcquireShared("https://pool-monitor-interlock.invalid", id)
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
	gate := s.poolMonitorGate.Load()
	deny := state.Reason != "" || ctx.Err() != nil || gate == nil || !gate.Enabled || gate.Target != target ||
		!account.Enabled || account.Target != target
	if inventory {
		policy := account.InventoryPolicies[target]
		deny = deny || !policy.Enabled && !policy.CleanupEnabled
	} else {
		deny = deny || !account.AutomationPolicies[target].AutoReloginEnabled
	}
	if !deny && !inventory && target == "cpa" {
		// A peer can replace the CPA connection without changing the shared
		// policy. Already queued workers must verify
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
