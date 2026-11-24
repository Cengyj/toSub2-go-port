package replenish

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

const MaxManualUpload = 100

// ManualUpload dispatches exactly the requested revisions, in selection order.
// Explicit uploads share the automatic runner's admission, durable journal,
// before-send checks and ownership transfer.
func (s *Service) ManualUpload(ctx context.Context, target, id string, rev int64, configRev string, selected []inventory.Selection) (Run, error) {
	if len(selected) == 0 || len(selected) > MaxManualUpload || configRev == "" || rev < 0 {
		return Run{}, ErrPolicy
	}
	seen := make(map[string]bool, len(selected))
	for _, selection := range selected {
		id := selection.ID
		if len(id) != 64 || id != strings.ToLower(id) || seen[id] || selection.Revision < 1 {
			return Run{}, ErrPolicy
		}
		if _, err := hex.DecodeString(id); err != nil {
			return Run{}, ErrPolicy
		}
		seen[id] = true
	}
	return s.run(ctx, target, "manual-upload", id, rev, configRev, selected)
}

type manualCreator interface {
	CreateManual(context.Context, remote.Dispatch) (string, error)
}

func (s *Service) uploadSelected(ctx context.Context, target string, p Policy, c Connection, r *Run, obs Summary, writer manualCreator) string {
	partial := false
	for n, selection := range r.Selections {
		if err := s.current(ctx, target, p, c); err != nil {
			return code(err)
		}
		if writer == nil && len(obs.Records) >= p.TotalLimit {
			return "total_limit"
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
		reason := s.dispatch(ctx, target, p, c, obs, r, item, writer)
		if reason == "" && writer == nil {
			var rows []inventory.Item
			obs, rows, err = s.observe(ctx, target, p, c, r)
			if err == nil {
				_, err = s.reconcile(ctx, target, c, rows, obs, false)
			}
		}
		// A disconnected browser or service drain cannot discard a receipt.
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		current, readErr := s.repo.Get(finish, item.ID)
		cancel()
		if readErr != nil || current.OperationID != row.OperationID {
			row.State, row.Code = "unconfirmed", "local_commit_pending"
			return row.Code
		}
		row.State, row.Code = current.State, current.Code
		if reason != "" {
			row.Code = reason
			// These outcomes conclusively concern a single selected identity.
			// Connection, storage and delivery uncertainties stop the batch.
			switch reason {
			case "account_busy", "account_guard_blocked", "remote_exists", "identity_conflict", "material_invalid",
				"authorization_expired", "incompatible_material", "dispatch_identity_mismatch", "quality_gate_blocked", "upload_rejected":
				partial = true
				continue
			}
			return reason
		}
		if err != nil {
			return code(err)
		}
		// A confirmed create receipt consumes this grant. Health and quota
		// are independent from the storage result of this named submission.
		if writer != nil {
			continue
		}
		if current.State == "verified" {
			r.Pending--
			continue
		}
		// A receipt proves acceptance. Read back the exact new binding before
		// sending the next named selection, even if its health is still pending.
		matches := 0
		for _, record := range obs.Records {
			if record.InScope && bound(current, record) {
				matches++
			}
		}
		if matches != 1 {
			return "verification_pending"
		}
	}
	// A later full observation can also verify a previous member of the batch.
	// Read its committed projection before reporting the final pending count.
	for n := range r.Results {
		row := &r.Results[n]
		if row.State != "accepted" && row.State != "quota_pending" {
			continue
		}
		item, err := s.repo.Get(ctx, row.ID)
		if err != nil || item.OperationID != row.OperationID {
			row.State, row.Code = "unconfirmed", "local_commit_pending"
			return row.Code
		}
		row.State, row.Code = item.State, item.Code
		if item.State == "verified" {
			r.Pending--
		}
	}
	if partial {
		return "manual_upload_partial"
	}
	if r.Pending > 0 {
		return "verification_pending"
	}
	return "manual_upload_complete"
}

// The run file and each item's history have separate commit boundaries. After
// a crash, only read the history for the interrupted selection. A later claim
// of the same item must never supply the receipt for this operation.
func (s *Service) interrupted(r Run) Run {
	r.Code = "interrupted_check_receipts"
	if r.Action != "manual-upload" {
		return r
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	unconfirmedIntents := 0
	for n := range r.Results {
		row := &r.Results[n]
		if row.State != "checking" && row.State != "claimed" {
			continue
		}
		row.State, row.Code = "unconfirmed", "local_commit_pending"
		if s.repo == nil {
			continue
		}
		item, err := s.repo.Get(ctx, row.ID)
		if err != nil {
			continue
		}
		row.State, row.Code = "not_attempted", "not_attempted"
		intent, accepted := false, false
		for _, event := range item.History {
			if event.OperationID != row.OperationID {
				continue
			}
			intent = intent || event.State == "dispatching"
			accepted = accepted || event.State == "accepted"
			row.State, row.Code = event.State, event.Code
			if event.State == "verified" {
				break
			}
		}
		if !intent {
			if row.State == "claimed" {
				row.Code = "interrupted_check_receipts"
			}
			continue
		}
		// A prepared intent alone cannot prove that bytes reached the target.
		switch row.State {
		case "dispatching":
			row.State, row.Code = "upload_unknown", "upload_result_unknown"
			unconfirmedIntents++
			r.Pending++
		case "upload_unknown":
			r.Dispatched++
			r.Pending++
		case "accepted", "quota_pending":
			r.Dispatched++
			r.Accepted++
			r.Pending++
		default:
			if accepted || row.Code == "upload_rejected" || targetBlocked(row.Code) {
				r.Dispatched++
			}
			if accepted {
				r.Accepted++
			}
		}
	}
	r.Remaining = max(0, r.Planned-r.Dispatched-unconfirmedIntents)
	return r
}
