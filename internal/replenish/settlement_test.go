package replenish

import (
	"context"
	"errors"
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
)

func TestSettlementRequiresOriginalBoundReceipts(t *testing.T) {
	service := historyService(t, t.TempDir())
	type scenario struct {
		name  string
		want  bool
		alter func(*Run)
	}
	empty := func(r *Run) {
		r.Results, r.Claims, r.UploadReadback = nil, nil, nil
		r.Planned, r.Dispatched, r.Accepted, r.Pending = 0, 0, 0, 0
		r.ReplenishStage = &RunStage{Code: "automatic_disabled"}
	}
	savedAccount := func(r *Run) {
		r.Results, r.Claims, r.UploadReadback = nil, nil, nil
		r.ReplenishStage.Code = "satisfied"
		d, _ := accountReceiptFixture(r.Target, Connection{BaseURL: "https://fixture.invalid", Revision: r.ConfigRevision}, "41", r.At.Add(500*time.Millisecond))
		d.ParentOperationID, d.PolicyRevision = r.OperationID, r.PolicyRevision
		a := AccountAttempt{AccountPreparation: AccountPreparation{
			Candidate: AccountCandidate{SourceID: d.SourceID, AccountID: d.AccountID, JobID: d.JobID, Email: d.Email},
			ChildID:   d.OperationID, JobID: d.JobID, Status: "succeeded", Settled: true, ExecutionDone: true, PersistenceConfirmed: true, AuthorizationSaved: true,
		}, Delivery: d}
		r.AccountAttempts = []AccountAttempt{a}
	}
	confirmedAccount := func(r *Run) {
		savedAccount(r)
		r.ReplenishStage.Code = "remote_binding_confirmed"
		a := &r.AccountAttempts[0]
		a.Delivery.Outcome, a.Delivery.Code, a.Delivery.HTTPStatus, a.Delivery.UploadedAt = "unknown", "account_upload_unknown", 502, time.Time{}
		a.Delivery.ConfirmedAt, a.Delivery.ConfirmedRemoteID = r.At.Add(500*time.Millisecond), a.Delivery.RemoteID
		a.ReadbackAt, a.ReadbackCode, a.ReadbackRemoteID = a.Delivery.ConfirmedAt, "remote_binding_confirmed", a.Delivery.RemoteID
	}
	unresolved := func(r *Run) {
		r.Code, r.ReplenishStage.Code = "automatic_attention", "upload_result_unknown"
		r.Pending, r.Accepted, r.ReplenishStage.Pending, r.ReplenishStage.Accepted = 1, 0, 1, 0
		r.UploadReadback = nil
	}
	cpaDeletion := func(r *Run) {
		empty(r)
		r.Target, r.CleanupDispatched, r.Cleaned = "cpa", 1, 1
		r.CleanupStage = &RunStage{Code: "cleanup_complete", Planned: 1, Dispatched: 1, Cleaned: 1}
		r.CleanupResults = []CleanupResult{{OperationID: r.OperationID, InventoryID: advanceKey("owner"),
			RemoteID: "original.json", ObservedAt: r.At, Outcome: "deleted", Code: "absence_confirmed", HTTPStatus: 502}}
	}
	for i, c := range []scenario{
		{"valid_confirmed_upload", true, func(r *Run) {}},
		{"valid_advance_confirmed_upload", true, func(r *Run) {
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: r.Results[0]}}
		}},
		{"advance_projected_readback", false, func(r *Run) {
			// Some old reservations already showed the confirmed binding
			// while Results retained the original transport failure.
			row := r.Results[0]
			row.State, row.Code, row.RemoteID, row.Outcome, row.HTTPStatus = "accepted", "remote_binding_confirmed", "41", "saved", 0
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: row}}
		}},
		{"valid_advance_confirmed_account", true, func(r *Run) {
			savedAccount(r)
			d := r.AccountAttempts[0].Delivery
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: accountDeliveryResult(d), Source: "account", AccountID: d.AccountID, JobID: d.JobID, Email: d.Email}}
		}},
		{"old_no_stage", false, func(r *Run) {
			empty(r)
			r.CleanupStage, r.ReplenishStage = nil, nil
		}},
		{"valid_rejected_upload", true, func(r *Run) {
			r.Code, r.ReplenishStage.Code = "automatic_attention", "upload_rejected"
			r.UploadReadback, r.Accepted, r.ReplenishStage.Accepted = nil, 0, 0
			row := &r.Results[0]
			row.Outcome, row.State, row.Code, row.HTTPStatus = "rejected", "available", "upload_rejected", 400
		}},
		{"obsolete_manager_refusal", false, func(r *Run) {
			r.Code, r.ReplenishStage.Code = "automatic_attention", "management_denied"
			r.UploadReadback, r.Accepted, r.ReplenishStage.Accepted = nil, 0, 0
			row := &r.Results[0]
			row.Outcome, row.State, row.Code, row.HTTPStatus = "rejected", "available", "management_denied", 403
		}},
		{"valid_health_pending", true, func(r *Run) {
			r.Code, r.ReplenishStage.Code = "automatic_attention", "saved_waiting_quota_reading"
			r.UploadReadback, r.Pending, r.ReplenishStage.Pending = nil, 1, 1
			row := &r.Results[0]
			row.Outcome, row.State, row.Code, row.RemoteID, row.HTTPStatus = "saved", "accepted", "remote_accepted", "41", 0
		}},
		{"valid_saved_account", true, savedAccount},
		{"valid_cpa_later_absence", true, cpaDeletion},
		{"valid_account_readback", true, confirmedAccount},
		{"absent_account_readback", false, func(r *Run) {
			confirmedAccount(r)
			a := &r.AccountAttempts[0]
			a.ReadbackAt, a.ReadbackCode, a.ReadbackRemoteID = time.Time{}, "", ""
		}},
		{"early_account_readback", false, func(r *Run) {
			confirmedAccount(r)
			a := &r.AccountAttempts[0]
			a.ReadbackAt = r.At.Add(-time.Second)
			a.Delivery.ConfirmedAt = a.ReadbackAt
		}},
		{"ordinary_v3_child", true, func(r *Run) { r.Scheduled, r.NextInspectionAt = false, time.Time{} }},
		{"v3_with_independent_deadline", false, func(r *Run) { r.Scheduled = false }},
		{"v3_without_interval", false, func(r *Run) {
			r.Scheduled, r.NextInspectionAt, r.PolicySnapshot.IntervalMinutes = false, time.Time{}, 0
		}},
		{"v3_without_cleanup_stage", false, func(r *Run) { r.Scheduled, r.NextInspectionAt, r.CleanupStage = false, time.Time{}, nil }},
		{"v3_without_replenish_stage", false, func(r *Run) { r.Scheduled, r.NextInspectionAt, r.ReplenishStage = false, time.Time{}, nil }},
		{"acceptance_in_cleanup_stage", false, func(r *Run) { r.CleanupStage.Accepted = 1 }},
		{"deletion_in_replenish_stage", false, func(r *Run) { r.ReplenishStage.Cleaned = 1 }},
		{"absent_dispatch_count", false, func(r *Run) { r.Dispatched = 0 }},
		{"absent_acceptance_count", false, func(r *Run) { r.Accepted = 0 }},
		{"absent_stage_dispatch_count", false, func(r *Run) { r.ReplenishStage.Dispatched = 0 }},
		{"absent_stage_acceptance_count", false, func(r *Run) { r.ReplenishStage.Accepted = 0 }},
		{"absent_cleanup_dispatch_count", false, func(r *Run) { cpaDeletion(r); r.CleanupDispatched = 0 }},
		{"absent_deleted_count", false, func(r *Run) { cpaDeletion(r); r.Cleaned = 0 }},
		{"absent_stage_cleanup_dispatch_count", false, func(r *Run) { cpaDeletion(r); r.CleanupStage.Dispatched = 0 }},
		{"absent_stage_deleted_count", false, func(r *Run) { cpaDeletion(r); r.CleanupStage.Cleaned = 0 }},
		{"unbalanced_pending", false, func(r *Run) { r.ReplenishStage.Pending = 1 }},
		{"valid_cross_parent_not_sent", true, func(r *Run) {
			empty(r)
			r.Code = "automatic_attention"
			r.CleanupStage = &RunStage{Code: "cleanup_verification_pending"}
			r.CleanupResults = []CleanupResult{{OperationID: newID(), RemoteID: "41", ObservedAt: r.At, Outcome: "not_sent", Code: "cleanup_verification_pending"}}
		}},
		{"legacy_confirmed_intent", false, func(r *Run) { r.Results[0].Outcome = ""; r.Results[0].Code = "interrupted_check_receipts" }},
		{"old_no_stages_or_outcome", false, func(r *Run) {
			r.ReplenishStage, r.CleanupStage, r.UploadReadback = nil, nil, nil
			r.Results[0].State, r.Results[0].Code, r.Results[0].RemoteID, r.Results[0].Outcome, r.Results[0].HTTPStatus = "accepted", "remote_accepted", "41", "", 0
		}},
		{"unknown_no_readback", false, unresolved},
		{"wrong_readback_id", false, func(r *Run) { r.UploadReadback.ID = advanceKey("another") }},
		{"wrong_result_id", false, func(r *Run) { r.Results[0].ID = advanceKey("another") }},
		{"wrong_generation", false, func(r *Run) { r.UploadReadback.Generation++ }},
		{"zero_generation", false, func(r *Run) { r.UploadReadback.Generation, r.Claims[0].Generation = 0, 0 }},
		{"failed_http_readback", false, func(r *Run) { r.UploadReadback.HTTPStatus = 403 }},
		{"invalid_remote", false, func(r *Run) { r.UploadReadback.RemoteID = "not-a-sub2-id" }},
		{"duplicate_pair", false, func(r *Run) {
			first := r.Results[0]
			first.Outcome, first.State, first.Code, first.HTTPStatus = "not_sent", "available", "paused", 0
			r.Results = append([]UploadResult{first}, r.Results...)
			r.Claims = append(r.Claims, r.Claims[0])
		}},
		{"absent_claim", false, func(r *Run) { r.Claims = nil }},
		{"absent_result", false, func(r *Run) { r.Results = nil }},
		{"absent_all_uploads", false, func(r *Run) {
			r.Results, r.Claims, r.UploadReadback, r.ReplenishStage = nil, nil, nil, nil
		}},
		{"absent_stage_upload", false, func(r *Run) { empty(r); r.ReplenishStage.Dispatched = 1 }},
		{"missing_unknown_upload", false, func(r *Run) { empty(r); r.ReplenishStage.Code = "upload_result_unknown" }},
		{"missing_account_confirmation", false, func(r *Run) { empty(r); r.Code = "remote_binding_confirmed" }},
		{"missing_account_unknown", false, func(r *Run) { empty(r); r.Code = "account_upload_unknown" }},
		{"orphan_account_advance", false, func(r *Run) {
			savedAccount(r)
			d := r.AccountAttempts[0].Delivery
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: accountDeliveryResult(d), Source: "account", AccountID: d.AccountID, JobID: d.JobID, Email: d.Email}}
			r.AccountAttempts = nil
			empty(r)
		}},
		{"orphan_credential_advance", false, func(r *Run) {
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: r.Results[0]}}
			empty(r)
		}},
		{"duplicate_credential_advance", false, func(r *Run) {
			row := AdvanceUpload{UploadResult: r.Results[0]}
			r.AdvanceUploads = []AdvanceUpload{row, row}
		}},
		{"advance_wrong_item", false, func(r *Run) {
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: r.Results[0]}}
			r.AdvanceUploads[0].ID = advanceKey("another")
		}},
		{"advance_wrong_operation", false, func(r *Run) {
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: r.Results[0]}}
			r.AdvanceUploads[0].OperationID = newID()
		}},
		{"advance_wrong_destination", false, func(r *Run) {
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: r.Results[0]}}
			row := &r.AdvanceUploads[0]
			row.State, row.Code, row.RemoteID, row.Outcome, row.HTTPStatus = "accepted", "remote_binding_confirmed", "42", "saved", 0
		}},
		{"advance_contradicts_original_outcome", false, func(r *Run) {
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: r.Results[0]}}
			row := &r.AdvanceUploads[0]
			row.State, row.Code, row.Outcome, row.HTTPStatus = "available", "upload_rejected", "rejected", 400
		}},
		{"saved_with_conflicting_code", false, func(r *Run) {
			r.UploadReadback, r.ReplenishStage.Code = nil, "satisfied"
			row := &r.Results[0]
			row.State, row.Code, row.RemoteID, row.Outcome, row.HTTPStatus = "accepted", "not_attempted", "41", "saved", 0
		}},
		{"saved_with_proxy_failure", false, func(r *Run) {
			r.UploadReadback, r.ReplenishStage.Code = nil, "satisfied"
			row := &r.Results[0]
			row.State, row.Code, row.RemoteID, row.Outcome = "accepted", "remote_accepted", "41", "saved"
		}},
		{"saved_with_unknown_code", false, func(r *Run) {
			r.UploadReadback, r.ReplenishStage.Code = nil, "satisfied"
			row := &r.Results[0]
			row.State, row.HTTPStatus, row.RemoteID, row.Outcome = "accepted", 0, "41", "saved"
		}},
		{"rejected_with_proxy_failure", false, func(r *Run) {
			r.UploadReadback, r.ReplenishStage.Code, r.Accepted, r.ReplenishStage.Accepted = nil, "upload_rejected", 0, 0
			row := &r.Results[0]
			row.State, row.Outcome, row.Code = "available", "rejected", "upload_rejected"
		}},
		{"account_saved_with_proxy_failure", false, func(r *Run) { savedAccount(r); r.AccountAttempts[0].Delivery.HTTPStatus = 502 }},
		{"account_saved_with_unknown_code", false, func(r *Run) { savedAccount(r); r.AccountAttempts[0].Delivery.Code = "account_upload_unknown" }},
		{"account_saved_without_authorization", false, func(r *Run) { savedAccount(r); r.AccountAttempts[0].AuthorizationSaved = false }},
		{"unconfirmed_preparation", false, func(r *Run) { empty(r); r.Code = "account_preparation_review" }},
		{"account_hides_another_send", false, func(r *Run) { savedAccount(r); r.Dispatched++ }},
		{"missing_deletion", false, func(r *Run) { cpaDeletion(r); r.CleanupResults = nil }},
		{"missing_unknown_deletion", false, func(r *Run) { empty(r); r.CleanupStage.Code = "delete_unknown" }},
		{"foreign_skip_cannot_resolve_deletion", false, func(r *Run) {
			empty(r)
			r.CleanupStage.Code = "delete_unknown"
			r.CleanupResults = []CleanupResult{{OperationID: newID(), RemoteID: "41", Outcome: "not_sent", Code: "cleanup_verification_pending"}}
		}},
		{"cpa_deleted_with_unknown_code", false, func(r *Run) { cpaDeletion(r); r.CleanupResults[0].Code = "delete_unknown" }},
		{"cpa_rejected_with_unknown_code", false, func(r *Run) {
			cpaDeletion(r)
			r.Cleaned, r.CleanupStage.Cleaned = 0, 0
			row := &r.CleanupResults[0]
			row.Outcome, row.Code = "rejected", "delete_unknown"
		}},
		{"cpa_deleted_conflicting_proof", false, func(r *Run) { cpaDeletion(r); r.CleanupResults[0].VerificationCode = "management_denied" }},
		{"duplicate_claim", false, func(r *Run) { r.Claims = append(r.Claims, r.Claims[0]) }},
		{"duplicate_result", false, func(r *Run) { r.Results = append(r.Results, r.Results[0]) }},
		{"old_unknown_no_readback", false, func(r *Run) { unresolved(r); r.Results[0].Outcome = "" }},
		{"unknown_tag_no_readback", false, func(r *Run) { unresolved(r); r.Results[0].Outcome = "other" }},
		{"not_sent_with_unknown_state", false, func(r *Run) { unresolved(r); r.Results[0].Outcome = "not_sent" }},
		{"empty_code", false, func(r *Run) { r.Code = "" }},
		{"inverted_times", false, func(r *Run) { r.At = r.FinishedAt.Add(time.Second) }},
		{"early_readback", false, func(r *Run) { r.UploadReadback.CheckedAt = r.At.Add(-time.Second) }},
		{"late_readback", false, func(r *Run) { r.UploadReadback.CheckedAt = r.FinishedAt.Add(time.Second) }},
		{"stage_started", false, func(r *Run) { r.ReplenishStage.Code = "started" }},
		{"stage_waiting", false, func(r *Run) { r.ReplenishStage.Code = "waiting_account" }},
		{"stage_commit_pending", false, func(r *Run) { r.CleanupStage.Code = "local_commit_pending" }},
		{"account_mismatched_parent", false, func(r *Run) { savedAccount(r); r.AccountAttempts[0].Delivery.ParentOperationID = newID() }},
		{"account_absent_result", false, func(r *Run) {
			savedAccount(r)
			d := &r.AccountAttempts[0].Delivery
			d.Outcome, d.Digest, d.RemoteID, d.UploadedAt = "", "", "", time.Time{}
		}},
		{"account_missing_remote", false, func(r *Run) { savedAccount(r); r.AccountAttempts[0].Delivery.RemoteID = "" }},
		{"account_conflicting_confirmation", false, func(r *Run) {
			savedAccount(r)
			a := &r.AccountAttempts[0]
			a.Delivery.Outcome, a.Delivery.Code, a.Delivery.UploadedAt = "unknown", "account_upload_unknown", time.Time{}
			a.Delivery.ConfirmedAt, a.Delivery.ConfirmedRemoteID = r.At.Add(500*time.Millisecond), a.Delivery.RemoteID
			a.ReadbackAt, a.ReadbackCode, a.ReadbackRemoteID = a.Delivery.ConfirmedAt, "remote_binding_confirmed", "42"
		}},
		{"sub2_cleanup_untrusted_proof", false, func(r *Run) {
			empty(r)
			r.Code, r.Pending, r.CleanupDispatched = "automatic_attention", 1, 1
			r.CleanupStage = &RunStage{Code: "delete_unknown", Planned: 1, Dispatched: 1, Pending: 1}
			r.CleanupResults = []CleanupResult{{OperationID: r.OperationID, RemoteID: "41", ObservedAt: r.At, Outcome: "unknown", Code: "delete_unknown", VerificationCode: "delete_confirmed"}}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := scheduledHistoryRun(1300+i, 7)
			r.PolicyRevision, r.ConfigRevision = 1, "abc123"
			r.Planned, r.Dispatched, r.Accepted = 1, 1, 1
			r.CleanupStage = &RunStage{Code: "automatic_disabled"}
			r.ReplenishStage = &RunStage{Code: "remote_binding_confirmed", Planned: 1, Dispatched: 1, Accepted: 1}
			ref := ClaimRef{ID: advanceKey("fixture"), OperationID: newID(), Generation: 1}
			r.Claims = []ClaimRef{ref}
			r.Results = []UploadResult{{ID: ref.ID, OperationID: ref.OperationID, State: "upload_unknown", Outcome: "unknown", Code: "upload_result_unknown", HTTPStatus: 502}}
			r.UploadReadback = &UploadReadback{ClaimRef: ref, CheckedAt: r.At.Add(500 * time.Millisecond), Code: "remote_binding_confirmed", RemoteID: "41"}
			c.alter(&r)
			writeHistoryRun(t, service, r)
			got, err := service.RunReceipt(t.Context(), r.Target, r.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			if settled := got.Settled(); settled != c.want {
				t.Errorf("Settled() = %v, want %v", settled, c.want)
			}
		})
	}
}

