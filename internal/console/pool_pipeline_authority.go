package console

import (
	"context"
	"errors"
	"sync"
	"time"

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
	if !s.poolMonitorSchemaKnown || !s.poolMonitorFileMatches() || s.poolMonitorError != "" || s.poolMonitorUncertain {
		return c, errMonitorInterlock
	}
	if p.Version != 3 {
		return c, nil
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
	if err != nil || current.Version != 3 || !current.Enabled || !samePipelineConfiguration(current, expected) || gate == nil || !gate.Pipeline || !gate.Enabled || gate.Target != current.Target {
		release()
		return nil, errors.Join(errMonitorInterlock, err)
	}
	return release, nil
}

// Old installations retain their saved behavior until an explicit v3 save,
// but no longer need four scheduler loops. Only this single timer invokes the
// old engines, whose existing durable guards remain the admission authority.
func (s *Server) legacyPoolPipelineTick(ctx context.Context) error {
	s.poolMonitorMu.Lock()
	p := s.poolMonitor.clone()
	valid := p.Version < 3 && s.poolMonitorSchemaKnown && s.poolMonitorError == "" && !s.poolMonitorUncertain && s.poolMonitorFileMatches()
	s.poolMonitorMu.Unlock()
	if !valid || ctx.Err() != nil {
		return errMonitorInterlock
	}
	if s.maintenance.Status().Enabled {
		return nil
	}
	if p.Mode == "inventory" || p.Version == 1 && !p.Enabled {
		if s.replenish == nil {
			return nil
		}
		var failure error
		for _, target := range []string{"cpa", "sub2api"} {
			if !s.inventoryAutomaticAllowed(target) {
				continue
			}
			_, err := s.replenish.ScheduledStep(ctx, target)
			if err != nil && !errors.Is(err, replenish.ErrPaused) && !errors.Is(err, replenish.ErrBusy) {
				failure = errors.Join(failure, err)
			}
		}
		return failure
	}
	if !p.Enabled {
		return nil
	}
	now := time.Now()
	if p.Target == "cpa" {
		s.cpaMu.Lock()
		due := s.cpaMonitor.nextCheckAt == nil || !now.Before(*s.cpaMonitor.nextCheckAt)
		if due {
			s.cpaMonitor.nextCheckAt = nil
		}
		s.cpaMu.Unlock()
		if !due {
			return nil
		}
		_, err := s.cpaMonitorCheck(ctx)
		s.cpaMu.Lock()
		if ctx.Err() == nil && s.cpa.MonitorEnabled && s.cpaConfiguredLocked() && !s.cpaMonitor.closed && s.poolMonitorAllows("cpa") {
			next := time.Now().UTC().Add(time.Duration(s.cpa.IntervalMinutes) * time.Minute)
			s.cpaMonitor.nextCheckAt = &next
		}
		s.cpaMu.Unlock()
		return err
	}
	s.monitorMu.Lock()
	due := s.monitorNextCheckAt == nil || !now.Before(*s.monitorNextCheckAt)
	if due {
		s.monitorNextCheckAt = nil
	}
	s.monitorMu.Unlock()
	if !due {
		return nil
	}
	_, err := s.monitorCheck(ctx, "scheduled")
	s.monitorMu.Lock()
	configuration := s.monitor.Configuration()
	if ctx.Err() == nil && configuration.Enabled && !s.monitorUncertain && !s.monitorClosed && s.poolMonitorAllows("sub2api") {
		next := time.Now().UTC().Add(configuration.Interval)
		s.monitorNextCheckAt = &next
	}
	s.monitorMu.Unlock()
	return err
}

// Legacy engines publish a deadline only after their actual observation has
// ended. The one pipeline timer uses that same value, including the historical
// Sub2API millisecond runtime override, without creating a second scheduler.
func (s *Server) poolLegacyScheduleDelay() time.Duration {
	snapshot := s.poolSnapshot.Load()
	if snapshot == nil || snapshot.settings.Version >= 3 || !snapshot.settings.Enabled || snapshot.settings.Mode == "inventory" {
		return 0
	}
	if snapshot.settings.Target == "cpa" {
		s.cpaMu.Lock()
		defer s.cpaMu.Unlock()
		if s.cpaMonitor.nextCheckAt != nil {
			return time.Until(*s.cpaMonitor.nextCheckAt)
		}
		return 0
	}
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	if s.monitorNextCheckAt != nil {
		return time.Until(*s.monitorNextCheckAt)
	}
	return 0
}

func (s *Server) resetPoolLegacySchedule() {
	s.monitorMu.Lock()
	s.monitorNextCheckAt = nil
	s.monitorMu.Unlock()
	s.cpaMu.Lock()
	s.cpaMonitor.nextCheckAt = nil
	s.cpaMu.Unlock()
}
