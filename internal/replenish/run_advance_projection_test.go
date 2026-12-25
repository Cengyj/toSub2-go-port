package replenish

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
)

// The CPA intent already carries a destination. Its presence on a saved
// warning cannot establish acceptance when the inventory remains unknown.
func TestScheduledAdvanceWarningRequiresIndependentReceipt(t *testing.T) {
	ctx := t.Context()
	x, item, r := responseIntent(t, "cpa")
	r.Action, r.Scheduled, r.Code, r.Accepted = "auto-maintain", true, "interrupted_check_receipts", 0
	r.PolicySnapshot = &RunPolicy{IntervalMinutes: 7}
	raw := UploadResult{ID: item.ID, OperationID: item.OperationID, State: "upload_unknown",
		Code: "upload_result_unknown", Outcome: "unknown", HTTPStatus: 502}
	r.Results[0], r.HTTPStatus = raw, raw.HTTPStatus
	r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[0], Code: "interrupted_check_receipts"}
	r.CleanupStage, r.ReplenishStage = automaticStage(false), stageResult(&r, r.Code, false)
	unknown, err := x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{State: raw.State, Code: raw.Code})
	if err != nil {
		t.Fatal(err)
	}
	projected := raw
	projected.State, projected.Code, projected.Outcome, projected.RemoteID = "accepted", "remote_binding_confirmed", "saved", item.RemoteID
	r.AdvanceUploads = []AdvanceUpload{{UploadResult: projected, SourceRemoteID: "source@example.invalid.json", Email: item.Email}}
	x.svc.advanceResults(ctx, &r)
	warning := r.AdvanceUploads[0]
	if warning.State != "accepted" || warning.Code != "local_commit_pending" || warning.Outcome != "saved" ||
		warning.RemoteID != item.RemoteID || r.Results[0] != raw {
		t.Fatal("missing advance warning on an unknown inventory projection")
	}
	commitResponse(t, x, r)
	event := unknown.UploadAttempt(item.OperationID).Result
	if event.State != "upload_unknown" || event.RemoteID == "" {
		t.Fatal("fixture needs a destination without a receipt")
	}
	if err := x.svc.checkReadbackOwner(ctx, &r, r.Claims[0], event); !errors.Is(err, ErrStorage) {
		t.Fatal("a local warning verified its own destination", err)
	}
	checkPendingIntent(t, x, unknown)
}

