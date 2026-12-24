package replenish

// RunActivity is a display filter. Multiple actions may share one journal.
// These hints prove neither a successful result nor permission to retry.
type RunActivity uint8

const (
	ActivityCleanup RunActivity = 1 << iota
	ActivityReplenish
	ActivityRelogin
	ActivityOther
	runActivityKinds = iota
	ActivityAny      = ActivityCleanup | ActivityReplenish | ActivityRelogin | ActivityOther
)

// A queued child can be canceled without ever running. Its ID, admission
// time and terminal flags alone do not prove execution. The same child
// states are recorded by 401 repair and deferred account preparation.
func LoginActivity(status string, saved bool) RunActivity {
	switch status {
	case "running", "waiting_input", "finalizing", "succeeded", "completed", "failed":
		return ActivityRelogin
	}
	if saved {
		return ActivityRelogin
	}
	return 0
}

func (r *Run) HistoryActivity() RunActivity {
	switch r.Action {
	case "observe", "preview", "cleanup-preview":
		return 0
	}
	var activity RunActivity
	if r.cleanupAttempted() {
		activity |= ActivityCleanup
	}
	upload := r.Dispatched > 0 || r.Accepted > 0 ||
		r.ReplenishStage != nil && (r.ReplenishStage.Dispatched > 0 || r.ReplenishStage.Accepted > 0)
	for i := range r.AccountAttempts {
		a := &r.AccountAttempts[i]
		activity |= LoginActivity(a.Status, a.AuthorizationSaved)
		switch accountDeliveryOutcome(a.Delivery) {
		case "saved", "rejected", "unknown":
			upload = true
		}
	}
	for i := 0; !upload && i < len(r.Results); i++ {
		upload = r.Results[i].uploadAttempted()
	}
	for i := 0; !upload && i < len(r.AdvanceUploads); i++ {
		upload = r.AdvanceUploads[i].uploadAttempted()
	}
	if upload {
		if r.Action == "manual-upload" {
			activity |= ActivityOther
		} else {
			activity |= ActivityReplenish
		}
	}
	return activity
}

// Older journals may have only per-item replies. A preflight refusal
// can use the same error code as a rejected POST, so not_sent wins.
func (row *UploadResult) uploadAttempted() bool {
	outcome := row.Outcome
	if outcome == "" {
		outcome = deliveryOutcome(row.State, row.Code)
	}
	switch outcome {
	case "saved", "rejected", "dispatching":
		return true
	case "unknown":
		// readUploadResult can synthesize an unconfirmed row from a
		// missing local journal without witnessing an upload intent.
		return row.State != "unconfirmed" || row.Code != "" && row.Code != "local_commit_pending" && row.Code != "interrupted_check_receipts"
	}
	return false
}

func (r *Run) cleanupAttempted() bool {
	if r.CleanupDispatched > 0 || r.Cleaned > 0 ||
		r.CleanupStage != nil && (r.CleanupStage.Dispatched > 0 || r.CleanupStage.Cleaned > 0) {
		return true
	}
	for i := range r.CleanupResults {
		row := &r.CleanupResults[i]
		if row.OperationID != "" && row.OperationID != r.OperationID {
			continue
		}
		switch row.Outcome {
		case "deleted", "rejected", "unknown":
			return true
		}
	}
	// Original single-account deletions predate per-item receipts.
	if r.Action == "delete-account" && len(r.CleanupResults) == 0 {
		switch r.Code {
		case "delete_confirmed", "delete_unknown", "delete_rejected", "delete_account_not_found_or_forbidden":
			return true
		}
	}
	return false
}
