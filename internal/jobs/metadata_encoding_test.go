package jobs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/store"
)

func TestMetadataCommitMatchesFormattedV2(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(t.Context(), 1, st, nil)
	defer m.cancel()
	at := time.Unix(1700000000, 123456789).UTC()
	active := &Job{ID: "active", Email: "active@example.test", Status: StatusImported, CreatedAt: at, Input: map[string]any{"password": "Synthetic-sensitive-canary"}, Logs: []string{"普通文本\n<note> & \"quoted\"", "Synthetic-sensitive-canary"}, LogEntries: []LogEntry{{Message: "Synthetic-sensitive-canary", At: at}}, Prompt: "Synthetic-sensitive-canary", AutoRepairPendingAccountIDs: []int{}}
	retained := &Job{ID: "retained", Email: "trash@example.test", Status: StatusCanceled, CreatedAt: at, Logs: []string{"first", "retained"}}
	entry := &TrashEntry{ID: "deleted", Email: retained.Email, State: TrashStateTrashed, DeletedAt: at, Jobs: []*Job{retained}}
	compare := func() {
		t.Helper()
		m.persistLocked()
		if m.lastPersistError != nil {
			t.Fatal(m.lastPersistError)
		}
		actual, err := os.ReadFile(st.Path("job-meta.json"))
		if err != nil {
			t.Fatal(err)
		}
		var header struct {
			Updated time.Time `json:"updated_at"`
		}
		if json.Unmarshal(actual, &header) != nil || header.Updated.IsZero() {
			t.Fatal("invalid timestamp")
		}
		rows := []map[string]any{}
		if m.jobs[active.ID] != nil {
			rows = append(rows, jobMetadata(active))
		}
		trash := []map[string]any{}
		if m.trash[entry.ID] != nil {
			trash = append(trash, map[string]any{"id": entry.ID, "email": entry.Email, "state": entry.State, "deletedAt": entry.DeletedAt, "purgeStartedAt": entry.PurgeStartedAt, "lastError": entry.LastError, "jobs": []map[string]any{jobMetadata(entry.Jobs[0])}})
		}
		want, err := json.MarshalIndent(map[string]any{"version": 2, "updated_at": header.Updated, "jobs": rows, "trash": trash}, "", "  ")
		if err != nil || !bytes.Equal(append(want, '\n'), actual) || bytes.Contains(actual, []byte("Synthetic-sensitive-canary")) {
			t.Fatal("committed bytes differ from the sanitized v2 document", err)
		}
	}
	compare()
	m.jobs[active.ID] = active
	compare()
	m.trash[entry.ID] = entry
	compare()
	compare()
	active.Logs[0] = "replacement"
	retained.Logs[1] = "next"
	compare()
	before, err := os.ReadFile(st.Path("job-meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	active.CreatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	m.persistLocked()
	bad, err := os.ReadFile(st.Path("job-meta.json"))
	if m.lastPersistError == nil || errors.Is(m.lastPersistError, store.ErrDurabilityUncertain) || err != nil || !bytes.Equal(before, bad) {
		t.Fatal("encoding failure changed the file")
	}
	active.CreatedAt = at
	compare()
	delete(m.jobs, active.ID)
	entry.Email, entry.Jobs = active.Email, []*Job{active}
	compare()
	delete(m.trash, entry.ID)
	m.jobs[active.ID] = active
	compare()
}

// Additional production commits, all synchronous and with a real temporary
// file. The 20 reader barrier is exercised in BenchmarkMetadataCommitLockWait.
func BenchmarkMetadataCommitMix(b *testing.B) {
	for _, tc := range []struct {
		name                         string
		count, lines, changes, trash int
	}{
		{"many", 1000, 20, 100, 0}, {"long", 100, 200, 1, 0}, {"trash", 1000, 20, 1, 200},
	} {
		b.Run(tc.name, func(b *testing.B) {
			m := scaleFixture(b, tc.count, tc.lines, true)
			targets := make([]*Job, tc.changes)
			for i := range targets {
				targets[i] = m.jobs[fmt.Sprintf("scale-%04d", i)]
			}
			for i := range tc.trash {
				key := fmt.Sprintf("scale-%04d", tc.count-1-i)
				j := m.jobs[key]
				delete(m.jobs, key)
				m.trash[key] = &TrashEntry{ID: key, Email: j.Email, State: TrashStateTrashed, DeletedAt: j.CreatedAt, Jobs: []*Job{j}}
			}
			if tc.name == "long" {
				for _, j := range m.jobs {
					for i := range j.Logs {
						j.Logs[i] += strings.Repeat(".", 160)
					}
				}
			}
			m.persistLocked()
			if m.lastPersistError != nil {
				b.Fatal(m.lastPersistError)
			}
			var samples []time.Duration
			b.ReportAllocs()
			for b.Loop() {
				start := time.Now()
				m.mu.Lock()
				for _, j := range targets {
					j.UpdatedAt = j.UpdatedAt.Add(time.Second)
				}
				m.persistLocked()
				err := m.lastPersistError
				m.mu.Unlock()
				if err != nil {
					b.Fatal(err)
				}
				samples = append(samples, time.Since(start))
			}
			reportQuantiles(b, samples)
			info, err := os.Stat(m.store.Path("job-meta.json"))
			if err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(info.Size()), "document-B")
			var saved struct {
				Jobs  []json.RawMessage `json:"jobs"`
				Trash []json.RawMessage `json:"trash"`
			}
			if err := m.store.ReadJSONWithLimit(b.Context(), "job-meta.json", &saved, MetadataJSONLimit); err != nil || len(saved.Jobs) != tc.count-tc.trash || len(saved.Trash) != tc.trash {
				b.Fatal("commit lost jobs or trash", err)
			}
		})
	}
}

// Include the full recovery batch, not just the first metadata write. Restore
// a fixed document before each iteration so one run cannot simplify the next.
func BenchmarkLocalMetadataRestore(b *testing.B) {
	for _, count := range []int{100, 1000} {
		b.Run(fmt.Sprintf("accounts-%d", count), func(b *testing.B) {
			m := scaleFixture(b, count, 20, true)
			var active, trash []map[string]any
			for i := range count {
				id := fmt.Sprintf("scale-%04d", i)
				j := m.jobs[id]
				row := jobMetadata(j)
				if i < count-count/10 {
					active = append(active, row)
				} else {
					trash = append(trash, map[string]any{"id": id, "email": j.Email, "state": TrashStateTrashed, "deletedAt": j.CreatedAt, "jobs": []any{row}})
				}
			}
			image, err := json.MarshalIndent(map[string]any{"version": 2, "jobs": active, "trash": trash, "updated_at": time.Unix(1700000000, 0).UTC()}, "", "  ")
			if err != nil {
				b.Fatal(err)
			}
			image = append(image, '\n')
			var samples []time.Duration
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				if err := m.store.WriteBytes(b.Context(), "job-meta.json", image); err != nil {
					b.Fatal(err)
				}
				restored := NewManager(b.Context(), 1, m.store, nil)
				restored.SetCredentialStore(credentials.NewMemoryStore())
				b.StartTimer()
				start := time.Now()
				err := restored.Restore(b.Context())
				elapsed := time.Since(start)
				b.StopTimer()
				restored.cancel()
				if err != nil || len(restored.jobs) != count-count/10 || len(restored.trash) != count/10 || len(restored.pending) != 0 || len(restored.active) != 0 {
					b.Fatal("restore did not retain both collections", err)
				}
				for _, j := range restored.jobs {
					if len(j.Logs) != 20 || len(j.LogEntries) != 20 {
						b.Fatal("incomplete history")
					}
				}
				samples = append(samples, elapsed)
				b.StartTimer()
			}
			reportQuantiles(b, samples)
			b.ReportMetric(float64(len(image)), "document-B")
		})
	}
}
