package accountquality

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/modelprobe"
)

func TestLookupIsolatesAccountOperationsFromInventoryDirectoryFailure(t *testing.T) {
	id := "credential:" + strings.Repeat("c", 64)
	s, f, listingFailure, retentionFailure, _ := newCheckedFixture(t, []Account{{ID: "a", Key: "same-email", Revision: "account-g1", CanCheck: true}, {ID: id, Key: id, Revision: "credential-g1", CanCheck: true}})
	var lookups, retentionReads atomic.Int32
	s.provider.LookupAccount = func(selected string) (Account, bool, error) {
		lookups.Add(1)
		if selected == id {
			return Account{}, false, errors.New("synthetic inventory item failure")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, account := range f.accounts {
			if account.ID == selected {
				return account, true, nil
			}
		}
		return Account{}, false, nil
	}
	s.provider.ListRetainedIDs = func() ([]string, error) {
		retentionReads.Add(1)
		return nil, ErrAccountsUnavailable
	}
	listingFailure.Store(true)
	retentionFailure.Store(true)
	if _, err := s.Refresh(t.Context(), nil, true); !errors.Is(err, ErrAccountsUnavailable) {
		t.Fatal("all-mode ignored incomplete inventory", err)
	}
	if err := s.PurgeAccountIDs(t.Context(), []string{"a"}); !errors.Is(err, ErrAccountsUnavailable) {
		t.Fatal("purge used partial identity evidence", err)
	}
	if receipt, err := s.Refresh(t.Context(), []string{"a"}, false); err != nil || len(receipt.Accepted) != 1 {
		t.Fatal("verified account blocked by unrelated inventory damage", receipt, err)
	}
	idle(t, s)
	rows, _, err := s.SnapshotsChecked([]string{"a"})
	if err != nil || rows["a"].LastAttempt.Status != "success" || len(rows["a"].ProbeHistory) != 1 || f.calls.Load() != 1 || lookups.Load() == 0 || retentionReads.Load() != 0 {
		t.Fatal("selected current account did not remain independent", err)
	}
	if _, _, err := s.SnapshotsChecked([]string{id}); !errors.Is(err, ErrAccountsUnavailable) {
		t.Fatal("broken credential was mistaken for missing", err)
	}
	if receipt, err := s.RefreshWithAuthorizations(t.Context(), []string{"a", id}, false, nil, map[string]string{id: "credential-g1"}); !errors.Is(err, ErrAccountsUnavailable) || len(receipt.Accepted) != 0 {
		t.Fatal("mixed incomplete selection partially admitted", receipt, err)
	}
	if f.calls.Load() != 1 {
		t.Fatal("rejected credential reached transport")
	}
	// An explicit retained-owner lookup can expose read-only history even
	// when the independent inventory retention directory cannot be read.
	f.mu.Lock()
	f.accounts = nil
	f.mu.Unlock()
	s.provider.IsRetained = func(selected string) (bool, error) { return selected == "a", nil }
	rows, _, err = s.SnapshotsChecked([]string{"a"})
	if err != nil || rows["a"].CanCheck || rows["a"].AuthorizationAvailable || len(rows["a"].ProbeHistory) != 1 || retentionReads.Load() != 0 {
		t.Fatal("independently retained account history lost", err)
	}
}

func TestQualifiedSubjectsKeepSeparateProbeHistories(t *testing.T) {
	raw := strings.Repeat("d", 64)
	first, second := "credential:"+raw, "credential:"+strings.Repeat("e", 64)
	s, f, failure, retentionFailure, root := newCheckedFixture(t, []Account{{ID: raw, Key: "same-email", Revision: "account-g1", CanCheck: true}, {ID: first, Key: first, Revision: "workspace-one-g1", CanCheck: true}, {ID: second, Key: second, Revision: "workspace-two-g1", CanCheck: true}})
	if receipt, err := s.Refresh(t.Context(), nil, true); err != nil || len(receipt.Accepted) != 3 || len(receipt.Merged) != 0 {
		t.Fatal("subject domains merged", receipt, err)
	}
	idle(t, s)
	if f.calls.Load() != 3 || f.released.Load() != 3 {
		t.Fatal("qualified subjects did not execute independently")
	}
	restored, err := New(root, checkedProvider(f, failure, retentionFailure))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close(context.Background())
	rows, _, err := restored.SnapshotsChecked([]string{raw, first, second})
	if err != nil || len(rows) != 3 {
		t.Fatal("qualified history did not restore", err)
	}
	seen := map[string]bool{}
	for _, id := range []string{raw, first, second} {
		row := rows[id]
		if row.LastResult == nil || row.LastAttempt.Status != "success" || len(row.ProbeHistory) != 1 || row.AuthorizationRevision != row.ResultAuthorizationRevision || seen[row.ProbeHistory[0].ID] {
			t.Fatal("probe cache or history crossed subject boundaries", row)
		}
		seen[row.ProbeHistory[0].ID] = true
	}
}

func TestProviderCurrentnessRecheckedAfterRunningMarkerBeforeTransport(t *testing.T) {
	s, f, failure, _, _ := newCheckedFixture(t, []Account{{ID: "a", Key: "a", Revision: "g1", CanCheck: true}})
	write := s.persist
	s.persist = func(ctx context.Context, name string, value any) error {
		if err := write(ctx, name, value); err != nil {
			return err
		}
		if row, ok := value.(storedRow); ok && row.Snapshot.LastAttempt.Status == "running" {
			failure.Store(true)
		}
		return nil
	}
	var calls atomic.Int32
	f.mu.Lock()
	f.probe = func(ctx context.Context, opts modelprobe.Options) (modelprobe.Result, error) {
		calls.Add(1)
		return good(ctx, opts)
	}
	f.mu.Unlock()
	if _, err := s.Refresh(t.Context(), []string{"a"}, false); err != nil {
		t.Fatal(err)
	}
	idle(t, s)
	failure.Store(false)
	rows, _, err := s.SnapshotsChecked([]string{"a"})
	if err != nil || calls.Load() != 0 || rows["a"].LastAttempt.ErrorCode != "accounts_unavailable" || len(rows["a"].ProbeHistory) != 0 {
		t.Fatal("transport started after directory became unverified", err)
	}
}

func TestLegacyFailedAttemptCannotBindRetainedResultToNewGrant(t *testing.T) {
	s, f, failure, retentionFailure, root := newCheckedFixture(t, []Account{{ID: "a", Key: "a", Revision: "g2", CanCheck: true}})
	settings, err := s.Settings()
	if err != nil {
		t.Fatal(err)
	}
	result := resultFor(options(settings), 1)
	legacy := storedRow{SchemaVersion: 1, AccountRevision: "g2", IdentityHash: "old-observation", OptionsHash: optionsHash(settings), Snapshot: Snapshot{ID: "a", LastResult: &result, LastAttempt: Attempt{Status: "failed", ErrorCode: "unauthorized"}}}
	if err := s.persist(t.Context(), snapshotFile("a"), legacy); err != nil {
		t.Fatal(err)
	}
	restored, err := New(root, checkedProvider(f, failure, retentionFailure))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close(context.Background())
	rows, _, err := restored.SnapshotsChecked([]string{"a"})
	row := rows["a"]
	if err != nil || row.LastResult == nil || !row.Stale || row.StaleReason != "authorization_changed" || row.ResultAuthorizationRevision != "" || row.AuthorizationRevision != "g2" {
		t.Fatal("ambiguous legacy attempt relabelled an old result as current", err)
	}
}
