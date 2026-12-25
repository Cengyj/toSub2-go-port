package replenish

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
)

type unavailableReadback struct {
	*fixtureRemote
	reads int
}

func (f *unavailableReadback) ConfirmUpload(context.Context, string, string, string) (bool, error) {
	f.reads++
	return false, errors.New("fixture unavailable")
}

func TestScheduledUnknownIntentStillReservesOneSlot(t *testing.T) {
	x, _, r := responseIntent(t, "cpa")
	remote := &unavailableReadback{fixtureRemote: x.f}
	x.c.Adapter = remote
	r.Code, r.Action, r.Dispatched, r.Accepted, r.Pending, r.Results = "started", "auto-maintain", 0, 0, 0, nil
	r.PolicySnapshot = &RunPolicy{IntervalMinutes: x.p.IntervalMinutes}
	r.CleanupStage = &RunStage{Code: "automatic_disabled"}
	r.ReplenishStage = &RunStage{Code: "started"}
	commitResponse(t, x, r)
	for range 2 {
		got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
		if err != nil || got.FinishedAt.IsZero() || remote.reads != 1 || got.Code != "upload_result_unknown" || got.Pending != 1 || got.Dispatched != 0 || got.Accepted != 0 ||
			got.Remaining != 0 || got.ReplenishStage.Remaining != got.Remaining || got.ReplenishStage.Pending != 1 || x.f.creates+x.f.deletes+x.calls != 0 {
			t.Fatal("uncertain intent changed its reservation", got.Code, got.Remaining, got.ReplenishStage, remote.reads, err)
		}
	}
}

func TestScheduledLocalConfirmationBeforeResumption(t *testing.T) {
	for _, kind := range []string{"observed", "advance", "not settled", "confirmed saved", "confirmed verified", "newer cooldown", "damaged cooldown"} {
		t.Run(kind, func(t *testing.T) {
			x, item, r := responseIntent(t, "cpa")
			remote := &unavailableReadback{fixtureRemote: x.f}
			x.c.Adapter = remote
			r.Code = "started"
			r.Accepted = 0
			r.Results[0].State, r.Results[0].Code, r.Results[0].Outcome, r.Results[0].RemoteID = "upload_unknown", "upload_result_unknown", "unknown", ""
			r.Results[0].HTTPStatus = 502
			r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[0], Code: "interrupted_check_receipts"}
			raw := r.Results[0]
			var err error
			if kind == "not settled" {
				r.Code, r.Results[0].State = "local_commit_pending", "unconfirmed"
				raw = r.Results[0]
			} else {
				item, err = x.repo.Transition(t.Context(), item.ID, item.OperationID, inventory.Update{State: "upload_unknown", Code: "upload_result_unknown"})
				if err != nil {
					t.Fatal(err)
				}
			}
			if kind == "advance" {
				r.AdvanceUploads = []AdvanceUpload{{UploadResult: raw, SourceRemoteID: "source.json"}}
			}
			commitResponse(t, x, r)
			// A separate explicit observation resolved this original intent before
			// the owner of the unanswered HTTP request was able to finish.
			item, err = x.repo.Transition(t.Context(), item.ID, item.OperationID, inventory.Update{State: "accepted", Code: "remote_binding_confirmed", RemoteID: item.RemoteID})
			if err != nil {
				t.Fatal(err)
			}
			if kind == "confirmed verified" {
				item, err = x.repo.Transition(t.Context(), item.ID, item.OperationID, inventory.Update{State: "verified", Code: "remote_verified", RemoteID: item.RemoteID})
				if err != nil {
					t.Fatal(err)
				}
			}
			want := item.UploadAttempt(item.OperationID).Result.UploadedAt
			if want.IsZero() {
				t.Fatal("missing confirmation time")
			}
			path := x.svc.path(r.Target, "dispatch-time")
			clock := want
			switch kind {
			case "newer cooldown":
				clock = want.Add(time.Minute)
				if err := commit(t.Context(), path, clock); err != nil {
					t.Fatal(err)
				}
			case "damaged cooldown":
				if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err = x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision); !errors.Is(err, ErrStorage) {
					t.Fatal("accepted damaged clock", err)
				}
				if buf, err := os.ReadFile(path); err != nil || string(buf) != "{" {
					t.Fatal("overwrote damaged clock", err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				if err != nil || got.FinishedAt.IsZero() || got.Accepted != 1 || got.Dispatched != 1 || got.Pending != 0 || got.Code != "remote_binding_confirmed" ||
					got.UploadReadback == nil || !got.UploadReadback.CheckedAt.Equal(want) || got.UploadReadback.RemoteID != item.RemoteID ||
					len(got.Results) != 1 || got.Results[0] != raw || remote.reads != 0 || x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("did not use the original local confirmation", got.Code, got.Accepted, got.Pending, remote.reads, err)
				}
				if !slices.Equal(got.AdvanceUploads, r.AdvanceUploads) {
					t.Fatal("overwrote advance response with later observation")
				}
				var actual time.Time
				if err := read(path, &actual); err != nil || !actual.Equal(clock) {
					t.Fatal("wrong restored cooldown", err)
				}
			}
		})
	}
}

