package replenish

import (
	"context"
	"time"

	"tosub2-go-port/internal/privatefile"
)

// HasPendingTransfer describes an unresolved local transfer, even after
// explicit release of the parent's wait. It never grants permission to send.
func (r *Run) HasPendingTransfer() bool {
	for i := range r.AccountAttempts {
		if r.AccountAttempts[i].TransferPending {
			return true
		}
	}
	return false
}

// Only an interrupted send intent still has a delivery to check. A saved
// or rejected reply with an open local transfer must not issue another read.
func (r *Run) NeedsTransferRecovery() bool {
	if len(r.AccountAttempts) == 0 || !r.FinishedAt.IsZero() {
		return false
	}
	last := &r.AccountAttempts[len(r.AccountAttempts)-1]
	return last.TransferPending && last.Delivery.Outcome == "dispatching"
}

func (r *Run) CanEndTransferWait() bool {
	return !r.NeedsTransferRecovery() && r.validTransferWait()
}

// An unfinished local transfer stops the round at its last account. Earlier
// preparations must have their own final outcomes before local resolution.
func (r *Run) validTransferWait() bool {
	if (r.Code != "started" && r.Code != "interrupted_check_receipts") || !r.FinishedAt.IsZero() {
		return false
	}
	last, err := r.lastAccountCheckpoint()
	return err == nil && last.TransferPending && last.terminalReceipt() && !last.NeedsReview &&
		last.AuthorizationSaved && last.Delivery.Digest != "" && !last.Delivery.beforeDispatch()
}

// Recovery owns the target and operation leases. Consume a newer reply
// from this exact independent journal, or use the existing bounded readback
// once. Neither is evidence that the local alias transfer was completed.
func (s *Service) recoverTransferIntent(ctx context.Context, r Run) (Run, error) {
	if r.Code != "started" || !r.NeedsTransferRecovery() || !r.validTransferWait() {
		return r, ErrStorage
	}
	if indexed, err := s.HasAccountWait(r.Target, r.OperationID); err != nil || !indexed {
		return r, ErrStorage
	}
	last := len(r.AccountAttempts) - 1
	a := &r.AccountAttempts[last]
	d, err := s.readAccountDelivery(ctx, r.Target, a.ChildID)
	if err != nil || !sameAccountDeliveryIdentity(a.Delivery, d) || d.beforeDispatch() ||
		privatefile.SyncDirectory(s.accountDeliveryDir(r.Target)) != nil {
		return r, ErrStorage
	}
	if d.Outcome == "dispatching" {
		if d != normalizedAccountDelivery(a.Delivery) {
			return r, ErrStorage
		}
		d.Outcome, d.Code = "unknown", "account_upload_unknown"
	}
	a.Delivery = d
	if !d.ConfirmedAt.IsZero() {
		a.ReadbackAt, a.ReadbackCode, a.ReadbackRemoteID = d.ConfirmedAt, "remote_binding_confirmed", d.ConfirmedRemoteID
	}
	if err := r.syncAccountAdvance(d); err != nil {
		return r, err
	}
	if d.Outcome != "not_sent" {
		r.Dispatched++
		r.Planned = max(r.Planned, r.Dispatched)
	}
	switch accountDeliveryOutcome(d) {
	case "unknown":
		r.Pending++
		if s.verifyAccountUpload(ctx, s.deps.Connection(r.Target), &r, last) == "local_commit_pending" {
			return r, ErrStorage
		}
		return r, nil
	case "saved":
		r.Accepted++
		_, at := accountDeliveryClock(d)
		if err := s.ensureDispatchTime(ctx, r.Target, at, nil); err != nil {
			return r, err
		}
	}
	return r, commit(ctx, s.runPath(r.Target, r.OperationID), r)
}

// The caller owns both operation and target leases. Keep the delivery and
// TransferPending unchanged. Explicit release ends only the parent wait,
// with the original account still fenced by AccountSourceBlocklist.
func (s *Service) finishTransferWait(ctx context.Context, r Run, interval int) (Run, error) {
	if !r.CanEndTransferWait() || r.Code != "started" || s.restoreClaimResults(ctx, &r) != nil || localReceiptPending(r) {
		return r, ErrStorage
	}
	a := &r.AccountAttempts[len(r.AccountAttempts)-1]
	d := normalizedAccountDelivery(a.Delivery)
	stored, err := s.readAccountDelivery(ctx, r.Target, a.ChildID)
	if err != nil || stored != d && (stored.Outcome != "dispatching" || !stored.ConfirmedAt.IsZero() || !sameAccountDeliveryIdentity(stored, d)) {
		return r, ErrStorage
	}
	p, err := s.policy(r.Target)
	if err != nil {
		return r, err
	}
	request := accountRequest(&r, p, s.deps.Connection(r.Target))
	if _, err := s.waitExitEvidence(ctx, &r, request); err != nil {
		return r, err
	}
	// The parent may have recorded the reply immediately before the
	// independent intent. Repair only that matching intent, never an
	// absent or conflicting receipt, and keep the transfer unresolved.
	if stored != d {
		if err := s.saveAccountDelivery(ctx, d); err != nil {
			return r, err
		}
	} else if privatefile.SyncDirectory(s.accountDeliveryDir(r.Target)) != nil {
		return r, ErrStorage
	}
	if _, at := accountDeliveryClock(d); !at.IsZero() {
		if err := s.ensureDispatchTime(ctx, r.Target, at, nil); err != nil {
			return r, err
		}
	}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	r.recordRecoveryResult("account_wait_ended_review")
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.publishFinishedRun(finish, r, interval)
}
