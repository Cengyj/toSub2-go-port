package replenish

import (
	"context"
	"errors"
	"slices"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

const MaxManualUpload = 100

// ManualUpload dispatches exactly the requested revisions, in selection order.
// Explicit uploads share the automatic runner's admission, durable journal,
// before-send checks and ownership transfer.
func (s *Service) ManualUpload(ctx context.Context, target, id string, rev int64, configRev string, selected []inventory.Selection) (Run, error) {
	if len(selected) > MaxManualUpload || configRev == "" || rev < 0 || !inventory.ValidSelections(selected) {
		return Run{}, ErrPolicy
	}
	return s.run(ctx, Run{Target: target, Action: "manual-upload", OperationID: id, PolicyRevision: rev, ConfigRevision: configRev, Selections: selected}, nil)
}

type manualCreator interface {
	CreateManual(context.Context, remote.Dispatch) (string, error)
}

func (s *Service) uploadSelected(ctx context.Context, target string, p Policy, c Connection, r *Run) string {
	partial := false
	for n, selection := range r.Selections {
		if err := s.current(ctx, r, c); err != nil {
			return code(err)
		}
		row := &r.Results[n]
		row.OperationID = newID()
		row.State, row.Code = "checking", "selection_check"
		// Bind the operation ID in the run before the item can be claimed.
		// After an interruption every possible send maps back to this batch.
		if err := commit(ctx, s.runPath(target, r.OperationID), r); err != nil {
			return code(err)
		}
		item, err := s.repo.ClaimSelected(ctx, target, c.BaseURL, c.Version, p.Revision, row.OperationID, selection)
		if err != nil {
			row.State, row.Code = "not_attempted", code(err)
			var blocked inventory.SelectionError
			if errors.As(err, &blocked) {
				row.Code = blocked.Error()
			}
			if blocked != "" || errors.Is(err, inventory.ErrConflict) || errors.Is(err, inventory.ErrNotFound) || errors.Is(err, inventory.ErrMaterialMissing) || errors.Is(err, inventory.ErrDecrypt) {
				partial = true
				continue
			}
			return row.Code
		}

		row.State, row.Code = item.State, item.Code
		r.HTTPStatus = 0
		reason := s.dispatch(ctx, target, p, c, Summary{}, r, item, row)
		// A refused retry can restore an earlier successful projection. Match
		// this operation's own journal entry, independent of the current owner.
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		attempt, readErr := s.repo.ReadUploadAttempt(finish, item.ID, row.OperationID)
		cancel()
		event := attempt.Result
		row.State = event.State
		if readErr != nil || row.State == "" || reason == "local_commit_pending" {
			// Keep the manager's delivery outcome if the separate local
			// projection still needs recovery.
			if row.State == "" {
				row.State = "unconfirmed"
			}
			if row.Code == "CLAIMED" {
				row.Code = "local_commit_pending"
			}
			return "local_commit_pending"
		}
		row.Code = event.Code
		if reason != "" {
			row.Code = reason
			// These outcomes conclusively concern a single selected identity.
			// Connection, storage and delivery uncertainties stop the batch.
			switch reason {
			case "account_busy", "account_guard_blocked", "remote_exists", "identity_conflict", cpaFilenameConflict, "material_invalid",
				"authorization_expired", "incompatible_material", "dispatch_identity_mismatch", "quality_gate_blocked", qualityProbePaymentRequired, "upload_rejected":
				partial = true
				continue
			}
			return reason
		}
	}
	// One observation after the CPA batch can add health and quota to an
	// already saved grant. Failure to read it does not revoke its receipt.
	if target == "cpa" && r.Accepted > 0 {
		r.Remaining = max(0, r.Planned-r.Dispatched)
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err := commit(finish, s.runPath(target, r.OperationID), r)
		cancel()
		if err != nil {
			return code(err)
		}
		s.observeManualReceipts(ctx, target, p, c, r)
	}
	if partial {
		return "manual_upload_partial"
	}
	return "manual_upload_complete"
}

// The run journal checkpoints settled rows before starting the next selection.
// Only the last started selection can have newer progress in its local journal.
func (s *Service) runningManualUpload(parent context.Context, r Run) Run {
	for n, row := range slices.Backward(r.Results) {
		if row.OperationID == "" {
			continue
		}
		if s.repo == nil || row.State != "checking" && row.State != "claimed" {
			break
		}
		ctx, cancel := context.WithTimeout(parent, 10*time.Second)
		attempt, err := s.repo.ReadUploadAttempt(ctx, row.ID, row.OperationID)
		cancel()
		event := attempt.Result
		if err != nil || event.State == "" || event.OperationID != row.OperationID || event.Target != r.Target {
			break
		}
		row.State, row.Code, row.Outcome = event.State, event.Code, "not_sent"
		if event.State == "dispatching" {
			// The before-send fence has committed. A response is still pending.
			row.Outcome = ""
		} else if attempt.Intent {
			row.Outcome = deliveryOutcome(event.State, event.Code)
			switch row.Outcome {
			case "saved":
				row.RemoteID = event.RemoteID
				r.Dispatched++
				r.Accepted++
				if event.State != "verified" {
					r.Pending++
				}
			case "unknown":
				r.Dispatched++
				r.Pending++
			case "rejected":
				r.Dispatched++
			}
		}
		r.Results[n] = row
		break
	}
	r.Remaining = max(0, r.Planned-r.Dispatched)
	return r
}

func (s *Service) observeManualReceipts(ctx context.Context, target string, p Policy, c Connection, r *Run) {
	observation, rows, err := s.observe(ctx, target, p, c, r)
	if err != nil {
		r.InspectionCode = code(err)
		return
	}
	if _, err = s.reviewCurrentReceipts(ctx, target, c, rows, observation, false, nil); err != nil {
		r.InspectionCode = code(err)
		return
	}
	for index := range r.Results {
		row := &r.Results[index]
		if row.State != "accepted" {
			continue
		}
		item, err := s.repo.Get(ctx, row.ID)
		if err != nil {
			r.InspectionCode = code(err)
			continue
		}
		if event := item.UploadAttempt(row.OperationID).Result; event.State != "" {
			row.State, row.Code = event.State, event.Code
			if event.State == "verified" {
				r.Pending--
			}
		}
	}
}

// The run file and each item's history have separate commit boundaries. After
// a crash, only read the history for the interrupted selection. A later claim
// of the same item must never supply the receipt for this operation.
func (s *Service) interrupted(r Run) Run {
	return s.interruptedContext(context.Background(), r)
}

func (s *Service) interruptedContext(parent context.Context, r Run) Run {
	if r.Action == "auto-maintain" {
		return s.interruptedMaintenance(parent, r)
	}
	// Before a policy dispatch, Pending is the result of the last complete
	// reconciliation. It can include older operations and exclude earlier
	// saves already accounted for by the target. Only the new claim was
	// not included. Review and readback checkpoints include all claims.
	policyCheckpoint := r.Code == "started" && r.Schema == 1 && (r.Action == "execute" || r.Action == "automatic")
	priorPending := r.Pending
	newClaim := r.ReviewProgress == nil && r.UploadReadback == nil && !r.lastCredentialReconciled()
	r.ReviewProgress = nil
	// A saved readback pairs the original advance and transport results.
	// Later observations must not replace just one of those two records.
	if len(r.AdvanceUploads) > 0 && r.UploadReadback == nil {
		ctx, cancel := context.WithTimeout(parent, 10*time.Second)
		defer cancel()
		s.advanceResults(ctx, &r)
	}
	if r.Action == "delete-account" {
		if len(r.CleanupResults) > 0 {
			cleanupTotals(&r)
		}
		if r.Pending != 0 {
			r.Code = "delete_unknown"
		} else if r.Cleaned != 0 {
			r.Code = "delete_confirmed"
		} else {
			r.Code, r.Remaining = "delete_unsent", r.Planned
		}
		return r
	}
	if r.Target == "sub2api" && len(r.CleanupResults) > 0 {
		r.Code = "interrupted_check_receipts"
		cleanupTotals(&r)
		return r
	}
	r.Code = "interrupted_check_receipts"
	if r.Target == "cpa" && (r.Action == "cleanup" || r.Action == "auto-cleanup") && len(r.CleanupResults) > 0 {
		s.recoverCPACleanup(parent, &r)
		return r
	}
	var rows []UploadResult
	var keepHealth bool
	switch r.Action {
	case "manual-upload":
		rows = r.Results
	case "execute", "automatic":
		rows = r.interruptedClaimRows()
		keepHealth = policyCheckpoint && r.hasReadbackPrefix()
	default:
		return r
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	r.Dispatched, r.Accepted, r.Pending = 0, 0, 0
	unconfirmedIntents := 0
	for n := range rows {
		if policyCheckpoint && n == len(rows)-1 {
			// Recovered rows for earlier claims describe delivery, not the
			// independent health and visibility checks at this checkpoint.
			r.Pending = priorPending
		}
		if parent.Err() != nil {
			return r
		}
		row := &rows[n]
		if row.State == "checking" || row.State == "claimed" {
			*row = s.readUploadResult(ctx, &r, n, *row, keepHealth && n+1 < len(rows))
		}
		// Older in-progress journals predate the separate delivery outcome.
		if row.Outcome == "" {
			row.Outcome = deliveryOutcome(row.State, row.Code)
		}
		switch row.Outcome {
		case "saved":
			r.Dispatched++
			r.Accepted++
			if row.State != "verified" {
				r.Pending++
			}
		case "rejected":
			r.Dispatched++
		case "unknown":
			check := r.UploadReadback
			if check != nil && check.Code == "remote_binding_confirmed" && !check.CheckedAt.IsZero() && check.RemoteID != "" &&
				check.ID == row.ID && check.OperationID == row.OperationID && slices.Contains(r.Claims, check.ClaimRef) {
				r.Dispatched++
				r.Accepted++
				continue
			}
			r.Pending++
			if row.Code == "interrupted_check_receipts" || row.Code == "local_commit_pending" {
				unconfirmedIntents++
			} else {
				r.Dispatched++
			}
		}
	}
	if policyCheckpoint && (!newClaim || len(rows) == 0) {
		r.Pending = priorPending
	}
	r.Results = rows
	accounts := r.accountDeliveryTotals()
	r.Dispatched += accounts.dispatched
	r.Accepted += accounts.accepted
	if !policyCheckpoint {
		r.Pending += accounts.pending
	} else {
		// The pre-send checkpoint predates the account's first Pending
		// increment. An unknown reply checkpoint already includes it.
		r.Pending = max(r.Pending+accounts.intents, accounts.pending)
	}
	r.Remaining = max(0, r.Planned-r.Dispatched-unconfirmedIntents)
	return r
}

func deliveryOutcome(state, code string) string {
	switch state {
	case "accepted", "verified", "quota_pending":
		return "saved"
	case "upload_unknown", "dispatching", "unconfirmed":
		return "unknown"
	}
	if uploadRefused(code) {
		return "rejected"
	}
	return "not_sent"
}

func interruptedUpload(row UploadResult, attempt inventory.UploadAttempt) UploadResult {
	row.State, row.Code, row.Outcome = "not_attempted", "not_attempted", "not_sent"
	event, sawIntent := attempt.Result, attempt.Intent
	if event.State == "" {
		return row
	}
	row.State, row.Code = event.State, event.Code
	if sawIntent {
		row.Outcome = deliveryOutcome(event.State, event.Code)
		if row.Outcome == "saved" {
			row.RemoteID = event.RemoteID
		}
	}
	if row.State == "claimed" || row.State == "dispatching" {
		row.Code = "interrupted_check_receipts"
		if sawIntent {
			row.State = "upload_unknown"
		}
	}
	return row
}
