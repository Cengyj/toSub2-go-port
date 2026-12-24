package jobs

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"tosub2-go-port/internal/store"
)

func TestMetadataBlockBudgetAndCorruption(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC()
	a := &Job{ID: "one", Email: "one@example.test", CreatedAt: at, Logs: []string{"first", "second"}}
	b := &Job{ID: "two", Email: "two@example.test", CreatedAt: at}
	projection := metadataProjectionCache{}.begin(2)
	var blocks []metadataBlock
	for _, job := range []*Job{a, b} {
		block, err := projection.encodedJob(job)
		if err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, block)
	}
	trash := []map[string]any{}
	want, err := json.MarshalIndent(map[string]any{"version": 2, "jobs": []map[string]any{jobMetadata(a), jobMetadata(b)}, "trash": trash, "updated_at": at}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	got, err := encodeMetadata(blocks, trash, at, int64(len(want)))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("exact limit or multi-row formatting changed", err)
	}
	if _, err := encodeMetadata(blocks, trash, at, int64(len(want)-1)); !errors.Is(err, store.ErrJSONTooLarge) {
		t.Fatal("final newline missing from limit", err)
	}
	for _, bad := range []metadataBlock{{}, {data: blocks[0].data, size: 1}, {data: blocks[0].data, size: blocks[0].size, checksum: ^blocks[0].checksum}} {
		if data, err := encodeMetadata([]metadataBlock{bad}, trash, at, MetadataJSONLimit); !errors.Is(err, errInvalidProjection) || data != nil {
			t.Fatal("damaged projection produced a document", err)
		}
	}
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(t.Context(), 1, st, nil)
	defer m.cancel()
	m.jobs[a.ID] = a
	m.persistLocked()
	if m.lastPersistError != nil {
		t.Fatal(m.lastPersistError)
	}
	before, err := os.ReadFile(st.Path("job-meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	cached := m.metadataProjection.current[a.ID]
	cached.encoded.checksum++
	m.metadataProjection.current[a.ID] = cached
	m.persistLocked()
	after, err := os.ReadFile(st.Path("job-meta.json"))
	if !errors.Is(m.lastPersistError, errInvalidProjection) || err != nil || !bytes.Equal(before, after) || len(m.metadataProjection.current) != 0 {
		t.Fatal("corrupt block was published or retained", err)
	}
	m.persistLocked()
	if m.lastPersistError != nil || len(m.metadataProjection.current) != 1 {
		t.Fatal("valid subsequent commit could not rebuild cache", m.lastPersistError)
	}

	delete(m.jobs, a.ID)
	b.CreatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	m.jobs[b.ID] = b
	m.persistLocked()
	if m.lastPersistError == nil || len(m.metadataProjection.current) != 0 {
		t.Fatal("rejected row retained a deleted job")
	}
}
