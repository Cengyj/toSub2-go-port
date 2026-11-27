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
	return s.run(ctx, Run{Target: target, Action: "manual-upload", OperationID: id, PolicyRevision: rev, ConfigRevision: configRev, Selections: selected})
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
		sent, accepted := r.Dispatched, r.Accepted
		r.HTTPStatus = 0
		reason := s.dispatch(ctx, target, p, c, Summary{}, r, item)
		row.HTTPStatus = r.HTTPStatus
		switch {
		case r.Accepted > accepted:
			row.Outcome = "saved"
		case r.Dispatched > sent && uploadRefused(reason):
			row.Outcome = "rejected"
		case r.Dispatched > sent || reason == "local_commit_pending":
			row.Outcome = "unknown"
		}
		// A refused retry can restore an earlier successful projection. Match
		// this operation's own journal entry, independent of the current owner.
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		current, readErr := s.repo.Get(finish, item.ID)
		cancel()
		event, _ := uploadEvent(current, row.OperationID)
		if readErr != nil || event.State == "" {
			row.State, row.Code = "unconfirmed", "local_commit_pending"
			return row.Code
		}
		row.State, row.Code = event.State, event.Code
		if row.Outcome == "saved" {
			row.RemoteID = event.RemoteID
		}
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
	}
	// One observation after the CPA batch can add health and quota to an
	// already saved grant. Failure to read it does not revoke its receipt.
	if target == "cpa" && r.Accepted > 0 {
		s.observeManualReceipts(ctx, target, p, c, r)
	}
	if partial {
		return "manual_upload_partial"
	}
	return "manual_upload_complete"
}

// An item keeps its operation ID while it is paused, removed or cleaned up.
// Only upload transitions can supply the receipt for that operation. A later
// binding check can still settle an uncertain send and verify its health.
func uploadEvent(item inventory.Item, op string) (result inventory.Event, intent bool) {
	for _, event := range item.History {
		if event.OperationID != op {
			continue
		}
		switch result.State {
		case "", "claimed", "dispatching":
		case "upload_unknown", "quarantined":
			if event.State != "accepted" {
				continue
			}
		case "accepted", "quota_pending", "verified":
			if event.State == result.State || event.State != "verified" && event.State != "quota_pending" {
				continue
			}
		default:
			return result, intent
		}
		result = event
		intent = intent || event.State == "dispatching"
	}
	return result, intent
}

func (s *Service) observeManualReceipts(ctx context.Context, target string, p Policy, c Connection, r *Run) {
	observation, rows, err := s.observe(ctx, target, p, c, r)
	if err != nil {
		r.InspectionCode = code(err)
		return
	}
	if _, err = s.reconcile(ctx, target, c, rows, observation, false); err != nil {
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
		if event, _ := uploadEvent(item, row.OperationID); event.State != "" {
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
	if r.Action == "delete-account" {
		if r.Pending != 0 {
			r.Code = "delete_unknown"
		} else {
			r.Code, r.Remaining = "delete_unsent", r.Planned
		}
		return r
	}
	r.Code = "interrupted_check_receipts"
	if r.Action != "manual-upload" {
		return r
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The journal can already include earlier selections. Recompute the
	// totals from all receipts, including completed rows, exactly once.
	r.Dispatched, r.Accepted, r.Pending = 0, 0, 0
	unconfirmedIntents := 0
	for n := range r.Results {
		row := &r.Results[n]
		if row.State == "checking" || row.State == "claimed" {
			row.Outcome, row.State, row.Code = "unknown", "unconfirmed", "local_commit_pending"
			if s.repo != nil {
				if item, err := s.repo.Get(ctx, row.ID); err == nil {
					*row = interruptedUpload(*row, item)
				}
			}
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
			r.Pending++
			if row.Code == "interrupted_check_receipts" || row.Code == "local_commit_pending" {
				unconfirmedIntents++
			} else {
				r.Dispatched++
			}
		}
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

func interruptedUpload(row UploadResult, item inventory.Item) UploadResult {
	row.State, row.Code, row.Outcome = "not_attempted", "not_attempted", "not_sent"
	event, sawIntent := uploadEvent(item, row.OperationID)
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
