package replenish

import (
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
)

func archiveManualFixture() Run {
	at := time.Unix(1700000000, 0).UTC()
	id := strings.Repeat("a", 64)
	return Run{Schema: 1, Target: "sub2api", OperationID: "synthetic-operation", At: at, FinishedAt: at.Add(time.Second),
		Action: "manual-upload", PolicyRevision: 1, ConfigRevision: "synthetic-connection", Code: "manual_upload_complete",
		Planned: 1, Dispatched: 1, Accepted: 1, Pending: 1,
		Selections: []inventory.Selection{{ID: id, Revision: 1}},
		Claims:     []ClaimRef{{ID: id, OperationID: "original-child", Generation: 1}},
		Results:    []UploadResult{{ID: id, OperationID: "original-child", State: "accepted", Outcome: "saved", Code: "remote_accepted", RemoteID: "11"}}}
}

func archiveDeletionFixture() Run {
	at := time.Unix(1700000000, 0).UTC()
	return Run{Schema: 1, Target: "sub2api", OperationID: "synthetic-operation", At: at, FinishedAt: at.Add(time.Second),
		Action: "delete-account", PolicyRevision: 1, ConfigRevision: "synthetic-connection", Code: "delete_confirmed",
		Planned: 1, RemoteID: "11", SelectedAt: at.Add(-time.Second), CleanupDispatched: 1, Cleaned: 1,
		CleanupResults: []CleanupResult{{OperationID: "synthetic-operation", RemoteID: "11", ObservedAt: at.Add(-time.Second),
			Outcome: "deleted", Code: "delete_confirmed"}}}
}

func TestRunHistoryArchiveManualAndDeletionEvidence(t *testing.T) {
	s := historyService(t, t.TempDir())
	for _, tc := range []struct {
		name   string
		valid  bool
		change func(*Run)
	}{
		{"upload/accepted-before-health", true, func(r *Run) {}},
		{"upload/legacy", false, func(r *Run) { r.Selections, r.Claims = nil, nil }},
		{"upload/partial-without-claim", true, func(r *Run) {
			r.Selections = append(r.Selections, inventory.Selection{ID: strings.Repeat("b", 64), Revision: 2})
			r.Results = append(r.Results, UploadResult{ID: r.Selections[1].ID, OperationID: "skipped-child", State: "not_attempted", Outcome: "not_sent", Code: "inventory_conflict"})
			r.Code, r.Planned, r.Remaining = "manual_upload_partial", 2, 1
		}},
		{"upload/wrong-selection", false, func(r *Run) { r.Selections[0].ID = strings.Repeat("b", 64) }},
		{"upload/wrong-child", false, func(r *Run) { r.Claims[0].OperationID = "different-child" }},
		{"upload/missing-results", false, func(r *Run) { r.Results = nil; r.Dispatched, r.Accepted, r.Pending = 0, 0, 0 }},
		{"upload/extra-claim", false, func(r *Run) { r.Claims = append(r.Claims, r.Claims[0]) }},
		{"upload/wrong-summary", false, func(r *Run) { r.Code = "manual_upload_partial" }},
		{"upload/fully-delivered-refusal", false, func(r *Run) { r.Code = "management_forbidden" }},
		{"upload/wrong-health-count", false, func(r *Run) { r.Pending = 0 }},
		{"upload/wrong-operation", false, func(r *Run) { r.Claims[0].OperationID = r.OperationID; r.Results[0].OperationID = r.OperationID }},
		{"upload/zero-revision", false, func(r *Run) { r.Selections[0].Revision = 0 }},
		{"upload/invalid-generation", false, func(r *Run) { r.Claims[0].Generation = 0 }},
		{"upload/unknown", false, func(r *Run) { r.Results[0].Outcome = "unknown" }},
		{"delete/confirmed", true, func(r *Run) {}},
		{"delete/legacy-dispatched", false, func(r *Run) { r.CleanupResults = nil }},
		{"delete/legacy-confirmed", false, func(r *Run) { r.CleanupResults = nil; r.CleanupDispatched = 0 }},
		{"delete/refused", true, func(r *Run) {
			r.Cleaned = 0
			r.Code, r.HTTPStatus = "management_forbidden", 403
			row := &r.CleanupResults[0]
			row.Outcome, row.Code, row.HTTPStatus = "rejected", r.Code, 403
		}},
		{"delete/not-sent", true, func(r *Run) {
			r.Cleaned, r.CleanupDispatched, r.Remaining = 0, 0, 1
			r.Code = "delete_account_unavailable"
			row := &r.CleanupResults[0]
			row.Outcome, row.Code = "not_sent", r.Code
		}},
		{"delete/prior-operation", true, func(r *Run) {
			r.Cleaned, r.CleanupDispatched, r.Remaining = 0, 0, 1
			r.Code = "cleanup_verification_pending"
			row := &r.CleanupResults[0]
			row.Outcome, row.Code, row.OperationID = "not_sent", r.Code, "prior-operation"
		}},
		{"delete/wrong-remote", false, func(r *Run) { r.RemoteID = "12" }},
		{"delete/wrong-time", false, func(r *Run) { r.SelectedAt = r.At }},
		{"delete/wrong-status", false, func(r *Run) { r.HTTPStatus = 502 }},
		{"delete/wrong-outcome", false, func(r *Run) { r.Code = "delete_unsent" }},
		{"delete/unanswered", false, func(r *Run) { r.Pending = 1 }},
		{"delete/missing", false, func(r *Run) { r.CleanupResults = nil; r.Cleaned, r.CleanupDispatched = 0, 0 }},
		{"delete/wrong-operation", false, func(r *Run) { r.CleanupResults[0].OperationID = "other-operation" }},
		{"delete/duplicate", false, func(r *Run) { r.CleanupResults = append(r.CleanupResults, r.CleanupResults[0]) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := archiveManualFixture()
			if strings.HasPrefix(tc.name, "delete/") {
				r = archiveDeletionFixture()
			}
			tc.change(&r)
			writeHistoryRun(t, s, r)
			heads, err := s.RunHistoryHeads(t.Context(), r.Target)
			if err != nil || len(heads) != 1 {
				t.Fatal("read archive heads", err)
			}
			// A folded position always falls back to checking the complete receipt.
			folded := heads[0]
			folded.archive = archiveVerify
			for _, h := range []RunHistoryHead{heads[0], folded} {
				if got := s.ArchiveSettled(t.Context(), h); got != tc.valid {
					t.Errorf("archive eligible=%t want %t (hint %d)", got, tc.valid, h.archive)
				}
			}
		})
	}
}

