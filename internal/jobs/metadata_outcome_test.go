package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/store"
)

// Restart a synthetic copy so startup recovery cannot repair the very file
// whose immediate post-failure contents the live manager still needs to see.
func checkCommitCollections(t *testing.T, st *store.Store, active, retained int) {
	t.Helper()
	raw, err := os.ReadFile(st.Path("job-meta.json"))
	var saved struct {
		Version     int
		Jobs, Trash []json.RawMessage
	}
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.Version != 2 || len(saved.Jobs) != active || len(saved.Trash) != retained {
		t.Fatalf("disk collections jobs=%d trash=%d, want %d/%d", len(saved.Jobs), len(saved.Trash), active, retained)
	}
	copyStore, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := copyStore.WriteBytes(t.Context(), "job-meta.json", raw); err != nil {
		t.Fatal(err)
	}
	restarted := NewManager(t.Context(), 1, copyStore, nil)
	defer restarted.cancel()
	restarted.SetCredentialStore(credentials.NewMemoryStore())
	if err := restarted.Restore(t.Context()); err != nil || len(restarted.jobs) != active || len(restarted.trash) != retained || len(restarted.pending)+len(restarted.active) != 0 {
		t.Fatal("recovery changed collection membership or admitted work", err)
	}
	for _, entry := range restarted.ListTrash() {
		for _, j := range entry.Jobs {
			if !j.RecoveryPaused || !j.AutoRepairSyncPaused {
				t.Fatal("restart dropped archive pause flags")
			}
		}
	}
}

func TestMetadataCommitMoveReturnsThisAttempt(t *testing.T) {
	for _, tc := range []struct {
		name          string
		cause, marker error
		failAt        int
	}{
		{"cancellation", syscall.ENOSPC, nil, 1},
		{"short", io.ErrShortWrite, nil, 2},
		{"full", syscall.ENOSPC, nil, 2},
		{"rename", os.ErrPermission, nil, 2},
		{"store-sync", syscall.EIO, store.ErrDurabilityUncertain, 2},
		{"private-sync", syscall.EIO, privatefile.ErrDurabilityUncertain, 2},
		{"committed", nil, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			for _, id := range []string{"older", "newer"} {
				if _, err := m.Submit(Spec{ID: id, Email: "owner@example.test", ImportOnly: true}); err != nil {
					t.Fatal(err)
				}
			}
			m.jobs["older"].RecoveryPaused = true
			m.jobs["newer"].AutoRepairSyncPaused = true
			m.persistLocked()
			if m.lastPersistError != nil {
				t.Fatal(m.lastPersistError)
			}
			calls, cleanups, pauses := 0, 0, 0
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { cleanups++; return nil })
			m.SetTrashPauseHook(func(context.Context, []*Job) error { pauses++; return nil })
			var log bytes.Buffer
			m.logger = slog.New(slog.NewTextHandler(&log, nil))
			const private = "synthetic-private-path-fixture"
			m.metadataWriter = func(ctx context.Context, name string, value any) error {
				calls++
				if calls != tc.failAt || tc.marker != nil {
					if err := st.WriteBytes(ctx, name, []byte(value.(json.RawMessage))); err != nil {
						return err
					}
				}
				if calls == tc.failAt {
					return errors.Join(tc.marker, &os.PathError{Op: "commit", Path: private, Err: tc.cause})
				}
				return nil
			}
			n, err := m.TrashAccounts(t.Context(), []string{"newer"})
			wantN, active, retained, expectedCalls := 0, 2, 0, 2
			var want error
			switch {
			case tc.failAt == 1:
				want = ErrCancellationPersistence
				expectedCalls = 1
			case tc.marker != nil:
				want = ErrTrashUncertain
				wantN, active, retained = 1, 0, 1
			case tc.cause != nil:
				want = ErrTrashPersistence
			default:
				wantN, active, retained = 1, 0, 1
			}
			if n != wantN || !errors.Is(err, want) || tc.cause != nil && !errors.Is(err, tc.cause) || tc.marker != nil && !errors.Is(err, tc.marker) {
				t.Errorf("move count=%d expected=%d stage=%t cause=%t marker=%t", n, wantN, errors.Is(err, want), errors.Is(err, tc.cause), errors.Is(err, tc.marker))
			}
			if err != nil && strings.Contains(err.Error(), private) || strings.Contains(log.String(), private) {
				t.Error("private cause escaped into diagnostic")
			}
			if calls != expectedCalls || cleanups != 0 || pauses != 1 || len(m.deleting) != 0 || len(m.jobs) != active || len(m.trash) != retained {
				t.Errorf("calls=%d cleanup=%d pause=%d jobs=%d retained=%d", calls, cleanups, pauses, len(m.jobs), len(m.trash))
			}
			if active > 0 && len(m.jobs) == active {
				old, newer := m.jobs["older"], m.jobs["newer"]
				if !old.RecoveryPaused || old.AutoRepairSyncPaused || newer.RecoveryPaused || !newer.AutoRepairSyncPaused {
					t.Fatal("rollback replaced distinct preexisting flags")
				}
			}
			checkCommitCollections(t, st, active, retained)
			// The next successful commit includes the actual visible state. It
			// cannot retroactively acknowledge or relabel the earlier receipt.
			m.persistLocked()
			if m.lastPersistError != nil || calls != expectedCalls+1 || !errors.Is(err, want) || tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Error("unrelated success hid the failed move")
			}
			checkCommitCollections(t, st, active, retained)
		})
	}
}

