package replenish

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/privatefile"
)

func TestStatusValidationIntervals(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name   string
		change func(*Summary, time.Time)
		future bool
	}{
		{"listing", func(v *Summary, end time.Time) { v.At = end.Add(-remote.ObservationTTL) }, false},
		{"health", func(v *Summary, end time.Time) { v.Records[0].ObservedAt = end.Add(-remote.ObservationTTL) }, false},
		{"short", func(v *Summary, end time.Time) { v.Records[0].Short.ValidUntil = end }, false},
		{"week", func(v *Summary, end time.Time) { v.Records[0].Week.ValidUntil = end }, false},
		{"future listing", func(v *Summary, end time.Time) { v.At = end }, true},
		{"future health", func(v *Summary, end time.Time) { v.Records[0].ObservedAt = end }, true},
		{"future quota", func(v *Summary, end time.Time) { v.Records[0].Short.UpdatedAt = end }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, scope := range []bool{false, true} {
				row := record("a", 1200)
				row.InScope, row.ObservedAt = scope, now
				row.Short.UpdatedAt, row.Week.UpdatedAt = now, now
				v := Summary{At: now, Complete: true, Records: []remote.Record{row}}
				end := now.Add(time.Second)
				tc.change(&v, end)
				got := statusDeadline(displaySummary(DefaultPolicy(), v, now), now)
				if tc.future {
					if !got.IsZero() {
						t.Fatal("reused future evidence", got)
					}
					continue
				}
				p := statusProof{from: now, until: got}
				if !got.Equal(end) || p.validAt(now.Add(-time.Nanosecond)) || !p.validAt(now) || !p.validAt(end.Add(-time.Nanosecond)) || p.validAt(end) {
					t.Fatal("wrong interval", got)
				}
			}
		})
	}
}

// Compare the actual conditional bytes (including reusing the last 200)
// with a fresh full read after every independent change. No elapsed-time
// assumptions about the host file system or its version support are needed.
func TestConditionalStatusEvidence(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	path := x.svc.path("cpa", "observation")
	v := storedObservation{Schema: 1, Revision: x.c.Revision, Summary: Evaluate(x.p, observation([]remote.Record{record("alpha", 1600)}), time.Now().Add(time.Second))}
	save := func() {
		t.Helper()
		if err := commit(ctx, path, v); err != nil {
			t.Fatal(err)
		}
	}
	var previous []byte
	var tag [sha256.Size]byte
	check := func() {
		t.Helper()
		body, digest, err := x.svc.StatusJSON(ctx, "cpa", tag)
		if err != nil {
			t.Fatal(err)
		}
		if body == nil {
			if previous == nil || digest != tag {
				t.Fatal("304 without a matching representation")
			}
			body = previous
		}
		state, err := x.svc.StatusContext(ctx, "cpa")
		if err != nil {
			t.Fatal(err)
		}
		full, err := json.Marshal(state)
		if err != nil || digest != sha256.Sum256(full) || !bytes.Equal(body, full) {
			t.Fatal("stale target status", err)
		}
		tag, previous = digest, body
	}
	save()
	check()
	check()
	initial := tag
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	other := bytes.ReplaceAll(raw, []byte("alpha"), []byte("bravo"))
	if bytes.Equal(raw, other) || len(raw) != len(other) {
		t.Fatal("bad fixture")
	}
	if err := privatefile.Write(ctx, path, other); err != nil {
		t.Fatal(err)
	}
	check()
	if initial == tag {
		t.Fatal("same size replacement hidden")
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	check()
	if initial != tag {
		t.Fatal("in-place rewrite hidden")
	}
	// Keep the ID, finish, size and independent hint unchanged. Neither
	// completion metadata nor a stale last.json describes these rows.
	r := historyRun(7)
	r.Target = "cpa"
	r.CandidateSkips = []UploadResult{{ID: "synthetic-a", Code: "identity_conflict"}}
	writeHistoryRun(t, x.svc, r)
	if err := commit(ctx, x.svc.path("cpa", "last"), r); err != nil {
		t.Fatal(err)
	}
	check()
	check()
	last := tag
	r.CandidateSkips[0].ID = "synthetic-b"
	writeHistoryRun(t, x.svc, r)
	check()
	if tag == last || !bytes.Contains(previous, []byte("synthetic-b")) {
		t.Fatal("same-size journal replacement hidden")
	}
	file := x.svc.runPath("cpa", r.OperationID)
	if err := privatefile.Write(ctx, file, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if body, _, err := x.svc.StatusJSON(ctx, "cpa", tag); !errors.Is(err, ErrStorage) || body != nil {
		t.Fatal("confirmed an unreadable journal", err)
	}
	writeHistoryRun(t, x.svc, r)
	check()
	initial = tag
	release, err := x.svc.admit("cpa", newID())
	if err != nil {
		t.Fatal(err)
	}
	check()
	release()
	if tag == initial {
		t.Fatal("missed current operation")
	}
	check()
	x.c.Revision = "other-revision"
	check()
	if bytes.Contains(previous, []byte("alpha")) {
		t.Fatal("observation survived connection switch")
	}
	x.c.Revision = v.Revision
	check()
	for _, at := range []time.Time{time.Now().Add(-time.Hour), time.Now().Add(time.Hour)} {
		v.Summary.At = at.UTC()
		save()
		check()
		check()
	}
	v.Summary.Complete = false
	v.Summary.Reason = "management_forbidden"
	v.Summary.At = time.Now().UTC()
	save()
	check()
	check()
	if err := privatefile.Write(ctx, path, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if body, _, err := x.svc.StatusJSON(ctx, "cpa", tag); !errors.Is(err, ErrStorage) || body != nil {
		t.Fatal("confirmed an unreadable file", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check()
}