func TestRunHistoryArchiveChecksCleanupRows(t *testing.T) {
	for _, tc := range []struct {
		name   string
		valid  bool
		change func(*Run)
	}{
		{"current", true, func(*Run) {}},
		{"unrelated-hold", true, func(r *Run) { r.Pending, r.CleanupStage.Pending = 12, 12 }},
		{"cpa-failed-http", false, func(r *Run) {
			r.Target = "cpa"
			row := &r.CleanupResults[0]
			row.RepairDecision, row.HTTPStatus = "", 500
		}},
		{"cpa-independent-absence", true, func(r *Run) {
			r.Target = "cpa"
			row := &r.CleanupResults[0]
			row.RepairDecision, row.Code, row.HTTPStatus = "", "absence_confirmed", 500
		}},
		{"prior-cpa-operation", true, func(r *Run) {
			r.Target = "cpa"
			r.CleanupResults[0].RepairDecision = ""
			r.CleanupResults = append(r.CleanupResults, CleanupResult{RemoteID: "historical.json", OperationID: "another-operation", Outcome: "not_sent", Code: "delete_confirmed"})
		}},
		{"duplicate", false, func(r *Run) {
			r.CleanupResults = append(r.CleanupResults, r.CleanupResults[0])
			r.CleanupStage.Cleaned, r.Cleaned, r.CleanupStage.Dispatched, r.CleanupDispatched = 2, 2, 2, 2
		}},
		{"wrong-original-status", false, func(r *Run) { r.CleanupResults[0].UpstreamStatus = 429 }},
		{"missing-observation", false, func(r *Run) { r.CleanupResults[0].ObservedAt = time.Time{} }},
		{"wrong-target-id", false, func(r *Run) { r.CleanupResults[0].RemoteID = "other.json" }},
		{"not-sent-confirmed", false, func(r *Run) {
			r.CleanupResults[0].Outcome = "not_sent"
			r.CleanupStage.Cleaned, r.Cleaned, r.CleanupStage.Dispatched, r.CleanupDispatched = 0, 0, 0, 0
		}},
		{"wrong-stage-total", false, func(r *Run) { r.CleanupStage.Cleaned = 0 }},
		{"wrong-run-total", false, func(r *Run) { r.CleanupDispatched = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := archiveDeletionFixture()
			r.Action, r.Code, r.RemoteID, r.SelectedAt = "auto-maintain", "automatic_complete", "", time.Time{}
			r.PolicySnapshot = &RunPolicy{IntervalMinutes: 5}
			r.CleanupStage = &RunStage{Code: "cleanup_complete", Cleaned: 1, Dispatched: 1}
			r.ReplenishStage = automaticStage(false)
			r.CleanupResults[0].UpstreamStatus, r.CleanupResults[0].RepairDecision = 401, "local_absence"
			tc.change(&r)
			if got := r.archiveEvidence() == archiveSettled; got != tc.valid {
				t.Errorf("archive eligible=%t, want %t", got, tc.valid)
			}
		})
	}
}
