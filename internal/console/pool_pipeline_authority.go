package console

import (
	"context"
	"errors"
	"sync"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/replenish"
)

func (s *Server) pipelineConfiguration(ctx context.Context) (poolPipelineConfiguration, error) {
	s.poolMonitorMu.Lock()
	defer s.poolMonitorMu.Unlock()
	p := s.poolMonitor
	c := poolPipelineConfiguration{Version: p.Version, Revision: p.Revision, Target: p.Target, Enabled: p.Enabled}
	if ctx.Err() != nil {
		return c, ctx.Err()
	}
	if p.Version != 3 || !s.poolMonitorSchemaKnown || !s.poolMonitorFileMatches() || s.poolMonitorError != "" || s.poolMonitorUncertain {
		return c, errMonitorInterlock
	}
	a := p.AutomationPolicies[p.Target]
	c.Policy = p.InventoryPolicies[p.Target]
	c.AutoReloginEnabled, c.ReloginFirst = a.AutoReloginEnabled, a.ReloginFirst
	c.ExcludedPlanTypes, c.ReloginCooldownMinutes = append([]string{}, a.ExcludedPlanTypes...), a.CooldownMinutes
	configured, revision, repairOnly := s.poolPipelineConnection(p.Target, c.Policy)
	c.ConfigRevision, c.RepairOnly = revision, repairOnly
	if p.Enabled && !configured {
		return c, errPoolMonitorInactive
	}
	return c, nil
}

// Runtime-only CPA credentials have always supported account repairs. Keep
// that read/repair path without granting the inventory writer a connection
// it cannot recover after restart. A process epoch invalidates old children.
func (s *Server) poolRepairConnectionRevisionLocked() string {
	if s.cpa.persistent {
		return poolRepairDigest("cpa", s.cpa.BaseURL, s.cpa.Revision, s.cpa.CredentialRef)
	}
	return poolRepairDigest("cpa-runtime", s.poolRuntimeEpoch, s.cpa.Revision, cpaAutoRepairBackend(s.cpaConfigLocked()))
}

func (s *Server) poolPipelineConnection(target string, policy replenish.Policy) (bool, string, bool) {
	connection := s.inventoryConnection(target)
	if target == "sub2api" && connection.Configured {
		// Protected upload settings can remain readable during an unconfirmed
		// service replacement. Keep the revision for an explicit pause, but
		// only a confirmed connection save can resume automatic work.
		return s.sub2MonitorConfirmed(), connection.Revision, false
	}
	if connection.Configured || target != "cpa" || policy.Enabled || policy.CleanupEnabled {
		return connection.Configured, connection.Revision, false
	}
	s.cpaMu.Lock()
	defer s.cpaMu.Unlock()
	if !s.cpaConfiguredLocked() || s.cpa.persistent || !s.cpaConnectionConfirmedLocked(context.Background()) {
		return false, connection.Revision, false
	}
	return true, s.poolRepairConnectionRevisionLocked(), true
}

// The leader owns ordering; this shared lease owns the configuration epoch.
// Child jobs can take the same shared lease without deadlocking their parent.
// A writer cannot replace policy until every admitted step has really drained.
func (s *Server) guardPoolPipeline(ctx context.Context, expected poolPipelineConfiguration) (func(), error) {
	enter, err := s.maintenance.Enter()
	if err != nil {
		return nil, err
	}
	task, err := maintenance.AcquireTask(s.cfg.OutputRoot)
	if err != nil {
		enter()
		return nil, err
	}
	identity, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
	if err != nil {
		_ = task()
		enter()
		return nil, err
	}
	lease, err := accountlock.AcquireShared("https://pool-monitor-interlock.invalid", identity)
	if err != nil {
		_ = task()
		enter()
		return nil, errors.Join(errMonitorInterlock, err)
	}
	release := sync.OnceFunc(func() { _ = lease(); _ = task(); enter() })
	current, err := s.pipelineConfiguration(ctx)
	gate := s.poolMonitorGate.Load()
	if err != nil || current.Version != 3 || !current.Enabled || !samePipelineConfiguration(current, expected) || gate == nil || !gate.Enabled || gate.Target != current.Target {
		release()
		return nil, errors.Join(errMonitorInterlock, err)
	}
	return release, nil
}
