package replenish

import (
	"errors"
	"strings"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// Both queues exclude a hidden save without double-counting capacity.
// A definitive refusal also used this member's attempt for this round,
// but establishes neither a save nor a permanent hold on the mailbox.
func (r *Run) reserveRoundMembers(index *remote.CandidateIndex, activity []inventory.Item) {
	for saved := range r.roundSaves {
		index.Reserve(saved.Email, saved.UserID, saved.WorkspaceID)
	}
	if r.Dispatched == r.Accepted {
		return
	}
	for i := range r.AccountAttempts {
		d := &r.AccountAttempts[i].Delivery
		if d.Outcome == "rejected" && d.UserID != "" && d.WorkspaceID != "" {
			index.Reserve("", d.UserID, d.WorkspaceID)
		}
	}
	for i := range r.CandidateSkips {
		skip := &r.CandidateSkips[i]
		if skip.Outcome != "rejected" || skip.OperationID == "" {
			continue
		}
		if item := activityItem(activity, skip.ID); item != nil && item.UserID != "" && item.Workspace != "" {
			index.Reserve("", item.UserID, item.Workspace)
		}
	}
}

// The preview and executor use this same public queue. Material stays sealed
// until ClaimCandidate revalidates the selected revision under the item lease.
func (r *Run) planCandidates(target string, p Policy, stock inventory.TargetStock, owners *uploadOwners, attempted map[string]bool) []inventory.QueueEntry {
	return r.filterCandidates(target, p, stock.Queue(), owners, attempted)
}

func (r *Run) filterCandidates(target string, p Policy, ordered []inventory.QueueEntry, owners *uploadOwners, attempted map[string]bool) []inventory.QueueEntry {
	candidates := ordered[:0]
	var identities *remote.CandidateIndex
	now := time.Now()
	for _, item := range ordered {
		if attempted[item.ID()] {
			continue
		}
		state, reason := item.Eligibility(target, p.RefreshEnabled, now)
		if reason == "" {
			reason = owners.Conflict(item.Identity())
		}
		if reason == "" {
			// A queue proposal is not delivery evidence. Do not let it
			// change the index shared with the account source.
			if identities == nil {
				identities = remote.NewCandidateIndex(target, nil, len(ordered))
			}
			reason = identities.CheckAndAdd(item.Identity())
		}
		if reason != "" {
			attempted[item.ID()] = true
			r.CandidateSkips = append(r.CandidateSkips, UploadResult{ID: item.ID(), State: state, Code: reason, Outcome: "not_sent"})
			continue
		}
		candidates = append(candidates, item)
	}
	return candidates
}

func candidateClaimFailure(err error, item inventory.Item) (string, bool) {
	var selection inventory.SelectionError
	switch {
	case errors.Is(err, inventory.ErrConflict):
		return "inventory_conflict", true
	case errors.Is(err, inventory.ErrNotFound):
		return "inventory_not_found", true
	case errors.Is(err, inventory.ErrEmpty):
		return "candidate_unavailable", true
	case errors.As(err, &selection):
		return string(selection), true
	case errors.Is(err, inventory.ErrMaterialMissing), errors.Is(err, inventory.ErrMaterialUnreadable):
		return code(err), true
	case item.State == "quarantined" || item.State == "needs_update":
		return strings.ToLower(item.Code), true
	default:
		return code(err), false
	}
}

// These outcomes concern one account and cannot invalidate an independent
// candidate. Transport refusals that actually sent still spend a delivery slot.
func candidateDispatchFailure(reason string) bool {
	switch reason {
	case "remote_exists", "identity_conflict", cpaFilenameConflict, "account_busy", "account_guard_blocked", "quality_gate_blocked", qualityProbePaymentRequired,
		"material_missing", "material_unreadable", "material_invalid", "authorization_expired", "incompatible_material", "account_authorization_unconfirmed",
		"dispatch_identity_mismatch", "refresh_identity_conflict", "refresh_rejected", "refresh_result_unknown", "refresh_unsent",
		"inventory_conflict", "inventory_not_found", "upload_bad_request", "upload_unprocessable", "upload_rejected":
		return true
	default:
		return false
	}
}
