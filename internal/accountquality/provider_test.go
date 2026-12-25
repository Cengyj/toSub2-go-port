package accountquality

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/modelprobe"
)

func checkedProvider(f *fixture, accountFailure, retentionFailure *atomic.Bool) Provider {
	p := fixtureProvider(f)
	accounts, retained := p.ListAccounts, p.ListRetainedIDs
	p.ListAccounts = func() ([]Account, error) {
		rows, err := accounts()
		if accountFailure.Load() {
			// Even a partial result is unusable. Its error is private and must
			// not enter status, public snapshots or persisted observations.
			return rows, errors.New("synthetic-private-directory-failure")
		}
		return rows, err
	}
	p.ListRetainedIDs = func() ([]string, error) {
		ids, err := retained()
		if retentionFailure.Load() {
			return ids, errors.New("synthetic-private-retention-failure")
		}
		return ids, err
	}
	return p
}

func newCheckedFixture(t *testing.T, accounts []Account) (*Service, *fixture, *atomic.Bool, *atomic.Bool, string) {
	t.Helper()
	root := t.TempDir()
	f := &fixture{accounts: accounts, probe: good}
	for _, account := range accounts {
		f.retained = append(f.retained, account.ID)
	}
	accountFailure, retentionFailure := &atomic.Bool{}, &atomic.Bool{}
	s, err := New(root, checkedProvider(f, accountFailure, retentionFailure))
	if err != nil {
		t.Fatal(err)
	}
	enable(t, s, nil)
	s.Start(t.Context())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return s, f, accountFailure, retentionFailure, root
}

func TestProviderDirectoryFailurePreservesHistoryAndRecoversAfterStartup(t *testing.T) {
	for _, kind := range []string{"accounts", "retained"} {
		t.Run(kind, func(t *testing.T) {
			s, f, accountFailure, retentionFailure, root := newCheckedFixture(t, []Account{{ID: "a", Key: "a", Revision: "g1", CanCheck: true}})
			if _, err := s.CheckForUpload(t.Context(), "a", upload("grant-a", good)); err != nil {
				t.Fatal(err)
			}
			before, _, err := s.SnapshotsChecked([]string{"a"})
			if err != nil || len(before["a"].ProbeHistory) != 1 {
				t.Fatal("missing confirmed baseline", err)
			}
			path := filepath.Join(root, directoryName, snapshotFile("a"))
			beforeFile, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			failure := accountFailure
			if kind == "retained" {
				failure = retentionFailure
			}
			failure.Store(true)
			restored, err := New(root, checkedProvider(f, accountFailure, retentionFailure))
			if err != nil {
				t.Fatal("read outage prevented safe service initialization", err)
			}
			defer restored.Close(context.Background())
			if _, _, err := restored.SnapshotsChecked([]string{"a"}); !errors.Is(err, ErrAccountsUnavailable) {
				t.Fatal("directory outage treated as deleted", err)
			}
			afterFile, _ := os.ReadFile(path)
			if string(beforeFile) != string(afterFile) || restored.Status().AccountsAvailable {
				t.Fatal("startup outage changed history or claimed availability")
			}
			failure.Store(false)
			after, _, err := restored.SnapshotsChecked([]string{"a"})
			if err != nil || !reflect.DeepEqual(before["a"].LastResult, after["a"].LastResult) || !reflect.DeepEqual(before["a"].ProbeHistory, after["a"].ProbeHistory) || !reflect.DeepEqual(before["a"].NextAllowedAt, after["a"].NextAllowedAt) || !restored.Status().AccountsAvailable {
				t.Fatal("recovered directory lost durable history/cooldown", err)
			}
			if f.calls.Load() != 0 {
				t.Fatal("reading recovery replayed a probe")
			}
		})
	}
}

