package replenish

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/privatefile"
)

// A primary operation ID supplied by a caller can equal a child operation ID.
// Recovery needs the unique raw owner of that child, independent of the public
// history lookup's primary-ID preference, page limit and live projections.
// The caller holds the target lease throughout the read and settlement.
func (s *Service) uploadResponseOwner(ctx context.Context, target, operation string) (Run, error) {
	group := slices.Index(historyTargets[:], target)
	if group < 0 || !ValidID(operation) {
		return Run{}, ErrPolicy
	}
	var owner Run
	var err error
	if historyVersions {
		err = s.withRunViews(ctx, target, runIndexed, func(*[len(historyTargets)]runTargetView) error {
			owner = Run{}
			// Reuse verified ownership hints. No rank sort or index publication
			// is needed for a single local recovery.
			view, err := s.observeRunTarget(ctx, group, &runWalk{query: operation, completionsOnly: true})
			if err != nil {
				return err
			}
			matches := view.walk.matches
			if len(matches) == 0 {
				return nil
			}
			if len(matches) > 1 {
				return ErrStorage
			}
			key := matches[0]
			owner, err = s.loadRun(target, key.name.id())
			if errors.Is(err, os.ErrNotExist) || err == nil && (!owner.At.Equal(key.at) || !owner.ownsUploadOperation(operation)) {
				return errRunRetry
			}
			return err
		})
	}
	if !historyVersions || errors.Is(err, errRunRetry) || errors.Is(err, errRunWalkUnsupported) {
		err = s.withRunScan(ctx, target, func() error {
			owner = Run{}
			return walkRunFilesPortable(ctx, s.runDir(target), func(name []byte, _ runVersion) error {
				row, err := s.loadRun(target, strings.TrimSuffix(string(name), ".json"))
				if err != nil {
					return ErrStorage
				}
				if row.ownsUploadOperation(operation) {
					if owner.OperationID != "" {
						return ErrStorage
					}
					owner = row
				}
				return nil
			})
		})
	}
	if ctx.Err() != nil {
		return Run{}, ctx.Err()
	}
	if err != nil {
		return Run{}, err
	}
	if owner.OperationID == "" {
		return Run{}, inventory.ErrNotFound
	}
	return owner, nil
}

// A crash can leave a claim with no reply. It cannot create two claims
// or two replies for one operation, even if the other account ID differs.
func (r *Run) claimEvidence(claim ClaimRef) (*UploadResult, *AdvanceUpload, error) {
	var found *ClaimRef
	for n := range r.Claims {
		if r.Claims[n].OperationID != claim.OperationID {
			continue
		}
		if found != nil {
			return nil, nil, ErrStorage
		}
		found = &r.Claims[n]
	}
	if found == nil || *found != claim {
		return nil, nil, inventory.ErrNotFound
	}
	var row *UploadResult
	for n := range r.Results {
		if r.Results[n].OperationID != claim.OperationID {
			continue
		}
		if row != nil {
			return nil, nil, ErrStorage
		}
		row = &r.Results[n]
	}
	if row != nil && row.ID != claim.ID {
		return nil, nil, inventory.ErrNotFound
	}

	var reservation *AdvanceUpload
	for i := range r.AdvanceUploads {
		a := &r.AdvanceUploads[i]
		if a.OperationID != claim.OperationID {
			continue
		}
		if reservation != nil || a.ID != claim.ID || a.Source != "" && a.Source != "credentials" {
			return nil, nil, ErrStorage
		}
		reservation = a
	}
	return row, reservation, nil
}

func (r *Run) claimResponse(claim ClaimRef) (*UploadResult, error) {
	row, advance, err := r.claimEvidence(claim)
	if err != nil || advance == nil {
		return row, err
	}
	// An advance reservation projects the same delivery. A local commit
	// warning can replace its reason, never the received account or outcome.
	if row == nil {
		// A pre-send checkpoint can contain the reservation alone.
		if advance.State != "claimed" || advance.Code != "not_attempted" || advance.Outcome != "not_sent" || advance.RemoteID != "" {
			return nil, ErrStorage
		}
		return nil, nil
	}
	if advance.Outcome != row.Outcome || advance.RemoteID != row.RemoteID ||
		advance.Code != row.Code && advance.Code != "local_commit_pending" &&
			!(row.Outcome == "unknown" && advance.Code == "interrupted_check_receipts") {
		return nil, ErrStorage
	}
	return row, nil
}

