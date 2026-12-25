package replenish

import (
	"strings"
	"testing"
)

// A malformed prefix may never supply a new success. The old single-claim
// path still checks the original operation against the item journal.
func TestReadbackRequiresOrderedReceipts(t *testing.T) {
	makeRun := func() Run {
		a := ClaimRef{ID: strings.Repeat("a", 64), OperationID: "operation-a", Generation: 1}
		b := ClaimRef{ID: strings.Repeat("b", 64), OperationID: "operation-b", Generation: 2}
		return Run{Target: "cpa", Code: "started", Dispatched: 2, Accepted: 1, Claims: []ClaimRef{a, b},
			UploadReadback: &UploadReadback{ClaimRef: b, Code: "interrupted_check_receipts"},
			Results: []UploadResult{
				{ID: a.ID, OperationID: a.OperationID, State: "accepted", Outcome: "saved", Code: "remote_accepted", RemoteID: "a@example.invalid.json"},
				{ID: b.ID, OperationID: b.OperationID, State: "upload_unknown", Outcome: "unknown", Code: "upload_result_unknown", HTTPStatus: 502},
			}}
	}
	for _, tc := range []struct {
		name   string
		change func(*Run)
	}{
		{"no-readback", func(r *Run) { r.UploadReadback = nil }},
		{"other-generation", func(r *Run) { r.UploadReadback.Generation++ }},
		{"missing", func(r *Run) { r.Results = r.Results[1:] }},
		{"reordered", func(r *Run) { r.Results[1], r.Results[0] = r.Results[0], r.Results[1] }},
		{"other-item", func(r *Run) { r.Results[0].ID = r.Claims[1].ID }},
		{"other-operation", func(r *Run) { r.Results[0].OperationID = "other-operation" }},
		{"duplicate", func(r *Run) {
			r.Results[0].OperationID = r.Claims[1].OperationID
			r.Claims[0].OperationID = r.Claims[1].OperationID
		}},
		{"duplicate-item", func(r *Run) {
			r.Results[0].ID, r.Claims[0].ID = r.Claims[1].ID, r.Claims[1].ID
		}},
		{"under-count", func(r *Run) {
			r.Results[0].Outcome, r.Results[0].State, r.Results[0].Code, r.Results[0].RemoteID = "not_sent", "available", "not_attempted", ""
		}},
		{"unexplained-save", func(r *Run) {
			r.Results[0].Outcome, r.Results[0].State, r.Results[0].Code, r.Results[0].RemoteID = "unknown", "unconfirmed", "local_commit_pending", ""
			r.Dispatched = 1
		}},
		{"unsettled-with-status", func(r *Run) {
			r.Results[0].Outcome, r.Results[0].State, r.Results[0].Code, r.Results[0].RemoteID = "unknown", "unconfirmed", "local_commit_pending", ""
			r.Results[0].HTTPStatus = 502
		}},
		{"over-count", func(r *Run) { r.Accepted = 0 }},
		{"not-sent", func(r *Run) { r.Dispatched = 1 }},
		{"unanswered-with-destination", func(r *Run) { r.Results[1].RemoteID = "different@example.invalid.json" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := makeRun()
			tc.change(&r)
			if r.hasReadbackPrefix() {
				t.Fatal("used an unproven earlier result")
			}
		})
	}
	r := makeRun()
	got := r.interruptedClaimRows()
	if !r.hasReadbackPrefix() || len(got) != 2 || got[0].State != "checking" || got[1] != r.Results[1] {
		t.Fatal("a historical status must not supply proof of delivery")
	}
	got[0].State = "verified"
	if r.Results[0].State != "accepted" {
		t.Fatal("projection modified the original response")
	}
	r.Results[0].Outcome, r.Results[0].State, r.Results[0].Code, r.Results[0].RemoteID = "unknown", "unconfirmed", "local_commit_pending", ""
	if !r.hasReadbackPrefix() || r.interruptedClaimRows()[0].State != "checking" {
		t.Fatal("lost a provisional result or used it as proof of delivery")
	}

	for _, conflict := range []string{"duplicate", "destination", "outcome", "item", "health"} {
		t.Run("advance-"+conflict, func(t *testing.T) {
			r := makeRun()
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: r.Results[0]}}
			a := &r.AdvanceUploads[0]
			switch conflict {
			case "duplicate":
				r.AdvanceUploads = append(r.AdvanceUploads, *a)
			case "destination":
				a.RemoteID = "other@example.invalid.json"
			case "outcome":
				a.State, a.Outcome, a.Code, a.RemoteID = "upload_failed", "rejected", "management_forbidden", ""
			case "health":
				a.State, a.Code = "verified", "remote_verified"
			case "item":
				a.ID = r.Claims[1].ID
			}
			if got := r.interruptedClaimRows()[0]; got.State != "checking" || got.Outcome != "" {
				t.Fatal("copied a contradictory advance response")
			}
		})
	}

	// A temporarily unreadable advance must not erase another item's
	// earlier checkpointed health. Both projections carry the warning.
	r = makeRun()
	a := ClaimRef{ID: strings.Repeat("c", 64), OperationID: "advance-op", Generation: 1}
	warning := UploadResult{ID: a.ID, OperationID: a.OperationID, Outcome: "saved", RemoteID: "advance@example.invalid.json", State: "accepted", Code: "local_commit_pending"}
	r.Claims = []ClaimRef{r.Claims[0], a, r.Claims[1]}
	r.Results = []UploadResult{r.Results[0], warning, r.Results[1]}
	r.AdvanceUploads = []AdvanceUpload{{UploadResult: warning}}
	r.Accepted, r.Dispatched = 2, 3
	if rows := r.interruptedClaimRows(); !r.hasReadbackPrefix() || rows[0].State != "checking" || rows[1] != warning || rows[2] != r.Results[2] {
		t.Fatal("one advance warning invalidated an independent checkpointed result")
	}
}
