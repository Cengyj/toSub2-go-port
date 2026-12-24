package accountquality

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/modelprobe"
	"tosub2-go-port/internal/privatefile"
)

func TestPendingSnapshotPreventsFailedRollbackFromRevivingAfterRestart(t *testing.T) {
	for _, kind := range []string{"scored", "manual-history"} {
		t.Run(kind, func(t *testing.T) {
			s, f, failure, retainedFailure, root := newCheckedFixture(t, []Account{{ID: "a", Key: "a", Revision: "g1", CanCheck: true}})
			if _, err := s.CheckForUpload(t.Context(), "a", upload("grant-a", good)); err != nil {
				t.Fatal(err)
			}
			before, _, _ := s.SnapshotsChecked([]string{"a"})
			write := s.persist
			candidateWritten := false
			s.persist = func(ctx context.Context, name string, value any) error {
				row, isRow := value.(storedRow)
				if isRow && candidateWritten {
					return errors.New("synthetic compensating write failure")
				}
				if err := write(ctx, name, value); err != nil {
					return err
				}
				if isRow && (kind == "manual-history" || row.Snapshot.LastAttempt.Status == "success") {
					candidateWritten = true
					failure.Store(true)
				}
				return nil
			}
			if kind == "scored" {
				if _, err := s.Refresh(t.Context(), []string{"a"}, false); err != nil {
					t.Fatal(err)
				}
				idle(t, s)
			} else {
				err := s.RecordProbeHistory(t.Context(), "a", "g1", func() error { return nil }, ProbeHistoryEntry{ID: "pelican-unconfirmed", Kind: "pelican", Status: "success", FinishedAt: time.Now().UTC()})
				if !errors.Is(err, ErrCachePersistence) {
					t.Fatal("failed rollback did not report uncertain persistence", err)
				}
			}
			if !candidateWritten {
				t.Fatal("failure fixture never wrote a candidate")
			}
			if _, err := os.Stat(filepath.Join(root, directoryName, pendingSnapshotFile("a"))); err != nil {
				t.Fatal("unconfirmed candidate lost its durable checkpoint", err)
			}
			failure.Store(false)
			restored, err := New(root, checkedProvider(f, failure, retainedFailure))
			if err != nil {
				t.Fatal(err)
			}
			restored.Start(t.Context())
			defer restored.Close(context.Background())
			rows, _, err := restored.SnapshotsChecked([]string{"a"})
			row := rows["a"]
			if err != nil || row.Persisted || row.LastAttempt.Status == "success" || !row.Stale || row.StaleReason != "persistence_unconfirmed" || !reflect.DeepEqual(before["a"].LastResult, row.LastResult) || !reflect.DeepEqual(before["a"].ProbeHistory, row.ProbeHistory) {
				t.Fatal("restart adopted unconfirmed response or lost previous history", err, row)
			}
			var probes atomic.Int32
			decision, err := restored.CheckForUpload(t.Context(), "a", upload("grant-a", func(ctx context.Context, opts modelprobe.Options) (modelprobe.Result, error) {
				probes.Add(1)
				return good(ctx, opts)
			}))
			if err != nil || !decision.Allowed || decision.Cached || probes.Load() != 1 {
				t.Fatal("unconfirmed result authorized upload without an explicit fresh check", decision, err)
			}
			if _, err := os.Stat(filepath.Join(root, directoryName, pendingSnapshotFile("a"))); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("confirmed new probe did not finish checkpoint recovery", err)
			}
		})
	}
}

func TestCheckpointRemovalFailureDoesNotPublishResultOrAuthorizeCache(t *testing.T) {
	s, f, failure, retentionFailure, root := newCheckedFixture(t, []Account{{ID: "a", Key: "a", Revision: "g1", CanCheck: true}})
	if _, err := s.CheckForUpload(t.Context(), "a", upload("grant-a", good)); err != nil {
		t.Fatal(err)
	}
	before, _, _ := s.SnapshotsChecked([]string{"a"})
	s.removePending = func(context.Context, string) error { return errors.New("synthetic checkpoint removal failure") }
	if receipt, err := s.Refresh(t.Context(), []string{"a"}, false); err != nil || len(receipt.Accepted) != 1 {
		t.Fatal(receipt, err)
	}
	idle(t, s)
	rows, _, err := s.SnapshotsChecked([]string{"a"})
	if err != nil || rows["a"].Persisted || rows["a"].LastAttempt.Status == "success" || !reflect.DeepEqual(before["a"].ProbeHistory, rows["a"].ProbeHistory) {
		t.Fatal("checkpoint cleanup failure published a fresh result", err)
	}
	restored, err := New(root, checkedProvider(f, failure, retentionFailure))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close(context.Background())
	rows, _, err = restored.SnapshotsChecked([]string{"a"})
	if err != nil || rows["a"].Persisted || !reflect.DeepEqual(before["a"].ProbeHistory, rows["a"].ProbeHistory) {
		t.Fatal("restart adopted result whose checkpoint was not cleared", err)
	}
}

