package replenish

import (
	"slices"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func TestAdvanceAndDeliveryJournalDigestCompatibility(t *testing.T) {
	x := setup(t)
	d, _ := accountReceiptFixture("cpa", x.c, "receipt", time.Now().UTC())
	key := advanceKey("journal-proof")
	for _, tc := range []struct {
		value string
		valid bool
	}{
		{key, true},
		{strings.ToUpper(key), true},
		{key[:63], false},
		{key[:63] + "z", false},
		{strings.Repeat(key, 1024), false},
	} {
		d.Digest = tc.value
		state := advanceState{Schema: 1, Target: d.Target, Instance: d.Instance, Processed: map[string]bool{tc.value: true}}
		if err := commit(t.Context(), x.svc.advancePath(d.Target, x.c), state); err != nil {
			t.Fatal(err)
		}
		_, err := x.svc.readAdvance(d.Target, x.c)
		if (err == nil) != tc.valid || validAccountDelivery(d) != tc.valid {
			t.Fatalf("journal digest contract changed for length %d", len(tc.value))
		}
	}
}

func TestAdvanceRedactedReceiptRequiresConsistentListing(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	p.TargetCount, p.AdvancePercent = 1, 100
	now := time.Now().UTC()
	owner, row := advanceTestOwner("sub2api", x.c, "42", now.Add(-110*time.Minute), now)
	legacy := row
	legacy.Binding = ""
	other := remote.Record{RemoteID: "43", Binding: owner.Binding}
	for _, tc := range []struct {
		name string
		rows []remote.Record
		want bool
	}{
		{"exact", []remote.Record{row}, true},
		{"legacy hidden marker", []remote.Record{legacy}, true},
		{"marker moved outside group", []remote.Record{legacy, other}, false},
		{"marker ambiguous outside group", []remote.Record{legacy, other, {RemoteID: "44", Binding: owner.Binding}}, false},
		{"duplicate marker", []remote.Record{row, other}, false},
		{"duplicate id", []remote.Record{legacy, {RemoteID: "42"}}, false},
		{"different upload", []remote.Record{{RemoteID: "42", Binding: "other", InScope: true}}, false},
		{"manual project marker", []remote.Record{{RemoteID: "42", ProjectMarker: "manual", InScope: true}}, false},
		{"unrecognized note", []remote.Record{{RemoteID: "42", UnrecognizedNote: true, InScope: true}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, got := advanceTestEvaluate(t, x.svc, "sub2api", p, x.c, []inventory.Item{owner}, tc.rows, now, true)
			if got.AdvanceLow != tc.want || (plan.source.RemoteID == "42") != tc.want || (got.Advance.Eligible == 1) != tc.want {
				t.Fatalf("receipt authorized wrong source: %+v", got.Advance)
			}
			if !tc.want && (got.Advance.UnknownTime != 1 || got.Advance.Reason != "advance_time_unknown") {
				t.Fatalf("ambiguous upload acquired a clock: %+v", got.Advance)
			}
		})
	}
	owner.RemoteID = ""
	if match := advanceUploadRow(indexRemoteRecords([]remote.Record{row}), owner, true); match == nil || match.RemoteID != row.RemoteID {
		t.Fatal("lost a unique marker for a receipt without an account ID")
	}
}

func TestAdvancePreservesObservationFailure(t *testing.T) {
	x := setup(t)
	now := time.Now().UTC()
	for _, summary := range []Summary{
		{At: now, Reason: "management_forbidden"},
		{At: now, Reason: "range_incomplete"},
		{At: now.Add(-10 * time.Minute), Complete: true, Reason: "observation_stale"},
	} {
		reason := summary.Reason
		plan, err := x.svc.evaluateAdvance(t.Context(), "cpa", advanceTestPolicy(), x.c, &summary, sourceEvidence{}, now)
		if err != nil || plan != nil || summary.AdvanceLow || summary.Reason != reason || summary.Advance == nil || summary.Advance.Reason != "advance_count_incomplete" {
			t.Errorf("lost primary observation failure %q: %+v, %v", reason, summary, err)
		}
	}
}

func TestAdvanceRedactedClockRejectsReusedLocalMarker(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	p.SourceScope = SourceAll
	now := time.Now().UTC()
	a, ar := advanceTestOwner("sub2api", x.c, "42", now.Add(-110*time.Minute), now)
	b, br := advanceTestOwner("sub2api", x.c, "43", now.Add(-110*time.Minute), now)
	b.History[0].Binding = a.Binding
	ar.Binding, br.Binding = "", ""
	for _, items := range [][]inventory.Item{{a, b}, {b, a}} {
		plan, got := advanceTestEvaluate(t, x.svc, "sub2api", p, x.c, items, []remote.Record{ar, br}, now, true)
		if got.AdvanceLow || got.Advance.Eligible != 0 || got.Advance.UnknownTime != 2 || plan.source.Key != "" {
			t.Fatalf("one ambiguous marker supplied two hidden upload clocks: %+v", got.Advance)
		}
	}
	other := a.History[0]
	other.OperationID, other.Binding = "independent", "independent"
	a.History = append(a.History, other)
	plan, got := advanceTestEvaluate(t, x.svc, "sub2api", p, x.c, []inventory.Item{a, b, a}, []remote.Record{ar, br}, now, true)
	if !got.AdvanceLow || got.Advance.Eligible != 1 || got.Advance.UnknownTime != 1 || plan.source.RemoteID != "42" {
		t.Fatalf("duplicate projections obscured an independent valid receipt: %+v", got.Advance)
	}
}

func TestAdvanceAmbiguousIDDoesNotReleaseReservedBatch(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	p.TargetCount, p.AdvancePercent = 1, 100
	now := time.Now().UTC()
	a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-110*time.Minute), now)
	items := []inventory.Item{a}
	plan, _ := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, []remote.Record{ar}, now, false)
	_, run := advanceTestReserve(t, x, "cpa", p, plan, x.add(t, 1, true)[0], "b", "saved")
	duplicate := ar
	duplicate.InScope = false
	plan, got := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, []remote.Record{ar, duplicate}, now, false)
	if got.Advance.Used != 1 || got.Advance.BatchID != run.AdvanceBatch.ID || got.AdvanceLow || plan.state.Processed[advanceKey("a")] {
		t.Fatalf("ambiguous account treated as gone: %+v", got.Advance)
	}
}

