package replenish

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func accountRequest(r *Run, p Policy, c Connection) AccountSourceRequest {
	return AccountSourceRequest{Target: r.Target, OperationID: r.OperationID, PolicyRevision: r.PolicyRevision,
		ConfigRevision: r.ConfigRevision, AutomaticTargetRevision: r.AutomaticTargetRevision, BaseURL: c.BaseURL, Limit: p.RoundLimit}
}

func (s *Service) planAccounts(ctx context.Context, r *Run, p Policy, c Connection, view *roundObservation) ([]AccountCandidate, error) {
	hooks := s.activeAccountSource()
	if hooks == nil || hooks.Candidates == nil || hooks.Prepare == nil || hooks.Acquire == nil {
		return nil, nil
	}
	owners, err := s.accountOwners(ctx, r, c, view)
	if err != nil {
		return nil, err
	}
	request := accountRequest(r, p, c)
	request.owners = owners
	request.tried = r.accountExclusions
	if request.tried == nil {
		request.tried = make(map[string]bool, len(r.AccountAttempts))
	}
	for i := range r.AccountAttempts {
		request.tried[r.AccountAttempts[i].JobID] = true
	}
	if r.accountExclusions == nil {
		// Filter before the directory applies its limit so unrelated
		// accounts keep their places in the original selection order.
		if err := s.excludeWaitingAccounts(ctx, r, request.tried); err != nil {
			return nil, err
		}
		r.accountCandidates, err = hooks.Candidates(ctx, request)
		if err != nil {
			return nil, err
		}
		r.accountExclusions = request.tried
	}
	// A login or a transfer on the other service can settle during a
	// directory lookup or a previous preparation. Recheck before spending
	// a slot. Refill a truncated directory at most once per admission.
	for pass := 0; ; pass++ {
		// Even an empty directory can leave a credential fallback.
		if len(r.accountCandidates) == 0 {
			if view.stock.Len() > 0 {
				return nil, s.visitLocalUploads(ctx, true, owners.local.Reserve)
			}
			return nil, nil
		}
		if err := s.excludeWaitingAccounts(ctx, r, request.tried); err != nil {
			return nil, err
		}
		if err := s.visitLocalUploads(ctx, true, owners.local.Reserve); err != nil {
			return nil, err
		}
		rows := r.eligibleAccounts(request)
		if pass > 0 || len(r.accountCandidates) != request.Limit || len(rows)+len(r.AccountAttempts) >= request.Limit {
			return rows, nil
		}
		r.accountCandidates, err = hooks.Candidates(ctx, request)
		if err != nil {
			return nil, err
		}
	}
}

func (r *Run) eligibleAccounts(request AccountSourceRequest) []AccountCandidate {
	rows := r.accountCandidates
	seen := make(map[string]bool, len(rows)+len(r.AccountAttempts))
	for _, attempt := range r.AccountAttempts {
		seen[attempt.Candidate.SourceID] = true
	}
	result := make([]AccountCandidate, 0, min(len(rows), request.Limit))
	for _, row := range rows {
		if row.SourceID == "" || row.JobID == "" || row.AccountID == "" || row.Email == "" ||
			len(row.SourceID) > 256 || len(row.JobID) > 256 || len(row.AccountID) > 256 || len(row.Email) > 320 || seen[row.SourceID] || request.SkipAccount(row.JobID, row.Email) {
			continue
		}
		seen[row.SourceID] = true
		result = append(result, row)
		if len(result)+len(r.AccountAttempts) >= request.Limit {
			break
		}
	}
	return result
}

// Admission belongs only to a new attempt. Continue has already verified the
// child receipt and made its transition out of waiting durable. Re-entering
// that wait would allow an interrupted delivery to look like a new login.
func (s *Service) prepareAccount(ctx context.Context, r *Run, p Policy, c Connection, hooks *AccountSourceHooks, attempt *AccountAttempt) string {
	r.checkpointRound()
	waiting := *r
	waiting.Code = "waiting_account"
	if waiting.Action == "auto-maintain" {
		s.finishReplenishStage(&waiting, waiting.Code)
	}
	if err := s.checkpointAccountWait(ctx, waiting); err != nil {
		return "local_commit_pending"
	}
	r.accountWaitIndexed = true
	if err := commit(ctx, s.runPath(r.Target, r.OperationID), waiting); err != nil {
		return "local_commit_pending"
	}
	var prepared AccountPreparation
	err := s.current(ctx, r, c)
	if err == nil {
		prepared, err = hooks.Prepare(ctx, accountRequest(r, p, c), attempt.Candidate, attempt.ChildID)
		if err == nil && prepared.sameChild(attempt.AccountPreparation) {
			attempt.AccountPreparation = prepared
			return ""
		}
		if !errors.Is(err, ErrAccountNotStarted) || prepared != (AccountPreparation{}) {
			// A failed read or another child's receipt cannot disprove
			// admission. Future checks may only inspect this child ID.
			attempt.Code, attempt.NeedsReview = "account_prepare_unconfirmed", true
			if err == nil {
				attempt.Code = "account_preparation_mismatch"
			}
			return "waiting_account"
		}
	}
	// No child intent was issued. Retire only the provisional attempt
	// in the final parent receipt. A crash before that commit still
	// requires verification of the checkpointed child ID.
	r.AccountAttempts = r.AccountAttempts[:len(r.AccountAttempts)-1]
	return code(err)
}

