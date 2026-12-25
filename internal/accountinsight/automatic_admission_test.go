package accountinsight

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/protocol"
)

func insightAdmissionLease(ctx context.Context, revision string, run func()) *Lease {
	return &Lease{Context: ctx, AuthorizationRevision: revision, Validate: ctx.Err, Release: func() {}, Query: func(context.Context, protocol.InsightsOptions) protocol.InsightResult {
		run()
		return protocol.InsightResult{Usage: &protocol.InsightUsage{Source: "synthetic-admitted"}}
	}}
}

func TestInsightPausedAutomaticQueueDoesNotBlockManual(t *testing.T) {
	for _, pause := range []string{"mode", "maintenance", "disabled"} {
		t.Run(pause, func(t *testing.T) {
			account := Account{ID: "old-mode-account", Revision: "one", CanQuery: true}
			credential := Account{ID: "credential:" + strings.Repeat("c", 64), Revision: "one", CanQuery: true}
			s := newRefreshAllQueueFixture(t, []Account{account, credential})
			s.settings.Automatic = pause != "disabled"
			if pause == "maintenance" {
				s.PauseAutomatic(true)
			}
			var queries, automaticCalls atomic.Int32
			if pause == "mode" {
				s.provider.AutomaticAllowed = func(id string) bool { return id == credential.ID }
			}
			s.provider.AcquireAutomatic = func(context.Context, string) (func(), error) {
				automaticCalls.Add(1)
				return nil, ErrAutomaticAdmissionDenied
			}
			s.provider.Acquire = func(ctx context.Context, id string) (*Lease, error) {
				if id != credential.ID {
					t.Error("old automatic work reached query admission")
				}
				return insightAdmissionLease(ctx, credential.Revision, func() { queries.Add(1) }), nil
			}
			s.enqueueLocked(account, "old-mode-automatic", true)
			if _, err := s.Refresh([]string{credential.ID}); err != nil {
				t.Fatal(err)
			}
			s.dispatch()
			s.wg.Wait()
			if queries.Load() != 1 || automaticCalls.Load() != 0 || len(s.flights) != 0 || len(s.pending) != 0 {
				t.Fatal("old automatic work consumed manual admission or applied its gate")
			}
			old, _ := s.Snapshot(account.ID)
			if old.LastAttempt.Status != "cancelled" || old.LastAttempt.QueryID != "old-mode-automatic" {
				t.Fatal("mode switch lost the queued history")
			}
		})
	}
}

func TestInsightManualRequestPromotesPausedAutomaticTicket(t *testing.T) {
	a := Account{ID: "manual-selected", Revision: "one", CanQuery: true}
	s := newRefreshAllQueueFixture(t, []Account{a})
	s.settings.Automatic = true
	var queries atomic.Int32
	s.provider.AutomaticAllowed = func(string) bool { return false }
	s.provider.AcquireAutomatic = func(context.Context, string) (func(), error) {
		t.Error("manual request used automatic admission")
		return nil, ErrAutomaticAdmissionDenied
	}
	s.provider.Acquire = func(ctx context.Context, _ string) (*Lease, error) {
		return insightAdmissionLease(ctx, a.Revision, func() { queries.Add(1) }), nil
	}
	s.enqueueLocked(a, "original-automatic", true)
	receipt, err := s.RefreshExpected([]string{a.ID}, map[string]string{a.ID: a.Revision})
	if err != nil || len(receipt.Merged) != 1 || len(s.pending) != 1 || s.pending[0].automatic {
		t.Fatal("manual request remained permanently paused", err)
	}
	s.dispatch()
	s.wg.Wait()
	if queries.Load() != 1 || len(s.flights) != 0 {
		t.Fatal("promoted query was duplicated or left paused")
	}
}

func TestInsightAutomaticBusyRetriesBehindManual(t *testing.T) {
	a := Account{ID: "auto", Revision: "one", CanQuery: true}
	b := Account{ID: "manual", Revision: "one", CanQuery: true}
	s := newRefreshAllQueueFixture(t, []Account{a, b})
	s.settings.Automatic = true
	s.admissionInterval = 0
	var blocked atomic.Bool
	blocked.Store(true)
	var autoQueries, manualQueries, releases atomic.Int32
	s.provider.AcquireAutomatic = func(context.Context, string) (func(), error) {
		if blocked.Load() {
			return nil, ErrAutomaticAdmissionBusy
		}
		return func() { releases.Add(1) }, nil
	}
	s.provider.Acquire = func(ctx context.Context, id string) (*Lease, error) {
		return insightAdmissionLease(ctx, a.Revision, func() {
			if id == a.ID {
				autoQueries.Add(1)
			} else {
				manualQueries.Add(1)
			}
		}), nil
	}
	s.enqueueLocked(a, "busy-automatic", true)
	if _, err := s.Refresh([]string{b.ID}); err != nil {
		t.Fatal(err)
	}
	s.dispatch()
	s.wg.Wait()
	if autoQueries.Load() != 0 || len(s.pending) != 2 || s.pending[0].id != b.ID {
		t.Fatal("transient automatic conflict lost or monopolized the queue")
	}
	s.dispatch()
	s.wg.Wait()
	if manualQueries.Load() != 1 || autoQueries.Load() != 0 {
		t.Fatal("manual query waited behind automatic gate")
	}
	blocked.Store(false)
	s.dispatch()
	s.wg.Wait()
	if autoQueries.Load() != 1 || releases.Load() != 1 || len(s.flights) != 0 {
		t.Fatal("automatic admission did not recover exactly once")
	}
}