func TestMetadataCommitDiscoveryPreservesVisibleReplacement(t *testing.T) {
	for _, marker := range []error{store.ErrDurabilityUncertain, privatefile.ErrDurabilityUncertain} {
		t.Run(map[bool]string{true: "store", false: "private"}[marker == store.ErrDurabilityUncertain], func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			discoveryFixture(t, st.Root, "found", "found@example.test", StatusImported, false, false)
			writes := 0
			m.metadataWriter = func(ctx context.Context, name string, value any) error {
				writes++
				if err := st.WriteBytes(ctx, name, []byte(value.(json.RawMessage))); err != nil {
					return err
				}
				return errors.Join(marker, syscall.EIO)
			}
			err := m.SyncOutputs(t.Context(), true)
			if !errors.Is(err, marker) || !errors.Is(err, syscall.EIO) || len(m.jobs) != 1 || len(m.pending) != 0 {
				t.Error("uncertain discovery lost visible job or cause")
			}
			checkCommitCollections(t, st, 1, 0)
			_ = m.SyncOutputs(t.Context(), true)
			if writes != 1 || !m.PublicAccountSummary().DiscoveryIncomplete {
				t.Error("a later scan replayed the import or claimed durability")
			}
			m.metadataWriter = nil
			if err := m.persistLocked(); err != nil || m.PublicAccountSummary().DiscoveryIncomplete || !errors.Is(m.lastPersistFailure.Load(), marker) {
				t.Fatal("recovery did not confirm the visible state and preserve the earlier diagnosis", err)
			}
			checkCommitCollections(t, st, 1, 0)
		})
	}
}