// tryAccountSource launches at most RoundLimit real login children per round.
// Login failures do not invent deliveries, and never permit an unbounded scan
// of every account. A pending child suspends the whole round without holding
// any process, target or account lease.
func (s *Service) tryAccountSource(ctx context.Context, r *Run, p Policy, c Connection, view *roundObservation) string {
	hooks := s.activeAccountSource()
	if hooks == nil {
		return ""
	}
	for {
		if err := ctx.Err(); err != nil {
			return code(err)
		}
		index := -1
		for n := range r.AccountAttempts {
			if r.AccountAttempts[n].Delivery.Outcome == "" {
				index = n
				break
			}
		}
		if index < 0 {
			if len(r.AccountAttempts) >= p.RoundLimit {
				return ""
			}
			candidates, err := s.planAccounts(ctx, r, p, c, view)
			if err != nil {
				return code(err)
			}
			if len(candidates) == 0 {
				return ""
			}
			if err := ctx.Err(); err != nil {
				return code(err)
			}
			candidate := candidates[0]
			var nonce [32]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				return "local_commit_pending"
			}
			childID := newID()
			r.AccountAttempts = append(r.AccountAttempts, AccountAttempt{
				AccountPreparation: AccountPreparation{Candidate: candidate, ChildID: childID, JobID: candidate.JobID, Status: "preparing"},
				Delivery: AccountDelivery{SourceID: candidate.SourceID, AccountID: candidate.AccountID, JobID: candidate.JobID,
					ParentOperationID: r.OperationID, PolicyRevision: r.PolicyRevision, ConfigRevision: r.ConfigRevision,
					OperationID: childID, Target: r.Target, Instance: c.BaseURL, Marker: "tosub2-upload-v1-" + hex.EncodeToString(nonce[:])},
			})
			index = len(r.AccountAttempts) - 1
			if reason := s.prepareAccount(ctx, r, p, c, hooks, &r.AccountAttempts[index]); reason != "" {
				return reason
			}
		} else if err := s.current(ctx, r, c); err != nil {
			return code(err)
		}
		attempt := &r.AccountAttempts[index]
		if !attempt.terminalReceipt() || attempt.NeedsReview {
			return "waiting_account"
		}
		if !attempt.AuthorizationSaved {
			attempt.Delivery.Outcome, attempt.Delivery.Code = "not_sent", "account_login_failed"
		}
		// Cancellation stops new work. A confirmed child still belongs in
		// the final receipt, which the caller publishes under its own context.
		if err := ctx.Err(); err != nil {
			return code(err)
		}
		if !attempt.AuthorizationSaved {
			// Cancellation racing this local checkpoint cannot invalidate the
			// known login failure. The next iteration checks ctx before admission.
			if err := commit(context.WithoutCancel(ctx), s.runPath(r.Target, r.OperationID), r); err != nil {
				return "local_commit_pending"
			}
			continue
		}
		r.Planned = max(r.Planned, r.Dispatched+1)
		if view.needsReview(p) {
			if reason := s.confirmBeforeDelivery(ctx, r, p, c, view); reason != "" {
				return reason
			}
		}
		before := r.Dispatched
		reason := s.dispatchAccount(ctx, r, p, c, view, index)
		if reason != "" && !candidateDispatchFailure(reason) && reason != "account_login_failed" {
			return reason
		}
		if r.Dispatched > before {
			return ""
		}
		// Unsent failures consume only this candidate. The parent budget and
		// preference stay unchanged for the next independent account.
	}
}

