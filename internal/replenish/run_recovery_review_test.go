package replenish

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// Recreate the two independently durable files from a legacy crash. The
// immutable acceptance exists, but the item still contains the earlier intent.
// Use the repository's own receipt and remove only the optional response time.
func legacyPendingAcceptance(t *testing.T, x *fixture, item inventory.Item, code string) {
	t.Helper()
	ctx := t.Context()
	root := filepath.Join(x.svc.dataRoot, "credential-inventory", "v1")
	path := filepath.Join(root, "items", item.ID+".json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{
		State: "accepted", Code: code, RemoteID: item.RemoteID,
	}); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root, "receipts", item.ID, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatal("expected one synthetic acceptance", len(files), err)
	}
	var fields map[string]json.RawMessage
	if err := read(files[0], &fields); err != nil || len(fields["confirmedAt"]) == 0 {
		t.Fatal("fixture did not emit a timestamped receipt", err)
	}
	delete(fields, "confirmedAt")
	if err := commit(ctx, files[0], fields); err != nil {
		t.Fatal(err)
	}
	if err := commitEncoded(ctx, path, before); err != nil {
		t.Fatal(err)
	}
	evidence, err := x.repo.ReadUploadAttempt(ctx, item.ID, item.OperationID)
	if err != nil || !evidence.Intent || evidence.Result.State != "accepted" || evidence.Result.RemoteID != item.RemoteID ||
		!evidence.Result.UploadedAt.IsZero() || evidence.Result.UploadTimeSource != "" {
		t.Fatal("invalid legacy receipt fixture", err)
	}
}

func TestRunRecoveryLegacyAcceptanceWithoutResponseTime(t *testing.T) {
	for _, stage := range []string{"intent", "unknown"} {
		for _, scenario := range []string{"missing-clock", "future-clock", "settled-clock"} {
			name := stage + "/" + scenario
			existing := scenario != "missing-clock"
			t.Run(name, func(t *testing.T) {
				ctx := t.Context()
				x, item, r := responseIntent(t, "cpa")
				adapter := &unavailableReadback{fixtureRemote: x.f}
				x.c.Adapter = adapter
				r.Code, r.Accepted = "started", 0
				code := "remote_accepted"
				if stage == "intent" {
					r.Dispatched, r.Pending, r.Results = 0, 0, nil
				} else {
					var err error
					item, err = x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{State: "upload_unknown", Code: "upload_result_unknown"})
					if err != nil {
						t.Fatal(err)
					}
					code = "remote_binding_confirmed"
					r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[0], Code: "interrupted_check_receipts"}
					r.Results[0] = UploadResult{ID: item.ID, OperationID: item.OperationID, State: "upload_unknown",
						Code: "upload_result_unknown", Outcome: "unknown", HTTPStatus: 502}
				}
				commitResponse(t, x, r)
				legacyPendingAcceptance(t, x, item, code)
				path := x.svc.path(r.Target, "dispatch-time")
				var clock, finished, checked time.Time
				if existing {
					clock = time.Now().UTC()
					if scenario == "future-clock" {
						clock = clock.Add(time.Hour)
					}
					if err := commit(ctx, path, clock); err != nil {
						t.Fatal(err)
					}
				}
				started := time.Now().UTC()
				for range 2 {
					got, err := x.svc.Act(ctx, r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
					if err != nil || got.FinishedAt.IsZero() || got.Dispatched != 1 || got.Accepted != 1 || len(got.Results) != 1 ||
						got.Results[0].OperationID != item.OperationID || adapter.reads != 0 || x.f.creates+x.f.deletes+x.calls != 0 {
						t.Fatal("lost local acceptance or reopened the target", got.Code, got.Accepted, adapter.reads, err)
					}
					if !finished.IsZero() && !got.FinishedAt.Equal(finished) {
						t.Fatal("reopened a completed operation")
					}
					finished = got.FinishedAt
					var actual time.Time
					if err := read(path, &actual); err != nil || actual.IsZero() || !clock.IsZero() && !actual.Equal(clock) {
						t.Fatal("missing or changed cooldown", err)
					}
					if !existing && (actual.Before(started) || actual.After(finished)) {
						t.Fatal("invented a response time for a legacy receipt")
					}
					clock = actual
					if stage == "unknown" {
						check := got.UploadReadback
						if got.Results[0] != r.Results[0] || got.Pending != 0 || check == nil || check.ClaimRef != r.Claims[0] ||
							check.Code != "remote_binding_confirmed" || check.RemoteID != item.RemoteID ||
							check.CheckedAt.Before(started) || check.CheckedAt.After(finished) || !existing && !check.CheckedAt.Equal(clock) ||
							!checked.IsZero() && !check.CheckedAt.Equal(checked) {
							t.Fatal("legacy confirmation overwrote the unanswered response or used the wrong clock")
						}
						checked = check.CheckedAt
					}
					a, err := x.repo.ReadUploadAttempt(ctx, item.ID, item.OperationID)
					if err != nil || !a.Intent || a.Result.State != "accepted" || a.Result.OperationID != item.OperationID ||
						a.Result.Generation != item.Generation || a.Result.RemoteID != item.RemoteID || a.Result.Binding != item.Binding ||
						a.Result.Digest != item.Digest || a.Result.Target != item.Target || a.Result.Instance != item.Instance {
						t.Fatal("lost the original inventory receipt or its owner", err)
					}
				}
			})
		}
	}
}

