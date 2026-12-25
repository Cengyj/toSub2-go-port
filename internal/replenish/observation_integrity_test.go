package replenish

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/privatefile"
)

func TestObservationRejectsBrokenRowsAndUnmeasuredZero(t *testing.T) {
	x := setup(t)
	now := time.Now().UTC()
	rows := []remote.Record{record("one", 0), record("two", 9101)}
	o := storedObservation{Schema: 1, Revision: x.c.Revision, Summary: Evaluate(x.p, observation(rows), now.Add(time.Second))}
	data, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	path := x.svc.path("cpa", "observation")
	if err := privatefile.Write(t.Context(), path, data); err != nil {
		t.Fatal(err)
	}
	state, err := x.svc.Status("cpa")
	if err != nil || state.Observation == nil || !state.Observation.QuotaComplete || state.Observation.Percent != 91.01 || len(state.Observation.Records) != 2 {
		t.Fatal("explicit zero not preserved", err)
	}
	for _, tc := range []string{"missing", "null", "negative", "over 100%", "null row", "missing row", "no rows", "no ID", "duplicate ID", "repeated out of scope", "bad count", "no count", "overcount", "empty eligible"} {
		t.Run(tc, func(t *testing.T) {
			var body map[string]any
			if err := json.Unmarshal(data, &body); err != nil {
				t.Fatal(err)
			}
			summary := body["Summary"].(map[string]any)
			rows := summary["records"].([]any)
			row := rows[0].(map[string]any)
			short, week := row["short"].(map[string]any), row["week"].(map[string]any)
			switch tc {
			case "missing":
				delete(short, "remainingBP")
			case "null":
				week["remainingBP"] = nil
			case "negative":
				week["remainingBP"] = -1
			case "over 100%":
				short["remainingBP"] = 10001
			case "null row":
				rows[0] = nil
			case "missing row":
				summary["records"] = rows[1:]
			case "no rows":
				delete(summary, "records")
			case "no ID":
				delete(row, "remoteId")
			case "duplicate ID":
				row["remoteId"] = "two"
			case "repeated out of scope":
				row["inScope"], row["remoteId"], summary["observedRecords"] = false, "two", 1
			case "bad count":
				summary["observedRecords"] = -1
			case "no count":
				delete(summary, "observedRecords")
			case "overcount":
				summary["normal"] = 3
			case "empty eligible":
				summary["eligibleRecords"] = -1
			}
			if err := commit(t.Context(), path, body); err != nil {
				t.Fatal(err)
			}
			state, err := x.svc.Status("cpa")
			if !errors.Is(err, ErrStorage) || state.Observation != nil {
				t.Fatal("invalid evidence used as a measurement", err)
			}
		})
	}
}

func TestObservationRequiresCurrentScopeAndPreservesPartialResults(t *testing.T) {
	x := setup(t)
	now := time.Now().UTC()
	row := record("one", 0)
	path := x.svc.path("cpa", "observation")
	summary := Evaluate(x.p, observation([]remote.Record{row, {}, {}}), now.Add(time.Second))
	for _, schema := range []int{0, 1, 2, 99} {
		body := map[string]any{"Revision": x.c.Revision, "GroupID": 0, "Summary": summary}
		if schema != 0 {
			body["Schema"] = schema
		}
		if err := commit(t.Context(), path, body); err != nil {
			t.Fatal(err)
		}
		state, err := x.svc.Status("cpa")
		if err != nil || (state.Observation != nil) != (schema == 1) {
			t.Fatalf("incorrect scope for CPA schema %d, %v", schema, err)
		}
		if v := state.Observation; v != nil && (!v.QuotaComplete || v.Percent != 0 || v.Normal != 1 || *v.ObservedRecords != 1 || len(v.Records) != 3) {
			t.Fatal("lost current observation")
		}
	}
	for _, change := range []func(*Summary){
		func(v *Summary) { v.SourceScope = "" },
		func(v *Summary) { v.QuotaBasis = "" },
		func(v *Summary) { v.QuotaBasis = "average" },
		func(v *Summary) { v.CountBasis = "" },
		func(v *Summary) { v.CountBasis = "visible_oauth_records" },
	} {
		prior := summary
		change(&prior)
		if err := commit(t.Context(), path, storedObservation{Schema: 1, Revision: x.c.Revision, Summary: prior}); err != nil {
			t.Fatal(err)
		}
		if state, err := x.svc.Status("cpa"); err != nil || state.Observation != nil {
			t.Fatal("obsolete cache projected into live measurements", err)
		}
	}
	summary.Complete, summary.CountComplete, summary.QuotaComplete = false, true, true
	summary.CountLow, summary.QuotaLow, summary.AdvanceLow = true, true, true
	summary.Records = []remote.Record{{InScope: true}}
	for _, reason := range []string{"satisfied", "management_forbidden", "range_incomplete"} {
		summary.Reason = reason
		in := storedObservation{Schema: 1, Revision: x.c.Revision, Summary: summary}
		if err := commit(t.Context(), path, &in); err != nil {
			t.Fatal(err)
		}
		state, err := x.svc.Status("cpa")
		v := state.Observation
		want := reason
		if want == "satisfied" {
			want = "range_incomplete"
		}
		if err != nil || v == nil || v.Reason != want || v.Complete || v.CountComplete || v.QuotaComplete || v.needsUpload() || len(v.Records) != 1 {
			t.Fatal("partial observation lost or treated as complete", err)
		}
	}
}

