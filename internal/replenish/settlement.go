package replenish

// Settled authorizes the parent to advance. A finished journal can still
// contain an uncertain mutation. Conversely, health checks on an accepted
// upload and holds belonging to earlier operations do not reopen this one.
func (r Run) Settled() bool {
	if r.At.IsZero() || r.FinishedAt.Before(r.At) || r.Pending < 0 || r.openReceipt(r.Code) || r.InspectionCode == "local_commit_pending" {
		return false
	}
	// Both the standalone scheduler and a monitor-owned maintenance
	// operation publish the two stages, even when one stage is disabled.
	if r.Action == "auto-maintain" {
		if !r.validMaintenance() || r.CleanupStage.Accepted != 0 || r.ReplenishStage.Cleaned != 0 {
			return false
		}
		for _, stage := range []*RunStage{r.CleanupStage, r.ReplenishStage} {
			if stage.Pending < 0 || r.openReceipt(stage.Code) || stage.InspectionCode == "local_commit_pending" {
				return false
			}
		}
		if r.Pending != maintenancePending(&r) {
			return false
		}
	} else if r.Scheduled || r.CleanupStage != nil || r.ReplenishStage != nil {
		return false
	}
	return r.settledAccounts() && r.settledUploads() && r.settledCleanup()
}

func (r *Run) openReceipt(code string) bool {
	switch code {
	case "", "started", "waiting_account", "local_commit_pending", "interrupted_check_receipts", "account_wait_ended_review", "account_preparation_review":
		return true
	case "refresh_save_pending":
		return r.recoveredRotation == nil
	case "upload_result_unknown":
		return r.UploadReadback == nil
	case "account_upload_unknown", "remote_binding_confirmed":
		// Either source can finish on a confirmed readback. Its full
		// identity is checked below.
		if code == "remote_binding_confirmed" && r.UploadReadback != nil {
			return false
		}
		for i := range r.AccountAttempts {
			if !r.AccountAttempts[i].Delivery.ConfirmedAt.IsZero() {
				return false
			}
		}
		return true
	case "delete_unknown", "delete_result_unknown":
		// A skipped row can refer to an older operation. Only this
		// operation's CPA deletion can have a later local confirmation.
		for i := range r.CleanupResults {
			row := &r.CleanupResults[i]
			if r.Target == "cpa" && row.OperationID == r.OperationID && row.Outcome == "unknown" {
				return false // settledCleanup checks the independent proof
			}
		}
		return true
	}
	return false
}

func (r *Run) settledAccounts() bool {
	if r.validateAccountReceipts() != nil {
		return false
	}
	for i := range r.AccountAttempts {
		if !r.settledAccount(&r.AccountAttempts[i]) {
			return false
		}
	}
	return true
}

// Validate the owning run and its account/claim references before checking
// the terminal evidence for one child.
func (r *Run) settledAccount(a *AccountAttempt) bool {
	if !a.terminalReceipt() || a.NeedsReview || a.TransferPending {
		return false
	}
	d := &a.Delivery
	if !a.AuthorizationSaved && d.Outcome != "not_sent" {
		return false
	}
	switch accountDeliveryOutcome(*d) {
	case "saved":
		id, at := accountDeliveryClock(*d)
		// A later readback has its own evidence. The failed POST's
		// HTTP status must not invalidate that independent confirmation.
		status := 0
		if d.Outcome == "saved" {
			if d.Code != "remote_accepted" {
				return false
			}
			status = d.HTTPStatus
		}
		if at.Before(r.At) || at.After(r.FinishedAt) || !acceptedUpload(r.Target, id, status) {
			return false
		}
	case "rejected":
		if !refusedUpload(r.Target, d.Code, d.HTTPStatus) {
			return false
		}
	case "not_sent":
	default:
		return false
	}
	// Recovery can complete either journal first. By settlement, a later
	// confirmation must also be bound to the preparation by validateAccountReceipts.
	if !d.ConfirmedAt.IsZero() {
		return a.ReadbackCode == "remote_binding_confirmed"
	}
	return a.ReadbackAt.IsZero() && a.ReadbackRemoteID == "" && a.ReadbackCode == ""
}

// Policy uploads store the replies in claim order. An operation and an
// inventory item can each occur only once, including across source fallback.
func (r *Run) validClaimReplies() bool {
	if len(r.Claims) != len(r.Results) {
		return false
	}
	operations := make(map[string]*UploadResult, len(r.Claims))
	items := make(map[string]bool, len(r.Claims))
	for i, claim := range r.Claims {
		row := &r.Results[i]
		if !claim.valid() || operations[claim.OperationID] != nil || items[claim.ID] ||
			row.ID != claim.ID || row.OperationID != claim.OperationID {
			return false
		}
		operations[claim.OperationID], items[claim.ID] = row, true
	}
	// A reservation projects one of those operations at another point in
	// time. It cannot own a second send or a different destination.
	for i := range r.AdvanceUploads {
		a := &r.AdvanceUploads[i]
		if a.Source == "account" {
			continue // validateAccountReceipts checks the preparation owner.
		}
		row := operations[a.OperationID]
		if row == nil || a.ID != row.ID || !a.agreesWithClaim(row) {
			return false
		}
		delete(operations, a.OperationID)
	}
	return true
}