// An adapter can receive a management refusal during its last preflight.
// It has neither entered CheckBeforeSend nor dispatched the credential.
type refusedUploadPreflight struct{ *fixtureRemote }

func (f *refusedUploadPreflight) Create(context.Context, remote.Dispatch) (string, error) {
	return "", errors.Join(remote.ErrUnsent, &remote.HTTPError{Status: 403, Cause: remote.ErrManagementForbidden})
}

func TestSettlementPreflightRefusalDoesNotReopenAnUnsentRound(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			x := setup(t)
			x.add(t, 1, true)
			p := saveConnectionPolicy(t, x, target)
			x.c.Adapter = &refusedUploadPreflight{x.f}
			r, err := x.svc.Act(t.Context(), target, "auto-maintain", newID(), p.Revision, x.c.Revision)
			if err != nil || r.FinishedAt.IsZero() || r.Dispatched != 0 || len(r.Results) != 1 || r.Results[0].Code != "management_forbidden" || r.Results[0].Outcome != "not_sent" {
				t.Fatal("preflight did not preserve the unsent operation", r.Code, err)
			}
			saved, err := x.svc.RunReceipt(t.Context(), target, r.OperationID)
			if err != nil || !r.Settled() || !saved.Settled() || x.f.creates != 0 || x.f.deletes != 0 {
				t.Error("an unsent refusal blocked the parent", err)
			}
		})
	}
}
