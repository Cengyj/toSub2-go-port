package accountinsight

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

func TestInsightManualModeSwitchesOnlyControlPeriodicWork(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, automatic := range []bool{false, true} {
			for _, excluded := range []bool{false, true} {
				name := fmt.Sprintf("enabled=%t/automatic=%t/excluded=%t", enabled, automatic, excluded)
				t.Run(name, func(t *testing.T) {
					a := Account{ID: "one", AuthorizationMethod: "chatgpt", Revision: "v1", CanQuery: true}
					s := newRefreshAllQueueFixture(t, []Account{a})
					c := DefaultSettings()
					c.Enabled, c.Automatic = enabled, automatic
					if excluded {
						c.ExcludedAccountIDs = []string{a.ID}
					}
					if _, err := s.Update(t.Context(), c); err != nil {
						t.Fatal(err)
					}
					var calls, leases atomic.Int32
					s.provider.Acquire = func(ctx context.Context, id string) (*Lease, error) {
						return insightAdmissionLease(ctx, a.Revision, func() { calls.Add(1) }), nil
					}
					s.provider.AcquireAutomatic = func(context.Context, string) (func(), error) {
						leases.Add(1)
						return func() {}, nil
					}
					now := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
					s.now = func() time.Time { return now }
					s.snapshots[a.ID] = storedSnapshot{SchemaVersion: 1, AccountRevision: a.Revision, Snapshot: Snapshot{ID: a.ID, AuthorizationMethod: a.AuthorizationMethod, NextCheckAt: &now}}
					periodic := enabled && automatic && !excluded
					snap, _ := s.Snapshot(a.ID)
					status := s.StatusForSelection([]string{a.ID})
					if !snap.CanQuery || snap.RefreshState != "eligible" || snap.Automatic != periodic || (snap.NextCheckAt != nil) != periodic ||
						status.Enabled != enabled || status.Automatic != automatic || status.Refresh.Eligible != 1 || status.Selection.Eligible != 1 {
						t.Errorf("manual eligibility or periodic work state disagreed with the switch combination")
					}
					s.dispatch()
					s.wg.Wait()
					if !periodic {
						if calls.Load() != 0 || leases.Load() != 0 {
							t.Fatal("disabled timer contacted a provider")
						}
						r, err := s.Refresh([]string{a.ID})
						if err != nil || !slices.Equal(r.Accepted, []string{a.ID}) {
							t.Fatal("explicit query rejected", err)
						}
						s.dispatch()
						s.wg.Wait()
					}
					result, _ := s.Snapshot(a.ID)
					if calls.Load() != 1 || (leases.Load() == 1) != periodic || result.LastAttempt.Status != "success" || result.Usage == nil || !result.Persisted || result.RefreshState != "coolingDown" {
						t.Fatal("manual or periodic work did not finish and persist once", result.LastAttempt.Status)
					}
					restored, err := New(filepath.Dir(s.disk.Root), s.provider)
					if err != nil {
						t.Fatal(err)
					}
					if settings := restored.Settings(); settings.Enabled != enabled || settings.Automatic != automatic {
						t.Fatal("explicit work changed settings")
					}
					if saved, _ := restored.Snapshot(a.ID); saved.Usage == nil || saved.LastAttempt.Status != "success" {
						t.Fatal("restart lost result")
					}
				})
			}
		}
	}
}

