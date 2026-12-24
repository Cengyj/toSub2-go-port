package replenish

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/privatefile"
)

// A crash can occur between the per-item confirmation, the parent checkpoint
// and the target clock. Keep a later clock and confirm an existing replacement
// instead of moving the cooldown to the time of each restart.
func (s *Service) ensureDispatchTime(ctx context.Context, target string, at time.Time, receipt *inventory.Event) error {
	path := s.path(target, "dispatch-time")
	var last time.Time
	err := read(path, &last)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return ErrStorage
	}
	if receipt != nil && receipt.UploadedAt.IsZero() && deliveryOutcome(receipt.State, receipt.Code) == "saved" {
		// A legacy acceptance has no response time. An existing clock
		// covering its intent survives even a later local verification.
		if receipt.At.IsZero() {
			return ErrStorage
		}
		switch {
		case !last.Before(receipt.At):
			at = last
		case at.IsZero():
			at = time.Now().UTC()
		}
		if at.Before(receipt.At) {
			return ErrStorage
		}
	}
	if at.IsZero() {
		return ErrStorage
	}
	switch {
	case last.Before(at):
		if err := commit(ctx, path, at); err != nil {
			return journalFailure(ErrStorage, err)
		}
	case privatefile.SyncDirectory(filepath.Dir(path)) != nil:
		return ErrStorage
	}
	return nil
}

// Rebuild in claim order. An advance reservation can supply a result
// only once. Ambiguous projections use the original per-item journal.
func (r *Run) interruptedClaimRows() []UploadResult {
	if len(r.Claims) == 0 {
		return nil
	}
	advances := make(map[string]*AdvanceUpload, len(r.AdvanceUploads))
	for n := range r.AdvanceUploads {
		if r.AdvanceUploads[n].Source == "account" {
			continue
		}
		a := &r.AdvanceUploads[n]
		if _, exists := advances[a.OperationID]; exists {
			advances[a.OperationID] = nil
		} else {
			advances[a.OperationID] = a
		}
	}
	rows := make([]UploadResult, len(r.Claims))
	for n, claim := range r.Claims {
		row := UploadResult{ID: claim.ID, OperationID: claim.OperationID, State: "checking"}
		if r.UploadReadback != nil && claim == r.UploadReadback.ClaimRef {
			for _, original := range r.Results {
				if original.ID == row.ID && original.OperationID == row.OperationID && original.Code == "upload_result_unknown" && original.Outcome == "unknown" {
					row = original
					break
				}
			}
		} else if a := advances[claim.OperationID]; a != nil && a.ID == row.ID && (a.Outcome == "saved" || a.Outcome == "rejected") {
			if r.UploadReadback == nil || n >= len(r.Results) || r.Results[n] == a.UploadResult {
				row = a.UploadResult
			} else if a.Code == "local_commit_pending" && a.confirmsEarlierResult(r.Target, r.Results[n]) {
				// Still check the independent item. It can prove the
				// response but cannot reconstruct the transport status.
				row.HTTPStatus = a.HTTPStatus
			}
		}
		rows[n] = row
	}
	return rows
}

// Only this operation's claim rows are needed for a final or partial
// receipt. Do not run full interruption recovery here: it can refresh
// health, update advance rows and recalculate unrelated counters.
func (s *Service) claimResults(ctx context.Context, r *Run, count int) []UploadResult {
	if count == 0 {
		return nil
	}
	snapshot := Run{Target: r.Target, ConfigRevision: r.ConfigRevision, PolicyRevision: r.PolicyRevision,
		Claims: r.Claims[:count], AdvanceUploads: r.AdvanceUploads}
	snapshot.Results = snapshot.interruptedClaimRows()
	for n, row := range snapshot.Results {
		snapshot.Results[n] = s.readUploadResult(ctx, &snapshot, n, row, row.Outcome == "saved")
	}
	return snapshot.Results
}

func (s *Service) readUploadResult(ctx context.Context, r *Run, n int, row UploadResult, keepHealth bool) UploadResult {
	var attempt inventory.UploadAttempt
	err := ErrStorage
	if s.repo != nil {
		if keepHealth {
			attempt, err = s.readPriorAttempt(ctx, r, r.Claims[n], &r.Results[n])
		} else {
			attempt, err = s.repo.ReadUploadAttempt(ctx, row.ID, row.OperationID)
		}
	}
	if err == nil {
		return interruptedUpload(row, attempt)
	}
	row.Outcome, row.State, row.Code = "unknown", "unconfirmed", "local_commit_pending"
	if errors.Is(err, inventory.ErrNotFound) {
		// A removed historical record leaves the original delivery unknown.
		// Retrying a local storage read cannot restore it.
		row.Code = "interrupted_check_receipts"
	}
	return row
}