func TestObservationRowLimitBeforeExpansion(t *testing.T) {
	for _, row := range []string{"{}", "null"} {
		data := []byte(`{"\u017Fummary":{"recordſ":[` + strings.Repeat(row+",", maxObservationRecords) + row + `]}}`)
		var got storedObservation
		if !errors.Is(decodeObservation(data, &got), ErrStorage) || got.Summary.Records != nil {
			t.Fatal("oversized array of compact rows expanded")
		}
	}
	path := filepath.Join(t.TempDir(), "observation.json")
	saved := []byte(`{"Schema":1,"Revision":"prior"}`)
	if err := privatefile.Write(t.Context(), path, saved); err != nil {
		t.Fatal(err)
	}
	obs := storedObservation{Schema: 1, Summary: Summary{Records: make([]remote.Record, maxObservationRecords+1)}}
	for _, value := range []any{obs, &obs} {
		if err := commit(t.Context(), path, value); !errors.Is(err, ErrWrite) {
			t.Fatal("oversized observation committed", err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(saved, got) {
		t.Fatal("failed write replaced prior observation", err)
	}
}

func TestStoredQuotaNeverOutlivesItsMeasurement(t *testing.T) {
	x := setup(t)
	p := x.p
	p.TargetCount, p.ThresholdPercent = 1, 50
	p, err := x.svc.Save(t.Context(), "cpa", p)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, tc := range []struct {
		name                  string
		stamp, expires, until time.Time
		status                string
	}{
		{"old reading", now.Add(-11 * time.Minute), now.Add(time.Minute), now.Add(-time.Minute), "stale"},
		{"already expired", now.Add(-5 * time.Minute), now.Add(-time.Minute), now.Add(-time.Minute), "stale"},
		{"early reset", now.Add(-time.Minute), now.Add(time.Minute), now.Add(time.Minute), "known"},
		{"future deadline", now.Add(-time.Minute), now.Add(time.Hour), now.Add(9 * time.Minute), "known"},
		{"full age", now.Add(-time.Minute), now.Add(9 * time.Minute), now.Add(9 * time.Minute), "known"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := record("one", 100)
			r.Short.UpdatedAt, r.Short.ValidUntil = tc.stamp, tc.expires
			prior := storedObservation{Schema: 1, Revision: x.c.Revision, Summary: Evaluate(p, observation([]remote.Record{r}), now.Add(time.Second))}
			if err := commit(t.Context(), x.svc.path("cpa", "observation"), prior); err != nil {
				t.Fatal(err)
			}
			state, err := x.svc.Status("cpa")
			v := state.Observation
			if err != nil || v == nil || !v.Complete || !v.CountComplete || v.Normal != 1 || len(v.Records) != 1 {
				t.Fatal("quota validity changed a separate account count", err)
			}
			got := v.Records[0].Short
			live := tc.status == "known"
			if v.QuotaComplete != live || v.QuotaLow != live || (!live && v.Reason != "quota_incomplete") || got.Status != tc.status || got.RemainingBP != 100 || !got.ValidUntil.Equal(tc.until) {
				t.Fatalf("incorrect window %v, reason=%s", got, v.Reason)
			}
		})
	}
}

func TestCorruptSelectionDigestNeverAuthorizesDeletion(t *testing.T) {
	for _, tc := range []struct {
		field string
		value any
	}{
		{"projectMarkerDigests", nil},
		{"projectMarkerDigests", ""},
		{"projectMarkerDigests", "c:" + strings.Repeat("b", 64)},
		{"projectMarkerDigests", strings.Repeat("a", 63)},
		{"selectionDigests", nil},
		{"selectionDigests", ""},
		{"selectionDigests", "c:" + strings.Repeat("a", 63)},
		{"selectionDigests", "c:" + strings.Repeat("A", 64)},
		{"selectionDigests", "o:" + strings.Repeat("a", 64)},
	} {
		t.Run(tc.field, func(t *testing.T) {
			x := setup(t)
			x.c.Adapter = selectedDeleteFixture{x.f}
			x.f.rows = []remote.Record{record("42", 1000)}
			ctx := t.Context()
			at := observedSub2Selection(t, x, DefaultPolicy())
			path := x.svc.path("sub2api", "observation")
			var body map[string]any
			if err := read(path, &body); err != nil {
				t.Fatal(err)
			}
			body[tc.field] = map[string]any{"42": tc.value}
			if err := commit(ctx, path, body); err != nil {
				t.Fatal(err)
			}
			state, err := x.svc.Status("sub2api")
			if err != nil || state.Observation == nil || len(state.Observation.Records) != 1 || state.Observation.Records[0].RemoteID != "42" {
				t.Fatal("private selection evidence hid public diagnostics", err)
			}
			run, err := x.svc.DeleteSub2Account(ctx, newID(), 0, x.c.Revision, "42", at)
			if err != nil || x.f.deletes != 0 || run.CleanupDispatched != 0 || run.Code != "delete_account_unavailable" {
				t.Fatalf("incomplete proof permitted deletion: calls=%d code=%s err=%v", x.f.deletes, run.Code, err)
			}
		})
	}
}
