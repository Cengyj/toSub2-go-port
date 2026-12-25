package accountinsight

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/protocol"
)

func noRetainedAccounts() ([]string, error) { return nil, nil }

func TestInsightProviderRequiresBothInventoriesBeforeCleanup(t *testing.T) {
	s := newCleanupService(t, Provider{ListAccounts: func() ([]Account, error) { return nil, nil },
		ListRetainedIDs: noRetainedAccounts})
	writeCleanupSnapshot(t, s, "recoverable")
	for _, missing := range []string{"active", "retained"} {
		provider := s.provider
		if missing == "active" {
			provider.ListAccounts = nil
		} else {
			provider.ListRetainedIDs = nil
		}
		if _, err := New(filepath.Dir(s.disk.Root), provider); err == nil {
			t.Fatal("accepted missing inventory", missing)
		}
		if _, err := os.Stat(s.disk.Path(snapshotFile("recoverable"))); err != nil {
			t.Fatal("missing inventory permitted startup cleanup", err)
		}
	}
}

func TestInsightSettingsReceiptIndependentOfInventoryAvailability(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		name := "disabled"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			account := Account{ID: "one", Revision: "current", CanQuery: true}
			unavailable := true
			provider := Provider{ListRetainedIDs: noRetainedAccounts,
				ListAccounts: func() ([]Account, error) {
					if unavailable {
						return []Account{account}, errors.New("synthetic private details")
					}
					return []Account{account}, nil
				},
				Acquire: func(context.Context, string) (*Lease, error) {
					t.Fatal("settings or status checks started a query")
					return nil, nil
				},
			}
			s, err := New(root, provider)
			if err != nil {
				t.Fatal(err)
			}
			next := DefaultSettings()
			next.Enabled, next.Automatic, next.IntervalMinutes = enabled, false, 9
			next.ExcludedAccountIDs = []string{"other"}
			receipt, err := s.Update(t.Context(), next)
			if err != nil {
				t.Fatal(err)
			}
			if len(receipt.ExcludedAccountIDs) != 1 || receipt.ExcludedAccountIDs[0] != "other" {
				t.Fatal("receipt lost the configured exclusion")
			}
			receipt.ExcludedAccountIDs[0] = "changed-by-client"
			if active := s.Settings(); len(active.ExcludedAccountIDs) != 1 || active.ExcludedAccountIDs[0] != "other" {
				t.Fatal("mutating the receipt changed the service's exclusion set")
			}
			var disk Settings
			if err := s.read("settings.json", &disk); err != nil || disk.Revision != 1 || disk.Enabled != enabled || disk.Automatic || disk.IntervalMinutes != 9 || disk.PersistenceWarning != "" {
				t.Fatal("contents of the saved policy differ from the submitted settings", err)
			}
			if err := s.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			restored, err := New(root, provider)
			if err != nil {
				t.Fatal(err)
			}
			restored.ctx, restored.cancel = context.WithCancel(t.Context())
			t.Cleanup(restored.cancel)
			for _, current := range []Settings{receipt, restored.Settings()} {
				if current.PersistenceWarning != "" || current.Revision != 1 || current.Enabled != enabled || current.Automatic || current.IntervalMinutes != 9 {
					t.Error("a confirmed write or restart inherited an inventory failure as a settings persistence error")
				}
			}
			if status := restored.Status(); status.RefreshAvailable || status.LastError != ErrAccountsUnavailable.Error() || status.Enabled != enabled {
				t.Fatal("status hid the sanitized inventory failure or changed the feature switch")
			}
			if result, err := restored.RefreshAll(); !errors.Is(err, ErrAccountsUnavailable) || len(result.Accepted) != 0 {
				t.Fatal("an unavailable or partial inventory admitted global work", err)
			}
			unavailable = false
			if status := restored.Status(); !status.RefreshAvailable || status.LastError != "" {
				t.Fatal("status did not recover independently of the saved policy")
			}
			result, err := restored.RefreshAll()
			if err != nil || len(result.Accepted) != 1 || result.Accepted[0] != account.ID || restored.Settings().Enabled != enabled {
				t.Fatal("manual refresh did not recover independently of the saved timer switch", err)
			}
		})
	}
}

