package replenish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/privatefile"
)

func TestManualTargetSharesAdmissionEvidence(t *testing.T) {
	x := setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := x.svc.ManualTargetContext(ctx, "cpa"); !errors.Is(err, context.Canceled) {
		t.Fatal("read ignored cancellation", err)
	}
	if _, err := x.svc.ManualTargetContext(t.Context(), "unknown"); !errors.Is(err, ErrPolicy) {
		t.Fatal("unrecognized target", err)
	}
	for _, target := range []string{"cpa", "sub2api"} {
		before, err := x.svc.Status(target)
		if err != nil {
			t.Fatal(err)
		}
		view, err := x.svc.ManualTargetContext(t.Context(), target)
		if err != nil || view.Policy.Revision != before.Policy.Revision || view.Running ||
			view.Connection.Revision != before.Connection.Revision || view.Connection.BaseURL != before.Connection.BaseURL ||
			(view.Connection.Sub2APIUpload != nil) != (target == "sub2api") {
			t.Fatalf("incorrect destination review for %s: %v", target, err)
		}
		done, err := x.svc.admit(target, newID())
		if err != nil {
			t.Fatal(err)
		}
		view, err = x.svc.ManualTargetContext(t.Context(), target)
		done()
		if err != nil || !view.Running {
			t.Fatal("missed live operation before journal publication", err)
		}
	}
	// A peer can hold a scheduled operation without a local active entry.
	id := newID()
	r := Run{Schema: 1, Target: "cpa", OperationID: id, Action: "auto-maintain", At: time.Now().UTC(), Code: "started", Scheduled: true,
		PolicySnapshot: &RunPolicy{IntervalMinutes: 5}, CleanupStage: automaticStage(false), ReplenishStage: &RunStage{Code: "started"}}
	unlock, err := x.svc.lock("cpa", "operation/"+id)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := commit(t.Context(), x.svc.runPath("cpa", id), r); err != nil {
		t.Fatal(err)
	}
	path := x.svc.path("cpa", "scheduled-operation")
	if err := commit(t.Context(), path, inspectionReference{id, 5}); err != nil {
		t.Fatal(err)
	}
	view, err := x.svc.ManualTargetContext(t.Context(), "cpa")
	if err != nil || !view.Running {
		t.Fatal("missed a scheduled operation in another instance", err)
	}
	if err := commit(t.Context(), path, inspectionReference{id, -1}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.svc.ManualTargetContext(t.Context(), "cpa"); !errors.Is(err, ErrStorage) {
		t.Fatal("trusted a malformed schedule", err)
	}
	if err := privatefile.Write(t.Context(), x.svc.path("cpa", "policy"), []byte("{")); err != nil {
		t.Fatal(err)
	}
	if _, err := x.svc.ManualTargetContext(t.Context(), "cpa"); !errors.Is(err, ErrPolicyUnreadable) {
		t.Fatal("trusted a malformed policy", err)
	}
}

func TestStatusAdvanceKeepsObservationFailure(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	p.CPACleanupMode = CPACleanupTerminal
	p.Revision, p.ConfigRevision = x.p.Revision, x.c.Revision
	if _, err := x.svc.Save(t.Context(), "cpa", p); err != nil {
		t.Fatal(err)
	}
	// An invalid item must neither replace an existing observation error nor
	// leave a satisfied result when local evidence was needed but unavailable.
	dir := filepath.Join(x.svc.dataRoot, "credential-inventory", "v1", "items")
	if err := privatefile.EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Write(t.Context(), filepath.Join(dir, strings.Repeat("a", 64)+".json"), []byte("{")); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, tc := range []struct {
		prior         Summary
		want, advance string
	}{
		{Summary{At: now, Reason: "management_forbidden"}, "management_forbidden", "advance_count_incomplete"},
		{Summary{At: now, Reason: "range_incomplete"}, "range_incomplete", "advance_count_incomplete"},
		{Summary{At: now.Add(-11 * time.Minute), Complete: true}, "observation_stale", "advance_count_incomplete"},
		{Summary{At: now, Complete: true}, "count_low", "advance_state_unavailable"},
		{Summary{At: now, Complete: true, Records: []remote.Record{record("a", 10000), record("b", 10000)}}, "advance_state_unavailable", "advance_state_unavailable"},
	} {
		tc.prior.SourceScope, tc.prior.QuotaBasis, tc.prior.CountBasis = p.SourceScope, p.QuotaBasis, "verified_identities"
		if tc.prior.Complete {
			tc.prior.ObservedRecords = new(len(tc.prior.Records))
		}
		obs := storedObservation{Schema: 1, Revision: x.c.Revision, Summary: tc.prior}
		if err := commit(t.Context(), x.svc.path("cpa", "observation"), obs); err != nil {
			t.Fatal(err)
		}
		state, err := x.svc.Status("cpa")
		got := state.Observation
		if err != nil || got == nil || got.Reason != tc.want || got.AdvanceLow || got.Advance == nil ||
			got.Advance.Reason != tc.advance || got.Advance.Limit != 1 {
			t.Fatalf("want reason %s and %s, got %+v (%v)", tc.want, tc.advance, got, err)
		}
	}
}

func TestStatusAdvanceRetainsPrivateSub2SelectionEvidence(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	p := advanceTestPolicy()
	p.TargetCount, p.AdvancePercent, p.ConfigRevision = 1, 100, x.c.Revision
	p, err := x.svc.Save(ctx, "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	i, r := advanceTestOwner("sub2api", x.c, "42", now.Add(-110*time.Minute), now)
	i.Revision, i.ImportedAt = 4, i.UploadedAt
	dir := filepath.Join(x.svc.dataRoot, "credential-inventory", "v1", "items")
	if err := commit(ctx, filepath.Join(dir, i.ID+".json"), map[string]any{"schema": 1, "item": i, "fingerprint": i.ID, "materialOperation": "synthetic-test"}); err != nil {
		t.Fatal(err)
	}
	on := true
	r.Account = &remote.AccountSettings{Status: "active", Schedulable: &on}
	private := projectMarkerDigest("synthetic creation time or private note")
	entry := func(value string) *string { return &value }
	for _, tc := range []struct {
		name, binding string
		marker, stamp *string
		old, want     bool
	}{
		{"exact old", i.Binding, nil, nil, true, false},
		{"exact current", i.Binding, nil, nil, false, true},
		{"hidden old", "", nil, nil, true, false},
		{"no note", "", nil, nil, false, true},
		{"timestamp", "", nil, entry("c:" + private), false, true},
		{"other project", "", entry(private), nil, false, false},
		{"unknown note", "", nil, entry("n:" + private), false, false},
		{"bad stamp", "", nil, entry("c:invalid"), false, false},
		{"bad stamp prefix", "", nil, entry("x:" + private), false, false},
		{"bad stamp case", "", nil, entry("c:" + strings.ToUpper(private)), false, false},
		{"empty selection entry", "", nil, entry(""), false, false},
		{"empty project entry", "", entry(""), nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.Binding = tc.binding
			o := remote.Observation{Complete: true, ObservedAt: now, IdentitiesRedacted: true, Records: []remote.Record{r}}
			saved := storedObservation{Schema: 2, Revision: x.c.Revision, Summary: Evaluate(p, o, now), ProjectMarkerDigests: map[string]string{}}
			if !tc.old {
				saved.SelectionIdentityChecked = true
				saved.SelectionDigests = map[string]string{}
			}
			if tc.marker != nil {
				saved.ProjectMarkerDigests[r.RemoteID] = *tc.marker
			}
			if tc.stamp != nil {
				saved.SelectionDigests[r.RemoteID] = *tc.stamp
			}
			if err := commit(ctx, x.svc.path("sub2api", "observation"), saved); err != nil {
				t.Fatal(err)
			}
			s, err := New(x.svc.dataRoot, inventory.NewMetadata(x.svc.dataRoot), x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close(context.Background())
			state, err := s.Status("sub2api")
			got := state.Observation
			if tc.old {
				if err != nil || got != nil {
					t.Fatal("obsolete selection evidence reached live status", err)
				}
				return
			}
			if err != nil || got == nil || got.Advance == nil || got.AdvanceLow != tc.want || (got.Advance.Eligible == 1) != tc.want {
				t.Fatalf("wrong clock after reload: %+v, %v", got, err)
			}
			data, err := json.Marshal(state)
			if err != nil || bytes.Contains(data, []byte(private)) || bytes.Contains(data, []byte("selectionDigests")) {
				t.Fatal("private selection evidence escaped")
			}
			// Earlier snapshots checked stock bindings across all groups.
			// Missing project-note coverage affects only account receipts.
			if tc.want {
				o.Records = append(o.Records, remote.Record{RemoteID: "43", InScope: false})
				saved.Summary = Evaluate(p, o, now)
				if err := commit(ctx, x.svc.path("sub2api", "observation"), saved); err != nil {
					t.Fatal(err)
				}
				withOtherGroup, err := s.Status("sub2api")
				if err != nil || withOtherGroup.Observation == nil || !withOtherGroup.Observation.AdvanceLow {
					t.Fatal("an unrelated group invalidated an inventory binding", err)
				}
			}
		})
	}
}

func TestScheduleDueChecksCurrentConfig(t *testing.T) {
	x := setup(t)
	choice, err := x.svc.SelectAutomaticTarget(t.Context(), "cpa", 0)
	if err != nil {
		t.Fatal(err)
	}
	clock := targetSchedule{due: time.Now().Add(time.Hour)}
	x.svc.confirmedTargetFile = nil
	x.svc.runScheduled(t.Context(), "cpa", &clock)
	if x.svc.confirmedTargetFile != nil {
		t.Fatal("early tick re-read durable selection")
	}
	if _, err := x.svc.SelectAutomaticTarget(t.Context(), "sub2api", choice.Revision); err != nil {
		t.Fatal(err)
	}
	clock.due = time.Time{}
	x.svc.runScheduled(t.Context(), "cpa", &clock)
	if !clock.due.IsZero() || x.f.creates+x.f.deletes+x.calls != 0 {
		t.Fatal("due tick used a previously selected target")
	}
}