// The absence of HTTP status is normal for a validated business receipt.
// When recorded, a transport refusal must agree with its specific reason.
func refusalStatusMatches(code string, status int) bool {
	if status == 0 {
		return true
	}
	switch code {
	case "management_unauthorized":
		return status == http.StatusUnauthorized
	case "management_forbidden":
		return status == http.StatusForbidden
	case "management_locked":
		return status == http.StatusLocked
	case "management_denied":
		return status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusLocked
	case "upload_bad_request":
		return status == http.StatusBadRequest
	case "upload_unprocessable":
		return status == http.StatusUnprocessableEntity
	case "upload_rate_limited":
		return status == http.StatusTooManyRequests
	case "upload_rejected":
		// A conflict, timeout or generic proxy error can follow delivery.
		return status == http.StatusOK || status == http.StatusBadRequest || status == http.StatusUnprocessableEntity || status == http.StatusTooManyRequests
	}
	return false
}

func acceptedUpload(target, remoteID string, status int) bool {
	return remoteID != "" && (target != "sub2api" || remote.ValidSub2AccountID(remoteID)) &&
		(status == 0 || status == http.StatusOK)
}

// A later CPA health check establishes the original acceptance, but does
// not authorize replaying its historical health assessment on recovery.
func (row *UploadResult) acceptanceCode(target string) (string, bool) {
	if !acceptedUpload(target, row.RemoteID, row.HTTPStatus) {
		return "", false
	}
	switch row.State {
	case "dispatching", "unconfirmed", "accepted":
		return row.Code, row.Code == "remote_accepted" || row.Code == "remote_binding_confirmed"
	case "verified":
		return "remote_binding_confirmed", target == "cpa" && row.Code == "remote_verified"
	case "quota_pending":
		return "remote_binding_confirmed", target == "cpa" && row.Code == "remote_quota_pending"
	}
	return "", false
}

func refusedUpload(target, code string, status int) bool {
	if !uploadRefused(code) || !refusalStatusMatches(code, status) {
		return false
	}
	// Only Sub2API guarantees validation and rate limits precede a create.
	// A CPA proxy can return the same status after delivery.
	return target != "cpa" || managementRefused(code) || code == "upload_rejected" && status == 0
}

func (row *UploadResult) validRefusal(target string) bool {
	switch row.State {
	case "dispatching", "unconfirmed", "upload_failed", "available", "paused", "pending", "needs_update":
		return row.RemoteID == "" && refusedUpload(target, row.Code, row.HTTPStatus)
	}
	return false
}

// Keep the original transport response separate from observations made after
// an unanswered send. A readback belongs only to an unknown outcome.
func (r *Run) responseUpdate(claim ClaimRef, row *UploadResult) (inventory.Update, error) {
	update := inventory.Update{Code: row.Code}
	if r.UploadReadback != nil && row.Outcome != "unknown" {
		return inventory.Update{}, ErrStorage
	}
	switch row.Outcome {
	case "saved":
		code, ok := row.acceptanceCode(r.Target)
		if !ok {
			return inventory.Update{}, inventory.ErrInvalid
		}
		update.State, update.RemoteID, update.Code = "accepted", row.RemoteID, code
	case "rejected":
		if !row.validRefusal(r.Target) {
			return inventory.Update{}, inventory.ErrInvalid
		}
		update.State = "available"
	case "unknown":
		check := r.UploadReadback
		if row.Code != "upload_result_unknown" || row.RemoteID != "" || row.State != "unconfirmed" ||
			check == nil || check.ClaimRef != claim || !check.CheckedAt.IsZero() || check.RemoteID != "" || check.Code != "interrupted_check_receipts" {
			return inventory.Update{}, ErrStorage
		}
		update.State = "upload_unknown"
	default:
		return inventory.Update{}, ErrStorage
	}
	return update, nil
}

