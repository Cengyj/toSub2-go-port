package replenish

import (
	"errors"
	"strings"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// The preview and executor use this same public queue. Material stays sealed
// until ClaimCandidate revalidates the selected revision under the item lease.
func (r *Run) planCandidates(target string, p Policy, stock inventory.TargetStock, o Summary, attempted map[string]bool) []inventory.QueueEntry {
	ordered := stock.Queue()
	candidates := ordered[:0]
	var identities *remote.CandidateIndex
	now := time.Now()
	for _, item := range ordered {
		if attempted[item.ID()] {
			continue
		}
		state, reason := item.Eligibility(target, p.RefreshEnabled, now)
		if reason == "" {
			if identities == nil {
				identities = remote.NewCandidateIndex(target, o.Records, len(ordered))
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
	case errors.Is(err, inventory.ErrMaterialMissing), errors.Is(err, inventory.ErrDecrypt):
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
		"material_missing", "material_unreadable", "material_invalid", "authorization_expired", "incompatible_material",
		"dispatch_identity_mismatch", "refresh_identity_conflict", "refresh_rejected", "refresh_result_unknown", "refresh_unsent",
		"inventory_conflict", "inventory_not_found", "upload_bad_request", "upload_unprocessable", "upload_rejected":
		return true
	default:
		return false
	}
}