func TestProviderDirectoryFailureCannotAdmitPurgeOrDiscardCachedRows(t *testing.T) {
	s, _, failure, _, root := newCheckedFixture(t, []Account{{ID: "a", Key: "a", Revision: "g1", CanCheck: true}})
	if _, err := s.CheckForUpload(t.Context(), "a", upload("grant-a", good)); err != nil {
		t.Fatal(err)
	}
	before, _, _ := s.SnapshotsChecked([]string{"a"})
	path := filepath.Join(root, directoryName, snapshotFile("a"))
	beforeFile, _ := os.ReadFile(path)
	failure.Store(true)
	if _, err := s.Refresh(t.Context(), []string{"a"}, false); !errors.Is(err, ErrAccountsUnavailable) {
		t.Fatal("outage admitted probe", err)
	}
	if decision, err := s.CheckForUpload(t.Context(), "a", upload("grant-a", good)); decision.Allowed || !errors.Is(err, ErrAccountsUnavailable) {
		t.Fatal("outage used cached upload decision", err)
	}
	if err := s.PurgeAccountIDs(t.Context(), []string{"a"}); !errors.Is(err, ErrAccountsUnavailable) {
		t.Fatal("outage permitted destructive purge", err)
	}
	rows, _, err := s.SnapshotsChecked([]string{"a"})
	if !errors.Is(err, ErrAccountsUnavailable) || rows["a"].CanCheck || rows["a"].AuthorizationAvailable || !rows["a"].Stale || rows["a"].StaleReason != "accounts_unavailable" || rows["a"].AuthorizationRevision != "" || !reflect.DeepEqual(before["a"].ProbeHistory, rows["a"].ProbeHistory) {
		t.Fatal("failed listing invented currentness or discarded cached display evidence", err)
	}
	if strings.Contains(s.Status().LastError, "synthetic-private") || strings.Contains(rows["a"].UnavailableReason, "synthetic-private") {
		t.Fatal("provider details leaked")
	}
	afterFile, _ := os.ReadFile(path)
	if string(beforeFile) != string(afterFile) {
		t.Fatal("directory outage changed confirmed disk evidence")
	}
}

func TestProviderFailureDuringCompletionKeepsConfirmedHistoryAfterRestart(t *testing.T) {
	for _, phase := range []string{"response", "terminal-write"} {
		t.Run(phase, func(t *testing.T) {
			s, f, failure, retainedFailure, root := newCheckedFixture(t, []Account{{ID: "a", Key: "a", Revision: "g1", CanCheck: true}})
			if _, err := s.CheckForUpload(t.Context(), "a", upload("grant-a", good)); err != nil {
				t.Fatal(err)
			}
			before, _, _ := s.SnapshotsChecked([]string{"a"})
			if phase == "response" {
				f.mu.Lock()
				f.probe = func(ctx context.Context, opts modelprobe.Options) (modelprobe.Result, error) {
					failure.Store(true)
					return good(ctx, opts)
				}
				f.mu.Unlock()
			} else {
				write := s.persist
				s.persist = func(ctx context.Context, name string, value any) error {
					if err := write(ctx, name, value); err != nil {
						return err
					}
					if row, ok := value.(storedRow); ok && row.Snapshot.LastAttempt.Status == "success" {
						failure.Store(true)
					}
					return nil
				}
			}
			if _, err := s.Refresh(t.Context(), []string{"a"}, false); err != nil {
				t.Fatal(err)
			}
			idle(t, s)
			failure.Store(false)
			after, _, err := s.SnapshotsChecked([]string{"a"})
			if err != nil || after["a"].LastAttempt.Status != "failed" || after["a"].LastAttempt.ErrorCode != "accounts_unavailable" || !reflect.DeepEqual(before["a"].LastResult, after["a"].LastResult) || !reflect.DeepEqual(before["a"].ProbeHistory, after["a"].ProbeHistory) {
				t.Fatal("unverified completion became current or replaced history", err)
			}
			restored, err := New(root, checkedProvider(f, failure, retainedFailure))
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close(context.Background())
			rows, _, err := restored.SnapshotsChecked([]string{"a"})
			if err != nil || rows["a"].LastAttempt.Status == "success" || !reflect.DeepEqual(before["a"].ProbeHistory, rows["a"].ProbeHistory) || f.calls.Load() != 1 {
				t.Fatal("restart restored unverified completion or replayed query", err)
			}
		})
	}
}

