package replenish

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"tosub2-go-port/internal/inventory"
)

// AccountSourceBlocked checks unresolved receipts for this real account across
// destinations. It blocks preparing another grant, not independent accounts.
// Unknown delivery retains its original fence even after a positive readback:
// the separate legacy transfer journal must also have a confirmed settlement.
func (s *Service) AccountSourceBlocked(ctx context.Context, sourceID, jobID string) (bool, error) {
	if sourceID == "" || jobID == "" {
		return false, ErrPolicy
	}
	blocked, err := s.AccountSourceBlocklist(ctx)
	return blocked[sourceID] || blocked[jobID], err
}

// AccountSourceBlocklist scans receipts once for a complete candidate snapshot.
// Its keys are stable SourceIDs and JobIDs, never display emails.
func (s *Service) AccountSourceBlocklist(ctx context.Context) (map[string]bool, error) {
	blocked := make(map[string]bool)
	for _, target := range []string{"sub2api", "cpa"} {
		err := s.visitAccountDeliveries(ctx, target, func(delivery AccountDelivery) error {
			unresolved := accountDeliveryOutcome(delivery) == "unknown"
			if !unresolved {
				parent, err := s.loadRun(target, delivery.ParentOperationID)
				if err != nil {
					return err
				}
				for _, attempt := range parent.AccountAttempts {
					if attempt.ChildID == delivery.OperationID && attempt.TransferPending {
						unresolved = true
						break
					}
				}
			}
			if unresolved {
				blocked[delivery.SourceID], blocked[delivery.JobID] = true, true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return blocked, nil
}

type accountDeliveryCounts struct {
	dispatched, accepted, pending int
	intents                       int // in-flight sends not yet included in the parent's Pending
}

func (r *Run) accountDeliveryTotals() (counts accountDeliveryCounts) {
	for _, attempt := range r.AccountAttempts {
		d := attempt.Delivery
		switch accountDeliveryOutcome(d) {
		case "saved":
			counts.dispatched++
			counts.accepted++
		case "rejected":
			counts.dispatched++
		case "unknown":
			counts.dispatched++
			counts.pending++
			if d.Outcome == "dispatching" {
				counts.intents++
			}
		}
	}
	return
}

// A credential save enters RoundSaves only at a subsequent account checkpoint.
// The runner has already reconciled the pool before admitting that account.
// Keep the holds from that observation, even if the saved credential's current
// health has changed since the checkpoint.
func (r *Run) lastCredentialReconciled() bool {
	if len(r.Claims) == 0 || len(r.AccountAttempts) == 0 {
		return false
	}
	last := r.Claims[len(r.Claims)-1]
	for _, save := range r.RoundSaves {
		if save.Source == "credentials" && save.OperationID == last.OperationID {
			return true
		}
	}
	return false
}

// Validate the original parent before rebuilding counters or reading a
// remote result. A preparation ID cannot name a different candidate, a
// credential claim, or another account's advance reservation.
func (r *Run) validateAccountReceipts() error {
	if len(r.AccountAttempts) == 0 && len(r.AdvanceUploads) == 0 {
		return nil
	}
	owners := make(map[string]*AccountDelivery, len(r.AccountAttempts))
	for n := range r.AccountAttempts {
		a := &r.AccountAttempts[n]
		d := &a.Delivery
		if !ValidID(a.ChildID) || owners[a.ChildID] != nil || d.OperationID != a.ChildID || d.ParentOperationID != r.OperationID ||
			d.Target != r.Target || d.Instance == "" || d.PolicyRevision != r.PolicyRevision || d.ConfigRevision != r.ConfigRevision ||
			d.SourceID == "" || d.SourceID != a.Candidate.SourceID || d.AccountID == "" || d.AccountID != a.Candidate.AccountID ||
			d.JobID == "" || d.JobID != a.JobID || d.JobID != a.Candidate.JobID || !inventory.ValidProjectMarker(d.Marker) {
			return ErrStorage
		}
		if d.Digest == "" {
			if d.Outcome != "" && d.Outcome != "not_sent" || d.RemoteID != "" || !d.UploadedAt.IsZero() ||
				!d.ConfirmedAt.IsZero() || d.ConfirmedRemoteID != "" || a.TransferPending || !a.ReadbackAt.IsZero() {
				return ErrStorage
			}
		} else if !validAccountDelivery(*d) || !strings.EqualFold(d.Email, a.Candidate.Email) {
			return ErrStorage
		}
		if a.ReadbackCode == "remote_binding_confirmed" && (d.ConfirmedAt.IsZero() ||
			!a.ReadbackAt.Equal(d.ConfirmedAt) || a.ReadbackRemoteID != d.ConfirmedRemoteID) {
			return ErrStorage
		}
		owners[a.ChildID] = d
	}
	for _, claim := range r.Claims {
		if owners[claim.OperationID] != nil {
			return ErrStorage
		}
	}
	for n := range r.AdvanceUploads {
		row := &r.AdvanceUploads[n]
		if row.Source == "account" {
			d := owners[row.OperationID]
			if d == nil || !row.matchesAccountDelivery(r, *d) {
				return ErrStorage
			}
			delete(owners, row.OperationID)
		}
	}
	return nil
}

func (d AccountDelivery) beforeDispatch() bool {
	return d.Outcome == "" || d.Outcome == "not_sent" && d.Code == "not_attempted"
}

// A waiting or started parent can predate the independent send intent.
// The same window exists after an advance reservation, where the parent
// already pins the exact payload. Neither checkpoint may replace a newer
// delivery with a synthetic not_sent outcome or authorize another send.
func (s *Service) projectPreparationDelivery(ctx context.Context, r *Run, a *AccountAttempt, confirm bool) error {
	d, err := s.readAccountDelivery(ctx, r.Target, a.ChildID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !sameAccountDeliveryOwner(a.Delivery, d) || !strings.EqualFold(a.Candidate.Email, d.Email) ||
		a.Delivery.Digest != "" && !sameAccountDeliveryIdentity(a.Delivery, d) {
		return ErrStorage
	}
	if d.beforeDispatch() {
		return nil // No send was admitted by this reservation.
	}
	// A sibling directory flush for the parent cannot establish that this
	// delivery survived. Confirm it before publishing any derived evidence.
	if confirm {
		if err := confirmReceiptDirectory(s.accountDeliveryDir(r.Target)); err != nil {
			return err
		}
	}
	if err := r.syncAccountAdvance(d); err != nil {
		return err
	}
	a.Delivery = d
	if !d.ConfirmedAt.IsZero() {
		a.ReadbackAt, a.ReadbackCode, a.ReadbackRemoteID = d.ConfirmedAt, "remote_binding_confirmed", d.ConfirmedRemoteID
	}
	return nil
}

// Only an abandoned started journal, re-read under its shared operation
// lease, needs this projection. No cooldown or other local state is changed.
func (s *Service) projectInterruptedPreparations(ctx context.Context, r *Run) error {
	validated := false
	for n := range r.AccountAttempts {
		a := &r.AccountAttempts[n]
		if !a.Delivery.beforeDispatch() {
			continue
		}
		if !validated {
			if err := r.validateAccountReceipts(); err != nil {
				return err
			}
			validated = true
		}
		if err := s.projectPreparationDelivery(ctx, r, a, false); err != nil {
			return err
		}
		d := a.Delivery
		if d.Outcome != "" && d.Outcome != "not_sent" {
			r.Planned = max(r.Planned, r.Dispatched+1)
		}
		// interruptedContext counts dispatching intents itself. It assumes
		// an unknown reply was already included in the checkpoint's holds.
		if d.Outcome == "unknown" && d.ConfirmedAt.IsZero() {
			r.Pending++
		}
	}
	return nil
}

func (s *Service) restorePreparationDelivery(ctx context.Context, r *Run, a *AccountAttempt) error {
	if err := s.projectPreparationDelivery(ctx, r, a, true); err != nil {
		return err
	}
	if _, at := accountDeliveryClock(a.Delivery); !at.IsZero() {
		return s.ensureDispatchTime(ctx, r.Target, at, nil)
	}
	return nil
}

// Repair only local records and perform at most the original bounded readback.
// This path never opens account material, prepares a login or calls Create.
func (s *Service) recoverAccountDeliveries(ctx context.Context, r *Run) error {
	old := r.accountDeliveryTotals()
	baseSent, baseSaved, basePending := max(0, r.Dispatched-old.dispatched), max(0, r.Accepted-old.accepted), max(0, r.Pending-old.pending)
	var result string
	for n := range r.AccountAttempts {
		attempt := &r.AccountAttempts[n]
		d := &attempt.Delivery
		if d.beforeDispatch() {
			if err := s.restorePreparationDelivery(ctx, r, attempt); err != nil {
				return err
			}
			switch {
			case d.Outcome == "":
				d.Outcome, d.Code = "not_sent", "interrupted_before_upload"
			case !d.ConfirmedAt.IsZero():
				result = "remote_binding_confirmed"
			case accountDeliveryOutcome(*d) == "unknown":
				result = "account_upload_unknown"
			}
			continue
		}
		if d.Digest == "" {
			continue
		}
		stored, err := s.readAccountDelivery(ctx, r.Target, d.OperationID)
		if err == nil {
			if !sameAccountDeliveryIdentity(stored, *d) && !(d.Outcome == "dispatching" && sameAccountDeliveryIdentity(*d, stored)) {
				return ErrStorage
			}
			if d.Outcome == "dispatching" && stored.Outcome != "dispatching" {
				*d = stored
			} else if d.Outcome == "unknown" && d.ConfirmedAt.IsZero() && !stored.ConfirmedAt.IsZero() {
				withoutProof := stored
				withoutProof.ConfirmedAt, withoutProof.ConfirmedRemoteID = time.Time{}, ""
				if withoutProof != normalizedAccountDelivery(*d) {
					return ErrStorage
				}
				*d = stored
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if d.Outcome == "dispatching" && d.ConfirmedAt.IsZero() {
			d.Outcome, d.Code = "unknown", "account_upload_unknown"
		}
		if !d.ConfirmedAt.IsZero() {
			// The independent journal may already contain the proof even if
			// the parent still holds just the intent. Preserve both facts.
			if !attempt.ReadbackAt.IsZero() && (!attempt.ReadbackAt.Equal(d.ConfirmedAt) ||
				attempt.ReadbackRemoteID != d.ConfirmedRemoteID || attempt.ReadbackCode != "remote_binding_confirmed") {
				return ErrStorage
			}
			attempt.ReadbackAt, attempt.ReadbackCode, attempt.ReadbackRemoteID = d.ConfirmedAt, "remote_binding_confirmed", d.ConfirmedRemoteID
			result = attempt.ReadbackCode
		}
		if err := r.syncAccountAdvance(*d); err != nil {
			return err
		}
		if err := s.saveAccountDelivery(ctx, *d); err != nil {
			return err
		}
		if attempt.TransferPending {
			return ErrStorage
		}
		if d.Outcome == "saved" {
			if err := s.ensureDispatchTime(ctx, r.Target, d.UploadedAt, nil); err != nil {
				return err
			}
		} else if !d.ConfirmedAt.IsZero() {
			if err := s.ensureDispatchTime(ctx, r.Target, d.ConfirmedAt, nil); err != nil {
				return err
			}
		} else if d.Outcome == "unknown" && attempt.ReadbackAt.IsZero() {
			result = s.verifyAccountUpload(ctx, s.deps.Connection(r.Target), r, n)
			if result == "local_commit_pending" {
				return ErrStorage
			}
		}
	}
	current := r.accountDeliveryTotals()
	r.Dispatched, r.Accepted, r.Pending = baseSent+current.dispatched, baseSaved+current.accepted, basePending+current.pending
	if added := current.dispatched - old.dispatched; added > 0 {
		r.Planned = max(r.Planned, r.Dispatched)
		r.Remaining = max(0, r.Remaining-added)
	}
	if result == "" && (r.Code == "local_commit_pending" || r.Code == "interrupted_check_receipts") {
		if current.pending > 0 {
			result = "account_upload_unknown"
		} else if len(r.Claims) == 0 || r.Code == "interrupted_check_receipts" && r.lastCredentialReconciled() {
			result = "account_recovery_complete"
		}
	}
	// A preceding account must not replace a credential's stage result with
	// the aggregate maintenance code or close an unsettled credential reply.
	if result != "" {
		r.recordRecoveryResult(result)
	}
	return nil
}