func TestInsightSettingsAndCleanupKeepIndependentWarnings(t *testing.T) {
	s := newCleanupService(t, Provider{ListRetainedIDs: noRetainedAccounts, ListAccounts: func() ([]Account, error) { return nil, nil }})
	writeCleanupSnapshot(t, s, "orphan")
	if err := s.pruneDeleted(t.Context(), func(string) error { return errors.New("synthetic cleanup fault") }); !errors.Is(err, ErrCacheCleanup) {
		t.Fatal("cleanup fault was not exercised", err)
	}
	if s.Settings().PersistenceWarning != "" || s.Status().LastError != ErrCacheCleanup.Error() {
		t.Error("a cleanup failure was reported as a settings failure")
	}
	original := s.persist
	s.persist = func(context.Context, string, any) error { return errors.New("synthetic settings fault") }
	failed, err := s.Update(t.Context(), DefaultSettings())
	status := s.Status()
	if !errors.Is(err, ErrPersistence) || failed.PersistenceWarning == "" || strings.Contains(failed.PersistenceWarning, ErrCacheCleanup.Error()) ||
		!strings.Contains(status.LastError, failed.PersistenceWarning) || !strings.Contains(status.LastError, ErrCacheCleanup.Error()) {
		t.Error("simultaneous cleanup and settings warnings were not preserved independently")
	}
	s.persist = original
	saved, err := s.Update(t.Context(), DefaultSettings())
	if err != nil || saved.PersistenceWarning != "" || s.Status().LastError != ErrCacheCleanup.Error() {
		t.Error("settings retry erased an unresolved cleanup warning", err)
	}
	if err := s.PruneDeleted(t.Context()); err != nil || s.Status().LastError != "" {
		t.Fatal("successful cleanup retained its warning", err)
	}
}