func TestShutdownKeepsFailureBetweenSuccessfulCommits(t *testing.T) {
	m, _ := accountQueryManager(t)
	job := accountQueryJob(t, m, "close-observe", "close-observe@example.test")
	lease := accountQueryLease(t, m, t.Context(), job.ID)
	defer lease.Release()
	started := make(chan struct{})
	failure := errors.New("synthetic drain failure")
	writes := 0
	m.metadataWriter = func(context.Context, string, any) error {
		writes++
		if writes == 1 {
			close(started)
		}
		if writes == 2 {
			return failure
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.Shutdown(ctx) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	m.mu.Lock()
	m.persistLocked()
	m.persistLocked()
	m.mu.Unlock()
	lease.Release()
	if err := <-done; !errors.Is(err, failure) {
		t.Fatal("draining silently lost a failed commit")
	}
	if err := m.Shutdown(ctx); err != nil {
		t.Fatal("independent shutdown could not confirm recovery", err)
	}
}

func TestMetadataCommitExpiryOwnsFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name          string
		marker, stage error
	}{
		{"before", nil, ErrAdmissionPersistence},
		{"store", store.ErrDurabilityUncertain, ErrAdmissionUncertain},
		{"private", privatefile.ErrDurabilityUncertain, ErrAdmissionUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, st := accountQueryManager(t)
			j := accountQueryJob(t, m, "expiry-commit", "metadata@example.test")
			next := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
			calls := 0
			m.metadataWriter = func(ctx context.Context, name string, data any) error {
				calls++
				if calls != 1 || tc.marker != nil {
					if err := st.WriteBytes(ctx, name, []byte(data.(json.RawMessage))); err != nil {
						return err
					}
				}
				if calls == 1 {
					return errors.Join(tc.marker, syscall.EIO)
				}
				return nil
			}
			value, err := m.SetManualExpiryContext(t.Context(), j.ID, &next)
			if value != nil || !errors.Is(err, tc.stage) || !errors.Is(err, syscall.EIO) || tc.marker != nil && !errors.Is(err, tc.marker) {
				t.Errorf("wrong receipt stage=%t, cause=%t", errors.Is(err, tc.stage), errors.Is(err, syscall.EIO))
			}
			want := ""
			if tc.marker != nil {
				want = next.Format(time.RFC3339)
			}
			if m.jobs[j.ID].ManualExpiresAt != want {
				t.Errorf("replacement visibility mismatch")
			}
			if _, retry := m.SetManualExpiryContext(t.Context(), j.ID, &next); retry != nil || calls != 2 || !errors.Is(err, tc.stage) {
				t.Fatal("explicit retry did not get its own receipt", retry, calls)
			}
			if _, retry := m.SetManualExpiryContext(t.Context(), j.ID, &next); retry != nil || calls != 2 {
				t.Fatal("confirmed equal value was written again", retry, calls)
			}
			checkCommitCollections(t, st, 1, 0)
		})
	}
}

func TestShutdownTimeoutKeepsFailureDuringDrain(t *testing.T) {
	m, _ := accountQueryManager(t)
	job := accountQueryJob(t, m, "close-timeout", "close-timeout@example.test")
	lease := accountQueryLease(t, m, t.Context(), job.ID)
	defer lease.Release()
	entered := make(chan struct{})
	calls := 0
	m.metadataWriter = func(context.Context, string, any) error {
		calls++
		switch calls {
		case 1:
			close(entered)
		case 2:
			return syscall.ENOSPC
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.Shutdown(ctx) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	m.mu.Lock()
	m.persistLocked()
	m.persistLocked()
	m.mu.Unlock()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || !errors.Is(err, syscall.ENOSPC) {
		t.Fatal("timeout discarded an intervening commit failure", err)
	}
}

type blockedDiscoveryStore struct {
	*cancelRestoreVault
	ready, canceled, released chan struct{}
}

func (s *blockedDiscoveryStore) LoadContext(ctx context.Context, _ string) (credentials.Credentials, error) {
	close(s.ready)
	<-ctx.Done()
	close(s.canceled)
	<-s.released
	return credentials.Credentials{}, ctx.Err()
}

func TestShutdownDrainsInFlightLocalDiscovery(t *testing.T) {
	m, st := accountQueryManager(t)
	discoveryFixture(t, st.Root, "incoming", "incoming@example.test", "", true, false)
	block := &blockedDiscoveryStore{&cancelRestoreVault{}, make(chan struct{}), make(chan struct{}), make(chan struct{})}
	m.SetCredentialStore(block)
	released := false
	defer func() {
		if !released {
			close(block.released)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	scan := make(chan error, 1)
	go func() { scan <- m.SyncOutputs(ctx, true) }()
	select {
	case <-block.ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	stop, abort := context.WithCancel(ctx)
	defer abort()
	closed := make(chan error, 1)
	go func() { closed <- m.Shutdown(stop) }()
	select {
	case <-block.canceled:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	abort()
	if err := <-closed; !errors.Is(err, context.Canceled) {
		t.Error("shutdown claimed completion with an outstanding import", err)
	}
	select {
	case <-m.drained:
		t.Error("manager signaled drain before discovery released its reservation")
	default:
	}
	close(block.released)
	released = true
	if err := <-scan; !errors.Is(err, context.Canceled) {
		t.Fatal("local scan ignored shutdown", err)
	}
	if err := m.Shutdown(ctx); err != nil || len(m.importing)+len(m.importGate)+len(m.jobs) != 0 || m.metadataProjection.current != nil {
		t.Fatal("discovery retained a reservation after drain", err)
	}
}