func TestInterruptedPurgeCannotRestoreHistoryFromPendingCheckpoint(t *testing.T) {
	s, f, failure, retentionFailure, root := newCheckedFixture(t, []Account{{ID: "a", Key: "a", Revision: "g1", CanCheck: true}})
	if _, err := s.CheckForUpload(t.Context(), "a", upload("grant-a", good)); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	previous := s.rows["a"]
	s.mu.Unlock()
	if err := s.checkpointSnapshot(t.Context(), "a", &previous); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.accounts = nil
	f.mu.Unlock()
	err := s.purgeAccountIDs(t.Context(), []string{"a"}, func(path string) error {
		if filepath.Base(path) == pendingSnapshotFile("a") {
			return errors.New("synthetic interrupted purge")
		}
		return os.Remove(path)
	})
	if !errors.Is(err, ErrCacheCleanup) {
		t.Fatal("partial purge did not report incomplete cleanup", err)
	}
	restored, err := New(root, checkedProvider(f, failure, retentionFailure))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close(context.Background())
	rows, _, err := restored.SnapshotsChecked([]string{"a"})
	if err != nil || rows["a"].LastResult != nil || len(rows["a"].ProbeHistory) != 0 {
		t.Fatal("orphan checkpoint resurrected explicitly purged history", err)
	}
	if err := restored.PurgeAccountIDs(t.Context(), []string{"a"}); err != nil {
		t.Fatal("retry could not remove orphan checkpoint", err)
	}
	if _, err := os.Stat(filepath.Join(root, directoryName, pendingSnapshotFile("a"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("orphan checkpoint remains", err)
	}
}

func TestCheckpointUnlinkUncertaintyCanResolveByRestartReadback(t *testing.T) {
	s, f, failure, retentionFailure, root := newCheckedFixture(t, []Account{{ID: "a", Key: "a", Revision: "g1", CanCheck: true}})
	if _, err := s.CheckForUpload(t.Context(), "a", upload("grant-a", good)); err != nil {
		t.Fatal(err)
	}
	s.removePending = func(ctx context.Context, path string) error {
		if err := privatefile.Remove(ctx, path); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	if _, err := s.Refresh(t.Context(), []string{"a"}, false); err != nil {
		t.Fatal(err)
	}
	idle(t, s)
	rows, _, _ := s.SnapshotsChecked([]string{"a"})
	if rows["a"].Persisted || rows["a"].LastAttempt.ErrorCode != "persistence_failed" || len(rows["a"].ProbeHistory) != 1 {
		t.Fatal("uncertain unlink claimed confirmed completion in the live request")
	}
	if _, err := os.Stat(filepath.Join(root, directoryName, pendingSnapshotFile("a"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("fixture did not reach the post-unlink uncertainty boundary", err)
	}
	restored, err := New(root, checkedProvider(f, failure, retentionFailure))
	if err != nil {
		t.Fatal(err)
	}
	restored.Start(t.Context())
	defer restored.Close(context.Background())
	rows, _, err = restored.SnapshotsChecked([]string{"a"})
	if err != nil || !rows["a"].Persisted || rows["a"].LastAttempt.Status != "success" || len(rows["a"].ProbeHistory) != 2 || f.calls.Load() != 1 {
		t.Fatal("restart did not resolve already-validated durable completion without replay", err)
	}
	var requests atomic.Int32
	decision, err := restored.CheckForUpload(t.Context(), "a", upload("grant-a", func(ctx context.Context, opts modelprobe.Options) (modelprobe.Result, error) {
		requests.Add(1)
		return good(ctx, opts)
	}))
	if err != nil || !decision.Allowed || !decision.Cached || requests.Load() != 0 {
		t.Fatal("confirmed readback did not preserve exact-grant cache eligibility", decision, err)
	}
}
