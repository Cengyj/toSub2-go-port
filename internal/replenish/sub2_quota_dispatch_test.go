package replenish

import (
	"context"
	"strconv"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// The fixture uses the list shape which supplies quota snapshots but withholds
// the grant identity. Its policy must reason from visible rows and receipts.
type sub2QuotaFixture struct{ *fixtureRemote }

// The new account is visible and shares its quota owner's unchanged cached
// windows. Fetching the list again changes only the local observation time.
type cachedOwnerFixture struct{ sub2QuotaFixture }

func (f cachedOwnerFixture) Create(ctx context.Context, d remote.Dispatch) (string, error) {
	id, err := f.sub2QuotaFixture.Create(ctx, d)
	if err == nil {
		added := &f.rows[len(f.rows)-1]
		added.QuotaID, added.Short, added.Week = f.rows[0].QuotaID, f.rows[0].Short, f.rows[0].Week
	}
	return id, err
}

func TestQuotaOnlyUnchangedWindowsEndRoundAfterOneSave(t *testing.T) {
	x := setup(t)
	x.c.Adapter = cachedOwnerFixture{sub2QuotaFixture{x.f}}
	x.f.rows = []remote.Record{record("100", 500)}
	p := DefaultPolicy()
	p.CountEnabled, p.QuotaEnabled, p.CooldownMinutes, p.ConfigRevision = false, true, 0, x.c.Revision
	p, err := x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	x.add(t, 3, true)
	run, err := x.svc.Act(t.Context(), "sub2api", "execute", newID(), p.Revision, x.c.Revision)
	if err != nil || x.f.creates != 1 || x.f.deletes != 0 || run.Accepted != 1 || run.Code != "saved_waiting_quota_reading" {
		t.Fatalf("unchanged quota windows: creates=%d deletes=%d accepted=%d result=%s error=%v", x.f.creates, x.f.deletes, run.Accepted, run.Code, err)
	}
}

func (f sub2QuotaFixture) Observe(ctx context.Context) (remote.Observation, error) {
	raw, err := f.fixtureRemote.Observe(ctx)
	on := true
	rows := make([]remote.Record, 0, len(raw.Records))
	for _, row := range raw.Records {
		row.Short.Source, row.Week.Source = remote.Sub2QuotaSnapshotSource, remote.Sub2QuotaSnapshotSource
		row.Account = &remote.AccountSettings{Status: "active", Schedulable: &on}
		row.Email, row.AccountID, row.UserID, row.State = "", "", "", remote.Unknown
		rows = append(rows, row)
	}
	raw.Records, raw.IdentitiesRedacted = rows, true
	return raw, err
}

func (f sub2QuotaFixture) Prepare(account map[string]any, operationID string) (remote.Dispatch, error) {
	d, err := f.fixtureRemote.Prepare(account, operationID)
	d.RemoteID = ""
	return d, err
}

func (f sub2QuotaFixture) Create(ctx context.Context, d remote.Dispatch) (string, error) {
	id, err := f.fixtureRemote.Create(ctx, d)
	if err != nil {
		return id, err
	}
	id = strconv.Itoa(f.creates)
	f.rows[len(f.rows)-1].RemoteID, f.rows[len(f.rows)-1].QuotaID = id, "owner-"+id
	return id, nil
}

func TestSub2QuotaTriggersAfterConfirmedManualUploads(t *testing.T) {
	for _, change := range []string{"prior account disappeared", "notes changed"} {
		t.Run(change, func(t *testing.T) {
			x := setup(t)
			ctx := t.Context()
			x.c.Adapter = sub2QuotaFixture{x.f}
			p := DefaultPolicy()
			p.Enabled, p.QuotaEnabled = true, true
			p.TargetCount, p.ThresholdPercent, p.CooldownMinutes = 2, 15, 0
			p.ConfigRevision = x.c.Revision
			p, err := x.svc.Save(ctx, "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			items := x.add(t, 4, true)
			manual, err := x.svc.ManualUpload(ctx, "sub2api", newID(), p.Revision, x.c.Revision, selections(items[0], items[1]))
			if err != nil || manual.Accepted != 2 {
				t.Fatal("manual uploads", manual.Code, err)
			}
			if change == "prior account disappeared" {
				// Persist proof that this exact manual upload was previously
				// visible, before simulating its removal outside this console.
				inspected, err := x.svc.Act(ctx, "sub2api", "automatic", newID(), p.Revision, x.c.Revision)
				if err != nil || inspected.Code != "satisfied" || inspected.Pending != 0 || inspected.Dispatched != 0 {
					t.Fatal("prior complete inspection", inspected.Code, err)
				}
				x.f.rows[0] = record("100", 500)
			} else {
				x.f.rows[0].Binding = ""
			}
			x.f.rows[0].Short.RemainingBP, x.f.rows[1].Short.RemainingBP = 500, 800
			remaining := 200
			x.f.createdRemainingBP = &remaining
			act := func(action string) Run {
				t.Helper()
				r, err := x.svc.Act(ctx, "sub2api", action, newID(), p.Revision, x.c.Revision)
				if err != nil {
					t.Fatal(action, err)
				}
				return r
			}
			preview := act("preview")
			if preview.Code != "plan_ready" || preview.Planned != 1 || preview.Trigger != "quota_low" || preview.InitialObservation.Percent != 13 || preview.InitialObservation.policyCount() != 2 || x.f.creates != 2 {
				t.Fatalf("quota-only preview: %+v", preview)
			}
			run := act("automatic")
			if run.Code != "satisfied" || run.Trigger != "quota_low" || run.Dispatched != 1 || run.Accepted != 1 || run.Pending != 0 || run.Observation.Percent != 15 || x.f.creates != 3 {
				t.Fatalf("quota-only dispatch: %+v", run)
			}
			if len(run.Claims) != 1 || run.Claims[0].ID == items[0].ID || run.Claims[0].ID == items[1].ID {
				t.Fatal("reused an already manually uploaded credential")
			}
			if next := act("automatic"); next.Code != "satisfied" || next.Dispatched != 0 || x.f.creates != 3 {
				t.Fatal("extra dispatch after the quota target was reached", next.Code)
			}
			for i, result := range manual.Results {
				item, err := x.repo.Get(ctx, items[i].ID)
				if err != nil || item.State != "accepted" || item.RemoteID != result.RemoteID || item.OperationID != result.OperationID {
					t.Fatal("old receipt was lost", i, err)
				}
			}
		})
	}
}

func TestMissingSub2AccountOnlyHoldsIfDeliveryIsUnknown(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	item := inventory.Item{ID: "item", Target: "sub2api", Instance: x.c.BaseURL, OperationID: "upload", Generation: 3, State: "accepted", Binding: "note", RemoteID: "11"}
	now := time.Now().UTC()
	summary := Summary{At: now, Complete: true, IdentitiesRedacted: true}
	entry := inspectionEntry{
		AutoInspection: inventory.AutoInspection{ObservedAt: now.Add(-time.Minute)},
		Instance:       item.Instance, Generation: item.Generation, Binding: item.Binding, RemoteID: item.RemoteID, OperationID: item.OperationID,
	}
	for _, tc := range []struct {
		name        string
		change      func(*inspectionEntry, *inventory.Item)
		wantPending int
	}{
		{"previously visible", func(*inspectionEntry, *inventory.Item) {}, 0},
		{"never observed", func(e *inspectionEntry, _ *inventory.Item) { e.ObservedAt = time.Time{} }, 0},
		{"different upload", func(e *inspectionEntry, _ *inventory.Item) { e.OperationID = "old-upload" }, 0},
		{"older generation", func(e *inspectionEntry, _ *inventory.Item) { e.Generation-- }, 0},
		{"different remote ID", func(e *inspectionEntry, _ *inventory.Item) { e.RemoteID = "22" }, 0},
		{"different binding", func(e *inspectionEntry, _ *inventory.Item) { e.Binding = "old-binding" }, 0},
		{"different instance", func(e *inspectionEntry, _ *inventory.Item) { e.Instance = "https://other.invalid" }, 0},
		{"upload not confirmed", func(_ *inspectionEntry, i *inventory.Item) { i.State = "upload_unknown"; i.RemoteID = "" }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, i := entry, item
			tc.change(&e, &i)
			idx := inspectionIndex{Schema: 1, Target: i.Target, Items: map[string]inspectionEntry{i.ID: e}}
			if err := commit(ctx, x.svc.path(i.Target, "auto-inspections"), idx); err != nil {
				t.Fatal(err)
			}
			got, err := x.svc.reconcile(ctx, i.Target, x.c, []inventory.Item{i}, summary, true, nil)
			if err != nil || got != tc.wantPending {
				t.Fatalf("pending = %d, want %d, error %v", got, tc.wantPending, err)
			}
		})
	}
}

func TestSub2CountGapUsesEarlierManualObservationAfterRestart(t *testing.T) {
	for _, outcome := range []string{"saved receipt", "lost response"} {
		t.Run(outcome, func(t *testing.T) {
			x := setup(t)
			x.c.Adapter = sub2QuotaFixture{x.f}
			ctx := t.Context()
			p := DefaultPolicy()
			p.Enabled, p.TargetCount, p.CooldownMinutes, p.ConfigRevision = true, 1, 0, x.c.Revision
			p, err := x.svc.Save(ctx, "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			items := x.add(t, 2, true)
			x.f.uncertain = outcome == "lost response"
			run := x.manual(t, "sub2api", newID(), selections(items[0]))
			if outcome == "lost response" {
				if run.Results[0].Outcome != "unknown" || run.Results[0].RemoteID != "" || x.f.creates != 1 {
					t.Fatal(run)
				}
				// The manager allocated this ID before its creation response was lost.
				// Only the first subsequent listing exposes the ID to the console.
				x.f.rows[0].RemoteID = "1"
				x.f.uncertain = false
			} else if run.Accepted != 1 || x.f.creates != 1 {
				t.Fatal(run)
			}
			act := func(action string) Run {
				t.Helper()
				r, err := x.svc.Act(ctx, "sub2api", action, newID(), p.Revision, x.c.Revision)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			created := x.f.rows[0]
			x.f.rows = nil
			plan := act("preview")
			if x.f.creates != 1 || (outcome == "lost response" && (plan.Code != "plan_ready" || plan.Pending != 1 || plan.Planned != 1)) ||
				(outcome == "saved receipt" && (plan.Code != "plan_ready" || plan.Pending != 0 || plan.Planned != 1)) {
				t.Fatal("preview did not distinguish saved from unknown delivery", plan)
			}
			x.f.rows = []remote.Record{created}
			if observed := act("observe"); observed.Code != "satisfied" || observed.Pending != 0 {
				t.Fatal(observed)
			}
			dbItem, err := x.repo.Get(ctx, items[0].ID)
			if err != nil || dbItem.State != "accepted" || dbItem.RemoteID != created.RemoteID || readInspection(t, x.svc, dbItem) != nil {
				t.Fatal("manual listing was presented as a scheduled health inspection", err)
			}
			x.f.rows = nil
			old := x.svc
			if err := old.Close(ctx); err != nil {
				t.Fatal(err)
			}
			x.svc, err = New(old.dataRoot, x.repo, old.deps)
			if err != nil {
				t.Fatal(err)
			}
			if plan := act("preview"); plan.Code != "plan_ready" || plan.Planned != 1 || x.f.creates != 1 {
				t.Fatal("previously observed binding kept the count policy waiting", plan)
			}
			if replacement := act("execute"); replacement.Accepted != 1 || len(replacement.Claims) != 1 || replacement.Claims[0].ID == items[0].ID || x.f.creates != 2 {
				t.Fatal("replacement did not use a new identity", replacement)
			}
		})
	}
}

func TestMissingHistoricalSub2ReceiptDoesNotRequireFirstSight(t *testing.T) {
	for _, action := range []string{"removed", "other target"} {
		t.Run(action, func(t *testing.T) {
			x := setup(t)
			x.c.Adapter = sub2QuotaFixture{x.f}
			ctx := t.Context()
			p := DefaultPolicy()
			p.TargetCount, p.CooldownMinutes, p.ConfigRevision = 1, 0, x.c.Revision
			p, err := x.svc.Save(ctx, "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			items := x.add(t, 2, true)
			run := x.manual(t, "sub2api", newID(), selections(items[0]))
			if run.Accepted != 1 {
				t.Fatal(run)
			}
			pick, err := x.repo.Get(ctx, items[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			sub2 := x.c
			if action == "removed" {
				if ch, err := x.repo.Remove(ctx, selections(pick)); err != nil || ch[0].Code != "LOCAL_REMOVED" {
					t.Fatal(ch, err)
				}
			} else {
				cpa := &fixtureRemote{}
				x.c.Adapter, x.c.BaseURL = cpa, "https://another.invalid"
				if repeat := x.manual(t, "cpa", newID(), selections(pick)); repeat.Accepted != 1 || cpa.creates != 1 {
					t.Fatal(repeat)
				}
				x.c = sub2
			}
			created := x.f.rows[0]
			act := func(action string) Run {
				t.Helper()
				r, err := x.svc.Act(ctx, "sub2api", action, newID(), p.Revision, x.c.Revision)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			x.f.rows = nil
			if r := act("preview"); r.Code != "plan_ready" || r.Planned != 1 || r.Pending != 0 || x.f.creates != 1 {
				t.Fatal("saved receipt held the preview until first sight", r)
			}
			x.f.rows = []remote.Record{created}
			if r := act("observe"); r.Code != "satisfied" || r.Pending != 0 {
				t.Fatal(r)
			}
			x.f.rows = nil
			if r := act("execute"); r.Accepted != 1 || r.Claims[0].ID == pick.ID || x.f.creates != 2 {
				t.Fatal("previously visible create blocked new demand", r)
			}
		})
	}
}

func TestSub2VisibilityReservationRequiresTheNewAccount(t *testing.T) {
	item := inventory.Item{RemoteID: "73", Binding: "new-upload"}
	row := record(item.RemoteID, 10000)
	row.Account = &remote.AccountSettings{Status: "active"}
	row.Binding = item.Binding
	for _, tc := range []struct {
		name string
		rows []remote.Record
		want bool
	}{
		{"matching marker", []remote.Record{row}, true},
		{"hidden marker and matching created ID", []remote.Record{{RemoteID: item.RemoteID, InScope: true, Account: row.Account}}, true},
		{"not listed yet", nil, false},
		{"outside scope", []remote.Record{{RemoteID: item.RemoteID, Binding: item.Binding, Account: row.Account}}, true},
		{"different marker", []remote.Record{{RemoteID: item.RemoteID, InScope: true, Binding: "old-upload", Account: row.Account}}, false},
		{"unrecognized visible note", []remote.Record{{RemoteID: item.RemoteID, InScope: true, UnrecognizedNote: true, Account: row.Account}}, false},
		{"another project owner", []remote.Record{{RemoteID: item.RemoteID, InScope: true, ProjectMarker: "another-project", Account: row.Account}}, false},
		{"duplicate marker", []remote.Record{row, {RemoteID: "74", InScope: true, Binding: item.Binding, Account: row.Account}}, false},
		{"not eligible", []remote.Record{{RemoteID: item.RemoteID, InScope: true, Account: &remote.AccountSettings{Status: "error"}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := indexRemoteRecords(tc.rows).listsUpload(item, true); got != tc.want {
				t.Fatalf("readback visible = %v, want %v", got, tc.want)
			}
		})
	}
}