// A reservation can explain fields left on a provisional row. Only the
// matching original inventory event can restore a conclusive outcome.
func TestRepairEarlierAdvanceRequiresIndependentReceipt(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			ctx := t.Context()
			x, item, base := responseIntent(t, target)
			update := inventory.Update{State: "available", Code: "upload_bad_request"}
			status := 400
			if target == "cpa" {
				update = inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: item.RemoteID}
				status = 200
			}
			if _, err := x.repo.Transition(ctx, item.ID, item.OperationID, update); err != nil {
				t.Fatal(err)
			}
			claim := base.Claims[0]
			original := x.svc.claimResults(ctx, &base, 1)[0]
			original.HTTPStatus = status
			if original.Code != update.Code || original.RemoteID != update.RemoteID ||
				target == "sub2api" && original.Outcome != "rejected" || target == "cpa" && original.Outcome != "saved" {
				t.Fatal("fixture did not close the first delivery", original.State, original.Code)
			}
			if target == "cpa" {
				// This health check belongs to a later listing.
				if _, err := x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{State: "verified", Code: "remote_verified", RemoteID: item.RemoteID}); err != nil {
					t.Fatal(err)
				}
			}
			last := ClaimRef{ID: advanceKey("another"), OperationID: newID(), Generation: 1}
			tail := UploadResult{ID: last.ID, OperationID: last.OperationID, Outcome: "unknown", Code: "upload_result_unknown", State: "upload_unknown", HTTPStatus: 502}
			placeholder := original
			placeholder.Outcome, placeholder.Code, placeholder.State = "unknown", "local_commit_pending", "unconfirmed"
			for _, test := range []struct {
				name string
				edit func(*Run)
				ok   bool
			}{
				{"original", func(*Run) {}, true},
				{"warning", func(r *Run) {
					r.AdvanceUploads[0].Code = "local_commit_pending"
					if target == "sub2api" {
						r.AdvanceUploads[0].State = "upload_failed"
					}
				}, true},
				{"row-destination", func(r *Run) { r.Results[0].RemoteID = "another" }, false},
				{"destination", func(r *Run) { r.Results[0].RemoteID, r.AdvanceUploads[0].RemoteID = "another", "another" }, false},
				{"state", func(r *Run) { r.AdvanceUploads[0].State = "deleted" }, false},
				{"row-status", func(r *Run) { r.Results[0].HTTPStatus = 403 }, false},
				{"status", func(r *Run) { r.Results[0].HTTPStatus, r.AdvanceUploads[0].HTTPStatus = 403, 403 }, false},
				{"generation", func(r *Run) { r.Claims[0].Generation++ }, false},
				{"revision", func(r *Run) { r.ConfigRevision = "different" }, false},
				{"wrong-source", func(r *Run) { r.AdvanceUploads[0].Source = "account" }, false},
				{"duplicate", func(r *Run) { r.AdvanceUploads = append(r.AdvanceUploads, r.AdvanceUploads[0]) }, false},
				{"duplicate-claim", func(r *Run) { r.Claims[1].OperationID = claim.OperationID }, false},
				{"no-reservation", func(r *Run) { r.AdvanceUploads = nil }, false},
			} {
				t.Run(test.name, func(t *testing.T) {
					r := base
					r.Results, r.Claims = []UploadResult{placeholder, tail}, []ClaimRef{claim, last}
					r.AdvanceUploads = []AdvanceUpload{{UploadResult: original}}
					r.Action, r.Code, r.Planned, r.Dispatched = "automatic", "started", 2, 2
					if target == "sub2api" {
						r.Accepted = 0
					}
					r.UploadReadback = &UploadReadback{ClaimRef: last, Code: "interrupted_check_receipts"}
					test.edit(&r)
					before, reserved := r.Results[0], slices.Clone(r.AdvanceUploads)
					if _, err := r.claimResponse(claim); test.ok && err == nil {
						t.Fatal("a provisional row became an authoritative response")
					}
					err := x.svc.repairEarlierResults(ctx, &r)
					if test.ok && (err != nil || r.Results[0] != original) || !test.ok && (!errors.Is(err, ErrStorage) || r.Results[0] != before) {
						t.Fatal("incorrect repair", r.Results[0].State, r.Results[0].Code, err)
					}
					if r.Results[1] != tail || !slices.Equal(r.AdvanceUploads, reserved) || x.f.creates+x.f.deletes+x.calls != 0 {
						t.Fatal("repair changed another receipt or contacted the target")
					}
					if test.ok {
						if got := x.svc.interrupted(r); !slices.Equal(got.Results, r.Results) || !slices.Equal(got.AdvanceUploads, reserved) {
							t.Fatal("interruption lost the original response or its transport status", got.Results[0].State, got.Results[0].HTTPStatus)
						}
					}
				})
			}
		})
	}
}

