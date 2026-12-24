package accountquality

import (
	"context"
	"errors"
	"os"

	"tosub2-go-port/internal/privatefile"
)

// A pending checkpoint precedes any terminal result or history replacement.
// It protects the last confirmed evidence even if post-write verification and
// the compensating write both fail. It contains no grant or model response.
type pendingSnapshot struct {
	SchemaVersion int        `json:"schemaVersion"`
	ID            string     `json:"id"`
	Previous      *storedRow `json:"previous,omitempty"`
}

func pendingSnapshotFile(id string) string { return digest(id) + ".pending.json" }

func (s *Service) checkpointSnapshot(ctx context.Context, id string, previous *storedRow) error {
	checkpoint := pendingSnapshot{SchemaVersion: 1, ID: id}
	if previous != nil {
		copy := *previous
		copy.Snapshot = cloneSnapshot(previous.Snapshot)
		checkpoint.Previous = &copy
	}
	if err := s.persist(ctx, pendingSnapshotFile(id), checkpoint); err != nil {
		return ErrCachePersistence
	}
	return nil
}

func (s *Service) clearSnapshotCheckpoint(ctx context.Context, id string) error {
	remove := s.removePending
	if remove == nil {
		remove = privatefile.Remove
	}
	if err := remove(ctx, s.disk.Path(pendingSnapshotFile(id))); err != nil {
		return ErrCachePersistence
	}
	return nil
}

func (s *Service) markSnapshotUnconfirmed(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.rows[id]
	row.SchemaVersion, row.Snapshot.ID = 1, id
	row.Unconfirmed, row.Snapshot.Persisted = true, false
	s.rows[id] = row
	s.loaded[id] = true
	s.version++
}

// The caller first establishes that the result file exists. A leftover
// checkpoint without that file can be an interrupted explicit purge and must
// never recreate deleted history.
func (s *Service) pendingSnapshotRow(id string) (storedRow, bool) {
	var checkpoint pendingSnapshot
	err := readPrivateJSON(s.disk.Root, pendingSnapshotFile(id), &checkpoint)
	if errors.Is(err, os.ErrNotExist) {
		return storedRow{}, false
	}
	row := storedRow{SchemaVersion: 1, Snapshot: Snapshot{ID: id}}
	if err == nil && checkpoint.SchemaVersion == 1 && checkpoint.ID == id && checkpoint.Previous != nil && checkpoint.Previous.SchemaVersion == 1 && checkpoint.Previous.Snapshot.ID == id {
		row = *checkpoint.Previous
		row.Snapshot = cloneSnapshot(row.Snapshot)
		backfillResultRevision(&row)
	}
	row.Unconfirmed = true
	row.Snapshot.Persisted = false
	row.Snapshot.Stale = true
	interrupted := row.Snapshot.LastAttempt.Status == "running" || row.Snapshot.LastAttempt.Status == "queued"
	row.Snapshot.LastAttempt.Status = "failed"
	row.Snapshot.LastAttempt.ErrorCode = "persistence_unconfirmed"
	row.Snapshot.LastAttempt.Message = "上次检测结果未确认保存，历史结果保留，不会自动重放"
	if interrupted {
		row.Snapshot.LastAttempt.Status = "cancelled"
		row.Snapshot.LastAttempt.ErrorCode = "interrupted"
	}
	return row, true
}