func TestInsightManualModeMixedSelectionAndAllRespectEligibility(t *testing.T) {
	credential := "credential:" + strings.Repeat("c", 64)
	accounts := []Account{
		{ID: "one", Revision: "v1", CanQuery: true},
		{ID: credential, Revision: "g1", CanQuery: true},
		{ID: "busy", Revision: "v1", Reason: "busy"},
		{ID: "blocked", Revision: "v1", CanQuery: true},
		{ID: "cooling", Revision: "v1", CanQuery: true},
	}
	s := newRefreshAllQueueFixture(t, accounts)
	s.settings = DefaultSettings()
	s.settings.ExcludedAccountIDs = []string{"one", credential}
	now := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	end := now.Add(time.Minute)
	s.snapshots["blocked"] = storedSnapshot{AccountRevision: "v1", BlockedCode: "authorization_expired", BlockedReason: "expired"}
	s.snapshots["cooling"] = storedSnapshot{AccountRevision: "v1", Snapshot: Snapshot{NextAllowedAt: &end}}
	if _, err := s.RefreshExpected([]string{"one", credential}, map[string]string{credential: "g0"}); !errors.Is(err, ErrAuthorizationChanged) || len(s.pending) != 0 {
		t.Fatal("stale authorization admitted partial work", err)
	}
	r, err := s.RefreshExpected([]string{credential, credential, "busy", "blocked", "cooling"}, map[string]string{credential: "g1"})
	if err != nil || !slices.Equal(r.Accepted, []string{credential}) || len(r.Skipped) != 3 {
		t.Fatal("batch did not distinguish eligibility and exclusions", err)
	}
	all, err := s.RefreshAll()
	if err != nil || !slices.Equal(all.Accepted, []string{"one"}) || !slices.Equal(all.Merged, []string{credential}) || len(all.Skipped) != 3 {
		t.Fatal("all query ignored manual eligibility or duplicated a ticket", err)
	}
	if got := s.Status().Refresh; got.CoolingDown != 1 || got.Unavailable != 2 || got.Queued != 2 {
		t.Fatal("receipt and status disagree", got)
	}
	now = end
	if r, err := s.Refresh([]string{"cooling"}); err != nil || len(r.Accepted) != 1 {
		t.Fatal("boundary did not release cooldown", err)
	}
}

func TestInsightManualModeRejectsBrokenPolicyUntilExplicitRepair(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
	}{
		{"definite", errors.New("synthetic disk unavailable")},
		{"uncertain", store.ErrDurabilityUncertain},
		{"lost-write", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := Account{ID: "one", AuthorizationMethod: "chatgpt", Revision: "v1", CanQuery: true}
			s := newRefreshAllQueueFixture(t, []Account{a})
			s.settings = DefaultSettings()
			write := s.persist
			s.persist = func(context.Context, string, any) error { return tc.failure }
			c := s.Settings()
			c.Enabled = true
			failed, err := s.Update(t.Context(), c)
			if err == nil || failed.PersistenceWarning == "" {
				t.Fatal("fixture did not enter persistence failure")
			}
			if r, err := s.RefreshAll(); !errors.Is(err, ErrDisabled) || r.QueryID != "" || len(s.pending) != 0 {
				t.Fatal("failed settings allowed collection", err)
			}
			if snap, _ := s.Snapshot(a.ID); snap.CanQuery || snap.UnavailableReason == "" || s.Status().Refresh.Unavailable != 1 {
				t.Fatal("fault did not close manual admission")
			}
			s.persist = write
			failed.Enabled = false
			if _, err := s.Update(t.Context(), failed); err != nil {
				t.Fatal(err)
			}
			if r, err := s.RefreshAll(); err != nil || len(r.Accepted) != 1 {
				t.Fatal("repair could not resume a manual query", err)
			}
		})
	}
}

func TestInsightManualModeDeadlineIsNotUserCancellation(t *testing.T) {
	s, f := newFixture(t)
	f.query = func(ctx context.Context) protocol.InsightResult { <-ctx.Done(); return protocol.InsightResult{} }
	s.mu.Lock()
	s.budget = 25 * time.Millisecond
	s.mu.Unlock()
	if _, err := s.Refresh([]string{"synthetic"}); err != nil {
		t.Fatal(err)
	}
	result := waitResult(t, s, "failed")
	if result.LastAttempt.ErrorCode != "query_timeout" || result.Persisted || f.calls.Load() != 1 {
		t.Fatal("timeout treated as disabled or cancelled", result.LastAttempt)
	}
}