// A parent journal can be the only durable copy of the manager's reply.
// Require the same generation and configuration before any local write.
func (s *Service) recoverRunResponse(ctx context.Context, item inventory.Item) (inventory.Item, error) {
	run, err := s.uploadResponseOwner(ctx, item.Target, item.OperationID)
	if err != nil {
		return inventory.Item{}, err
	}
	switch run.Action {
	case "manual-upload", "execute", "automatic", "auto-maintain":
	default:
		return inventory.Item{}, inventory.ErrNotFound
	}
	// Earlier claims must have closed before the runner started another
	// dispatch. Only the last claim can have an unsettled response.
	claim := ClaimRef{item.ID, item.OperationID, item.Generation}
	if run.PolicyRevision != item.PolicyVersion || Version(run.ConfigRevision) != item.ConfigVersion ||
		len(run.Claims) == 0 || run.Claims[len(run.Claims)-1] != claim {
		return inventory.Item{}, inventory.ErrNotFound
	}
	row, err := run.claimResponse(claim)
	if err != nil {
		return inventory.Item{}, err
	}
	if row == nil || row.Outcome != "saved" && row.Outcome != "rejected" {
		return inventory.Item{}, inventory.ErrNotFound
	}
	if err := privatefile.SyncDirectory(s.runDir(item.Target)); err != nil {
		return inventory.Item{}, ErrStorage
	}
	if err := s.settleUploadResponse(ctx, &run, row); err != nil {
		return inventory.Item{}, err
	}
	return s.repo.Get(ctx, item.ID)
}

func (row *UploadResult) unanswered() bool {
	if row.RemoteID != "" || row.Outcome != "" && row.Outcome != "unknown" {
		return false
	}
	switch row.State {
	case "upload_unknown", "dispatching", "unconfirmed":
	default:
		return false
	}
	switch row.Code {
	case "", "upload_result_unknown", "interrupted_check_receipts", "local_commit_pending":
		return true
	}
	return false
}

// On restart, inspect the raw journal before writing or opening a readback.
// Rebuilding in-progress counters can legitimately replace the projected rows,
// but must not hide contradictory evidence in the original file.
func (s *Service) checkReadbackOwner(ctx context.Context, r *Run, claim ClaimRef, intent inventory.Event) error {
	owner, err := s.uploadResponseOwner(ctx, r.Target, claim.OperationID)
	if err != nil || owner.OperationID != r.OperationID || owner.PolicyRevision != intent.PolicyVersion ||
		Version(owner.ConfigRevision) != intent.ConfigVersion || intent.Target != owner.Target || intent.OperationID != claim.OperationID {
		return ErrStorage
	}
	s.alignLegacyAdvance(ctx, &owner, claim, intent)
	reply, err := owner.claimResponse(claim)
	if err != nil || reply != nil && !reply.unanswered() {
		return ErrStorage
	}
	check := owner.UploadReadback
	if saved := r.UploadReadback; saved != nil && saved.Code == "remote_binding_confirmed" {
		if check == nil || check.Code != saved.Code || check.ClaimRef != saved.ClaimRef ||
			!check.CheckedAt.Equal(saved.CheckedAt) || check.RemoteID != saved.RemoteID || check.HTTPStatus != saved.HTTPStatus ||
			reply == nil || reply.Outcome != "unknown" {
			return ErrStorage
		}
	}
	if check == nil {
		return nil
	}
	if check.ClaimRef != claim || check.Generation != intent.Generation {
		return ErrStorage
	}
	if check.Code == "remote_binding_confirmed" {
		if !check.confirms(owner.Target, claim) || intent.RemoteID != "" && check.RemoteID != intent.RemoteID {
			return ErrStorage
		}
	} else if check.RemoteID != "" || check.CheckedAt.IsZero() && check.Code != "interrupted_check_receipts" {
		return ErrStorage
	}
	return nil
}
