package replenish

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

type legacyPendingReader struct {
	*fixtureRemote
	found        bool
	reads, lists int
}

func (f *legacyPendingReader) ConfirmUpload(context.Context, string, string, string) (bool, error) {
	f.reads++
	return f.found, nil
}

func (f *legacyPendingReader) Observe(ctx context.Context) (remote.Observation, error) {
	f.lists++
	return f.fixtureRemote.Observe(ctx)
}

// A current interruption preserves the prior observation. An old checkpoint
// that omitted its holds cannot be used to confirm or repeat the readback.
func TestScheduledInterruptedPendingChecks(t *testing.T) {
	for _, tc := range []struct{ name, phase, cleanup string }{
		{"before-read", "before", ""},
		{"before-read-no-match", "missing", ""},
		{"confirmed-on-disk", "confirmed", ""},
		{"confirmed-by-local-observation", "observed", ""},
		{"unrelated-cleanup", "confirmed", "separate"},
		{"overlap-before-read", "before", "overlap"},
		{"overlap-after-read", "confirmed", "overlap"},
		{"overlap-no-match", "missing", "overlap"},
		{"overlap-observation", "observed", "overlap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			x, item, r := responseIntent(t, "cpa")
			reader := &legacyPendingReader{fixtureRemote: x.f, found: tc.phase != "missing"}
			x.c.Adapter = reader
			r.Action, r.Scheduled, r.Code = "auto-maintain", true, "interrupted_check_receipts"
			r.PolicySnapshot = &RunPolicy{IntervalMinutes: 7}
			r.Planned, r.Dispatched, r.Accepted, r.Pending, r.Remaining = 3, 0, 0, 1, 2
			r.Results[0] = UploadResult{ID: item.ID, OperationID: item.OperationID,
				State: "upload_unknown", Outcome: "unknown", Code: r.Code}
			r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[0], Code: r.Code}
			r.ReceiptChecks = []ReceiptCheck{{ID: advanceKey("earlier-health"), OperationID: newID(),
				State: "pending", Code: "cpa_saved_health_pending", DeliveryOutcome: "saved",
				RemoteID: "earlier@example.invalid.json", ObservedAt: r.At}}
			r.CleanupStage = &RunStage{Code: "automatic_disabled"}
			r.ReplenishStage = &RunStage{Code: r.Code, Planned: 3, Pending: 1, Remaining: 2}
			wantTotal := 1
			if tc.cleanup != "" {
				deletion := CleanupResult{InventoryID: advanceKey("earlier-delete"), OperationID: r.OperationID,
					RemoteID: "removed@example.invalid.json", Outcome: "unknown", Code: "delete_unknown", ObservedAt: r.At}
				r.CleanupResults = []CleanupResult{deletion}
				r.CleanupDispatched = 1
				r.CleanupStage = &RunStage{Code: "delete_unknown", Planned: 1, Dispatched: 1, Pending: 1}
				wantTotal++
				if tc.cleanup == "overlap" {
					r.ReceiptChecks = append(r.ReceiptChecks, ReceiptCheck{ID: deletion.InventoryID, OperationID: r.OperationID,
						State: "pending", Code: "cpa_delete_verification_pending", DeliveryOutcome: "unknown",
						RemoteID: deletion.RemoteID, ObservedAt: r.At})
				} else {
					r.Pending++ // The cleanup receipt was absent from the replenishment observation.
				}
			}
			r.Pending += len(r.ReceiptChecks)
			r.ReplenishStage.Pending += len(r.ReceiptChecks)
			wantReads, wantSaved, wantStage := 1, 1, len(r.ReceiptChecks)
			wantCode, wantCheck := "automatic_attention", "remote_binding_confirmed"
			switch tc.phase {
			case "confirmed":
				wantReads = 0
				r.Accepted, r.Pending = 1, r.Pending-1
				r.UploadReadback.Code, r.UploadReadback.CheckedAt, r.UploadReadback.RemoteID = wantCheck, time.Now().UTC(), item.RemoteID
				r.Dispatched = 1
			case "observed":
				wantReads = 0
			case "missing":
				wantSaved, wantTotal, wantStage = 0, wantTotal+1, wantStage+1
				wantCode, wantCheck = "upload_result_unknown", "upload_result_unknown"
			}
			if err := commit(ctx, x.svc.path(r.Target, "scheduled-operation"), inspectionReference{r.OperationID, 7}); err != nil {
				t.Fatal(err)
			}
			if tc.phase == "observed" {
				if _, err := x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{
					State: "accepted", Code: "remote_binding_confirmed", RemoteID: item.RemoteID,
				}); err != nil {
					t.Fatal(err)
				}
			}
			incomplete := r
			incomplete.Pending -= len(incomplete.ReceiptChecks)
			commitResponse(t, x, incomplete)
			if _, err := x.svc.previousInspection(ctx, r.Target); !errors.Is(err, ErrStorage) {
				t.Fatal("the scheduler reconstructed omitted pending checks", err)
			}
			if got, err := x.svc.Act(ctx, r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision); !errors.Is(err, ErrStorage) || !got.FinishedAt.IsZero() {
				t.Fatal("same-ID request closed an inconsistent journal", err)
			}
			if _, err := os.Stat(x.svc.path(r.Target, "dispatch-time")); !errors.Is(err, os.ErrNotExist) || reader.reads != 0 {
				t.Fatal("unverified counters changed cooldown or repeated a read", err)
			}
			commitResponse(t, x, r)
			var finished, checked time.Time
			for attempt := range 2 {
				var got Run
				var err error
				if (attempt == 0) == (tc.phase == "observed") {
					got, err = x.svc.Act(ctx, r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				} else {
					got, err = x.svc.previousInspection(ctx, r.Target)
				}
				if err != nil || got.FinishedAt.IsZero() || got.Code != wantCode || got.Pending != wantTotal ||
					got.Accepted != wantSaved || got.Dispatched != wantSaved || got.Remaining != 2 ||
					got.ReplenishStage == nil || got.ReplenishStage.Code != wantCheck || got.ReplenishStage.Pending != wantStage ||
					got.ReplenishStage.Accepted != wantSaved || got.ReplenishStage.Dispatched != wantSaved || got.ReplenishStage.Remaining != 2 ||
					got.CleanupStage == nil || *got.CleanupStage != *r.CleanupStage || maintenancePending(&got) != wantTotal {
					t.Fatalf("lost or duplicated earlier checks: code=%s pending=%d want=%d stage=%+v wantPending=%d err=%v",
						got.Code, got.Pending, wantTotal, got.ReplenishStage, wantStage, err)
				}
				check := got.UploadReadback
				if check == nil || check.Code != wantCheck || check.ClaimRef != r.Claims[0] || check.CheckedAt.IsZero() ||
					tc.phase == "confirmed" && *check != *r.UploadReadback ||
					!slices.Equal(got.Results, r.Results) || !slices.Equal(got.ReceiptChecks, r.ReceiptChecks) ||
					!slices.Equal(got.CleanupResults, r.CleanupResults) || reader.reads != wantReads ||
					reader.lists+x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("changed historical evidence or repeated target work", reader.reads, reader.lists)
				}
				if !finished.IsZero() && (!finished.Equal(got.FinishedAt) || !checked.Equal(check.CheckedAt)) {
					t.Fatal("reopened a finished operation")
				}
				finished, checked = got.FinishedAt, check.CheckedAt
				var clock time.Time
				err = read(x.svc.path(r.Target, "dispatch-time"), &clock)
				if wantSaved == 1 && (err != nil || !clock.Equal(checked)) || wantSaved == 0 && !errors.Is(err, os.ErrNotExist) {
					t.Fatal("cooldown disagrees with the checked delivery", err)
				}
			}
		})
	}
}

