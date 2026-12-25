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

func TestInsightPendingCommitRejectsUnconfirmedCandidateAfterRestart(t *testing.T) {
	for _, withPrior := range []bool{false, true} {
		name := "first-query"
		if withPrior {
			name = "existing-history"
		}
		t.Run(name, func(t *testing.T) {
			a := Account{ID: "credential:" + strings.Repeat("c", 64), Revision: "synthetic-v1", AuthorizationMethod: "chatgpt", CanQuery: true}
			s := newRefreshAllQueueFixture(t, []Account{a})
			var lookupFailed atomic.Bool
			s.provider.LookupAccount = func(id string) (Account, bool, error) {
				if lookupFailed.Load() {
					return Account{}, false, errors.New("private lookup failure")
				}
				return a, id == a.ID, nil
			}
			s.provider.Acquire = func(ctx context.Context, _ string) (*Lease, error) {
				return &Lease{Context: ctx, Validate: ctx.Err, Release: func() {}, AuthorizationRevision: a.Revision,
					Query: func(context.Context, protocol.InsightsOptions) protocol.InsightResult {
						return protocol.InsightResult{Usage: &protocol.InsightUsage{Source: "candidate", ObservedAt: time.Now().UTC()}}
					}}, nil
			}
			prior := cleanupSnapshot(a.ID)
			prior.Snapshot.Persisted = true
			if withPrior {
				s.snapshots[a.ID] = prior
				if err := s.disk.WriteJSON(t.Context(), snapshotFile(a.ID), prior); err != nil {
					t.Fatal(err)
				}
			}
			var writes atomic.Int32
			s.persist = func(ctx context.Context, name string, value any) error {
				if writes.Add(1) > 1 {
					return errors.New("all subsequent writes fail")
				}
				if err := s.disk.WriteJSON(ctx, name, value); err != nil {
					return err
				}
				lookupFailed.Store(true)
				return nil
			}
			if _, err := s.RefreshExpected([]string{a.ID}, map[string]string{a.ID: a.Revision}); err != nil {
				t.Fatal(err)
			}
			s.dispatch()
			s.wg.Wait()
			var candidate storedSnapshot
			if err := s.read(snapshotFile(a.ID), &candidate); err != nil || candidate.Snapshot.Usage == nil || candidate.Snapshot.Usage.Source != "candidate" {
				t.Fatal("test did not reach candidate replacement", err)
			}
			if _, err := os.Stat(s.disk.Path(pendingSnapshotFile(a.ID))); err != nil || writes.Load() != 1 {
				t.Fatal("failure lost durable journal or depended on rollback", err)
			}
			lookupFailed.Store(false)
			restarted, err := New(filepath.Dir(s.disk.Root), s.provider)
			if err != nil {
				t.Fatal(err)
			}
			got, ok := restarted.Snapshot(a.ID)
			if !ok || got.LastAttempt.ErrorCode != "cache_commit_unconfirmed" || got.LastAttempt.Status != "failed" || got.Persisted || !got.Stale {
				t.Fatalf("restart promoted an unconfirmed candidate: %+v", got)
			}
			if withPrior {
				if got.Usage == nil || got.Usage.Source != "synthetic" || !got.Usage.ObservedAt.Equal(prior.Snapshot.Usage.ObservedAt) {
					t.Fatal("restart lost the prior verified observation")
				}
			} else if got.Usage != nil || got.LastSuccessAt != nil {
				t.Fatal("first unconfirmed response became historical success")
			}
			// The original process can recover without restarting or a rollback.
			s.persist = s.disk.WriteJSON
			later := time.Now().UTC().Add(2 * time.Hour)
			s.now = func() time.Time { return later }
			if receipt, err := s.RefreshExpected([]string{a.ID}, map[string]string{a.ID: a.Revision}); err != nil || len(receipt.Accepted) != 1 {
				t.Fatal("confirmed retry was not admitted", err)
			}
			s.dispatch()
			s.wg.Wait()
			if _, err := os.Stat(s.disk.Path(pendingSnapshotFile(a.ID))); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("confirmed retry left its journal", err)
			}
			restarted, err = New(filepath.Dir(s.disk.Root), s.provider)
			if err != nil {
				t.Fatal(err)
			}
			got, _ = restarted.Snapshot(a.ID)
			if got.LastAttempt.Status != "success" || got.Usage == nil || got.Usage.Source != "candidate" || !got.Persisted {
				t.Fatal("confirmed retry did not durably replace history")
			}
		})
	}
}