func TestProviderFailureDuringManualHistoryCommitRollsBack(t *testing.T) {
	s, _, failure, _, root := newCheckedFixture(t, []Account{{ID: "a", Key: "a", Revision: "g1", CanCheck: true}})
	if _, err := s.CheckForUpload(t.Context(), "a", upload("grant-a", good)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, directoryName, snapshotFile("a"))
	before, _ := os.ReadFile(path)
	write := s.persist
	s.persist = func(ctx context.Context, name string, value any) error {
		if err := write(ctx, name, value); err != nil {
			return err
		}
		failure.Store(true)
		return nil
	}
	err := s.RecordProbeHistory(t.Context(), "a", "g1", func() error { return nil }, ProbeHistoryEntry{ID: "pelican-listing-race", Kind: "pelican", Status: "success", FinishedAt: time.Now().UTC()})
	if !errors.Is(err, ErrAccountsUnavailable) {
		t.Fatal("manual history ignored post-write listing failure", err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("manual history did not preserve prior durable evidence")
	}
}

func TestResultRevisionNeverRebindsOldScoreAfterNewGrantFailure(t *testing.T) {
	s, f, failure, retentionFailure, root := newCheckedFixture(t, []Account{{ID: "a", Key: "a", Revision: "g1", CanCheck: true}})
	if _, err := s.CheckForUpload(t.Context(), "a", upload("grant-a", good)); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.accounts[0].Revision = "g2"
	f.probe = func(context.Context, modelprobe.Options) (modelprobe.Result, error) {
		return modelprobe.Result{}, &modelprobe.Error{Code: "unauthorized", HTTPStatus: 401}
	}
	f.mu.Unlock()
	if _, err := s.Refresh(t.Context(), []string{"a"}, false); err != nil {
		t.Fatal(err)
	}
	idle(t, s)
	for _, service := range []*Service{s, func() *Service {
		restored, err := New(root, checkedProvider(f, failure, retentionFailure))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = restored.Close(context.Background()) })
		return restored
	}()} {
		rows, _, err := service.SnapshotsChecked([]string{"a"})
		snap := rows["a"]
		if err != nil || snap.LastResult == nil || !snap.Stale || snap.StaleReason != "authorization_changed" || snap.AuthorizationRevision != "g2" || snap.ResultAuthorizationRevision != "g1" {
			t.Fatal("failed new authorization made old score current", err, snap)
		}
	}
}