func (a *AdvanceUpload) agreesWithClaim(row *UploadResult) bool {
	if a.Source != "" && a.Source != "credentials" {
		return false
	}
	switch a.Outcome {
	case "saved":
		return deliveryOutcome(row.State, row.Code) == "saved" && a.RemoteID == row.RemoteID
	case "rejected":
		return deliveryOutcome(row.State, row.Code) == "rejected" && row.Outcome != "not_sent" && a.RemoteID == ""
	case "", "not_sent", "unknown":
		// A pre-send checkpoint can predate the authoritative reply.
		return a.RemoteID == "" || a.RemoteID == row.RemoteID
	}
	return false
}

func (r *Run) settledUploads() bool {
	// Manual batches use the original selection, not policy claim rows.
	if r.Action != "manual-upload" && !r.validClaimReplies() {
		return false
	}
	accounts := r.accountDeliveryTotals()
	sent, saved := accounts.dispatched, accounts.accepted
	confirmed := false
	for i := range r.Results {
		row := &r.Results[i]
		if row.State == "" || row.Code == "" || row.Code == "local_commit_pending" {
			return false
		}
		if row.State == "refresh_save_pending" && (r.recoveredRotation == nil || i != len(r.Claims)-1 || *r.recoveredRotation != r.Claims[i]) {
			return false
		}
		outcome := deliveryOutcome(row.State, row.Code)
		// In a preflight refusal no dispatch intent exists. Both that
		// refusal and a rejected POST can carry the same management code.
		if row.Outcome == "" || row.Outcome != outcome && !(row.Outcome == "not_sent" && outcome == "rejected") {
			return false
		}
		switch outcome {
		case "saved":
			if _, ok := row.acceptanceCode(r.Target); !ok {
				return false
			}
			sent++
			saved++
		case "unknown":
			// A bounded readback always ends the round. It proves only the
			// last original claim, never a reply with the same operation ID
			// and a different item or generation.
			check := r.UploadReadback
			if i != len(r.Claims)-1 || !row.unanswered() || !check.confirms(r.Target, r.Claims[i]) ||
				check.CheckedAt.Before(r.At) || check.CheckedAt.After(r.FinishedAt) {
				return false
			}
			confirmed = true
			sent++
			saved++
		case "rejected":
			if row.RemoteID != "" || row.Outcome != "not_sent" && !row.validRefusal(r.Target) {
				return false
			}
			if row.Outcome != "not_sent" {
				sent++
			}
		default:
			if row.RemoteID != "" || row.Code == "upload_result_unknown" {
				return false
			}
		}
	}
	return (r.UploadReadback == nil || confirmed) && r.Dispatched == sent && r.Accepted == saved &&
		(r.ReplenishStage == nil || r.ReplenishStage.Dispatched == sent && r.ReplenishStage.Accepted == saved)
}

func (r *Run) settledCleanup() bool {
	sent, deleted := 0, 0
	for i := range r.CleanupResults {
		row := &r.CleanupResults[i]
		switch row.Outcome {
		case "not_sent", "retained", "planned":
			// A skipped row may identify an older operation's deletion fence.
			continue
		case "deleted", "rejected":
			if row.OperationID != r.OperationID || row.RemoteID == "" ||
				row.VerificationCode != "" && row.VerificationCode != row.Code || !row.confirmedDeletionResponse(r.Target) {
				return false
			}
			sent++
			if row.Outcome == "deleted" {
				deleted++
			}
		case "unknown":
			// Only CPA reads a later, independently bound inventory proof.
			if r.Target != "cpa" || row.OperationID != r.OperationID || row.InventoryID == "" || row.RemoteID == "" {
				return false
			}
			// A proof obtained after publication can resolve the uncertainty.
			// Cleaned still counts only this run's original deletion receipts.
			switch row.VerificationCode {
			case "delete_confirmed", "absence_confirmed", "management_unauthorized", "management_forbidden", "management_locked", "delete_rejected":
			default:
				return false
			}
			sent++
		default:
			return false
		}
	}
	return r.CleanupDispatched == sent && r.Cleaned == deleted &&
		(r.CleanupStage == nil || r.CleanupStage.Dispatched == sent && r.CleanupStage.Cleaned == deleted)
}

func (row *CleanupResult) confirmedDeletionResponse(target string) bool {
	if target == "sub2api" {
		return row.Outcome == settledDeletionOutcome(row.Code, row.HTTPStatus)
	}
	// A later CPA inventory proof can resolve an original transport
	// failure. The original HTTP status belongs to that earlier request.
	switch row.Outcome {
	case "deleted":
		return row.Code == "delete_confirmed" || row.Code == "absence_confirmed"
	case "rejected":
		return row.Code == "delete_rejected" || managementRefused(row.Code)
	}
	return false
}

func (check *UploadReadback) confirms(target string, claim ClaimRef) bool {
	return check != nil && check.Code == "remote_binding_confirmed" && check.ClaimRef == claim && claim.Generation > 0 &&
		!check.CheckedAt.IsZero() && acceptedUpload(target, check.RemoteID, check.HTTPStatus)
}