func TestInsightPendingCommitPreservesPriorWhenCandidateIsDamaged(t *testing.T) {
	a := Account{ID: "damaged-candidate", Revision: "synthetic-v1", CanQuery: true}
	s := newRefreshAllQueueFixture(t, []Account{a})
	prior := cleanupSnapshot(a.ID)
	if err := s.disk.WriteJSON(t.Context(), snapshotFile(a.ID), prior); err != nil {
		t.Fatal(err)
	}
	if err := s.beginSnapshotCommit(t.Context(), a.ID, "unfinished"); err != nil {
		t.Fatal(err)
	}
	if err := s.disk.WriteBytes(t.Context(), snapshotFile(a.ID), []byte("damaged candidate")); err != nil {
		t.Fatal(err)
	}
	for _, unavailable := range []bool{false, true} {
		p := s.provider
		if unavailable {
			p.ListAccounts = func() ([]Account, error) { return nil, errors.New("list failed") }
		}
		restarted, err := New(filepath.Dir(s.disk.Root), p)
		if err != nil {
			t.Fatal(err)
		}
		row := restarted.snapshots[a.ID]
		if row.Snapshot.Usage == nil || row.Snapshot.Usage.Source != "synthetic" || row.Snapshot.LastAttempt.ErrorCode != "cache_commit_unconfirmed" {
			t.Fatal("verified prior journal did not survive damaged candidate and inventory outage")
		}
	}
}

func TestInsightUnknownPendingCommitNeverPromotesOrOverwritesCandidate(t *testing.T) {
	for _, content := range []string{
		`{"schemaVersion":`,
		`{"schemaVersion":2,"id":"journal-owner","queryId":"unknown"}`,
		`{"schemaVersion":1,"id":"another-owner","queryId":"unknown"}`,
		`{"schemaVersion":1,"id":"journal-owner","queryId":"unknown","previous":{"schemaVersion":2,"snapshot":{"id":"journal-owner"}}}`,
	} {
		a := Account{ID: "journal-owner", Revision: "synthetic-v1", CanQuery: true}
		s := newRefreshAllQueueFixture(t, []Account{a})
		writeCleanupSnapshot(t, s, a.ID)
		path := s.disk.Path(pendingSnapshotFile(a.ID))
		if err := s.disk.WriteBytes(t.Context(), pendingSnapshotFile(a.ID), []byte(content)); err != nil {
			t.Fatal(err)
		}
		restarted, err := New(filepath.Dir(s.disk.Root), s.provider)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := restarted.Snapshot(a.ID)
		if got.Usage != nil || got.LastAttempt.ErrorCode != "cache_unavailable" || got.Persisted {
			t.Fatal("unknown journal allowed a candidate to become successful history")
		}
		if err := restarted.beginSnapshotCommit(t.Context(), a.ID, "fresh-query"); err == nil {
			t.Fatal("unknown recovery evidence was overwritten")
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(after, []byte(content)) {
			t.Fatal("unknown journal bytes were changed", err)
		}
	}
}

func TestInsightPendingJournalCleanupFailureNeverResurrectsHistory(t *testing.T) {
	for _, operation := range []string{"prune", "purge"} {
		for _, id := range []string{"raw-account", "credential:" + strings.Repeat("d", 64)} {
			t.Run(operation+"/"+id[:3], func(t *testing.T) {
				s := newCleanupService(t, Provider{ListRetainedIDs: noRetainedAccounts, ListAccounts: func() ([]Account, error) { return nil, nil }})
				writeCleanupSnapshot(t, s, id)
				if err := s.beginSnapshotCommit(t.Context(), id, "unfinished"); err != nil {
					t.Fatal(err)
				}
				candidate := cleanupSnapshot(id)
				candidate.Snapshot.Usage.Source = "unconfirmed"
				if err := s.disk.WriteJSON(t.Context(), snapshotFile(id), candidate); err != nil {
					t.Fatal(err)
				}
				remove := func(path string) error {
					if strings.HasSuffix(path, ".pending") {
						return errors.New("journal removal failed")
					}
					return os.Remove(path)
				}
				var err error
				if operation == "prune" {
					err = s.pruneDeleted(t.Context(), remove)
				} else {
					err = s.purgeAccountIDs(t.Context(), []string{id}, remove)
				}
				if !errors.Is(err, ErrCacheCleanup) {
					t.Fatal("partial cleanup incorrectly succeeded", err)
				}
				if _, err := os.Stat(s.disk.Path(snapshotFile(id))); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("test did not remove the candidate first", err)
				}
				if _, err := os.Stat(s.disk.Path(pendingSnapshotFile(id))); err != nil {
					t.Fatal("test did not leave a pending journal", err)
				}
				p := s.provider
				p.ListAccounts = func() ([]Account, error) {
					return []Account{{ID: id, AuthorizationMethod: "chatgpt", Revision: "synthetic-v1"}}, nil
				}
				restarted, err := New(filepath.Dir(s.disk.Root), p)
				if err != nil {
					t.Fatal(err)
				}
				got, _ := restarted.Snapshot(id)
				if got.Usage != nil || got.LastAttempt.Status != "never" {
					t.Fatal("orphan journal resurrected permanently removed data")
				}
				// A subsequent query must not reattach an orphan's purged prior to
				// its new candidate, even when its final identity check also fails.
				var unavailable atomic.Bool
				restarted.provider.LookupAccount = func(subject string) (Account, bool, error) {
					if unavailable.Load() {
						return Account{}, false, errors.New("final lookup failed")
					}
					return Account{ID: id, AuthorizationMethod: "chatgpt", Revision: "synthetic-v1", CanQuery: true}, subject == id, nil
				}
				restarted.provider.Acquire = func(ctx context.Context, _ string) (*Lease, error) {
					return &Lease{Context: ctx, AuthorizationRevision: "synthetic-v1", Validate: ctx.Err, Release: func() {},
						Query: func(context.Context, protocol.InsightsOptions) protocol.InsightResult {
							return protocol.InsightResult{Usage: &protocol.InsightUsage{Source: "new-unconfirmed"}}
						}}, nil
				}
				restarted.persist = func(ctx context.Context, name string, value any) error {
					if err := restarted.disk.WriteJSON(ctx, name, value); err != nil {
						return err
					}
					unavailable.Store(true)
					return nil
				}
				restarted.ctx, restarted.cancel = context.WithCancel(t.Context())
				t.Cleanup(restarted.cancel)
				restarted.settings.Enabled, restarted.settings.Automatic = true, false
				if receipt, err := restarted.Refresh([]string{id}); err != nil || len(receipt.Accepted) != 1 {
					t.Fatal("post-purge fresh query was not admitted", err)
				}
				restarted.dispatch()
				restarted.wg.Wait()
				again, err := New(filepath.Dir(s.disk.Root), p)
				if err != nil {
					t.Fatal(err)
				}
				got, _ = again.Snapshot(id)
				if got.Usage != nil || got.LastSuccessAt != nil || got.LastAttempt.ErrorCode != "cache_commit_unconfirmed" {
					t.Fatal("failed fresh query reattached permanently purged prior history")
				}
				if operation == "prune" {
					err = s.PruneDeleted(t.Context())
				} else {
					err = s.PurgeAccountIDs(t.Context(), []string{id})
				}
				if err != nil {
					t.Fatal("cleanup retry did not remove orphan journal", err)
				}
				if _, err := os.Stat(s.disk.Path(pendingSnapshotFile(id))); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("cleanup retry silently retained private prior history", err)
				}
			})
		}
	}
}