func (s *Service) dispatchAccount(ctx context.Context, r *Run, p Policy, c Connection, view *roundObservation, index int) string {
	attempt := &r.AccountAttempts[index]
	setUnsent := func(reason string) string {
		attempt.Delivery.Outcome, attempt.Delivery.Code = "not_sent", reason
		return reason
	}
	lease, err := s.deps.AccountSource.Acquire(ctx, accountRequest(r, p, c), attempt.AccountPreparation)
	if err != nil {
		if errors.Is(err, accountlock.ErrBusy) || errors.Is(err, ErrBusy) {
			return setUnsent("account_busy")
		}
		return setUnsent(code(err))
	}
	if lease == nil || lease.Release == nil || lease.Validate == nil || lease.Quality == nil || lease.BeforeSend == nil || lease.Complete == nil {
		if lease != nil && lease.Release != nil {
			lease.Release()
		}
		return setUnsent("account_source_unavailable")
	}
	defer lease.Release()
	validate := func() error {
		if err := s.current(ctx, r, c); err != nil {
			return err
		}
		if !lease.ExpiresAt.IsZero() && !time.Now().Before(lease.ExpiresAt) {
			return inventory.ErrConflict
		}
		return lease.Validate()
	}
	if err := validate(); err != nil {
		return setUnsent(code(err))
	}
	preparer, ok := c.Adapter.(remote.AccountPreparer)
	if !ok {
		return setUnsent("account_source_unavailable")
	}
	d, err := preparer.PrepareAccount(lease.Account, attempt.ChildID, attempt.Delivery.Marker)
	if err != nil {
		return setUnsent(code(err))
	}
	if !strings.EqualFold(d.Email, attempt.Candidate.Email) {
		return setUnsent("dispatch_identity_mismatch")
	}
	if err := s.checkAccountOwner(ctx, r, c, view, d); err != nil {
		return setUnsent(code(err))
	}
	checkCtx := r.observationContext(inspectionContext(ctx), p, attempt.Delivery.Marker)
	qualityGuard, err := lease.Quality(checkCtx, validate)
	if err != nil {
		if admission := validate(); admission != nil {
			return setUnsent(code(admission))
		}
		reason := code(err)
		if reason != "quality_settings_unavailable" && reason != "revision_changed" && reason != qualityProbePaymentRequired && !errors.Is(err, remote.ErrUnsent) {
			reason = "quality_gate_blocked"
		}
		return setUnsent(reason)
	}
	if qualityGuard == nil {
		return setUnsent("quality_settings_unavailable")
	}
	condition := s.newDeliveryCondition(ctx, r.Target, p, c, r, view.summary)
	checkCtx = remote.WithObservationCheck(checkCtx, func(live remote.Observation) error {
		if err := condition.check(live); err != nil {
			return err
		}
		// The same prepared candidate already passed the round exclusions.
		// Check the fresh listing without building another full index.
		if remote.CandidateConflict(r.Target, d.Email, d.UserID, d.AccountID, live.Records) != "" {
			return remote.ErrConflict
		}
		return s.recheckLocalUpload(ctx, d, false)
	})
	intent := false
	remoteID, uploadErr := c.Adapter.Create(remote.WithBeforeSend(checkCtx, func() error {
		if err := validate(); err != nil {
			return err
		}
		if err := qualityGuard(); err != nil {
			return err
		}
		if !condition.checked {
			return remote.ErrIncomplete
		}
		attempt.Delivery.Digest, attempt.Delivery.RemoteID = d.Digest, d.RemoteID
		attempt.Delivery.Email, attempt.Delivery.UserID, attempt.Delivery.WorkspaceID = d.Email, d.UserID, d.AccountID
		attempt.Delivery.Outcome, attempt.Delivery.Code = "not_sent", "not_attempted"
		if condition.advance != nil {
			if err := s.reserveAccountAdvance(ctx, r.Target, c, p, condition.advance, attempt.Delivery, r); err != nil {
				return err
			}
		}
		if err := lease.BeforeSend(ctx); err != nil {
			return err
		}
		// The alias transfer is now open. Include it in both the send
		// intent and the first response checkpoint. An exit at Complete
		// must not leave a settled-looking response on disk.
		attempt.TransferPending = true
		// A transfer to the other service can settle between the final
		// listing and acquisition of the alias lease on either target.
		if err := s.recheckLocalUpload(ctx, d, true); err != nil {
			return err
		}
		attempt.Delivery.Outcome, attempt.Delivery.Code = "dispatching", "upload_intent"
		if err := s.saveAccountDelivery(ctx, attempt.Delivery); err != nil {
			return err
		}
		r.checkpointRound()
		if err := commit(ctx, s.runPath(r.Target, r.OperationID), r); err != nil {
			return err
		}
		if err := validate(); err != nil {
			return err
		}
		// Writing the transfer, delivery and parent intents can outlive the
		// original probe policy. Its guard is read-only and never probes again.
		if err := qualityGuard(); err != nil {
			return err
		}
		if err := condition.beforeSend(p, r, lease.ExpiresAt); err != nil {
			return err
		}
		intent = true
		return nil
	}), d)
	uploadErr = preflightError(checkCtx, uploadErr)
	delivery := &attempt.Delivery
	delivery.HTTPStatus = httpStatus(uploadErr)
	r.HTTPStatus = delivery.HTTPStatus
	switch {
	case errors.Is(uploadErr, remote.ErrUnsent), errors.Is(uploadErr, remote.ErrConflict):
		delivery.Outcome, delivery.Code = "not_sent", code(uploadErr)
		if errors.Is(uploadErr, ErrGapClosed) {
			delivery.Code = "gap_rechecked"
		}
	case !intent:
		delivery.Outcome, delivery.Code = "unknown", "account_upload_unknown"
	case uploadErr == nil:
		delivery.Outcome, delivery.Code, delivery.RemoteID, delivery.UploadedAt = "saved", "remote_accepted", remoteID, time.Now().UTC()
	case managementRefused(code(uploadErr)) || errors.Is(uploadErr, remote.ErrRejected):
		delivery.Outcome, delivery.Code = "rejected", code(uploadErr)
	default:
		delivery.Outcome, delivery.Code = "unknown", "account_upload_unknown"
	}
	if delivery.Outcome != "not_sent" {
		r.Dispatched++
	}
	if delivery.Outcome == "saved" {
		r.Accepted++
		r.RoundSaves = append(r.RoundSaves, delivery.roundSave())
		r.recordQuotaBaseline(condition.quota)
	} else if delivery.Outcome == "unknown" {
		r.Pending++
	}
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	r.checkpointRound()
	advanceErr := r.syncAccountAdvance(*delivery)
	// Preserve the actual response in the parent before updating the second
	// local receipt. A later local failure cannot turn it into another send.
	parentErr := commit(finish, s.runPath(r.Target, r.OperationID), r)
	var receiptErr error
	if delivery.Digest != "" {
		receiptErr = s.saveAccountDelivery(finish, *delivery)
	}
	var transferErr error
	if attempt.TransferPending {
		transferErr = lease.Complete(finish, *delivery)
		// Normal progress publishes the cleared flag at the next existing
		// checkpoint. No additional write is needed on the success path.
		attempt.TransferPending = transferErr != nil
	}
	if parentErr != nil || receiptErr != nil || transferErr != nil || advanceErr != nil {
		if parentErr != nil || transferErr == nil {
			// A partial local write must not erase the actual response.
			// On failure the original intent still prohibits another send.
			_ = commit(finish, s.runPath(r.Target, r.OperationID), r)
		}
		return "local_commit_pending"
	}
	if delivery.Outcome == "saved" {
		if err := s.ensureDispatchTime(finish, r.Target, delivery.UploadedAt, nil); err != nil {
			_ = commit(finish, s.runPath(r.Target, r.OperationID), r)
			return "local_commit_pending"
		}
		return ""
	}
	if delivery.Outcome == "unknown" {
		return s.verifyAccountUpload(ctx, c, r, index)
	}
	return delivery.Code
}

