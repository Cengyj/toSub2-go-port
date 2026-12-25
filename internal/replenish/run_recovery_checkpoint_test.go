package replenish

import (
	"errors"
	"os"
	"slices"
	"testing"
	"time"
)

// verifyUnansweredCreate checkpoints the manager's confirmation and its
// counters before publishing the cooldown and recomputing the stage totals.
func confirmedCheckpoint(t *testing.T, target, code string) (*fixture, *interruptedReadCounter, Run) {
	t.Helper()
	x, item, r := responseIntent(t, target)
	remote := &interruptedReadCounter{fixtureRemote: x.f}
	x.c.Adapter = remote
	r.Action, r.Code, r.Scheduled = "auto-maintain", code, true
	r.PolicySnapshot = &RunPolicy{IntervalMinutes: 7}
	r.Pending = 0
	r.Results[0].State, r.Results[0].Outcome, r.Results[0].Code, r.Results[0].RemoteID = "upload_unknown", "unknown", "upload_result_unknown", ""
	r.Results[0].HTTPStatus = 502
	r.CleanupStage = &RunStage{Code: "automatic_disabled"}
	r.ReplenishStage = &RunStage{Code: code, Planned: 1, Dispatched: 1, Pending: 1}
	if code == "started" {
		r.ReplenishStage = &RunStage{Code: "started"}
	}
	id := item.RemoteID
	if target == "sub2api" {
		id = "73"
	}
	r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[0], Code: "remote_binding_confirmed", RemoteID: id, CheckedAt: time.Now().UTC()}
	commitResponse(t, x, r)
	if err := commit(t.Context(), x.svc.path(target, "scheduled-operation"), inspectionReference{r.OperationID, 7}); err != nil {
		t.Fatal(err)
	}
	return x, remote, r
}