func TestTypedRefreshAndCancelUseCapturedAuthorizationRevision(t *testing.T) {
	raw := strings.Repeat("a", 64)
	id := "credential:" + raw
	s, f, failure, _, _ := newCheckedFixture(t, []Account{{ID: raw, Key: "same-email", Revision: "account-g1", CanCheck: true}, {ID: id, Key: id, Revision: "credential-g1", CanCheck: true}})
	s.runGate <- struct{}{}
	defer func() { <-s.runGate }()
	for _, revisions := range []map[string]string{nil, {id: "credential-g0"}} {
		r, err := s.RefreshWithAuthorizations(t.Context(), []string{raw, id}, false, nil, revisions)
		if !errors.Is(err, ErrSuperseded) || len(r.Accepted) != 0 || s.Status().Queued != 0 {
			t.Fatal("mixed stale selection partially admitted", r, err)
		}
	}
	r, err := s.RefreshWithAuthorizations(t.Context(), []string{raw, id}, false, nil, map[string]string{id: "credential-g1"})
	if err != nil || len(r.Accepted) != 2 || len(r.Merged) != 0 {
		t.Fatal("typed identity collided with equal raw account ID", r, err)
	}
	s.mu.Lock()
	checkID := s.flights[id].checkID
	s.mu.Unlock()
	if _, err := s.CancelWithAuthorizations(t.Context(), []string{raw, id}, map[string]string{id: "credential-g2"}, map[string]string{id: checkID}); !errors.Is(err, ErrSuperseded) || s.Status().Queued != 2 {
		t.Fatal("old receipt cancelled a different generation or partially cancelled", err)
	}
	for _, checkIDs := range []map[string]string{nil, {id: "old-check-id"}} {
		if _, err := s.CancelWithAuthorizations(t.Context(), []string{raw, id}, map[string]string{id: "credential-g1"}, checkIDs); !errors.Is(err, ErrSuperseded) || s.Status().Queued != 2 {
			t.Fatal("stale same-generation receipt cancelled a replacement flight", err)
		}
	}
	f.mu.Lock()
	f.accounts[1].Revision = "credential-g2"
	f.mu.Unlock()
	rows, _, err := s.SnapshotsChecked([]string{id})
	if err != nil || rows[id].AuthorizationRevision != "credential-g2" || rows[id].FlightAuthorizationRevision != "credential-g1" || rows[id].LastAttempt.CheckID != checkID {
		t.Fatal("snapshot lost the old flight's exact cancellation identity", err)
	}
	failure.Store(true)
	if receipt, err := s.CancelWithAuthorizations(t.Context(), []string{id}, map[string]string{id: "credential-g1"}, map[string]string{id: checkID}); err != nil || len(receipt.Cancelled) != 1 || s.Status().Queued != 1 {
		t.Fatal("exact old flight could not be cancelled during listing outage", receipt, err)
	}
	if _, err := s.Cancel(t.Context(), []string{raw}); err != nil {
		t.Fatal(err)
	}
	if f.calls.Load() != 0 {
		t.Fatal("held queue called upstream")
	}
}

func TestTypedLeaseCannotExecuteReplacementGrant(t *testing.T) {
	checkReplacementLease(t, "credential:"+strings.Repeat("b", 64), "g2")
}

func TestAccountLeaseCannotExecuteReplacementGrant(t *testing.T) {
	checkReplacementLease(t, "account", "g2")
}

func TestProbeLeaseRequiresAuthorizationRevision(t *testing.T) {
	t.Run("account", func(t *testing.T) { checkReplacementLease(t, "account", "") })
	t.Run("credential", func(t *testing.T) { checkReplacementLease(t, "credential:"+strings.Repeat("b", 64), "") })
}

func TestProbeSkipsUnavailableAccountsWithoutAcquiringLease(t *testing.T) {
	s, f, _, _, _ := newCheckedFixture(t, []Account{
		{ID: "missing", Reason: "尚无授权"},
		{ID: "unsupported", Revision: "g1", Reason: "当前授权不支持检测"},
	})
	receipt, err := s.Refresh(t.Context(), nil, true)
	if err != nil || len(receipt.Accepted) != 0 || len(receipt.Skipped) != 2 || f.calls.Load() != 0 {
		t.Fatalf("unavailable account was admitted or rejected the batch: %+v %v", receipt, err)
	}
	for i, account := range f.accounts {
		if got := receipt.Skipped[i]; got.ID != account.ID || got.Reason != account.Reason {
			t.Fatalf("lost skip reason: %+v", got)
		}
	}
}