func TestInsightPrunePreservesRetainedCredentialJournalAndUnknownFiles(t *testing.T) {
	id := "credential:" + strings.Repeat("e", 64)
	s := newCleanupService(t, Provider{ListAccounts: func() ([]Account, error) { return nil, nil }, ListRetainedIDs: func() ([]string, error) { return []string{id}, nil }})
	writeCleanupSnapshot(t, s, id)
	if err := s.beginSnapshotCommit(t.Context(), id, "unfinished"); err != nil {
		t.Fatal(err)
	}
	unknown := pendingSnapshotFile("unknown")
	if err := s.disk.WriteBytes(t.Context(), unknown, []byte("unknown private recovery data")); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneDeleted(t.Context()); !errors.Is(err, ErrCacheCleanup) {
		t.Fatal("unknown recovery data did not report incomplete cleanup", err)
	}
	for _, name := range []string{snapshotFile(id), pendingSnapshotFile(id), unknown} {
		if _, err := os.Stat(s.disk.Path(name)); err != nil {
			t.Fatal("retained credential or unknown file was removed", err)
		}
	}
	if err := s.PurgeAccountIDs(t.Context(), []string{id}); err != nil {
		t.Fatal("explicit owner-confirmed purge could not remove retained history", err)
	}
	if _, err := os.Stat(s.disk.Path(unknown)); err != nil {
		t.Fatal("explicit purge removed unrelated unknown data", err)
	}
}