// A is settled. Its local journal is unavailable only while B's unanswered
// request is being checkpointed. A single unsuccessful read of B must count,
// even when the parent cannot yet close because of A.
func TestRunRecoveryPriorReadFailureDoesNotRepeatUnsuccessfulReadback(t *testing.T) {
	for _, scenario := range []string{"unknown", "unsettled", "unknown/advance", "unsettled/advance"} {
		t.Run(scenario, func(t *testing.T) {
			phase, _, advance := strings.Cut(scenario, "/")
			ctx := t.Context()
			x, b, r := responseIntent(t, "cpa")
			adapter := &unavailableReadback{fixtureRemote: x.f}
			x.c.Adapter = adapter
			stock := x.addDistinctStock(t, "previous")
			a, err := x.repo.ClaimSelected(ctx, r.Target, x.c.BaseURL, x.c.Version, r.PolicyRevision, newID(), selections(stock)[0])
			if err != nil {
				t.Fatal(err)
			}
			a, err = x.repo.Transition(ctx, a.ID, a.OperationID, inventory.Update{State: "dispatching", Code: "upload_intent",
				Binding: a.OperationID, Digest: advanceKey(a.OperationID), RemoteID: "previous@example.invalid.json"})
			if err != nil {
				t.Fatal(err)
			}
			for _, u := range []inventory.Update{
				{State: "accepted", Code: "remote_accepted", RemoteID: a.RemoteID},
				{State: "verified", Code: "remote_verified", RemoteID: a.RemoteID},
			} {
				a, err = x.repo.Transition(ctx, a.ID, a.OperationID, u)
				if err != nil {
					t.Fatal(err)
				}
			}
			r.Claims = append([]ClaimRef{{ID: a.ID, OperationID: a.OperationID, Generation: a.Generation}}, r.Claims...)
			if advance {
				r.AdvanceUploads = []AdvanceUpload{{UploadResult: UploadResult{ID: a.ID, OperationID: a.OperationID,
					State: a.State, Code: a.Code, Outcome: "saved", RemoteID: a.RemoteID, HTTPStatus: 200}, SourceRemoteID: "previous-source"}}
			}
			r.Code, r.Results, r.Planned, r.Pending = "started", nil, 2, 0
			commitResponse(t, x, r)
			r.Dispatched, r.Pending, r.HTTPStatus = 2, 1, 502
			r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[1], Code: "interrupted_check_receipts"}
			if phase == "unknown" {
				if _, err := x.repo.Transition(ctx, b.ID, b.OperationID, inventory.Update{State: "upload_unknown", Code: "upload_result_unknown"}); err != nil {
					t.Fatal(err)
				}
			}
			// Replace only A's synthetic metadata with unreadable bytes. A
			// missing file would instead exercise permanent historical removal.
			path := filepath.Join(x.svc.dataRoot, "credential-inventory", "v1", "items", a.ID+".json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := commitEncoded(ctx, path, []byte("{")); err != nil {
				t.Fatal(err)
			}
			if phase == "unknown" {
				r.Code = x.svc.checkUnknownUpload(ctx, x.c, &r)
			} else {
				x.svc.recordUnsettledDelivery(&r, b, UploadResult{ID: b.ID, OperationID: b.OperationID,
					State: "unconfirmed", Outcome: "unknown", Code: "upload_result_unknown", HTTPStatus: 502})
				r.Code = "local_commit_pending"
			}
			open, err := x.svc.finishRun(ctx, r, 0)
			if !errors.Is(err, ErrStorage) || !open.FinishedAt.IsZero() || adapter.reads > 1 {
				t.Fatal("closed an incomplete parent or repeated the readback", open.Code, adapter.reads, err)
			}
			if err := commitEncoded(ctx, path, before); err != nil {
				t.Fatal(err)
			}
			var finished, checked time.Time
			for range 2 {
				got, err := x.svc.Act(ctx, r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				if err != nil || got.FinishedAt.IsZero() || got.Dispatched != 2 || got.Accepted != 1 || got.Pending != 1 || got.Remaining != 0 ||
					len(got.Results) != 2 || got.Results[0].OperationID != a.OperationID || got.Results[0].Outcome != "saved" ||
					got.Results[1].OperationID != b.OperationID || got.Results[1].Outcome != "unknown" || got.Results[1].HTTPStatus != 502 ||
					got.UploadReadback == nil || got.UploadReadback.ClaimRef != r.Claims[1] || got.UploadReadback.CheckedAt.IsZero() ||
					adapter.reads != 1 || x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("lost a receipt or repeated B's failed readback", got.Code, adapter.reads, err)
				}
				if !finished.IsZero() && (!finished.Equal(got.FinishedAt) || !checked.Equal(got.UploadReadback.CheckedAt)) {
					t.Fatal("reopened an already checked delivery")
				}
				if advance && (len(got.AdvanceUploads) != 1 || got.AdvanceUploads[0] != r.AdvanceUploads[0] ||
					got.Results[0] != r.AdvanceUploads[0].UploadResult) {
					t.Fatal("reconstruction changed a proven advance receipt")
				}
				finished, checked = got.FinishedAt, got.UploadReadback.CheckedAt
			}
		})
	}
}