func TestAccountProbeRejectsAnotherOwnerWithSameGrantRevision(t *testing.T) {
	a := Account{ID: "reused", Key: "mail", Revision: "fixed", AccountVersion: "original", CanCheck: true}
	s, f, _, _, _ := newCheckedFixture(t, []Account{a})
	acquire := s.provider.Acquire
	var probes atomic.Int32
	s.provider.Acquire = func(ctx context.Context, id string) (*Lease, error) {
		lease, err := acquire(ctx, id)
		if err == nil {
			lease.AccountVersion, lease.AuthorizationRevision = "other", a.Revision
			lease.Probe = func(ctx context.Context, o modelprobe.Options) (modelprobe.Result, error) {
				probes.Add(1)
				return good(ctx, o)
			}
		}
		return lease, err
	}
	r, err := s.RefreshSelection(t.Context(), []string{a.ID}, false, nil, map[string]string{a.ID: a.AccountVersion}, map[string]string{a.ID: a.Revision})
	if err != nil || len(r.Accepted) != 1 {
		t.Fatal(r, err)
	}
	idle(t, s)
	rows, _, err := s.SnapshotsChecked([]string{a.ID})
	if err != nil || probes.Load() != 0 || f.released.Load() != 1 || rows[a.ID].LastAttempt.ErrorCode != "superseded" {
		t.Fatal("wrong owner was allowed to run or its reservation was not released", probes.Load(), f.released.Load(), err)
	}
}

func TestAccountUploadCannotRetargetQueuedProbe(t *testing.T) {
	for _, changed := range []string{"grant", "operation"} {
		t.Run(changed, func(t *testing.T) {
			s, f, _ := newFixture(t)
			s.runGate <- struct{}{}
			if r, err := s.Refresh(t.Context(), []string{"a"}, false); err != nil || len(r.Accepted) != 1 {
				<-s.runGate
				t.Fatal("queue", err)
			}
			f.mu.Lock()
			if changed == "grant" {
				f.accounts[0].Revision = "next"
			} else {
				f.accounts[0].AccountVersion = "next"
			}
			f.mu.Unlock()
			var calls atomic.Int32
			probe := upload("replacement", func(ctx context.Context, o modelprobe.Options) (modelprobe.Result, error) {
				calls.Add(1)
				return good(ctx, o)
			})
			done := make(chan error, 1)
			go func() {
				_, err := s.CheckForUpload(t.Context(), "a", probe)
				done <- err
			}()
			waitFor(t, func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				return len(done) > 0 || s.flights["email-a"] != nil && s.flights["email-a"].executor == "upload"
			})
			<-s.runGate
			err := <-done
			idle(t, s)
			if !errors.Is(err, ErrSuperseded) || calls.Load() != 0 {
				t.Fatalf("a previous manual check was rebound to the current upload, calls=%d error=%v", calls.Load(), err)
			}
			if decision, err := s.CheckForUpload(t.Context(), "a", probe); err != nil || !decision.Allowed || calls.Load() != 1 {
				t.Fatal("a new independent admission should be possible after cleanup", err, calls.Load())
			}
		})
	}
}

func checkReplacementLease(t *testing.T, id, leaseRevision string) {
	t.Helper()
	s, f, _, _, _ := newCheckedFixture(t, []Account{{ID: id, Key: id, Revision: "g1", CanCheck: true}})
	acquire := s.provider.Acquire
	var probes atomic.Int32
	s.provider.Acquire = func(ctx context.Context, id string) (*Lease, error) {
		lease, err := acquire(ctx, id)
		if err == nil {
			lease.AuthorizationRevision = leaseRevision
			lease.Probe = func(ctx context.Context, options modelprobe.Options) (modelprobe.Result, error) {
				probes.Add(1)
				return good(ctx, options)
			}
		}
		return lease, err
	}
	if receipt, err := s.RefreshWithAuthorizations(t.Context(), []string{id}, false, nil, map[string]string{id: "g1"}); err != nil || len(receipt.Accepted) != 1 {
		t.Fatal(receipt, err)
	}
	idle(t, s)
	rows, _, err := s.SnapshotsChecked([]string{id})
	if err != nil || probes.Load() != 0 || f.released.Load() != 1 || rows[id].LastAttempt.ErrorCode != "superseded" || len(rows[id].ProbeHistory) != 0 {
		t.Fatal("queued g1 probe used replacement grant", err)
	}
}