func TestAdvanceOrdersAndRetainsAllQuotaAliases(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	now := time.Now().UTC()
	a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-110*time.Minute), now)
	b, br := advanceTestOwner("cpa", x.c, "b", now.Add(-110*time.Minute), now)
	c, cr := advanceTestOwner("cpa", x.c, "c", now.Add(-100*time.Minute), now)
	d, dr := advanceTestOwner("cpa", x.c, "d", now.Add(-120*time.Minute), now)
	br.QuotaID, cr.QuotaID = ar.QuotaID, dr.QuotaID
	items, rows := []inventory.Item{c, b, d, a}, []remote.Record{br, cr, ar, dr}
	plan, _ := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
	members := plan.state.Batch.Members
	if len(members) != 2 || !slices.Equal(members[0].RemoteIDs, []string{"d", "c"}) ||
		!slices.Equal(members[1].RemoteIDs, []string{"a", "b"}) || plan.source.RemoteID != "d" {
		t.Fatal("cohort order or resource aliases changed", members)
	}
	state := plan.state
	state.Batch, state.Processed[advanceKey("c")] = nil, true
	if err := commit(t.Context(), x.svc.advancePath("cpa", x.c), state); err != nil {
		t.Fatal(err)
	}
	plan, got := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
	if len(plan.state.Batch.Members) != 1 || plan.source.RemoteID != "a" || got.Advance.Eligible != 1 {
		t.Fatal("a processed alias allowed another reserve", got.Advance)
	}
}

func TestAdvancePersistedCohortUsesCurrentQuotaRepresentative(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	p.TargetCount = 4
	now := time.Now().UTC()
	var items []inventory.Item
	var rows []remote.Record
	for _, id := range []string{"a", "b", "c", "d"} {
		item, row := advanceTestOwner("cpa", x.c, id, now.Add(-110*time.Minute), now)
		items, rows = append(items, item), append(rows, row)
	}
	plan, _ := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
	_, run := advanceTestReserve(t, x, "cpa", p, plan, x.add(t, 1, true)[0], "e", "saved")
	// Two new files now represent B's quota. Neither file changes the age
	// or position of B in its already reserved cohort.
	for _, id := range []string{"z", "y"} {
		item, row := advanceTestOwner("cpa", x.c, id, now, now)
		row.QuotaID = rows[1].QuotaID
		items, rows = append(items, item), append(rows, row)
	}
	rows[1].InScope = false
	plan, got := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
	if got.Advance.BatchID != run.AdvanceBatch.ID || got.Advance.Used != 1 || got.Advance.Eligible != 3 ||
		got.Advance.Remaining != 1 || plan.source.RemoteID != "b" {
		t.Fatal("representative replacement changed the saved cohort or multiplied its allowance", got.Advance)
	}
	// With no rows at all a complete listing can still retire the batch.
	plan, got = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, nil, now, false)
	if got.Advance.Used != 0 || got.AdvanceLow || len(plan.state.Processed) != 4 || !got.CountLow {
		t.Fatal("empty complete listing lost retirement or ordinary demand", got.Advance)
	}
}
