package replenish

import (
	"context"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	adapter "tosub2-go-port/internal/inventoryremote"
)

// A was saved but its health was not confirmed when B's 502 was recorded.
// A later, independent observation can verify A before B's owner restarts.
// Both the historical view and the completed run must retain the earlier A.
func TestReadbackKeepsPreviouslyCheckpointedHealth(t *testing.T) {
	for _, tc := range []struct {
		action string
		found  bool
	}{
		{"execute", true},
		{"automatic", false},
		{"auto-maintain", true},
		{"auto-maintain", false},
	} {
		name := tc.action + map[bool]string{true: "/confirmed", false: "/missing"}[tc.found]
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			x := setup(t)
			remote := &legacyPendingReader{fixtureRemote: x.f, found: tc.found}
			x.c.Adapter = remote
			items := x.add(t, 2, true)
			r := Run{Schema: 1, Target: "cpa", OperationID: newID(), At: time.Now().UTC(), Code: "started",
				Action: tc.action, PolicyRevision: x.p.Revision, ConfigRevision: x.c.Revision, Planned: 2}
			if r.Action == "auto-maintain" {
				r.Scheduled = true
				r.PolicySnapshot = &RunPolicy{IntervalMinutes: 7}
				r.CleanupStage, r.ReplenishStage = automaticStage(false), &RunStage{Code: "started"}
				if err := commit(ctx, x.svc.path(r.Target, "scheduled-operation"), inspectionReference{r.OperationID, 7}); err != nil {
					t.Fatal(err)
				}
			}
			send := func(stock inventory.Item, response inventory.Update) inventory.Item {
				t.Helper()
				i, err := x.repo.ClaimSelected(ctx, r.Target, x.c.BaseURL, x.c.Version, r.PolicyRevision, newID(), selections(stock)[0])
				if err != nil {
					t.Fatal(err)
				}
				r.Claims = append(r.Claims, ClaimRef{ID: i.ID, OperationID: i.OperationID, Generation: i.Generation})
				i, err = x.repo.Transition(ctx, i.ID, i.OperationID, inventory.Update{State: "dispatching", Code: "upload_intent",
					Binding: i.OperationID, RemoteID: i.Email + ".json", Digest: advanceKey(i.OperationID)})
				if err != nil {
					t.Fatal(err)
				}
				i, err = x.repo.Transition(ctx, i.ID, i.OperationID, response)
				if err != nil {
					t.Fatal(err)
				}
				r.Dispatched++
				return i
			}
			a := send(items[0], inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: items[0].Email + ".json"})
			r.Accepted = 1
			pending, err := x.svc.reconcile(ctx, r.Target, x.c, []inventory.Item{a}, Summary{At: time.Now().UTC(), Complete: true}, false, &r)
			if err != nil || pending != 1 || len(r.ReceiptChecks) != 1 || r.ReceiptChecks[0].Code != "cpa_saved_waiting_listing" {
				t.Fatal("missing historical visibility check", pending, err)
			}
			b := send(items[1], inventory.Update{State: "upload_unknown", Code: "upload_result_unknown"})
			r.Pending, r.HTTPStatus = pending+1, 502
			r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[1], Code: "interrupted_check_receipts"}
			// The writer can checkpoint an unanswered response after cancellation.
			// Stop before finishRun, leaving its real pre-readback bytes on disk.
			stopped, cancel := context.WithCancel(ctx)
			cancel()
			x.svc.checkUnknownUpload(stopped, x.c, &r)
			raw, err := x.svc.loadRun(r.Target, r.OperationID)
			if err != nil || raw.Code != "started" || raw.UploadReadback == nil || !raw.UploadReadback.CheckedAt.IsZero() ||
				len(raw.Results) != 2 || raw.Results[0].OperationID != a.OperationID || raw.Results[0].State != "accepted" ||
				raw.Results[0].Code != "remote_accepted" || raw.Results[0].Outcome != "saved" || raw.Results[0].RemoteID != a.RemoteID ||
				raw.Results[1].OperationID != b.OperationID || raw.Results[1].HTTPStatus != 502 || raw.Results[1].Outcome != "unknown" || remote.reads != 0 {
				t.Fatal("did not capture the pre-readback checkpoint", err)
			}
			if tc.action == "execute" {
				// A fabricated successful health check has no matching event.
				other := raw
				other.Results = slices.Clone(raw.Results)
				other.Results[0].State, other.Results[0].Code = "verified", "remote_verified"
				if got := x.svc.interrupted(other); !slices.Equal(got.Results, raw.Results) {
					t.Fatal("projected an unobserved verification")
				}
			}
			// Apply a later observation only to the item, never to the old run.
			now := record(a.RemoteID, 10000)
			now.Binding, now.UserID, now.AccountID, now.Email = a.Binding, a.UserID, a.Workspace, a.Email
			if _, err := x.svc.reviewCurrentReceipts(ctx, r.Target, x.c, []inventory.Item{a},
				Summary{At: now.ObservedAt, Complete: true, Records: []adapter.Record{now}}, false, nil); err != nil {
				t.Fatal(err)
			}
			updated, err := x.repo.ReadUploadAttempt(ctx, a.ID, a.OperationID)
			if err != nil || updated.Result.State != "verified" || updated.Result.Code != "remote_verified" {
				t.Fatal("later observation did not change the live projection", err)
			}
			if tc.action == "execute" {
				// A valid-looking state for the wrong destination or without a
				// matching event cannot replace the original item's evidence.
				for _, change := range []func(*UploadResult){
					func(row *UploadResult) { row.RemoteID = "other@example.invalid.json" },
					func(row *UploadResult) { row.Code = "remote_quota_pending" },
					func(row *UploadResult) { row.State, row.Code = "quota_pending", "remote_quota_pending" },
				} {
					other := raw
					other.Results = slices.Clone(raw.Results)
					change(&other.Results[0])
					got := x.svc.interrupted(other)
					if len(got.Results) != 2 || got.Results[0].State != "verified" || got.Results[0].RemoteID != a.RemoteID {
						t.Fatal("preserved an uncorroborated health check or destination")
					}
				}
				// An earlier temporary read failure supplies no historical
				// health label. Repair only the original acceptance, before
				// the service attempts to settle B or publish a completion.
				missing := raw
				missing.Results = slices.Clone(raw.Results)
				missing.Results[0] = UploadResult{ID: a.ID, OperationID: a.OperationID, State: "unconfirmed", Code: "local_commit_pending", Outcome: "unknown"}
				if got := x.svc.interrupted(missing); !slices.Equal(got.Results, raw.Results) {
					t.Error("history replaced a checkpointed receipt after a provisional read")
				}
				if err := x.svc.repairEarlierResults(ctx, &missing); err != nil || !slices.Equal(missing.Results, raw.Results) {
					t.Error("completion rewrote the earlier result after a provisional read", err)
				}
				// A different advance whose delivery is known can carry a
				// local warning without invalidating the original A.
				mixed := raw
				advance := ClaimRef{ID: advanceKey("extra-advance"), OperationID: newID(), Generation: 1}
				warning := UploadResult{ID: advance.ID, OperationID: advance.OperationID, State: "accepted", Outcome: "saved",
					Code: "local_commit_pending", RemoteID: "advance@example.invalid.json"}
				mixed.Claims = []ClaimRef{raw.Claims[0], advance, raw.Claims[1]}
				mixed.Results = []UploadResult{raw.Results[0], warning, raw.Results[1]}
				mixed.AdvanceUploads = []AdvanceUpload{{UploadResult: warning}}
				mixed.Accepted, mixed.Dispatched, mixed.Planned = 2, 3, 3
				if got := x.svc.interrupted(mixed); !slices.Equal(got.Results, mixed.Results) || got.Accepted != 2 || got.Dispatched != 3 {
					t.Error("history replaced a checkpointed receipt beside a local advance warning")
				}
			}
			if err := x.svc.Close(ctx); err != nil {
				t.Fatal(err)
			}
			peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close(ctx)
			history := func(id string, expectedPending int) {
				t.Helper()
				rows, total, err := peer.Runs(r.Target, id, 1, 10)
				if err != nil || total != 1 || len(rows) != 1 || rows[0].OperationID != r.OperationID || rows[0].Pending != expectedPending ||
					!slices.Equal(rows[0].Results, raw.Results) || !slices.Equal(rows[0].ReceiptChecks, raw.ReceiptChecks) {
					t.Errorf("history replaced a checkpointed receipt: got=%+v want=%+v err=%v", firstReadbackRows(rows), raw.Results, err)
				}
			}
			history(r.OperationID, 2)
			history(a.OperationID, 2)
			if remote.reads+remote.lists != 0 {
				t.Fatal("history performed remote work")
			}
			wantAccepted, wantPending, wantCode := 1, 2, "upload_result_unknown"
			if tc.found {
				wantAccepted, wantPending, wantCode = 2, 1, "remote_binding_confirmed"
				if r.Scheduled {
					wantCode = "automatic_attention"
				}
			}
			var finished, checked time.Time
			for attempt := range 2 {
				var got Run
				if r.Scheduled && attempt == 0 {
					got, err = peer.previousInspection(ctx, r.Target)
				} else {
					got, err = peer.Act(ctx, r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				}
				if err != nil || got.FinishedAt.IsZero() || got.Code != wantCode || got.Accepted != wantAccepted || got.Dispatched != 2 ||
					got.Pending != wantPending || got.Remaining != 0 || got.UploadReadback == nil || got.UploadReadback.CheckedAt.IsZero() ||
					got.UploadReadback.ClaimRef != raw.Claims[1] || remote.reads != 1 || remote.lists+x.calls+x.f.creates+x.f.deletes != 0 {
					t.Fatal("recovery lost a hold or repeated work", got.Code, got.Accepted, got.Pending, remote.reads, err)
				}
				if !slices.Equal(got.Results, raw.Results) || !slices.Equal(got.ReceiptChecks, raw.ReceiptChecks) || !slices.Equal(got.Claims, raw.Claims) {
					t.Errorf("completion rewrote the earlier result: got=%+v want=%+v", got.Results, raw.Results)
				}
				if r.Scheduled && (got.ReplenishStage == nil || got.ReplenishStage.Pending != wantPending || got.ReplenishStage.Accepted != wantAccepted) {
					t.Fatal("wrong replenishment totals", got.ReplenishStage)
				}
				if attempt > 0 && (got.FinishedAt != finished || got.UploadReadback.CheckedAt != checked) {
					t.Fatal("same-ID retry reopened the completed operation")
				}
				finished, checked = got.FinishedAt, got.UploadReadback.CheckedAt
			}
			history(a.OperationID, wantPending)
			live, err := x.repo.Get(ctx, a.ID)
			if err != nil || live.State != "verified" || live.OperationID != a.OperationID || remote.reads != 1 || remote.lists != 0 {
				t.Fatal("recovery changed the live item or read the manager again", err)
			}
		})
	}
}

func firstReadbackRows(rows []Run) []UploadResult {
	if len(rows) == 0 {
		return nil
	}
	return rows[0].Results
}
