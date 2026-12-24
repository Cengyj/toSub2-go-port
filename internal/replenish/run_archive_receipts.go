package replenish

import (
	"net/http"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// Check the displayed identities and counters before hiding a receipt.
// These are extra archive checks, not permission to schedule another
// operation. Folded index positions and later CPA proofs use the same path.
func (r *Run) archiveConfirmed() bool {
	switch r.Action {
	case "cleanup", "cleanup-preview", "auto-cleanup", "auto-maintain":
		if !r.archiveCleanup() {
			return false
		}
	case "manual-upload":
		if !r.archiveManualSelection() {
			return false
		}
	case "delete-account":
		if !r.archiveSelectedDeletion() {
			return false
		}
		if len(r.CleanupResults) == 0 {
			// Legacy receipts before per-account rows use the original
			// selected ID, HTTP status and counters as their sole evidence.
			// Only skip recounting those counters after checking all three.
			legacy := *r
			legacy.Cleaned, legacy.CleanupDispatched = 0, 0
			return legacy.Settled()
		}
	}
	return r.Settled()
}

func (r *Run) archiveManualSelection() bool {
	n := len(r.Results)
	if n == 0 || n > MaxManualUpload || n != r.Planned || r.Remaining != n-r.Dispatched ||
		r.Pending < 0 || r.Pending > n || len(r.Claims) > n ||
		len(r.Selections) != 0 && (len(r.Selections) != n || !inventory.ValidSelections(r.Selections)) {
		return false
	}
	// Claims form an ordered subset: a preflight refusal may have a
	// selection and child ID, but never reached a claim or a dispatch.
	var items map[string]bool
	if len(r.Selections) == 0 {
		items = make(map[string]bool, n)
	}
	children := make(map[string]bool, n)
	claimed, dispatched, accepted, health := 0, 0, 0, 0
	for i := range r.Results {
		row := &r.Results[i]
		if items != nil {
			if !inventory.ValidItemID(row.ID) || items[row.ID] {
				return false
			}
			items[row.ID] = true
		} else if r.Selections[i].ID != row.ID {
			return false
		}
		if op := row.OperationID; op != "" {
			if !ValidID(op) || op == r.OperationID || children[op] {
				return false
			}
			children[op] = true
		}
		ownsClaim := claimed < len(r.Claims) && r.Claims[claimed].ID == row.ID
		if ownsClaim {
			claim := r.Claims[claimed]
			if !claim.valid() || claim.OperationID != row.OperationID {
				return false
			}
			claimed++
		}
		if row.Outcome == "not_sent" {
			continue
		}
		outcome := deliveryOutcome(row.State, row.Code)
		if outcome == "saved" || outcome == "rejected" {
			if !ownsClaim && (len(r.Selections) > 0 || len(r.Claims) > 0) {
				return false
			}
			dispatched++
			if outcome == "saved" {
				accepted++
				if row.State != "verified" {
					health++
				}
			}
		}
	}
	if accepted == n && (r.Code == "manual_upload_partial" || r.Code == "upload_unsent" || uploadRefused(r.Code)) {
		return false
	}
	return claimed == len(r.Claims) && r.Dispatched == dispatched && r.Accepted == accepted &&
		(r.Code != "manual_upload_complete" || accepted == n) && (len(r.Selections) == 0 || r.Pending == health)
}

// Per-stage totals describe the original response. A subsequent CPA
// confirmation of an unknown row does not rewrite those counters.
func (r *Run) archiveCleanup() bool {
	seen := make(map[string]bool)
	sent, deleted := 0, 0
	for i := range r.CleanupResults {
		row := &r.CleanupResults[i]
		switch row.Outcome {
		case "deleted", "rejected", "unknown":
			if seen[row.RemoteID] || r.Action == "cleanup-preview" || r.Target == "sub2api" && !remote.ValidSub2AccountID(row.RemoteID) {
				return false
			}
			seen[row.RemoteID] = true
			sent++
			if row.Outcome == "deleted" {
				// A later CPA absence check is independent of the failed
				// transport. A direct deletion claim requires its own status.
				if row.Code == "delete_confirmed" && row.HTTPStatus != 0 && row.HTTPStatus != http.StatusOK {
					return false
				}
				if row.RepairDecision == "local_absence" && (row.UpstreamStatus != http.StatusUnauthorized || row.ObservedAt.IsZero()) {
					return false
				}
				deleted++
			}
		default:
			// CPA can skip a previously confirmed removal. Its operation
			// must be distinct from this one.
			if row.Code == "absence_confirmed" || row.Code == "delete_confirmed" &&
				!(r.Target == "cpa" && row.Outcome == "not_sent" && row.OperationID != r.OperationID && ValidID(row.OperationID)) {
				return false
			}
		}
	}
	// A pre-stage journal can omit counters. Settled still verifies
	// positive counts and every individual response in those records.
	return r.CleanupStage == nil || r.CleanupStage.Dispatched == sent && r.CleanupDispatched == sent &&
		r.CleanupStage.Cleaned == deleted && r.Cleaned == deleted
}

func (r *Run) archiveSelectedDeletion() bool {
	if r.Target != "sub2api" || !remote.ValidSub2AccountID(r.RemoteID) || r.Pending != 0 ||
		r.Cleaned < 0 || r.Cleaned > 1 || r.CleanupDispatched < 0 || r.CleanupDispatched > 1 {
		return false
	}
	if len(r.CleanupResults) == 0 {
		outcome := settledDeletionOutcome(r.Code, r.HTTPStatus)
		return outcome != "" && (outcome == "deleted") == (r.Cleaned == 1) &&
			(outcome != "not_sent" || r.CleanupDispatched == 0)
	}
	if len(r.CleanupResults) != 1 {
		return false
	}
	row := &r.CleanupResults[0]
	if row.RemoteID != r.RemoteID || row.ObservedAt.IsZero() || !row.ObservedAt.Equal(r.SelectedAt) ||
		row.Code != r.Code || r.HTTPStatus != 0 && r.HTTPStatus != row.HTTPStatus ||
		row.VerificationCode != "" && row.VerificationCode != row.Code {
		return false
	}
	if row.Outcome == "not_sent" {
		// A prior unresolved deletion can veto this request before send.
		// Keep the earlier operation visible until its own receipt settles.
		return r.Cleaned == 0 && r.CleanupDispatched == 0 && row.Code != "delete_confirmed" &&
			(row.OperationID == r.OperationID || row.Code == "cleanup_verification_pending" && ValidID(row.OperationID))
	}
	return row.OperationID == r.OperationID && r.CleanupDispatched == 1 &&
		(row.Outcome == "deleted" && r.Cleaned == 1 || row.Outcome == "rejected" && r.Cleaned == 0)
}
