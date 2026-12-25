package replenish

import (
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// The manager's success is durable in the parent before the item or its
// cooldown can be settled. A later inspection may already know more.
func TestScheduledSavedCheckpointKeepsOriginalDelivery(t *testing.T) {
	for _, tc := range []struct{ action, health string }{
		{"execute", "verified"},
		{"automatic", "quota_pending"},
		{"auto-maintain", "verified"},
		{"auto-maintain", "quota_pending"},
	} {
		t.Run(tc.action+"/"+tc.health, func(t *testing.T) {
			ctx := t.Context()
			x, item, r := responseIntent(t, "cpa")
			reader := &legacyPendingReader{fixtureRemote: x.f}
			x.c.Adapter, r.Action = reader, tc.action
			if r.Action == "auto-maintain" {
				first := x.addDistinctStock(t, "prior")
				a, err := x.repo.ClaimSelected(ctx, r.Target, x.c.BaseURL, x.c.Version, r.PolicyRevision, newID(), selections(first)[0])
				if err != nil {
					t.Fatal(err)
				}
				a, err = x.repo.Transition(ctx, a.ID, a.OperationID, inventory.Update{State: "dispatching", Code: "upload_intent", Binding: a.OperationID, Digest: advanceKey(a.OperationID), RemoteID: a.Email + ".json"})
				if err != nil {
					t.Fatal(err)
				}
				a, err = x.repo.Transition(ctx, a.ID, a.OperationID, inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: a.RemoteID})
				if err != nil {
					t.Fatal(err)
				}
				r.Claims = append([]ClaimRef{{ID: a.ID, OperationID: a.OperationID, Generation: a.Generation}}, r.Claims...)
				r.Planned, r.Dispatched, r.Accepted, r.Pending = 2, 2, 2, 2
				r.Scheduled = true
				r.PolicySnapshot = &RunPolicy{IntervalMinutes: 7}
				r.CleanupStage, r.ReplenishStage = automaticStage(false), stageResult(&r, r.Code, false)
				if err := commit(ctx, x.svc.path(r.Target, "scheduled-operation"), inspectionReference{r.OperationID, 7}); err != nil {
					t.Fatal(err)
				}
			}
			reply := r.Results[0]
			r.Results = nil
			x.svc.recordUnsettledDelivery(&r, item, reply)
			commitResponse(t, x, r)
			want := slices.Clone(r.Results)
			last := len(want) - 1
			want[last].State = "accepted"

			// Simulate both an interrupted item commit and a committed item
			// followed by an interrupted cooldown commit.
			if r.Scheduled {
				var err error
				item, err = x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{State: "accepted", Code: reply.Code, RemoteID: item.RemoteID})
				if err != nil {
					t.Fatal(err)
				}
			}
			row := record(item.RemoteID, 10000)
			row.Binding, row.UserID, row.AccountID, row.Email = item.Binding, item.UserID, item.Workspace, item.Email
			if tc.health == "quota_pending" {
				row.Week.Status = "missing"
			}
			if _, err := x.svc.reviewCurrentReceipts(ctx, r.Target, x.c, []inventory.Item{item}, Summary{At: row.ObservedAt, Complete: true, Records: []remote.Record{row}}, false, nil); err != nil {
				t.Fatal(err)
			}
			live, err := x.repo.Get(ctx, item.ID)
			if err != nil || live.State != tc.health || live.UploadedAt.IsZero() {
				t.Fatal("independent observation did not update the item", live.State, err)
			}
			var finished time.Time
			for n := range 2 {
				var got Run
				if r.Scheduled && n == 0 {
					got, err = x.svc.previousInspection(ctx, r.Target)
				} else {
					got, err = x.svc.Act(ctx, r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				}
				if err != nil || got.FinishedAt.IsZero() || n > 0 && !finished.Equal(got.FinishedAt) || got.Accepted != r.Accepted || got.Pending != r.Pending || got.Dispatched != r.Dispatched || got.UploadReadback != nil || len(got.Results) != len(want) {
					t.Fatal("changed the saved operation or its completion", got.Code, err)
				}
				finished = got.FinishedAt
				if !slices.Equal(got.Results, want) {
					t.Error("later health replaced the original save", got.Results[last].State, got.Results[last].Code)
				}
				if _, err := got.responseUpdate(got.Claims[last], &got.Results[last]); err != nil {
					t.Error("the service rejected its own settled receipt", err)
				}
				var clock time.Time
				now, err := x.repo.Get(ctx, item.ID)
				if err != nil || now.Revision != live.Revision || now.State != live.State || now.OperationID != live.OperationID || now.Code != live.Code ||
					read(x.svc.path(r.Target, "dispatch-time"), &clock) != nil || !clock.Equal(live.UploadedAt) || reader.reads+reader.lists+x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("replayed work or rewrote live evidence", err)
				}
			}
		})
	}
}