// An earlier CPA save can acquire new health evidence before the owner
// restarts. Keep the checkpoint's health only for an ordered, consistent
// history. The per-item journal still has to prove the delivery itself.
func (r *Run) hasReadbackPrefix() bool {
	last := len(r.Claims) - 1
	check := r.UploadReadback
	if r.Target != "cpa" || check == nil || last < 1 || r.Claims[last] != check.ClaimRef || !r.validClaimReplies() {
		return false
	}
	tail := r.Results[last]
	if tail.Outcome != "unknown" || tail.Code != "upload_result_unknown" || tail.State != "upload_unknown" || tail.RemoteID != "" {
		return false
	}
	accounts := r.accountDeliveryTotals()
	if accounts.pending != 0 {
		return false // An unresolved account cannot precede another send.
	}
	sent, saved, unresolved := accounts.dispatched+1, accounts.accepted, 0
	if check.Code == "remote_binding_confirmed" {
		saved++
	}
	for n := range last {
		row := &r.Results[n]
		switch row.Outcome {
		case "saved":
			sent++
			saved++
		case "rejected":
			sent++
		case "not_sent":
			if row.RemoteID != "" || deliveryOutcome(row.State, row.Code) != "not_sent" {
				return false
			}
		case "unknown":
			if row.State != "unconfirmed" || row.Code != "local_commit_pending" || row.RemoteID != "" || row.HTTPStatus != 0 {
				return false
			}
			unresolved++
		default:
			return false
		}
	}
	// A temporary local read failure can hide one dispatch and at most
	// one save per placeholder. A resolved prefix must balance exactly.
	if r.Dispatched < sent || r.Dispatched > sent+unresolved || r.Accepted < saved || r.Accepted > saved+(r.Dispatched-sent) {
		return false
	}
	return true
}

// A parent snapshot can select an earlier health label. The original
// item's journal remains authoritative for delivery and destination.
func (s *Service) readPriorAttempt(ctx context.Context, r *Run, claim ClaimRef, row *UploadResult) (inventory.UploadAttempt, error) {
	var prior inventory.Update
	switch row.State {
	case "accepted", "verified", "quota_pending":
		earlier := Run{Target: r.Target}
		if row.Outcome == "saved" {
			if _, err := earlier.responseUpdate(claim, row); err == nil {
				prior = inventory.Update{State: row.State, Code: row.Code, RemoteID: row.RemoteID}
			}
		}
	}
	// A temporary read error can leave either an unconfirmed placeholder
	// or a reservation retaining the response but not the old health label.
	if prior == (inventory.Update{}) && row.Code != "local_commit_pending" {
		return s.repo.ReadUploadAttempt(ctx, claim.ID, claim.OperationID)
	}
	attempt, err := s.repo.ReadUploadCheckpoint(ctx, claim.ID, claim.OperationID, prior)
	if err == nil && !r.matchesAttempt(claim, attempt.Result) {
		return inventory.UploadAttempt{}, ErrStorage
	}
	return attempt, err
}

// When a create response must be checkpointed immediately, an earlier
// *local* receipt may be temporarily unreadable. Refresh that placeholder
// only. Never replace the last response, counters, or historical health.
func (s *Service) repairEarlierResults(ctx context.Context, r *Run) error {
	for n := 0; n+1 < len(r.Results); n++ {
		row := &r.Results[n]
		if row.State != "unconfirmed" || row.Code != "local_commit_pending" {
			continue
		}
		if s.repo == nil || len(r.Claims) != len(r.Results) || row.Outcome != "unknown" {
			return ErrStorage
		}
		claim := r.Claims[n]
		match, advance, err := r.claimEvidence(claim)
		if err != nil || match != row {
			return ErrStorage
		}
		// claimResults starts from a known advance reply, then replaces
		// only the state, code and outcome if its local journal is busy.
		// The remaining destination and status must still match that copy.
		prior := row
		if advance != nil && (advance.Outcome == "saved" || advance.Outcome == "rejected") {
			if row.RemoteID != advance.RemoteID || row.HTTPStatus != advance.HTTPStatus {
				return ErrStorage
			}
			prior = &advance.UploadResult
		} else if row.RemoteID != "" || row.HTTPStatus != 0 {
			return ErrStorage
		}
		attempt, err := s.readPriorAttempt(ctx, r, claim, prior)
		if err != nil || !r.matchesAttempt(claim, attempt.Result) {
			return ErrStorage
		}
		resolved := interruptedUpload(*prior, attempt)
		if resolved.Outcome == "unknown" || advance != nil && !advance.confirmsEarlierResult(r.Target, resolved) {
			return ErrStorage
		}
		*row = resolved
	}
	return nil
}

