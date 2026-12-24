package replenish

import (
	"errors"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
)

func TestScheduledIntentKeepsPriorReconciliation(t *testing.T) {
	for _, action := range []string{"execute", "automatic", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			x, _, r := responseIntent(t, "cpa")
			remote := &interruptedReadCounter{fixtureRemote: x.f}
			x.c.Adapter = remote
			r.Code, r.Action, r.Dispatched, r.Accepted, r.Results = "started", action, 0, 0, nil
			r.ReceiptChecks = []ReceiptCheck{{ID: "prior", OperationID: "old-operation", State: "pending", Code: "cpa_saved_health_pending"}}
			r.Pending = 1
			if action == "auto-maintain" {
				r.CleanupStage = &RunStage{Code: "automatic_disabled"}
				r.ReplenishStage = &RunStage{Code: "started"}
			}
			commitResponse(t, x, r)
			view, err := x.svc.readRun(r.Target, r.OperationID)
			if err != nil || view.Pending != 2 || remote.reads != 0 || view.Code != "interrupted_check_receipts" {
				t.Errorf("earlier check missing from interrupted receipt: pending=%d, err=%v", view.Pending, err)
			}
			for range 2 {
				got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				if err != nil || got.Pending != 1 || got.Accepted != 1 || got.Dispatched != 1 || len(got.ReceiptChecks) != 1 || remote.reads != 1 || x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("confirmed send changed an independent pending check", got.Pending, got.Accepted, got.Dispatched, remote.reads, err)
				}
				if action == "auto-maintain" && (got.ReplenishStage.Pending != 1 || got.Code != "automatic_attention") {
					t.Fatal("earlier uncertainty suppressed in combined run", got.Code, got.ReplenishStage.Pending)
				}
			}
		})
	}
}

// Earlier accepted items already contributed to a fresh target count.
// An additional review checkpoint contains no uncounted last claim.
func TestScheduledRebuildSeparatesPriorSavesFromPendingChecks(t *testing.T) {
	for _, action := range []string{"execute", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			x, item, r := responseIntent(t, "sub2api")
			_, err := x.repo.Transition(t.Context(), item.ID, item.OperationID, inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: "73"})
			if err != nil {
				t.Fatal(err)
			}
			r.Code, r.Action, r.Pending, r.Results = "started", action, 0, nil
			r.Planned = 2
			if action == "auto-maintain" {
				r.CleanupStage = &RunStage{Code: "automatic_disabled"}
				r.ReplenishStage = &RunStage{Code: "started"}
			}
			r.ReviewProgress = &ReviewProgress{Attempt: 1, Count: 2, IntervalSeconds: 1}
			got := x.svc.interrupted(r)
			if got.Pending != 0 || got.ReviewProgress != nil || got.Dispatched != 1 || got.Accepted != 1 || len(got.Results) != 1 {
				t.Errorf("completed review regained an unrelated pending save: pending=%d dispatched=%d accepted=%d", got.Pending, got.Dispatched, got.Accepted)
			}
			stock := x.add(t, 2, true)
			var next inventory.Item
			for _, candidate := range stock {
				if candidate.ID != item.ID {
					next = candidate
				}
			}
			selected, err := x.repo.ClaimSelected(t.Context(), r.Target, x.c.BaseURL, x.c.Version, r.PolicyRevision, newID(), selections(next)[0])
			if err != nil {
				t.Fatal(err)
			}
			selected, err = x.repo.Transition(t.Context(), selected.ID, selected.OperationID, inventory.Update{State: "dispatching", Code: "upload_intent", Binding: selected.OperationID, Digest: advanceKey(selected.OperationID)})
			if err != nil {
				t.Fatal(err)
			}
			r.ReviewProgress = nil
			r.Claims = append(r.Claims, ClaimRef{ID: selected.ID, OperationID: selected.OperationID, Generation: selected.Generation})
			got = x.svc.interrupted(r)
			if got.Pending != 1 || got.Accepted != 1 || got.Dispatched != 1 || len(got.Results) != 2 || got.Results[1].Outcome != "unknown" {
				t.Fatal("only the last intent should be pending", got.Pending, got.Dispatched, got.Accepted)
			}
		})
	}
}

func TestScheduledReadbackCheckpointFailureStaysOpen(t *testing.T) {
	x, item, r := responseIntent(t, "cpa")
	remote := &interruptedReadCounter{fixtureRemote: x.f}
	x.c.Adapter = remote
	r.Accepted, r.Code, r.Results = 0, "started", nil
	r.Pending, r.Dispatched = 0, 0
	commitResponse(t, x, r)
	if _, err := x.repo.Transition(t.Context(), item.ID, item.OperationID, inventory.Update{State: "upload_unknown", Code: "upload_result_unknown"}); err != nil {
		t.Fatal(err)
	}
	// The first parent publication of the unknown reply failed. The earlier
	// claim exists on disk and remains eligible for recovery under this ID.
	r.Code, r.Dispatched, r.Pending = "local_commit_pending", 1, 1
	r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[0], Code: "interrupted_check_receipts"}
	r.Results = []UploadResult{{ID: item.ID, OperationID: item.OperationID, State: "upload_unknown", Outcome: "unknown", Code: "upload_result_unknown"}}
	got, err := x.svc.finishRun(t.Context(), r, 0)
	if !errors.Is(err, ErrStorage) || !got.FinishedAt.IsZero() || remote.reads != 0 {
		t.Errorf("closed before checking original request: %v", err)
	}
	before, err := x.svc.loadRun(r.Target, r.OperationID)
	if err != nil || before.Code != "started" || !before.FinishedAt.IsZero() {
		t.Fatal("old checkpoint lost", err)
	}
	for range 2 {
		got, err = x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
		if err != nil || got.FinishedAt.IsZero() || got.UploadReadback == nil || got.UploadReadback.CheckedAt.Equal(time.Time{}) ||
			got.Accepted != 1 || got.Pending != 0 || remote.reads != 1 || x.f.creates+x.f.deletes+x.calls != 0 {
			t.Fatal("replay changed request count", remote.reads, err)
		}
	}
}