func TestScheduledCheckedReadbackSurvivesRestart(t *testing.T) {
	for _, tc := range []struct {
		target, code, clock string
		direct              bool
	}{
		{"cpa", "interrupted_check_receipts", "missing", false},
		{"cpa", "started", "earlier", false},
		{"cpa", "upload_result_unknown", "newer", false},
		{"sub2api", "interrupted_check_receipts", "same", false},
		{"cpa", "local_commit_pending", "missing", true},
		{"cpa", "started", "missing", true},
	} {
		t.Run(tc.target+"/"+tc.code+"/"+tc.clock, func(t *testing.T) {
			x, remote, r := confirmedCheckpoint(t, tc.target, tc.code)
			p := x.svc.path(r.Target, "dispatch-time")
			checked := r.UploadReadback.CheckedAt
			want := checked
			var unchanged os.FileInfo
			if tc.clock != "missing" {
				prior := checked
				switch tc.clock {
				case "earlier":
					prior = checked.Add(-time.Minute)
				case "newer":
					prior = checked.Add(time.Minute)
					want = prior
				}
				if err := commit(t.Context(), p, prior); err != nil {
					t.Fatal(err)
				}
				if !prior.Before(checked) {
					var err error
					unchanged, err = os.Stat(p)
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := x.svc.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close(t.Context())
			var finished time.Time
			for range 2 {
				var got Run
				if tc.direct {
					got, err = peer.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				} else {
					got, err = peer.previousInspection(t.Context(), r.Target)
				}
				if err != nil {
					t.Fatal("readback did not close", err)
				}
				if got.Code != "automatic_complete" || got.FinishedAt.IsZero() || !got.NextInspectionAt.Equal(got.FinishedAt.Add(7*time.Minute)) ||
					got.Accepted != 1 || got.Pending != 0 || got.ReplenishStage == nil || got.ReplenishStage.Accepted != 1 || got.ReplenishStage.Pending != 0 ||
					got.ReplenishStage.Code != "remote_binding_confirmed" || !slices.Equal(got.Results, r.Results) || got.UploadReadback == nil || *got.UploadReadback != *r.UploadReadback {
					t.Errorf("stale recovered checkpoint: code=%s accepted=%d pending=%d stage=%+v", got.Code, got.Accepted, got.Pending, got.ReplenishStage)
				}
				if !finished.IsZero() && !got.FinishedAt.Equal(finished) {
					t.Error("reopened a finished receipt")
				}
				finished = got.FinishedAt
				var actual time.Time
				if err := read(p, &actual); err != nil || !actual.Equal(want) {
					t.Error("cooldown not restored from checked receipt", err)
				}
				if unchanged != nil {
					if next, err := os.Stat(p); err != nil || !os.SameFile(unchanged, next) {
						t.Error("rewrote a current cooldown", err)
					}
				}
				if remote.reads != 0 || x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("replayed external work")
				}
			}
		})
	}
}

func TestScheduledCheckedReadbackStoppedOnInconsistentState(t *testing.T) {
	for _, kind := range []string{"clock", "claim", "unknown remote", "owner", "counter", "other reply", "no result", "stale projection"} {
		t.Run(kind, func(t *testing.T) {
			x, remote, r := confirmedCheckpoint(t, "cpa", "interrupted_check_receipts")
			s := x.svc
			p := s.path(r.Target, "dispatch-time")
			switch kind {
			case "clock":
				if err := os.WriteFile(p, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "claim":
				r.UploadReadback.Generation++
			case "unknown remote":
				r.UploadReadback.RemoteID = ""
			case "owner":
				other := r
				other.OperationID = newID()
				commitResponse(t, x, other)
			case "counter":
				r.Accepted = 0
			case "other reply":
				r.Results[0].Outcome = "saved"
			case "no result":
				r.Results = nil
			case "stale projection": // A qualified in-memory record cannot replace a different raw journal.
				raw := r
				raw.UploadReadback = nil
				commitResponse(t, x, raw)
			}
			if kind != "stale projection" {
				commitResponse(t, x, r)
			}
			path := s.runPath(r.Target, r.OperationID)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "stale projection" {
				err = s.checkInterruptedDelivery(t.Context(), &r)
			} else {
				_, err = s.previousInspection(t.Context(), r.Target)
			}
			if !errors.Is(err, ErrStorage) {
				t.Errorf("invalid checkpoint treated as settled: %v", err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !slices.Equal(before, after) || remote.reads != 0 || x.f.creates+x.f.deletes+x.calls != 0 {
				t.Fatal("invalid evidence caused side effects", err)
			}
			raw, err := os.ReadFile(p)
			if kind == "clock" {
				if err != nil || string(raw) != "{" {
					t.Fatal("overwrote damaged clock", err)
				}
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				if repaired, err := s.previousInspection(t.Context(), r.Target); err != nil || repaired.FinishedAt.IsZero() || remote.reads != 0 {
					t.Fatal("repair did not resume", err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unverified confirmation changed cooldown", err)
			}
		})
	}
}

func TestScheduledRecoveryProgressUsesCheckpointCounters(t *testing.T) {
	x, _, r := confirmedCheckpoint(t, "cpa", "interrupted_check_receipts")
	release, err := x.svc.lock(r.Target, "operation/"+r.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var state Status
	_, err = x.svc.inspectionStatus(t.Context(), r.Target, &state)
	got := state.ActiveInspection
	if err != nil || !state.Running || got == nil || got.Pending != r.Pending || got.Accepted != r.Accepted {
		t.Fatal("newer recovery totals overwritten by earlier phase", err)
	}
}

func TestScheduledCheckedReadbackRetainsPendingCleanupOverlap(t *testing.T) {
	x, remote, r := confirmedCheckpoint(t, "cpa", "interrupted_check_receipts")
	r.CleanupStage = &RunStage{Code: "delete_unknown", Pending: 1}
	r.CleanupResults = []CleanupResult{{OperationID: r.OperationID, InventoryID: "old-pending", Outcome: "unknown"}}
	r.ReceiptChecks = []ReceiptCheck{{OperationID: r.OperationID, ID: "old-pending", Code: "cpa_delete_verification_pending"}}
	// The same older deletion was counted in both stages. The new send
	// has just been checked, leaving one unresolved receipt in each stage.
	r.ReplenishStage.Pending = 2
	r.Pending = 1
	commitResponse(t, x, r)
	got, err := x.svc.previousInspection(t.Context(), r.Target)
	if err != nil || got.Code != "automatic_attention" || got.Pending != 1 || got.CleanupStage.Pending != 1 || got.ReplenishStage.Pending != 1 || maintenancePending(&got) != 1 ||
		got.ReplenishStage.Accepted != 1 || remote.reads != 0 {
		t.Fatal("unrelated pending receipt disappeared", err)
	}
}

// This time the first process left only the intent, so the second process
// had to confirm a delivery that was not yet counted as dispatched.
func TestScheduledCheckedReadbackAfterIntentOnly(t *testing.T) {
	x, item, r := responseIntent(t, "cpa")
	remote := &interruptedReadCounter{fixtureRemote: x.f}
	x.c.Adapter = remote
	r.Code, r.Dispatched, r.Accepted, r.Pending, r.Results = "started", 0, 0, 0, nil
	r.Planned = 3
	commitResponse(t, x, r)
	if err := x.svc.checkInterruptedDelivery(t.Context(), &r); err != nil {
		t.Fatal(err)
	}
	if remote.reads != 1 || r.Dispatched != 1 || r.Accepted != 1 || r.Remaining != 2 || r.Pending != 0 || len(r.Results) != 1 || r.Results[0].Code != "interrupted_check_receipts" || r.Results[0].ID != item.ID {
		t.Fatal("confirmed intent did not record exactly one dispatch", remote.reads, r.Dispatched, r.Accepted, r.Pending, r.Remaining)
	}
	checkpoint, err := x.svc.loadRun(r.Target, r.OperationID)
	if err != nil || !checkpoint.FinishedAt.IsZero() || checkpoint.Dispatched != 1 {
		t.Fatal("invalid durable counter", err)
	}
	incomplete := checkpoint
	incomplete.Dispatched = 0
	commitResponse(t, x, incomplete)
	if got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision); !errors.Is(err, ErrStorage) || !got.FinishedAt.IsZero() || remote.reads != 1 {
		t.Fatal("an incomplete readback was accepted or repeated", err)
	}
	commitResponse(t, x, checkpoint)
	for range 2 {
		got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
		if err != nil || got.FinishedAt.IsZero() || got.Code != "remote_binding_confirmed" || got.Dispatched != 1 || got.Accepted != 1 || got.Pending != 0 || got.Remaining != 2 || remote.reads != 1 ||
			x.f.creates+x.f.deletes+x.calls != 0 {
			t.Fatal("intent-only checkpoint did not recover exactly once", err, got.Dispatched, remote.reads)
		}
	}
}

func TestScheduledCheckedReadbackPreservesPriorChecks(t *testing.T) {
	for _, direct := range []bool{true, false} {
		for _, cleanup := range []string{"automatic_disabled", "delete_rejected", "delete_unknown"} {
			t.Run(cleanup+map[bool]string{true: "/same-id", false: "/timer"}[direct], func(t *testing.T) {
				x, remote, r := confirmedCheckpoint(t, "cpa", "started")
				r.Planned = 3
				r.ReceiptChecks = []ReceiptCheck{{ID: "prior", OperationID: "old-operation", Code: "cpa_saved_health_pending", State: "pending"}}
				r.Pending = 1
				r.CleanupStage.Code = cleanup
				want := 1
				if cleanup == "delete_unknown" {
					r.CleanupStage.Pending = 1
					want++
				}
				commitResponse(t, x, r)
				var got Run
				var err error
				if direct {
					got, err = x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				} else {
					got, err = x.svc.previousInspection(t.Context(), r.Target)
				}
				if err != nil || got.Code != "automatic_attention" || got.ReplenishStage.Code != "remote_binding_confirmed" || got.Pending != want ||
					got.ReplenishStage.Pending != 1 || got.Remaining != 2 || got.ReplenishStage.Remaining != 2 || !slices.Equal(got.Results, r.Results) ||
					!slices.Equal(got.ReceiptChecks, r.ReceiptChecks) || remote.reads != 0 || x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("older unresolved checks lost on completion", got.Pending, got.Remaining, err)
				}
			})
		}
	}
}

func TestScheduledCheckedReadbackDoesNotClearRejectedCleanup(t *testing.T) {
	x, remote, r := confirmedCheckpoint(t, "cpa", "started")
	r.CleanupStage = &RunStage{Code: "delete_rejected", HTTPStatus: 400}
	commitResponse(t, x, r)
	got, err := x.svc.previousInspection(t.Context(), r.Target)
	if err != nil || got.Code != "automatic_attention" || got.CleanupStage.Code != "delete_rejected" || got.CleanupStage.HTTPStatus != 400 ||
		got.ReplenishStage.Code != "remote_binding_confirmed" || got.Pending != 0 || remote.reads != 0 {
		t.Fatal("confirmation hid cleanup failure", err)
	}
}

func TestScheduledCheckedReadbackValidatesOriginalCounters(t *testing.T) {
	for _, invalid := range []string{"accepted", "pending"} {
		t.Run(invalid, func(t *testing.T) {
			x, remote, r := confirmedCheckpoint(t, "cpa", "started")
			if invalid == "accepted" {
				r.Accepted = 0
			} else {
				r.Pending = -1
			}
			commitResponse(t, x, r)
			if _, err := x.svc.previousInspection(t.Context(), r.Target); !errors.Is(err, ErrStorage) || remote.reads != 0 {
				t.Fatal("repaired a contradictory raw counter", err)
			}
			if _, err := os.Stat(x.svc.path(r.Target, "dispatch-time")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unverified checkpoint advanced the clock", err)
			}
		})
	}
}
