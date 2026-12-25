package console

import (
	"context"
	"errors"
	"sync"

	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/maintenance"
)

// observationAutomaticAllowed is only a cheap admission veto. The query
// service still owns its enabled/automatic switches, exclusions and cooldowns;
// the durable decision and lifecycle lease belong to guardAutomaticObservation.
func (s *Server) observationAutomaticAllowed(id string) bool {
	if s == nil {
		return false
	}
	snapshot := s.poolSnapshot.Load()
	return application.ValidObservationSubject(id) && s.poolMonitorGate.Load() != nil && snapshot != nil && snapshot.valid
}

// guardAutomaticObservation is called for automatic queries only, before
// acquiring a grant. Manual queries remain independent of monitor settings and
// retain their ordinary maintenance and grant-ownership checks.
//
// A shared lease retains the confirmed policy until result commit and grant
// cleanup finish. Schema 3 permits both real subject types under the query
// service's independent switches and bounded concurrency. Cancellation must
// not release the lease before the runner exits.
func (s *Server) guardAutomaticObservation(ctx context.Context, id string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.observationAutomaticAllowed(id) {
		return nil, accountinsight.ErrAutomaticAdmissionDenied
	}
	finishAdmission, err := s.maintenance.Enter()
	if err != nil {
		return nil, errors.Join(accountinsight.ErrAutomaticAdmissionDenied, err)
	}
	finishWork, err := maintenance.AcquireTask(s.cfg.OutputRoot)
	if err != nil {
		finishAdmission()
		return nil, errors.Join(accountinsight.ErrAutomaticAdmissionDenied, err)
	}
	identity, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
	if err != nil {
		_ = finishWork()
		finishAdmission()
		return nil, errors.Join(accountinsight.ErrAutomaticAdmissionDenied, errMonitorInterlock)
	}
	finishMode, err := accountlock.AcquireShared("https://pool-monitor-interlock.invalid", identity)
	if err != nil {
		_ = finishWork()
		finishAdmission()
		if errors.Is(err, accountlock.ErrBusy) {
			return nil, accountinsight.ErrAutomaticAdmissionBusy
		}
		return nil, errors.Join(accountinsight.ErrAutomaticAdmissionDenied, errMonitorInterlock)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = finishMode()
			_ = finishWork()
			finishAdmission()
		})
	}
	// Keep the same lock order as savePoolMonitor: OS lease before policy
	// mutex. A matching in-memory mode cannot authorize a changed disk file.
	s.poolMonitorMu.Lock()
	state := s.monitorSafetyLocked(ctx)
	allowed := state.Reason == "" && s.poolMonitorSchemaKnown && s.poolMonitor.Version == 3 &&
		s.observationAutomaticAllowed(id) && ctx.Err() == nil
	s.poolMonitorMu.Unlock()
	if !allowed {
		release()
		return nil, errors.Join(accountinsight.ErrAutomaticAdmissionDenied, errMonitorInterlock, ctx.Err())
	}
	return release, nil
}
