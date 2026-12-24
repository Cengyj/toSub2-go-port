package replenish

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/privatefile"
)

func TestInspectionIndexSmallAndPacked(t *testing.T) {
	ctx := t.Context()
	s := historyService(t, t.TempDir())
	path := s.path("cpa", "auto-inspections")
	stamp := time.Unix(1776000000, 333).UTC()
	entry := inspectionEntry{OperationID: "old-upload", Instance: "https://audit.invalid", RemoteID: "synthetic", Generation: 3, FirstSeenAt: stamp, OutsideScopeAt: stamp, ScopeRevision: "legacy"}
	idx := inspectionIndex{Schema: 1, Target: "cpa", Items: map[string]inspectionEntry{"legacy-key": entry}}
	if err := commit(ctx, path, idx); err != nil {
		t.Fatal(err)
	}
	plain, err := os.ReadFile(path)
	want, encErr := json.Marshal(idx)
	if err != nil || encErr != nil || !bytes.Equal(plain, want) {
		t.Fatal("changed the legacy format")
	}
	if got, err := s.inspectionIndex("cpa"); err != nil || !reflect.DeepEqual(got, idx) {
		t.Fatal("small read", err)
	}

	// The capacity probe uses genuine 100,000-row indexes. Here a single
	// oversized synthetic field isolates format dispatch and version checks.
	entry.OperationID = "next-upload"
	entry.Binding = strings.Repeat("x", maxMetadataSize)
	idx.Items["new-key/next-upload"] = entry
	if err := commit(ctx, path, &idx); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(path)
	var envelope packedMetadata
	if err != nil || len(stored) > maxMetadataSize || json.Unmarshal(stored, &envelope) != nil || envelope.Schema != packedInspectionSchema {
		t.Fatal("wrong envelope", err)
	}
	if json.Unmarshal(stored, new(inspectionIndex)) == nil || !errors.Is(read(path, new(storedObservation)), ErrStorage) || !errors.Is(read(path, new(Run)), ErrStorage) {
		t.Fatal("accepted outside the inspection decoder")
	}
	for _, svc := range []*Service{s, historyService(t, s.dataRoot)} {
		got, err := svc.inspectionIndex("cpa")
		if err != nil || !reflect.DeepEqual(got, idx) {
			t.Fatal("did not recover the entire index", err)
		}
	}
	for _, kind := range []string{"wrong-format", "wrong-sum", "truncated"} {
		bad := envelope
		switch kind {
		case "wrong-format":
			bad.Schema = packedObservationSchema
		case "wrong-sum":
			bad.SHA256 = strings.Repeat("0", 64)
		case "truncated":
			bad.Data = bad.Data[:len(bad.Data)-1]
		}
		data, err := json.Marshal(bad)
		if err != nil || privatefile.Write(ctx, path, data) != nil {
			t.Fatal("bad fixture")
		}
		if got, err := s.inspectionIndex("cpa"); !errors.Is(err, ErrStorage) || got.Items != nil {
			t.Fatal("accepted stale or corrupt index", kind)
		}
	}
	if err := privatefile.Write(ctx, path, plain); err != nil {
		t.Fatal(err)
	}
	if got, err := s.inspectionIndex("cpa"); err != nil || len(got.Items) != 1 || got.Items["legacy-key"].OperationID != "old-upload" {
		t.Fatal("lost replacement by ordinary file", err)
	}
}

func TestInspectionUpdateMatchesRestart(t *testing.T) {
	root := t.TempDir()
	s := historyService(t, root)
	ctx := t.Context()
	const target = "cpa"
	path := s.path(target, "auto-inspections")
	c := Connection{BaseURL: "https://fixture.invalid"}
	item := inventory.Item{ID: "local", Target: target, Instance: c.BaseURL, OperationID: "upload", Generation: 1, RemoteID: "remote", Binding: "marker", State: "accepted", Email: "m@example.invalid", UserID: "user", Workspace: "account"}
	at := time.Now().UTC().Add(-time.Minute)
	row := remote.Record{RemoteID: item.RemoteID, Binding: item.Binding, Email: item.Email, UserID: item.UserID, AccountID: item.Workspace, InScope: true, ObservedAt: at, State: remote.Normal}
	save := func(stamp time.Time, scheduled bool) {
		t.Helper()
		v := Summary{At: stamp, Complete: true, Records: []remote.Record{row}}
		if err := s.recordInspections(ctx, target, c, []inventory.Item{item}, v, scheduled); err != nil {
			t.Fatal(err)
		}
	}
	check := func() {
		t.Helper()
		got, err := s.inspectionIndex(target)
		want, coldErr := historyService(t, root).inspectionIndex(target)
		if err != nil || coldErr != nil || len(got.Items) == 0 || !reflect.DeepEqual(got, want) {
			t.Fatal("writer and restart differ", err, coldErr)
		}
	}
	save(at, false)
	if _, ok := s.inspections.Load(target); ok {
		t.Fatal("first write created an unsolicited cache")
	}
	check()
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A zero-offset legacy timestamp normalizes to Z on the next publication.
	legacy := bytes.ReplaceAll(original, []byte(`Z"`), []byte(`+00:00"`))
	if bytes.Equal(original, legacy) || privatefile.Write(ctx, path, legacy) != nil {
		t.Fatal("legacy fixture")
	}
	save(at.Add(time.Second), true)
	check()
	save(at.Add(2*time.Second).In(time.FixedZone("seconds", -79)), true)
	check()
	row.Reason = string([]byte{0xff})
	save(at.Add(3*time.Second), true)
	check()
	row.Reason = ""
	save(at.Add(4*time.Second), true)
	if value, ok := s.inspections.Load(target); ok && value.(cachedInspections).version.Inode != 0 {
		t.Fatal("did not replace the existing cache with a pending check")
	}
	check()
	if entry := readInspection(t, s, item); entry == nil || !entry.ObservedAt.Equal(at.Add(4*time.Second)) {
		t.Fatal("did not publish the latest inspection")
	}
	save(at.Add(5*time.Second), true)
	// An independent replacement must win even before the first post-write read.
	if privatefile.Write(ctx, path, original) != nil {
		t.Fatal("replacement")
	}
	check()
	if got := readInspection(t, s, item); got != nil {
		t.Fatal("served superseded evidence")
	}
	save(at.Add(6*time.Second), true)
	if privatefile.Write(ctx, path, []byte("{")) != nil {
		t.Fatal("bad fixture")
	}
	if _, err := s.inspectionIndex(target); !errors.Is(err, ErrStorage) {
		t.Fatal("served a hint after corruption")
	}
}
