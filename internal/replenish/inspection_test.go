package replenish

import (
	"context"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func readInspection(t *testing.T, s *Service, item inventory.Item) *inventory.AutoInspection {
	t.Helper()
	items := []inventory.Item{item}
	if err := s.AnnotateAutoInspections(t.Context(), items); err != nil {
		t.Fatal(err)
	}
	return items[0].AutoInspection
}

func TestScheduledInspectionsTrackTheLastProblemEpisode(t *testing.T) {
	x := setup(t)
	item := x.add(t, 1, false)[0]
	run := x.manual(t, "cpa", newID(), selections(item))
	if run.Accepted != 1 || run.Results[0].State != "verified" {
		t.Fatal(run)
	}
	item, err := x.repo.Get(t.Context(), item.ID)
	if err != nil {
		t.Fatal(err)
	}
	x.p.CleanupEnabled = true
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	// This reader represents another local process and has no remote adapter
	// or protected material store. Polls must notice atomic file replacement.
	reader, err := New(x.svc.dataRoot, nil, Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close(context.Background())
	x.f.rows[0].State, x.f.rows[0].Reason = remote.Rejected, "upstream_401"
	for _, action := range []string{"observe", "preview", "execute", "cleanup-preview", "cleanup"} {
		x.act(t, action)
		if got := readInspection(t, reader, item); got != nil {
			t.Fatalf("%s generated a scheduled inspection: %+v", action, got)
		}
	}
	check := func(action, state, reason string) inventory.AutoInspection {
		t.Helper()
		x.f.rows[0].State, x.f.rows[0].Reason, x.f.rows[0].ObservedAt = state, reason, time.Now().UTC()
		last := x.act(t, action)
		got := readInspection(t, reader, item)
		if got == nil || got.State != state || got.Reason != reason || !got.ObservedAt.Equal(last.Observation.At) {
			t.Fatalf("action=%s state=%s inspection=%+v", action, state, got)
		}
		return *got
	}
	first := check("automatic", remote.Rejected, "upstream_401")
	if !first.ObservedAt.Equal(first.LastProblemAt) {
		t.Fatal(first)
	}
	for _, state := range []string{remote.Rejected, remote.Limited, remote.Failed, remote.Unknown, remote.Stale, remote.Disabled, remote.Normal} {
		next := check("automatic", state, "")
		if !next.ObservedAt.After(first.ObservedAt) || !next.LastProblemAt.Equal(first.LastProblemAt) {
			t.Fatal("continuous problem, inconclusive evidence or recovery changed the discovery time", next)
		}
	}
	second := check("auto-cleanup", remote.Disabled, "manager_disabled")
	if !second.LastProblemAt.After(first.LastProblemAt) || !second.LastProblemAt.Equal(second.ObservedAt) {
		t.Fatal("new problem after recovery was not timestamped", second)
	}
	x.f.err = remote.ErrManagementForbidden
	x.act(t, "automatic")
	if got := readInspection(t, reader, item); got == nil || *got != second {
		t.Fatal("management rejection replaced individual evidence", got)
	}
	stored, err := x.repo.Get(t.Context(), item.ID)
	if err != nil || stored.Revision != item.Revision || stored.State != "verified" || len(stored.History) != len(item.History) {
		t.Fatal("observation mutated the owned grant", err)
	}
}

func TestScheduledInspectionRequiresUniqueInScopeIdentity(t *testing.T) {
	x := setup(t)
	first := inventory.Item{ID: "first", UserID: "user-1", Workspace: "shared", Email: "member@example.invalid", Generation: 1,
		OperationID: "upload-A", Target: "cpa", Instance: x.c.BaseURL, Binding: "binding-A", RemoteID: "remote-A", State: "verified"}
	second := first
	second.ID, second.UserID, second.OperationID, second.Binding, second.RemoteID = "second", "user-2", "upload-B", "binding-B", "remote-B"
	items := []inventory.Item{first, second}
	now := time.Now().UTC()
	row := remote.Record{InScope: true, Binding: first.Binding, RemoteID: first.RemoteID, UserID: first.UserID, Email: first.Email, AccountID: first.Workspace,
		State: remote.Invalid, Reason: "terminal_renewal_and_current_401", ObservedAt: now}
	for _, change := range []func(*remote.Record){
		func(r *remote.Record) { r.InScope = false }, func(r *remote.Record) { r.Binding = "" },
		func(r *remote.Record) { r.UserID = second.UserID }, func(r *remote.Record) { r.RemoteID = second.RemoteID },
	} {
		bad := row
		change(&bad)
		if err := x.svc.recordInspections(t.Context(), "cpa", x.c, items, Summary{Complete: true, At: now, Records: []remote.Record{bad}}, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, summary := range []Summary{
		{Complete: true, At: now, Records: []remote.Record{row, row}},
		{Complete: false, At: now, Records: []remote.Record{row}},
		{Complete: true, At: now.Add(-time.Hour), Records: []remote.Record{row}},
	} {
		if err := x.svc.recordInspections(t.Context(), "cpa", x.c, items, summary, true); err != nil {
			t.Fatal(err)
		}
	}
	if got := readInspection(t, x.svc, first); got != nil {
		t.Fatal("ambiguous, incomplete, stale or out-of-scope inspection", got)
	}
	row.ObservedAt = now.Add(-time.Hour)
	o := Summary{Complete: true, At: now, Records: []remote.Record{row}}
	if err := x.svc.recordInspections(t.Context(), "cpa", x.c, items, o, true); err != nil {
		t.Fatal(err)
	}
	if got := readInspection(t, x.svc, first); got == nil || got.State != remote.Stale || !got.LastProblemAt.IsZero() {
		t.Fatal("old rejection stamped as new evidence", got)
	}
	if got := readInspection(t, x.svc, second); got != nil {
		t.Fatal("another workspace member inherited the inspection", got)
	}
	for _, alter := range []func(*inventory.Item){
		func(i *inventory.Item) { i.Target = "sub2api" }, func(i *inventory.Item) { i.Instance += "/replaced" },
		func(i *inventory.Item) { i.Generation++ }, func(i *inventory.Item) { i.Binding = "new-binding" },
		func(i *inventory.Item) { i.OperationID = "another-upload" }, func(i *inventory.Item) { i.RemoteID = "another-resource" },
	} {
		other := first
		alter(&other)
		if got := readInspection(t, x.svc, other); got != nil {
			t.Fatal("replaced identity inherited the inspection", got)
		}
	}
}

func TestCachedEvidenceCannotRestartOrCloseAnInspectionProblem(t *testing.T) {
	var entry inspectionEntry
	now := time.Now().UTC()
	seen := now.Add(-2 * time.Minute)
	rejected := remote.Record{State: remote.Rejected, Reason: "upstream_401", ObservedAt: seen}
	entry.observe(&rejected, now, now)
	normal := remote.Record{State: remote.Normal, ObservedAt: seen.Add(-time.Second)}
	entry.observe(&normal, now.Add(time.Second), now.Add(time.Second))
	if entry.State != remote.Stale || !entry.ProblemOpen || !entry.LastProblemAt.Equal(now) {
		t.Fatal("older cached normal closed the issue", entry)
	}
	normal.ObservedAt = now.Add(time.Second)
	entry.observe(&normal, now.Add(2*time.Second), now.Add(2*time.Second))
	entry.observe(&rejected, now.Add(3*time.Second), now.Add(3*time.Second))
	if entry.State != remote.Stale || entry.ProblemOpen || !entry.LastProblemAt.Equal(now) {
		t.Fatal("older rejection started a new problem", entry)
	}
}

func TestRedactedInspectionNeedsReceiptAndRecordsOnlyUncertainty(t *testing.T) {
	x := setup(t)
	item := inventory.Item{ID: "fixture", OperationID: "created", Target: "sub2api", Instance: x.c.BaseURL, Binding: "fixture-note", RemoteID: "8", Generation: 1, State: "accepted"}
	now := time.Now().UTC()
	row := remote.Record{RemoteID: "8", Binding: item.Binding, InScope: true, State: remote.Disabled, Reason: "manager_disabled", ObservedAt: now}
	obs := Summary{Complete: true, At: now, IdentitiesRedacted: true}
	for _, broken := range [][]remote.Record{{}, {row, row}, {{RemoteID: "8", Binding: "another", InScope: true}}, {{RemoteID: "9", Binding: item.Binding, InScope: true}}} {
		obs.Records = broken
		if err := x.svc.recordInspections(t.Context(), "sub2api", x.c, []inventory.Item{item}, obs, true); err != nil || readInspection(t, x.svc, item) != nil {
			t.Fatal("ambiguous record acquired a scheduled inspection", err)
		}
	}
	obs.Records = []remote.Record{row}
	if err := x.svc.recordInspections(t.Context(), "sub2api", x.c, []inventory.Item{item}, obs, true); err != nil {
		t.Fatal(err)
	}
	if got := readInspection(t, x.svc, item); got == nil || !got.ObservedAt.Equal(now) || got.Reason != "scoped_grant_redacted" || got.State != remote.Unknown || !got.LastProblemAt.IsZero() {
		t.Fatal("redacted current grant inherited status or issue time", got)
	}
}

func TestUnreadableInspectionPreservesInventoryAndReceipts(t *testing.T) {
	x := setup(t)
	items := x.add(t, 2, false)
	x.manual(t, "cpa", newID(), selections(items[0]))
	uploaded, err := x.repo.Get(t.Context(), items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	x.act(t, "automatic")
	if got := readInspection(t, x.svc, uploaded); got == nil || got.State != remote.Normal {
		t.Fatal("initial inspection", got)
	}
	// Corrupt only the display index; the fresh observation and all durable
	// ownership records are still readable.
	if err := commit(t.Context(), x.svc.path("cpa", "auto-inspections"), struct{ Schema int }{99}); err != nil {
		t.Fatal(err)
	}
	if got := readInspection(t, x.svc, uploaded); got == nil || got.State != "unavailable" || !got.ObservedAt.IsZero() || !got.LastProblemAt.IsZero() {
		t.Fatal("read failure misrepresented as a personal credential issue", got)
	}
	if got := readInspection(t, x.svc, items[1]); got != nil {
		t.Fatal("unrelated pending credential gained an inspection", got)
	}
	run := x.act(t, "automatic")
	if run.Code != "inventory_empty" || run.InspectionCode != "inspection_write_failed" || x.f.creates != 1 {
		t.Fatal("inspection index masked the independent policy outcome", run)
	}
}