// A reservation alone cannot resolve a placeholder. The independent item
// must prove the same outcome, destination and original response.
func (a *AdvanceUpload) confirmsEarlierResult(target string, resolved UploadResult) bool {
	if a.ID != resolved.ID || a.OperationID != resolved.OperationID || a.HTTPStatus != resolved.HTTPStatus ||
		a.Outcome != resolved.Outcome || a.RemoteID != resolved.RemoteID ||
		a.Code != resolved.Code && a.Code != "local_commit_pending" {
		return false
	}
	recorded := a.UploadResult
	recorded.Code = resolved.Code // a local warning alone may replace the reason
	switch resolved.Outcome {
	case "saved":
		_, original := recorded.acceptanceCode(target)
		_, valid := resolved.acceptanceCode(target)
		return original && valid
	case "rejected":
		return recorded.validRefusal(target) && resolved.validRefusal(target)
	case "not_sent":
		return resolved.RemoteID == ""
	}
	return false
}

// The parent can predate a refresh. The original upload operation and its
// immutable target and policy identify the event, even after a later claim.
func (r *Run) matchesAttempt(claim ClaimRef, e inventory.Event) bool {
	return e.OperationID == claim.OperationID && e.Target == r.Target &&
		e.PolicyVersion == r.PolicyRevision && e.ConfigVersion == Version(r.ConfigRevision) &&
		e.Generation >= claim.Generation && claim.Generation > 0
}

// An explicit observation can confirm a previously unanswered request before
// its owner restarts. Preserve the original transport outcome, including any
// advance reservation, and checkpoint the confirmation independently.
func (s *Service) recoveredDelivery(ctx context.Context, r *Run) (bool, error) {
	if len(r.Claims) == 0 || len(r.Results) == 0 {
		return false, nil
	}
	claim := r.Claims[len(r.Claims)-1]
	row := &r.Results[len(r.Results)-1]
	check := r.UploadReadback
	if check != nil {
		if !check.CheckedAt.IsZero() || row.Outcome != "unknown" {
			return false, nil
		}
	} else if row.Outcome != "saved" || r.Code != "interrupted_check_receipts" {
		return false, nil
	}
	if s.repo == nil || row.ID != claim.ID || row.OperationID != claim.OperationID {
		return false, ErrStorage
	}
	attempt, err := s.repo.ReadUploadAttempt(ctx, claim.ID, claim.OperationID)
	if err != nil {
		return false, ErrStorage
	}
	e := attempt.Result
	if !attempt.Intent || deliveryOutcome(e.State, e.Code) != "saved" {
		return false, nil
	}
	if !r.matchesAttempt(claim, e) || e.RemoteID == "" || e.Binding == "" || e.Digest == "" ||
		r.Target == "sub2api" && !remote.ValidSub2AccountID(e.RemoteID) {
		return false, ErrStorage
	}
	if check == nil {
		if row.RemoteID != e.RemoteID {
			return false, ErrStorage
		}
		owner, err := s.uploadResponseOwner(ctx, r.Target, claim.OperationID)
		if err != nil || owner.OperationID != r.OperationID {
			return false, ErrStorage
		}
		if reply, err := owner.claimResponse(claim); err != nil || reply != nil && (reply.Outcome != "saved" || reply.RemoteID != e.RemoteID) {
			return false, ErrStorage
		}
		return false, s.ensureDispatchTime(ctx, r.Target, e.UploadedAt, &e)
	}
	if check.ClaimRef != claim || check.Generation != e.Generation || r.Pending < 1 || row.RemoteID != "" {
		return false, ErrStorage
	}
	if err := s.checkReadbackOwner(ctx, r, claim, e); err != nil {
		return false, err
	}
	check.CheckedAt = e.UploadedAt
	if check.CheckedAt.IsZero() {
		// Persist the time of this local verification once, alongside the
		// original unknown transport outcome, before publishing its cooldown.
		check.CheckedAt = time.Now().UTC()
	}
	if code := s.checkpointConfirmation(ctx, r, e.RemoteID, &e); code == "local_commit_pending" {
		return false, ErrStorage
	}
	r.recordRecoveryResult(check.Code)
	return true, nil
}
