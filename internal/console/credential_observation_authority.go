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

// observationMode identifies a legacy observation domain without converting a
// credential into a login job. Invalid typed identifiers never fall back to
// the account domain.
func observationMode(id string) string {
	if !application.ValidObservationSubject(id) {
		return ""
	}
	if _, ok := application.ParseCredentialSubject(id); ok {
		return "inventory"
	}
	return "accounts"
}

// observationAutomaticAllowed is only a cheap admission veto. The query
// service still owns its enabled/automatic switches, exclusions and cooldowns;
// the durable decision and lifecycle lease belong to guardAutomaticObservation.
func (s *Server) observationAutomaticAllowed(id string) bool {
	if s == nil {
		return false
	}
	mode := observationMode(id)
	gate, snapshot := s.poolMonitorGate.Load(), s.poolSnapshot.Load()
	if mode == "" || gate == nil || snapshot == nil || !snapshot.valid {
		return false
	}
	if snapshot.settings.Version == 3 {
		return true
	}
	if snapshot.settings.Mode != mode {
		return false
	}
	// A save temporarily closes the runtime gate while holding the exclusive
	// mode lease. Keep the last published intent eligible for a busy retry;
	// a failed or same-mode save must not cancel an unstarted observation.
	// V1 preserves existing account observations only. A new credential
	// background query requires an explicit unified inventory-mode save.
	return mode == "accounts" || snapshot.settings.Version == 2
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
	allowed := state.Reason == "" && s.poolMonitorSchemaKnown && (s.poolMonitor.Version == 3 || s.poolMonitor.Mode == observationMode(id)) &&
		s.observationAutomaticAllowed(id) && ctx.Err() == nil
	s.poolMonitorMu.Unlock()
	if !allowed {
		release()
		return nil, errors.Join(accountinsight.ErrAutomaticAdmissionDenied, errMonitorInterlock, ctx.Err())
	}
	return release, nil
}
