package jobs

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestTrashSweepSnapshotOrderAndIsolation(t *testing.T) {
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	older := now.Add(-time.Hour)
	m := &Manager{trash: map[string]*TrashEntry{
		"z": {ID: "z", State: TrashStatePurging, DeletedAt: now},
		"a": {ID: "a", State: TrashStateTrashed, DeletedAt: older},
		"b": {ID: "b", State: TrashStateTrashed, DeletedAt: now},
	}}
	want := []TrashSweepEntry{
		{ID: "b", State: TrashStateTrashed, DeletedAt: now},
		{ID: "z", State: TrashStatePurging, DeletedAt: now},
		{ID: "a", State: TrashStateTrashed, DeletedAt: older},
	}
	entries, full := m.ListTrashForSweep(), m.ListTrash()
	if !slices.Equal(entries, want) || len(full) != len(want) {
		t.Fatalf("unexpected cleanup ordering: %v", entries)
	}
	for i, entry := range full {
		if entry.ID != want[i].ID || entry.State != want[i].State || entry.DeletedAt != want[i].DeletedAt {
			t.Fatalf("public order diverged at %d", i)
		}
	}
	m.trash["b"].State = TrashStatePurging
	delete(m.trash, "z")
	if !slices.Equal(entries, want) || len(m.ListTrashForSweep()) != 2 {
		t.Fatal("snapshot was aliased to or cached across manager mutations")
	}
	if m.HasAnyTrash() || m.HasAnyTrash("missing", "z") || !m.HasAnyTrash("z", "a") {
		t.Fatal("membership check used stale or unrelated trash entries")
	}
}

// Both paths read the same retained histories and consume exactly the fields
// needed to identify due entries. Neither performs cleanup or filesystem I/O.
func BenchmarkTrashSweepSnapshot(b *testing.B) {
	cutoff := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	m := &Manager{trash: make(map[string]*TrashEntry)}
	for i := range 128 {
		id := fmt.Sprintf("item-%03d", i)
		entry := &TrashEntry{ID: id, State: TrashStateTrashed, DeletedAt: cutoff.Add(time.Duration(i-63) * time.Hour)}
		for j := range 2 {
			entry.Jobs = append(entry.Jobs, &Job{
				ID:   fmt.Sprintf("job-%03d-%d", i, j),
				Logs: []string{"synthetic history", "queued", "canceled", "retained"},
			})
		}
		m.trash[id] = entry
	}
	due := func(id, state string, deletedAt time.Time) bool {
		return id != "" && (state == TrashStatePurging || !deletedAt.After(cutoff))
	}
	b.Run("PublicHistory", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			count := 0
			for _, entry := range m.ListTrash() {
				if due(entry.ID, entry.State, entry.DeletedAt) {
					count++
				}
			}
			if count != 64 {
				b.Fatal(count)
			}
		}
	})
	b.Run("SweepOnly", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			count := 0
			for _, entry := range m.ListTrashForSweep() {
				if due(entry.ID, entry.State, entry.DeletedAt) {
					count++
				}
			}
			if count != 64 {
				b.Fatal(count)
			}
		}
	})
}