// A later inventory observation can resolve the original request, but the
// reservation and transport reply in its journal must still agree.
func TestScheduledAdvanceProjection(t *testing.T) {
	for _, tc := range []struct {
		name     string
		checked  bool
		conflict string
	}{
		{"before-readback", false, ""},
		{"stale-projection", false, "stale"},
		{"stale-confirmation", true, "stale"},
		{"confirmed-on-disk", true, ""},
		{"verified-on-disk", true, ""},
		{"quota-on-disk", false, ""},
		{"superseded-health", false, ""},
		{"observed-after-checkpoint", true, ""},
		{"warning-confirmed", false, "stale"},
		{"warning-verified", true, "stale"},
		{"warning-quota", false, "stale"},
		{"warning-health-later", false, "stale"},
		{"warning-no-proof", false, "no-proof"},
		{"warning-unproved-health", false, "no-proof"},
		{"warning-wrong-owner", true, "item"},
		{"warning-wrong-destination", false, "remote"},
		{"warning-wrong-generation", false, "generation"},
		{"warning-wrong-checkpoint", true, "started"},
		{"unproved-health", false, "unproved-health"},
		{"different-advance-destination", false, "remote"},
		{"different-confirmed-destination", true, "readback"},
		{"different-inventory-owner", true, "item"},
		{"different-generation", false, "generation"},
		{"duplicate-reservation", true, "duplicate"},
		{"duplicate-owner", false, "owner"},
		{"contradictory-advance", false, "advance-reason"},
		{"wrong-checkpoint", true, "started"},
		{"not-checked-transport", true, "transport"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			x, item, r := responseIntent(t, "cpa")
			reader := &legacyPendingReader{fixtureRemote: x.f}
			x.c.Adapter = reader
			r.Action, r.Scheduled, r.Code, r.Accepted = "auto-maintain", true, "started", 0
			r.PolicySnapshot = &RunPolicy{IntervalMinutes: 7}
			r.CleanupStage, r.ReplenishStage = automaticStage(false), &RunStage{Code: "started"}
			raw := UploadResult{ID: item.ID, OperationID: item.OperationID, State: "upload_unknown",
				Code: "upload_result_unknown", Outcome: "unknown", HTTPStatus: 502}
			r.Results[0], r.HTTPStatus = raw, raw.HTTPStatus
			r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[0], Code: "interrupted_check_receipts"}
			original := AdvanceUpload{UploadResult: raw, SourceRemoteID: "source@example.invalid.json", Email: item.Email}
			r.AdvanceUploads = []AdvanceUpload{original}
			if _, err := x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{State: raw.State, Code: raw.Code}); err != nil {
				t.Fatal(err)
			}
			commitResponse(t, x, r)
			acceptedCode := "remote_binding_confirmed"
			if tc.conflict == "no-proof" {
				// A contradictory HTTP success, even if followed by a health
				// observation, is not independent proof of this unknown reply.
				acceptedCode = "remote_accepted"
			}
			accepted, err := x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{
				State: "accepted", Code: acceptedCode, RemoteID: item.RemoteID,
			})
			if err != nil {
				t.Fatal(err)
			}
			want := accepted.UploadAttempt(item.OperationID).Result.UploadedAt
			state, reason := "accepted", acceptedCode
			switch tc.name {
			case "verified-on-disk", "superseded-health", "warning-verified", "warning-unproved-health":
				state, reason = "verified", "remote_verified"
			case "quota-on-disk", "warning-quota":
				state, reason = "quota_pending", "remote_quota_pending"
			}
			if state != "accepted" {
				if _, err := x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{State: state, Code: reason, RemoteID: item.RemoteID}); err != nil {
					t.Fatal(err)
				}
			}
			x.svc.advanceResults(ctx, &r)
			projected := r.AdvanceUploads[0]
			if want.IsZero() || projected.State != state || projected.Code != reason ||
				projected.Outcome != "saved" || projected.RemoteID != item.RemoteID || r.Results[0] != raw {
				t.Fatal("fixture did not reproduce the old advance-only projection")
			}
			if strings.HasPrefix(tc.name, "warning-") {
				// Older auto-maintain recovery projected this reservation twice.
				// Fail only the second local read after observing a saved result.
				failed, cancel := context.WithCancel(ctx)
				cancel()
				x.svc.advanceResults(failed, &r)
				projected = r.AdvanceUploads[0]
				if projected.State != "accepted" || projected.Code != "local_commit_pending" ||
					projected.Outcome != "saved" || projected.RemoteID != item.RemoteID || r.Results[0] != raw {
					t.Fatal("second projection failed to preserve a saved warning and the original unknown reply")
				}
			}
			r.Code = "interrupted_check_receipts"
			r.ReplenishStage = stageResult(&r, r.Code, false)
			if tc.checked {
				want = time.Now().UTC()
				r.Pending, r.Accepted = 0, 1
				r.UploadReadback.CheckedAt, r.UploadReadback.RemoteID, r.UploadReadback.Code = want, item.RemoteID, "remote_binding_confirmed"
			}
			if tc.name == "superseded-health" || tc.name == "observed-after-checkpoint" || tc.name == "warning-health-later" {
				if _, err := x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{State: "quota_pending", Code: "remote_quota_pending", RemoteID: item.RemoteID}); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.conflict {
			case "":
				r.AdvanceUploads[0] = original
			case "unproved-health":
				r.AdvanceUploads[0].State = "verified"
				r.AdvanceUploads[0].Code = "remote_verified"
			case "remote":
				r.AdvanceUploads[0].RemoteID = "other@example.invalid.json"
			case "readback":
				r.UploadReadback.RemoteID = "other@example.invalid.json"
			case "item":
				r.AdvanceUploads[0].ID = advanceKey("another-inventory-owner")
			case "generation":
				r.Claims[0].Generation++
				r.UploadReadback.Generation++
			case "advance-reason":
				r.AdvanceUploads[0].Code = "remote_accepted"
			case "started":
				r.Code = "started"
			case "transport":
				r.Results[0].Code = "different_outcome"
			case "duplicate":
				r.AdvanceUploads = append(r.AdvanceUploads, projected)
			case "owner":
				other := r
				other.OperationID = newID()
				commitResponse(t, x, other)
			}
			commitResponse(t, x, r)
			if err := commit(ctx, x.svc.path(r.Target, "scheduled-operation"), inspectionReference{r.OperationID, 7}); err != nil {
				t.Fatal(err)
			}
			path, clock := x.svc.runPath(r.Target, r.OperationID), x.svc.path(r.Target, "dispatch-time")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var finished time.Time
			for attempt := range 2 {
				var got Run
				if attempt == 0 {
					got, err = x.svc.previousInspection(ctx, r.Target)
				} else {
					got, err = x.svc.Act(ctx, r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				}
				if reader.reads+reader.lists+x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("local recovery contacted the target or retried an upload")
				}
				if tc.conflict != "" {
					after, readErr := os.ReadFile(path)
					_, clockErr := os.Stat(clock)
					if !errors.Is(err, ErrStorage) || readErr != nil || !slices.Equal(after, before) || !errors.Is(clockErr, os.ErrNotExist) {
						t.Fatal("conflicting projection changed the parent or cooldown", err, readErr, clockErr)
					}
					continue
				}
				if err != nil || got.Code != "automatic_complete" || got.FinishedAt.IsZero() || got.Dispatched != 1 || got.Accepted != 1 ||
					got.Pending != 0 || got.Remaining != 0 || got.ReplenishStage == nil || got.ReplenishStage.Code != "remote_binding_confirmed" ||
					got.ReplenishStage.Pending != 0 || got.ReplenishStage.Accepted != 1 || !slices.Equal(got.Results, r.Results) ||
					got.UploadReadback == nil || got.UploadReadback.ClaimRef != r.Claims[0] || got.UploadReadback.Code != "remote_binding_confirmed" ||
					got.UploadReadback.RemoteID != item.RemoteID || !got.UploadReadback.CheckedAt.Equal(want) ||
					len(got.AdvanceUploads) != 1 || got.AdvanceUploads[0] != original {
					t.Fatal("lost the original transport reply or its independently confirmed owner", got.Code, err)
				}
				var actual time.Time
				if err := read(clock, &actual); err != nil || !actual.Equal(want) || !finished.IsZero() && !finished.Equal(got.FinishedAt) {
					t.Fatal("reopened the delivery or extended its cooldown", err)
				}
				finished = got.FinishedAt
			}
		})
	}
}