// The second review starts after the first advance has already settled.
// Its ordinary Results row is created only at completion. The reservation
// and the inventory already agree that the first slot is consumed.
func TestRunRecoveryAfterAdvanceAtNextPreUploadReview(t *testing.T) {
	for _, action := range []string{"execute", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			x := setup(t)
			adapter := &unavailableReadback{fixtureRemote: x.f}
			x.c.Adapter = adapter
			p := advanceTestPolicy()
			p.TargetCount, p.Enabled, p.Revision, p.ConfigRevision = 4, true, x.p.Revision, x.c.Revision
			p.PreUploadReview = PreUploadReview{Enabled: true, Count: 2, IntervalSeconds: 1}
			var err error
			x.p, err = x.svc.Save(ctx, "cpa", p)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Add(time.Minute)
			var items []inventory.Item
			var rows []remote.Record
			for _, id := range []string{"a", "b", "c", "d"} {
				i, row := advanceTestOwner("cpa", x.c, id, now.Add(-110*time.Minute), now)
				items, rows = append(items, i), append(rows, row)
			}
			stock := x.add(t, 2, true)
			plan, start := advanceTestEvaluate(t, x.svc, "cpa", x.p, x.c, items, rows, now, false)
			if plan == nil || start.Advance == nil || start.Advance.Remaining != 2 {
				t.Fatal("expected two advance slots")
			}
			began := time.Now().UTC()
			a, r := advanceTestReserve(t, x, "cpa", x.p, plan, stock[0], "e", "saved")
			r.At, r.Action, r.Planned, r.Dispatched, r.Accepted = began, action, 2, 1, 1
			r.Claims = []ClaimRef{{ID: a.ID, OperationID: a.OperationID, Generation: a.Generation}}
			x.svc.advanceResults(ctx, &r)
			if len(r.Results) != 0 || len(r.AdvanceUploads) != 1 || r.AdvanceUploads[0].Outcome != "saved" {
				t.Fatal("invalid advance checkpoint")
			}
			clock := time.Now().UTC()
			path := x.svc.path(r.Target, "dispatch-time")
			if err := commit(ctx, path, clock); err != nil {
				t.Fatal(err)
			}
			items, rows = append(items, a), append(rows, advanceTestRow(a, now))
			_, next := advanceTestEvaluate(t, x.svc, "cpa", x.p, x.c, items, rows, now, false)
			if !next.AdvanceLow || next.Advance == nil || next.Advance.Used != 1 || next.Advance.Remaining != 1 || nextAdvanceCycle(&r, next) {
				t.Fatal("second review must belong to the original advance cohort")
			}
			r.ReviewProgress = &ReviewProgress{Attempt: 1, Count: 2, IntervalSeconds: 1}
			if action == "auto-maintain" {
				r.Scheduled = true
				r.CleanupStage = automaticStage(false)
				r.ReplenishStage = &RunStage{Code: "started"}
				if err := commit(ctx, x.svc.path(r.Target, "scheduled-operation"), inspectionReference{r.OperationID, 7}); err != nil {
					t.Fatal(err)
				}
			}
			commitResponse(t, x, r)
			var finished time.Time
			for range 2 {
				var got Run
				if r.Scheduled {
					got, err = x.svc.previousInspection(ctx, r.Target, 7)
				} else {
					got, err = x.svc.Act(ctx, r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				}
				if err != nil || got.FinishedAt.IsZero() || got.ReviewProgress != nil || got.UploadReadback != nil ||
					got.Dispatched != 1 || got.Accepted != 1 || got.Pending != 0 || got.Remaining != 1 ||
					len(got.Results) != 1 || got.Results[0].OperationID != a.OperationID || got.Results[0].Outcome != "saved" ||
					len(got.AdvanceUploads) != 1 || got.AdvanceUploads[0].OperationID != a.OperationID || got.AdvanceUploads[0].Outcome != "saved" ||
					adapter.reads != 0 || x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("valid completed advance blocked recovery during the following review", got.Code, err)
				}
				if !finished.IsZero() && !finished.Equal(got.FinishedAt) {
					t.Fatal("reopened the completed review")
				}
				finished = got.FinishedAt
				var last time.Time
				if err := read(path, &last); err != nil || !last.Equal(clock) {
					t.Fatal("review changed an existing cooldown", err)
				}
			}
			_, after := advanceTestEvaluate(t, x.svc, "cpa", x.p, x.c, items, rows, now, false)
			if after.Advance == nil || after.Advance.BatchID != next.Advance.BatchID || after.Advance.Used != 1 || after.Advance.Remaining != 1 {
				t.Fatal("recovery changed the original advance allowance")
			}
		})
	}
}