func (s *Service) verifyAccountUpload(ctx context.Context, c Connection, r *Run, index int) string {
	attempt := &r.AccountAttempts[index]
	if !attempt.ReadbackAt.IsZero() {
		return "account_upload_unknown"
	}
	delivery := &attempt.Delivery
	readCtx, cancel := context.WithTimeout(remote.WithProjectSources(inspectionContext(ctx)), 5*time.Second)
	defer cancel()
	var remoteID string
	var err error
	if c.BaseURL != delivery.Instance {
		err = ErrRevision
	} else {
		remoteID, err = s.readDeliveryConfirmation(readCtx, c, r, remote.Dispatch{
			Source: remote.DispatchSourceAccount, RemoteID: delivery.RemoteID, Binding: delivery.Marker, Digest: delivery.Digest,
		})
	}
	attempt.ReadbackAt, attempt.ReadbackCode = time.Now().UTC(), "account_upload_unknown"
	if err != nil {
		attempt.ReadbackCode = code(err)
	}
	if err == nil && remoteID != "" {
		attempt.ReadbackCode, attempt.ReadbackRemoteID = "remote_binding_confirmed", remoteID
		delivery.ConfirmedAt, delivery.ConfirmedRemoteID = attempt.ReadbackAt, remoteID
		r.Accepted++
		r.Pending = max(0, r.Pending-1)
	}
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	if r.syncAccountAdvance(*delivery) != nil || commit(finish, s.runPath(r.Target, r.OperationID), r) != nil || s.saveAccountDelivery(finish, *delivery) != nil {
		return "local_commit_pending"
	}
	if !delivery.ConfirmedAt.IsZero() {
		if s.ensureDispatchTime(finish, r.Target, delivery.ConfirmedAt, nil) != nil {
			return "local_commit_pending"
		}
		return "remote_binding_confirmed"
	}
	return "account_upload_unknown"
}