func TestScheduledLocalConfirmationAfterAcknowledgedSave(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			x, item, r := responseIntent(t, target)
			r.Code, r.Dispatched, r.Accepted, r.Pending, r.Results = "started", 0, 0, 0, nil
			commitResponse(t, x, r)
			id := item.RemoteID
			if target == "sub2api" {
				id = "73"
			}
			item, err := x.repo.Transition(t.Context(), item.ID, item.OperationID, inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: id})
			if err != nil {
				t.Fatal(err)
			}
			want := item.UploadAttempt(item.OperationID).Result.UploadedAt
			if want.IsZero() {
				t.Fatal("missing time")
			}
			for range 2 {
				got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				if err != nil || got.FinishedAt.IsZero() || got.Dispatched != 1 || got.Accepted != 1 || len(got.Results) != 1 || got.Results[0].Outcome != "saved" || got.UploadReadback != nil ||
					x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("changed successful send", err)
				}
				var last time.Time
				if err := read(x.svc.path(r.Target, "dispatch-time"), &last); err != nil || !last.Equal(want) {
					t.Fatal("acknowledged save lost its cooldown", err)
				}
			}
		})
	}
}

func TestScheduledLocalConfirmationRetriesOnlyMissingPriorResult(t *testing.T) {
	for _, kind := range []string{"unknown", "saved", "ambiguous"} {
		t.Run(kind, func(t *testing.T) {
			x, remote, r := confirmedCheckpoint(t, "cpa", "started")
			if kind == "saved" {
				r.Code = "local_commit_pending"
				r.UploadReadback = nil
				r.Results[0] = UploadResult{ID: r.Claims[0].ID, OperationID: r.Claims[0].OperationID, State: "unconfirmed", Code: "remote_accepted", Outcome: "saved", RemoteID: "fixture@example.invalid.json"}
				r.ReplenishStage.Code = r.Code
				r.Pending = 1
			}
			first := x.addDistinctStock(t, "prior")
			a, err := x.repo.ClaimSelected(t.Context(), r.Target, x.c.BaseURL, x.c.Version, r.PolicyRevision, newID(), selections(first)[0])
			if err != nil {
				t.Fatal(err)
			}
			a, err = x.repo.Transition(t.Context(), a.ID, a.OperationID, inventory.Update{State: "dispatching", Code: "upload_intent", Binding: a.OperationID, Digest: advanceKey(a.OperationID), RemoteID: "prior@example.invalid.json"})
			if err != nil {
				t.Fatal(err)
			}
			a, err = x.repo.Transition(t.Context(), a.ID, a.OperationID, inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: a.RemoteID})
			if err != nil {
				t.Fatal(err)
			}
			last := r.Results[0]
			r.Claims = append([]ClaimRef{{ID: a.ID, OperationID: a.OperationID, Generation: a.Generation}}, r.Claims...)
			r.Results = append([]UploadResult{{ID: a.ID, OperationID: a.OperationID, State: "unconfirmed", Code: "local_commit_pending", Outcome: "unknown"}}, r.Results...)
			r.Accepted, r.Dispatched, r.Planned = 2, 2, 2
			if kind == "ambiguous" {
				r.Claims[0].ID = r.Claims[1].ID
			}
			commitResponse(t, x, r)
			for range 2 {
				got, err := x.svc.previousInspection(t.Context(), r.Target)
				if kind == "ambiguous" {
					if !errors.Is(err, ErrStorage) || remote.reads != 0 || x.f.creates+x.f.deletes+x.calls != 0 {
						t.Fatal("accepted unrelated prior claim", err)
					}
					continue
				}
				if err != nil || got.FinishedAt.IsZero() || got.Accepted != 2 || got.Dispatched != 2 || len(got.Results) != 2 ||
					got.Results[0].Outcome != "saved" || got.Results[0].RemoteID != a.RemoteID || got.Results[1].Outcome != last.Outcome || got.Results[1].HTTPStatus != last.HTTPStatus ||
					kind != "saved" && got.Results[1] != last || remote.reads != 0 || x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("temporary earlier read left this parent open", got.Code, got.Accepted, got.Pending, err)
				}
			}
		})
	}
}