func TestInsightInventoryFailurePreservesStartupHistoryAndRecoversWithoutRestart(t *testing.T) {
	root := t.TempDir()
	a := Account{ID: "credential:" + strings.Repeat("a", 64), Revision: "grant-one", AuthorizationMethod: "chatgpt", CanQuery: true}
	var unavailable atomic.Bool
	p := Provider{ListRetainedIDs: noRetainedAccounts,
		ListAccounts: func() ([]Account, error) {
			if unavailable.Load() {
				return []Account{a}, errors.New("synthetic private provider diagnostic")
			}
			return []Account{a}, nil
		},
		Acquire: func(context.Context, string) (*Lease, error) {
			t.Error("history reads must not acquire a grant")
			return nil, nil
		},
	}
	initial, err := New(root, p)
	if err != nil {
		t.Fatal(err)
	}
	row := cleanupSnapshot(a.ID)
	row.AccountRevision = a.Revision
	next := time.Now().UTC().Add(time.Hour)
	row.Snapshot.NextAllowedAt, row.Snapshot.NextCheckAt = &next, &next
	row.Snapshot.Persisted = true
	if err := initial.disk.WriteJSON(t.Context(), snapshotFile(a.ID), row); err != nil {
		t.Fatal(err)
	}
	writeCleanupSnapshot(t, initial, "old-removed-account")
	want, err := os.ReadFile(initial.disk.Path(snapshotFile(a.ID)))
	if err != nil {
		t.Fatal(err)
	}
	unavailable.Store(true)
	s, err := New(root, p)
	if err != nil {
		t.Fatal("temporary inventory failure prevented service recovery", err)
	}
	s.ctx, s.cancel = context.WithCancel(t.Context())
	t.Cleanup(s.cancel)
	s.settings.Enabled, s.settings.Automatic = true, false
	for _, refresh := range []func() (Receipt, error){func() (Receipt, error) { return s.Refresh([]string{a.ID}) }, s.RefreshAll} {
		if receipt, err := refresh(); !errors.Is(err, ErrAccountsUnavailable) || receipt.QueryID != "" || len(receipt.Accepted) != 0 || len(s.flights) != 0 {
			t.Fatal("failed or partial inventory admitted a query", err)
		}
	}
	got, ok, err := s.SnapshotWithError(a.ID)
	if !ok || !errors.Is(err, ErrAccountsUnavailable) || got.Usage == nil || !got.Stale || got.CanQuery || got.Automatic || got.AuthorizationRevision != a.Revision {
		t.Fatal("startup inventory outage hid or promoted cached history", err)
	}
	status, err := s.StatusForSelectionWithError([]string{a.ID})
	if !errors.Is(err, ErrAccountsUnavailable) || status.Selection != nil || status.RefreshAvailable || status.Refresh.Total != 0 || !strings.Contains(status.LastError, ErrAccountsUnavailable.Error()) || strings.Contains(status.LastError, "private") {
		t.Fatal("inventory failure became empty or eligible status", err)
	}
	if err := s.PruneDeleted(t.Context()); !errors.Is(err, ErrAccountsUnavailable) {
		t.Fatal("failed inventory permitted pruning", err)
	}
	if err := s.PurgeAccountIDs(t.Context(), []string{"old-removed-account"}); !errors.Is(err, ErrAccountsUnavailable) {
		t.Fatal("failed inventory permitted permanent cleanup", err)
	}
	retained, err := os.ReadFile(s.disk.Path(snapshotFile(a.ID)))
	if err != nil || !bytes.Equal(want, retained) {
		t.Fatal("outage changed historical bytes", err)
	}
	if _, err := os.Stat(s.disk.Path(snapshotFile("old-removed-account"))); err != nil {
		t.Fatal("startup deleted an unverified orphan", err)
	}
	unavailable.Store(false)
	got, ok, err = s.SnapshotWithError(a.ID)
	if err != nil || !ok || got.Usage == nil || got.NextAllowedAt == nil || !got.NextAllowedAt.Equal(next) || got.RefreshState != "coolingDown" {
		t.Fatal("restored inventory lost history or cooldown", err)
	}
	if receipt, err := s.Refresh([]string{a.ID}); err != nil || len(receipt.Accepted) != 0 || len(receipt.Skipped) != 1 {
		t.Fatal("outage reset cooldown", err)
	}
	if err := s.PruneDeleted(t.Context()); err != nil {
		t.Fatal("cleanup did not recover", err)
	}
	if _, err := os.Stat(s.disk.Path(snapshotFile("old-removed-account"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("confirmed orphan was not cleaned", err)
	}

}

func TestInsightRetentionFailureNeverTreatsTombstoneAsDeleted(t *testing.T) {
	var unavailable atomic.Bool
	p := Provider{ListAccounts: func() ([]Account, error) { return nil, nil },
		ListRetainedIDs: func() ([]string, error) {
			if unavailable.Load() {
				return nil, errors.New("synthetic retention failure")
			}
			return []string{"credential-tombstone"}, nil
		},
		Acquire: func(context.Context, string) (*Lease, error) { return nil, errors.New("unused") },
	}
	root := t.TempDir()
	s, err := New(root, p)
	if err != nil {
		t.Fatal(err)
	}
	writeCleanupSnapshot(t, s, "credential-tombstone")
	unavailable.Store(true)
	restored, err := New(root, p)
	if err != nil {
		t.Fatal(err)
	}
	if restored.snapshots["credential-tombstone"].Snapshot.Usage == nil {
		t.Fatal("retention outage lost recoverable history")
	}
	if err := restored.PruneDeleted(t.Context()); !errors.Is(err, ErrAccountsUnavailable) {
		t.Fatal("unavailable retention list did not stop cleanup", err)
	}
	if _, err := os.Stat(s.disk.Path(snapshotFile("credential-tombstone"))); err != nil {
		t.Fatal("retention outage removed history", err)
	}
	unavailable.Store(false)
	if err := restored.PruneDeleted(t.Context()); err != nil {
		t.Fatal(err)
	}
	if restored.snapshots["credential-tombstone"].Snapshot.Usage == nil {
		t.Fatal("retained identity lost after retention recovered")
	}
}

func TestInsightCleanupRechecksLookupErrorsBeforeDeleting(t *testing.T) {
	s := newCleanupService(t, Provider{ListRetainedIDs: noRetainedAccounts, ListAccounts: func() ([]Account, error) { return nil, nil },
		LookupAccount: func(string) (Account, bool, error) {
			return Account{}, false, errors.New("synthetic incomplete lookup")
		},
	})
	writeCleanupSnapshot(t, s, "unverified")
	s.snapshots["unverified"] = cleanupSnapshot("unverified")
	for _, cleanup := range []func() error{func() error { return s.PruneDeleted(t.Context()) }, func() error { return s.PurgeAccountIDs(t.Context(), []string{"unverified"}) }} {
		if err := cleanup(); !errors.Is(err, ErrAccountsUnavailable) {
			t.Fatal("unverified absence authorized cleanup", err)
		}
		if _, err := os.Stat(s.disk.Path(snapshotFile("unverified"))); err != nil || s.snapshots["unverified"].Snapshot.Usage == nil {
			t.Fatal("lookup error deleted cached history", err)
		}
	}
}

func TestInsightCurrentnessFailurePreservesPriorObservation(t *testing.T) {
	for _, phase := range []string{"before-acquire", "before-commit"} {
		t.Run(phase, func(t *testing.T) {
			a := Account{ID: "scoped", Revision: "synthetic-v1", CanQuery: true}
			s := newRefreshAllQueueFixture(t, []Account{a})
			var lookupFailed atomic.Bool
			var acquired, queries atomic.Int32
			s.provider.LookupAccount = func(id string) (Account, bool, error) {
				if lookupFailed.Load() {
					return Account{}, false, errors.New("synthetic lookup failure")
				}
				return a, id == a.ID, nil
			}
			s.provider.Acquire = func(ctx context.Context, _ string) (*Lease, error) {
				acquired.Add(1)
				return &Lease{Context: ctx, Validate: ctx.Err, Release: func() {}, AuthorizationRevision: a.Revision,
					Query: func(context.Context, protocol.InsightsOptions) protocol.InsightResult {
						queries.Add(1)
						lookupFailed.Store(true)
						return protocol.InsightResult{Usage: &protocol.InsightUsage{Source: "must-not-publish"}}
					}}, nil
			}
			row := cleanupSnapshot(a.ID)
			s.snapshots[a.ID] = row
			if err := s.disk.WriteJSON(t.Context(), snapshotFile(a.ID), row); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(s.disk.Path(snapshotFile(a.ID)))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Refresh([]string{a.ID}); err != nil {
				t.Fatal(err)
			}
			if phase == "before-acquire" {
				lookupFailed.Store(true)
			}
			s.dispatch()
			s.wg.Wait()
			after, err := os.ReadFile(s.disk.Path(snapshotFile(a.ID)))
			got, ok, lookupErr := s.SnapshotWithError(a.ID)
			if err != nil || !bytes.Equal(before, after) || !ok || !errors.Is(lookupErr, ErrAccountsUnavailable) || got.Usage == nil || got.Usage.Source != "synthetic" || got.LastAttempt.ErrorCode != "accounts_unavailable" {
				t.Fatal("unverified currentness replaced historical observations", err)
			}
			if phase == "before-acquire" && (acquired.Load() != 0 || queries.Load() != 0) {
				t.Fatal("unverified identity reached grant/network admission")
			}
		})
	}
}

func TestInsightExpectedRevisionRejectsWholeSelectionAndLateLease(t *testing.T) {
	a := Account{ID: "credential:" + strings.Repeat("b", 64), Revision: "current", CanQuery: true}
	b := Account{ID: "normal-account", Revision: "account-one", CanQuery: true}
	s := newRefreshAllQueueFixture(t, []Account{a, b})
	if receipt, err := s.RefreshExpected([]string{b.ID, a.ID}, map[string]string{a.ID: "old"}); !errors.Is(err, ErrAuthorizationChanged) || receipt.QueryID != "" || len(s.pending) != 0 {
		t.Fatal("stale mixed selection partially queued", err)
	}
	var queries, releases, fullReads atomic.Int32
	s.provider.ListAccounts = func() ([]Account, error) { fullReads.Add(1); return []Account{a, b}, nil }
	s.provider.LookupAccount = func(id string) (Account, bool, error) {
		if id == a.ID {
			return a, true, nil
		}
		return b, id == b.ID, nil
	}
	s.provider.Acquire = func(ctx context.Context, _ string) (*Lease, error) {
		return &Lease{Context: ctx, AuthorizationRevision: "replaced-during-acquire", Validate: ctx.Err, Release: func() { releases.Add(1) },
			Query: func(context.Context, protocol.InsightsOptions) protocol.InsightResult {
				queries.Add(1)
				return protocol.InsightResult{}
			}}, nil
	}
	receipt, err := s.RefreshExpected([]string{a.ID}, map[string]string{a.ID: a.Revision})
	if err != nil || len(receipt.Accepted) != 1 {
		t.Fatal(err)
	}
	before := fullReads.Load()
	if cancelled, err := s.CancelExpected(a.ID, "old", receipt.QueryID); cancelled || !errors.Is(err, ErrAuthorizationChanged) {
		t.Fatal("stale cancel affected current queue", err)
	}
	s.dispatch()
	s.wg.Wait()
	if queries.Load() != 0 || releases.Load() != 1 || fullReads.Load() != before {
		t.Fatal("late acquired revision reached network or rescanned inventory")
	}
	got, ok, err := s.SnapshotWithError(a.ID)
	if err != nil || !ok || got.AuthorizationRevision != a.Revision || got.LastAttempt.Status != "cancelled" {
		t.Fatal("revision-bound snapshot not preserved", err)
	}
}

func TestInsightOwnerChangeDoesNotReuseEqualGrantRevision(t *testing.T) {
	for _, when := range []string{"admission", "queued", "acquiring", "unchanged"} {
		t.Run(when, func(t *testing.T) {
			a := Account{ID: "reused", Revision: "unchanged", AccountVersion: "first", CanQuery: true}
			accounts := []Account{a}
			s := newRefreshAllQueueFixture(t, accounts)
			var calls, releases atomic.Int32
			s.provider.Acquire = func(ctx context.Context, id string) (*Lease, error) {
				version := a.AccountVersion
				if when == "acquiring" {
					version = "second"
				}
				return &Lease{Context: ctx, AccountVersion: version, AuthorizationRevision: a.Revision, Validate: ctx.Err,
					Release: func() { releases.Add(1) }, Query: func(context.Context, protocol.InsightsOptions) protocol.InsightResult {
						calls.Add(1)
						return protocol.InsightResult{}
					}}, nil
			}
			if when == "admission" {
				accounts[0].AccountVersion = "second"
			}
			r, err := s.RefreshSelection([]string{a.ID}, map[string]string{a.ID: a.AccountVersion}, map[string]string{a.ID: a.Revision})
			if when == "admission" {
				if !errors.Is(err, ErrAuthorizationChanged) || r.QueryID != "" || len(s.pending) > 0 {
					t.Fatal("accepted changed account", err)
				}
			} else if err != nil || len(r.Accepted) != 1 {
				t.Fatal("original selection not accepted", err)
			}
			if when == "queued" {
				accounts[0].AccountVersion = "second"
			}
			s.dispatch()
			s.wg.Wait()
			wantCalls, wantReleases := int32(0), int32(0)
			if when == "acquiring" || when == "unchanged" {
				wantReleases = 1
			}
			if when == "unchanged" {
				wantCalls = 1
			}
			if calls.Load() != wantCalls || releases.Load() != wantReleases || len(s.flights) != 0 {
				t.Fatalf("calls=%d releases=%d flights=%d", calls.Load(), releases.Load(), len(s.flights))
			}
		})
	}
}

func TestInsightExplicitSelectionIgnoresUnrelatedInventoryFailure(t *testing.T) {
	a := Account{ID: "independent-account", Revision: "one", CanQuery: true}
	s := newRefreshAllQueueFixture(t, []Account{a})
	var listCalls atomic.Int32
	s.provider.ListAccounts = func() ([]Account, error) {
		listCalls.Add(1)
		return nil, errors.New("another credential is unreadable")
	}
	s.provider.LookupAccount = func(id string) (Account, bool, error) {
		if id == a.ID {
			return a, true, nil
		}
		return Account{}, false, errors.New("selected credential is unreadable")
	}
	receipt, err := s.RefreshExpected([]string{a.ID}, map[string]string{a.ID: a.Revision})
	if err != nil || len(receipt.Accepted) != 1 {
		t.Fatal("unrelated credential disabled account admission", err)
	}
	rows, _, err := s.SnapshotsWithError([]string{a.ID})
	if err != nil || rows[a.ID].RefreshState != "queued" || listCalls.Load() != 0 {
		t.Fatal("explicit snapshots required the unrelated inventory", err)
	}
	if receipt, err := s.RefreshExpected([]string{a.ID, "broken-credential"}, nil); !errors.Is(err, ErrAccountsUnavailable) || len(receipt.Merged) != 0 || len(s.pending) != 1 {
		t.Fatal("partial selected inventory produced a successful receipt", err)
	}
	if _, err := s.RefreshAll(); !errors.Is(err, ErrAccountsUnavailable) || listCalls.Load() != 1 {
		t.Fatal("all-account request ignored incomplete inventory", err)
	}
}

func TestInsightStatusDistinguishesUnknownGlobalInventoryAndVerifiedSelection(t *testing.T) {
	a := Account{ID: "healthy-account", Revision: "one", CanQuery: true}
	s := newRefreshAllQueueFixture(t, []Account{a})
	var failed atomic.Bool
	failed.Store(true)
	s.provider.ListAccounts = func() ([]Account, error) {
		if failed.Load() {
			return []Account{a}, errors.New("synthetic private inventory failure")
		}
		return []Account{a}, nil
	}
	s.provider.LookupAccount = func(id string) (Account, bool, error) {
		if id == a.ID {
			return a, true, nil
		}
		return Account{}, false, errors.New("synthetic private selected failure")
	}
	row := cleanupSnapshot(a.ID)
	row.AccountRevision = a.Revision
	s.snapshots[a.ID] = row
	global, err := s.StatusWithError()
	if err != nil || global.RefreshAvailable || global.NextCheckAt != nil || global.Refresh.Total != 0 || global.Counts != (Counts{}) || global.Selection != nil || global.LastError != ErrAccountsUnavailable.Error() {
		t.Fatalf("global inventory outage was not explicitly unknown: %+v %v", global, err)
	}
	selected, err := s.StatusForSelectionWithError([]string{a.ID, a.ID})
	if err != nil || selected.RefreshAvailable || selected.Selection == nil || selected.Selection.Total != 1 || selected.Selection.Eligible != 1 || selected.Counts != (Counts{}) {
		t.Fatalf("verified selected account depended on broken global inventory: %+v %v", selected, err)
	}
	broken, err := s.StatusForSelectionWithError([]string{a.ID, "broken-selected"})
	if !errors.Is(err, ErrAccountsUnavailable) || broken.Selection != nil || broken.RefreshAvailable {
		t.Fatal("partial selection became a successful availability response", err)
	}
	failed.Store(false)
	recovered, err := s.StatusForSelectionWithError([]string{a.ID})
	if err != nil || !recovered.RefreshAvailable || recovered.Refresh.Total != 1 || recovered.Counts.Success != 1 || recovered.Selection.Eligible != 1 || recovered.LastError != "" {
		t.Fatalf("global status did not recover without restart: %+v %v", recovered, err)
	}
}

func TestInsightSnapshotProjectsOldFlightRevisionForExactCancellation(t *testing.T) {
	a := Account{ID: "credential:" + strings.Repeat("f", 64), Revision: "old-grant", CanQuery: true}
	s := newRefreshAllQueueFixture(t, []Account{a})
	s.provider.LookupAccount = func(id string) (Account, bool, error) { return a, id == a.ID, nil }
	receipt, err := s.RefreshExpected([]string{a.ID}, map[string]string{a.ID: a.Revision})
	if err != nil || len(receipt.Accepted) != 1 {
		t.Fatal(err)
	}
	a.Revision = "new-grant"
	snapshot, ok, err := s.SnapshotWithError(a.ID)
	if err != nil || !ok || snapshot.AuthorizationRevision != a.Revision || snapshot.FlightAuthorizationRevision != "old-grant" || snapshot.LastAttempt.QueryID != receipt.QueryID || snapshot.LastAttempt.Status != "never" || snapshot.RefreshState != "queued" {
		t.Fatalf("old flight lost its exact cancellation identity: %+v %v", snapshot, err)
	}
	if cancelled, err := s.CancelExpected(a.ID, snapshot.AuthorizationRevision, snapshot.LastAttempt.QueryID); cancelled || !errors.Is(err, ErrAuthorizationChanged) {
		t.Fatal("new grant cancelled old work without matching ownership", err)
	}
	if cancelled, err := s.CancelExpected(a.ID, snapshot.FlightAuthorizationRevision, snapshot.LastAttempt.QueryID); !cancelled || err != nil {
		t.Fatal("exact displayed flight was not cancellable", err)
	}
	snapshot, _, _ = s.SnapshotWithError(a.ID)
	if snapshot.FlightAuthorizationRevision != "" || snapshot.RefreshState != "eligible" {
		t.Fatal("completed ownership leaked into the new grant projection")
	}
}

func TestInsightMissingLeaseRevisionNeverDispatches(t *testing.T) {
	for _, a := range []Account{
		{ID: "account", AccountVersion: "owner", AuthorizationMethod: "chatgpt", Revision: "current", CanQuery: true},
		{ID: "credential:" + strings.Repeat("a", 64), AuthorizationMethod: "chatgpt", Revision: "current", CanQuery: true},
	} {
		t.Run(a.ID, func(t *testing.T) {
			s := newRefreshAllQueueFixture(t, []Account{a})
			var queries, releases atomic.Int32
			s.provider.Acquire = func(ctx context.Context, _ string) (*Lease, error) {
				return &Lease{Context: ctx, AccountVersion: a.AccountVersion, Validate: ctx.Err,
					Release: func() { releases.Add(1) },
					Query: func(context.Context, protocol.InsightsOptions) protocol.InsightResult {
						queries.Add(1)
						return protocol.InsightResult{}
					}}, nil
			}
			if receipt, err := s.RefreshAll(); err != nil || len(receipt.Accepted) != 1 {
				t.Fatal("the current account did not enter the queue", err)
			}
			s.dispatch()
			s.wg.Wait()
			snapshot, _ := s.Snapshot(a.ID)
			if releases.Load() != 1 || queries.Load() != 0 || snapshot.LastAttempt.Status != "cancelled" ||
				snapshot.LastAttempt.ErrorCode != "cancelled" || snapshot.Persisted || snapshot.Usage != nil {
				t.Fatal("an unbound lease was used or retained", snapshot.LastAttempt.Status, snapshot.LastAttempt.ErrorCode)
			}
		})
	}
}
