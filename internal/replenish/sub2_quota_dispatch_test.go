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

func TestMissingSub2AccountRequiresEvidenceForTheExactUpload(t *testing.T) {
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
		{"never observed", func(e *inspectionEntry, _ *inventory.Item) { e.ObservedAt = time.Time{} }, 1},
		{"different upload", func(e *inspectionEntry, _ *inventory.Item) { e.OperationID = "old-upload" }, 1},
		{"older generation", func(e *inspectionEntry, _ *inventory.Item) { e.Generation-- }, 1},
		{"different remote ID", func(e *inspectionEntry, _ *inventory.Item) { e.RemoteID = "22" }, 1},
		{"different binding", func(e *inspectionEntry, _ *inventory.Item) { e.Binding = "old-binding" }, 1},
		{"different instance", func(e *inspectionEntry, _ *inventory.Item) { e.Instance = "https://other.invalid" }, 1},
		{"upload not confirmed", func(_ *inspectionEntry, i *inventory.Item) { i.State = "upload_unknown"; i.RemoteID = "" }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, i := entry, item
			tc.change(&e, &i)
			idx := inspectionIndex{Schema: 1, Target: i.Target, Items: map[string]inspectionEntry{i.ID: e}}
			if err := commit(ctx, x.svc.path(i.Target, "auto-inspections"), idx); err != nil {
				t.Fatal(err)
			}
			got, err := x.svc.reconcile(ctx, i.Target, x.c, []inventory.Item{i}, summary, true)
			if err != nil || got != tc.wantPending {
				t.Fatalf("pending = %d, want %d, error %v", got, tc.wantPending, err)
			}
		})
	}
}