func TestInsightAutomaticLeaseHeldThroughCommitAndCancellation(t *testing.T) {
	for _, cancelDuringCommit := range []bool{false, true} {
		t.Run(map[bool]string{false: "commit", true: "cancel"}[cancelDuringCommit], func(t *testing.T) {
			a := Account{ID: "held-lease", Revision: "one", CanQuery: true}
			s := newRefreshAllQueueFixture(t, []Account{a})
			s.settings.Automatic = true
			var held atomic.Bool
			var releases atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			s.provider.AcquireAutomatic = func(context.Context, string) (func(), error) {
				held.Store(true)
				return func() { held.Store(false); releases.Add(1) }, nil
			}
			s.provider.Acquire = func(ctx context.Context, _ string) (*Lease, error) {
				if !held.Load() {
					t.Error("grant acquired before automatic lease")
				}
				return insightAdmissionLease(ctx, a.Revision, func() {
					if !held.Load() {
						t.Error("query ran without automatic lease")
					}
				}), nil
			}
			base := s.persist
			s.persist = func(ctx context.Context, name string, value any) error {
				if !held.Load() {
					t.Error("automatic lease released before result commit")
				}
				close(entered)
				<-release
				return base(ctx, name, value)
			}
			s.enqueueLocked(a, "guarded-query", true)
			s.dispatch()
			select {
			case <-entered:
			case <-time.After(time.Second):
				close(release)
				t.Fatal("query did not reach commit")
			}
			if cancelDuringCommit {
				if ok, err := s.CancelExpected(a.ID, a.Revision, "guarded-query"); !ok || err != nil {
					close(release)
					t.Fatal("cancel failed", err)
				}
			}
			if !held.Load() || releases.Load() != 0 {
				close(release)
				t.Fatal("incomplete query released automatic lease")
			}
			close(release)
			s.wg.Wait()
			if held.Load() || releases.Load() != 1 {
				t.Fatal("terminal commit did not release exactly one lease")
			}
		})
	}
}

func TestInsightManualMergeDuringAutomaticAdmissionSurvivesDenial(t *testing.T) {
	a := Account{ID: "waiting-admission", Revision: "one", CanQuery: true}
	s := newRefreshAllQueueFixture(t, []Account{a})
	s.settings.Automatic = true
	s.admissionInterval = 0
	entered, release := make(chan struct{}), make(chan struct{})
	var queries atomic.Int32
	s.provider.AcquireAutomatic = func(context.Context, string) (func(), error) {
		close(entered)
		<-release
		return nil, ErrAutomaticAdmissionDenied
	}
	s.provider.Acquire = func(ctx context.Context, _ string) (*Lease, error) {
		return insightAdmissionLease(ctx, a.Revision, func() { queries.Add(1) }), nil
	}
	s.enqueueLocked(a, "awaiting-mode", true)
	s.dispatch()
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("automatic admission did not start")
	}
	if receipt, err := s.RefreshExpected([]string{a.ID}, map[string]string{a.ID: a.Revision}); err != nil || len(receipt.Merged) != 1 {
		close(release)
		t.Fatal("manual merge failed", err)
	}
	close(release)
	s.wg.Wait()
	if len(s.pending) != 1 || s.pending[0].automatic {
		t.Fatal("manual request inherited denied automatic mode")
	}
	s.dispatch()
	s.wg.Wait()
	if queries.Load() != 1 {
		t.Fatal("manual intent did not execute exactly once")
	}
}

func TestInsightAutomaticAdmissionDenialNeverAcquiresGrant(t *testing.T) {
	a := Account{ID: "denied", Revision: "one", CanQuery: true}
	s := newRefreshAllQueueFixture(t, []Account{a})
	s.settings.Automatic = true
	s.provider.AcquireAutomatic = func(context.Context, string) (func(), error) {
		return nil, errors.Join(ErrAutomaticAdmissionDenied, errors.New("private provider details"))
	}
	s.enqueueLocked(a, "denied-query", true)
	s.dispatch()
	s.wg.Wait()
	got, _ := s.Snapshot(a.ID)
	if len(s.flights) != 0 || strings.Contains(got.LastAttempt.Message, "private") || got.LastAttempt.ErrorCode != "automatic_paused" {
		t.Fatal("automatic denial leaked provider failure or retained a ticket")
	}
}