// A direct policy recovery has no maintenance stages. Its top-level count
// must retain the same evidence as the scheduled wrapper.
func TestRunRecoveryPendingWithoutStages(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		x, item, r := responseIntent(t, "cpa")
		reader := &legacyPendingReader{fixtureRemote: x.f, found: confirmed}
		x.c.Adapter = reader
		r.Code, r.Dispatched, r.Accepted = "interrupted_check_receipts", 0, 0
		r.Results[0] = UploadResult{ID: item.ID, OperationID: item.OperationID, State: "upload_unknown", Outcome: "unknown", Code: r.Code}
		r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[0], Code: r.Code}
		r.ReceiptChecks = []ReceiptCheck{{ID: advanceKey("previous"), OperationID: newID(), State: "pending", Code: "cpa_saved_waiting_listing", ObservedAt: r.At, DeliveryOutcome: "saved"}}
		commitResponse(t, x, r)
		if got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision); !errors.Is(err, ErrStorage) || !got.FinishedAt.IsZero() || reader.reads != 0 {
			t.Fatal("missing prior checks did not stop direct recovery", err)
		}
		r.Pending++
		commitResponse(t, x, r)
		wantPending, wantCode := 2, "upload_result_unknown"
		if confirmed {
			wantPending, wantCode = 1, "remote_binding_confirmed"
		}
		for range 2 {
			got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
			if err != nil || got.Code != wantCode || got.Pending != wantPending || reader.reads != 1 || reader.lists+x.f.creates+x.f.deletes+x.calls != 0 || !slices.Equal(got.ReceiptChecks, r.ReceiptChecks) {
				t.Fatalf("previous checks lost in direct recovery: pending=%d code=%q reads=%d err=%v", got.Pending, got.Code, reader.reads, err)
			}
		}
	}
}
