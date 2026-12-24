package replenish

import (
	"context"
	"errors"
	"os"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/privatefile"
)

// A historical upload can explain a marker on the target. Only the current
// inventory operation can commit a deletion intent against that marker.
type cpaCleanupOwners struct {
	byBinding map[string]*inventory.Item
	byID      map[string]*inventory.Item
}

func indexCPACleanupOwners(items []inventory.Item, target, instance string) cpaCleanupOwners {
	owners := cpaCleanupOwners{make(map[string]*inventory.Item), make(map[string]*inventory.Item)}
	var ambiguousEmailFile bool
	put := func(index map[string]*inventory.Item, key string, owner *inventory.Item) {
		if key == "" {
			return
		}
		if previous, found := index[key]; found && previous != owner {
			index[key] = nil // two different local items claim the same reference
			ambiguousEmailFile = ambiguousEmailFile || authmaterial.IsEmailFilename(key)
		} else {
			index[key] = owner
		}
	}
	for n := range items {
		item := &items[n]
		if item.Target == target && item.Instance == instance && item.Binding != "" {
			put(owners.byBinding, item.Binding, item)
			put(owners.byID, item.RemoteID, item)
		}
		for ref := range item.TargetUses(target, instance, true) {
			if ref.Binding != "" {
				put(owners.byBinding, ref.Binding, item)
				put(owners.byID, ref.RemoteID, item)
			}
		}
	}
	// An email filename can be reused by another workspace after a confirmed
	// deletion. Resolve only these ambiguous names against live upload evidence.
	if !ambiguousEmailFile {
		return owners
	}
	live := make(map[string]*inventory.Item)
	for n := range items {
		item := &items[n]
		filename := authmaterial.EmailFilename(item.Email)
		if owner, found := owners.byID[filename]; !found || owner != nil {
			continue
		}
		for ref := range item.TargetUses(target, instance, false) {
			if ref.Binding != "" && ref.RemoteID == filename {
				put(live, filename, item)
				break
			}
		}
	}
	for filename, owner := range live {
		owners.byID[filename] = owner
	}
	return owners
}

func (owners cpaCleanupOwners) current(row *remote.Record, records remoteRecordIndex, target, instance string) (*inventory.Item, string) {
	byID, seenID := owners.byID[row.RemoteID]
	byBinding, seenBinding := owners.byBinding[row.Binding]
	if !seenID && !seenBinding && row.Reason != "file_identity_unconfirmed" {
		return nil, "cpa_cleanup_unowned"
	}
	if byID == nil || byID != byBinding || !byID.RemovalRequestedAt.IsZero() || byID.Target != target || byID.Instance != instance ||
		byID.RemoteID != row.RemoteID || byID.Binding != row.Binding || records.matchUpload(*byID, false) != row {
		return nil, "cpa_cleanup_ownership_unconfirmed"
	}
	switch byID.State {
	case "accepted", "verified", "quota_pending", "deleting", "delete_unknown", "deleted":
		return byID, ""
	}
	return nil, "cpa_cleanup_ownership_unconfirmed"
}

// An empty finding is an ordinary observation. A planned row may still be
// fenced by inventory ownership, a previous send or the per-round cap.
func cpaCleanupFinding(row remote.Record, allowUpstream bool, now time.Time) string {
	if !row.InScope {
		return ""
	}
	if row.State == remote.Stale {
		return "cpa_cleanup_stale"
	}
	if remote.CPACleanupEligible(row, allowUpstream, now) {
		return "cleanup_planned"
	}
	var reason string
	switch row.UpstreamStatus {
	case 401:
		reason = "cpa_cleanup_terminal_unconfirmed"
	case 402:
		reason = "cpa_cleanup_payment_required"
	case 403:
		reason = "cpa_cleanup_forbidden"
	case 429:
		reason = "cpa_cleanup_rate_limited"
	default:
		switch {
		case row.Reason == "file_identity_unconfirmed":
			return "cpa_cleanup_ownership_unconfirmed"
		case row.Reason == "remote_quota_blocked":
			return row.Reason
		case row.State == remote.Invalid:
			reason = "cpa_cleanup_terminal_unconfirmed"
		default:
			return ""
		}
	}
	if !freshHealth(row.ObservedAt, now) || row.CleanupProof != "" && !freshHealth(row.ProofAt, now) {
		return "cpa_cleanup_stale"
	}
	if allowUpstream && row.UpstreamStatus != 0 && row.UpstreamStatus != 429 {
		return "cpa_cleanup_status_unconfirmed"
	}
	return reason
}

func (s *Service) cleanup(ctx context.Context, t string, p Policy, c Connection, items []inventory.Item, o Summary, r *Run, preview bool) string {
	if r.Action == "auto-maintain" {
		// Reconciliation has a separate phase in the combined round.
		r.Pending = 0
	}
	type candidate struct {
		owner *inventory.Item
		row   *remote.Record
		index int
	}
	var candidates []candidate
	var records remoteRecordIndex
	var owners cpaCleanupOwners
	var blocked, limited bool
	allowUpstream := p.CPACleanupMode == CPACleanupUpstream
	now := time.Now()
	for n := range o.Records {
		row := &o.Records[n]
		reason := cpaCleanupFinding(*row, allowUpstream, now)
		if reason == "" {
			continue
		}
		if records.byID == nil {
			records = indexRemoteRecords(o.Records)
			owners = indexCPACleanupOwners(items, t, c.BaseURL)
		}
		result := CleanupResult{OperationID: r.OperationID, RemoteID: row.RemoteID, Email: row.Email,
			ObservedAt: row.ObservedAt, UpstreamStatus: row.UpstreamStatus, Outcome: "retained", Code: reason}
		owner, ownershipReason := owners.current(row, records, t, c.BaseURL)
		if owner != nil {
			result.InventoryID = owner.ID
		}
		switch {
		case owner == nil:
			result.Code = ownershipReason
		case owner.State == "deleting" || owner.State == "delete_unknown":
			blocked = true
			result.Outcome, result.Code, result.OperationID = "not_sent", "cleanup_verification_pending", owner.CleanupOperationID
		case owner.State == "deleted":
			result.Outcome, result.Code, result.OperationID = "not_sent", "delete_confirmed", owner.CleanupOperationID
		case reason == "cleanup_planned":
			if len(candidates) == p.CleanupLimit {
				limited = true
				result.Outcome, result.Code = "not_sent", "cleanup_limit_deferred"
			} else {
				candidates = append(candidates, candidate{owner, row, len(r.CleanupResults)})
				result.Outcome = "planned"
				if !preview {
					result.Outcome, result.Code = "not_sent", "not_attempted"
				}
			}
		}
		r.CleanupResults = append(r.CleanupResults, result)
	}
	r.Planned = len(candidates)
	if !preview && len(candidates) != 0 {
		// Preserve all selections and retained/deferred rows before attempting
		// the first account. Each final send fence publishes its own intent.
		r.Remaining = r.Planned
		if err := commit(ctx, s.runPath(t, r.OperationID), *r); err != nil {
			return "local_commit_pending"
		}
		for _, pick := range candidates {
			result := &r.CleanupResults[pick.index]
			if err := s.current(ctx, r, c); err != nil {
				result.Code = code(err)
				return result.Code
			}
			if reason := s.deleteOne(ctx, p, c, *pick.owner, *pick.row, r, result); reason != "" {
				return reason
			}
		}
	}
	switch {
	case blocked:
		return "cleanup_verification_pending"
	case limited:
		return "cleanup_limit"
	case preview:
		return "cleanup_plan_ready"
	default:
		return "cleanup_complete"
	}
}

func (s *Service) deleteOne(ctx context.Context, p Policy, c Connection, item inventory.Item, probe remote.Record, run *Run, row *CleanupResult) string {
	priorPending := run.Pending
	awaitingHealth := run.pendingUploadHealth[item.ID] == item.OperationID
	finishCounts := func() {
		if awaitingHealth && run.Pending > 0 {
			run.Pending--
		}
	}
	unlock, err := accountlock.Acquire(s.deps.Origin, item.Email)
	if err != nil {
		row.Code = "account_busy"
		finishCounts()
		return row.Code
	}
	defer unlock()
	if err = s.deps.Guard(ctx, item); err != nil {
		row.Code = "account_guard_blocked"
		finishCounts()
		return row.Code
	}
	// Earlier sends in this loop are settled before another row is attempted.
	// The initial count can still include a saved upload awaiting health for
	// this exact grant, or unrelated operations that must remain pending.
	totals := func() {
		cleanupTotals(run)
		run.Pending += priorPending
		if awaitingHealth {
			run.Pending--
		}
	}
	priorState := item.State
	guard := func() error {
		if err := s.current(ctx, run, c); err != nil {
			return err
		}
		if err := s.deps.Guard(ctx, item); err != nil {
			return err
		}
		next, err := s.transition(item, inventory.Update{State: "deleting", Code: "delete_intent", CleanupOperationID: run.OperationID,
			CleanupConfigVersion: c.Version, CleanupPolicyVersion: p.Revision})
		if err != nil {
			return err
		}
		item = next
		// An earlier read-only reconciliation may have advanced the saved
		// upload. A refusal must restore the state immediately before this intent.
		priorState = next.History[len(next.History)-2].State
		row.Outcome, row.Code = "unknown", "delete_unknown"
		totals()
		if err := commit(ctx, s.runPath(run.Target, run.OperationID), *run); err != nil {
			return err
		}
		return s.current(ctx, run, c)
	}
	preflight := inspectionContext(ctx)
	if p.CPACleanupMode == CPACleanupUpstream {
		preflight = remote.WithCPAUpstreamCleanup(preflight)
	}
	err = preflightError(preflight, c.Adapter.Delete(remote.WithBeforeSend(preflight, guard), probe))
	row.HTTPStatus = httpStatus(err)
	run.HTTPStatus = row.HTTPStatus
	switch {
	case err == nil:
		row.Outcome, row.Code = "deleted", "delete_confirmed"
	case errors.Is(err, remote.ErrNotOwned):
		row.Outcome, row.Code = "not_sent", "cleanup_account_changed"
	case errors.Is(err, remote.ErrUnsent):
		row.Outcome, row.Code = "not_sent", code(err)
		if row.Code == "upload_unsent" {
			row.Code = "delete_unsent"
		}
	case managementRefused(code(err)):
		row.Outcome, row.Code = "rejected", code(err)
	case errors.Is(err, remote.ErrRejected):
		row.Outcome, row.Code = "rejected", "delete_rejected"
	default:
		row.Outcome, row.Code = "unknown", "delete_unknown"
	}
	totals()
	// Preserve the remote response even if the inventory projection fails or
	// the original browser has disconnected.
	resultErr := s.saveCPACleanupResult(ctx, run)
	if item.State != "deleting" {
		if resultErr != nil || errors.Is(err, inventory.ErrUncertain) || err == nil {
			return "local_commit_pending"
		}
		return row.Code
	}
	state, reason := "deleted", "cleanup_accepted"
	switch row.Outcome {
	case "not_sent", "rejected":
		state, reason = priorState, row.Code
	case "unknown":
		state, reason = "delete_unknown", "delete_result_unknown"
	}
	_, saveErr := s.transition(item, inventory.Update{State: state, Code: reason})
	if saveErr != nil || resultErr != nil {
		return "local_commit_pending"
	}
	if err != nil {
		return reason
	}
	return ""
}

// A remote reply is evidence even when the originating request is canceled.
func (s *Service) saveCPACleanupResult(ctx context.Context, run *Run) error {
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return commit(finish, s.runPath(run.Target, run.OperationID), *run)
}

// A cleanup reply is saved in its parent journal before the item projection.
// Recover only that intent's response; another deletion or a later material
// generation must never supply evidence for the current owner.
func (s *Service) recoverCPACleanupResponse(ctx context.Context, item inventory.Item) (inventory.Item, error) {
	if item.Target != "cpa" || !ValidID(item.CleanupOperationID) || !item.HasCleanupIntent() {
		return inventory.Item{}, inventory.ErrNotFound
	}
	run, err := s.loadRun(item.Target, item.CleanupOperationID)
	if errors.Is(err, os.ErrNotExist) {
		return inventory.Item{}, inventory.ErrNotFound
	}
	if err != nil {
		return inventory.Item{}, err
	}
	switch run.Action {
	case "cleanup", "auto-cleanup", "auto-maintain":
	default:
		return inventory.Item{}, inventory.ErrNotFound
	}
	if run.PolicyRevision != item.CleanupPolicyVersion || Version(run.ConfigRevision) != item.CleanupConfigVersion {
		return inventory.Item{}, inventory.ErrNotFound
	}
	// A cleanup operation can cover several accounts. Each original
	// inventory ID and each remote file may identify only one of its rows.
	var found *CleanupResult
	for n := range run.CleanupResults {
		row := &run.CleanupResults[n]
		if row.InventoryID != item.ID && row.RemoteID != item.RemoteID {
			continue
		}
		if found != nil {
			return inventory.Item{}, ErrStorage
		}
		found = row
	}
	if found == nil || found.OperationID != item.CleanupOperationID || found.InventoryID != item.ID || found.RemoteID != item.RemoteID {
		return inventory.Item{}, inventory.ErrNotFound
	}
	if found.VerificationCode != "" && found.VerificationCode != found.Code {
		return inventory.Item{}, ErrStorage
	}
	reason := "cleanup_accepted"
	switch found.Outcome {
	case "deleted":
		if found.Code == "absence_confirmed" {
			reason = found.Code
		} else if found.Code != "delete_confirmed" || found.HTTPStatus != 0 && found.HTTPStatus != 200 {
			return inventory.Item{}, inventory.ErrInvalid
		}
	case "rejected":
		if !refusalStatusMatches(found.Code, found.HTTPStatus) {
			return inventory.Item{}, inventory.ErrInvalid
		}
	case "not_sent":
		if found.HTTPStatus != 0 {
			return inventory.Item{}, inventory.ErrInvalid
		}
	default:
		return inventory.Item{}, inventory.ErrNotFound
	}
	if err := privatefile.SyncDirectory(s.runDir(item.Target)); err != nil {
		return inventory.Item{}, ErrStorage
	}
	if found.Outcome != "deleted" {
		return s.repo.RecoverCleanupRejection(ctx, item, found.Outcome, found.Code)
	}
	return s.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{State: "deleted", Code: reason})
}

// The inventory deletion receipt may be newer than the parent run file. Read
// that exact operation, including after removal or another upload, without
// changing the item projection or contacting the target.
func (s *Service) checkCPACleanupEvidence(parent context.Context, run *Run) {
	if run.Target != "cpa" || len(run.CleanupResults) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	for n := range run.CleanupResults {
		if parent.Err() != nil {
			return
		}
		row := &run.CleanupResults[n]
		if row.Outcome != "unknown" && row.VerificationCode != "" && row.VerificationCode != row.Code {
			// A contrary proof on a definitive response cannot be erased by
			// projecting the journal. Keep the conflict visible to settlement.
			row.VerificationCode = "local_commit_pending"
			continue
		}
		row.VerificationCode = ""
		if row.Outcome != "unknown" || row.InventoryID == "" || row.OperationID != run.OperationID || s.repo == nil {
			continue
		}
		event, err := s.repo.ReadCleanupAttempt(ctx, row.InventoryID, row.OperationID)
		if errors.Is(err, inventory.ErrNotFound) {
			continue // retain the original deletion outcome after local removal
		}
		if err != nil {
			if run.FinishedAt.IsZero() {
				run.InspectionCode = "local_commit_pending"
			} else {
				row.VerificationCode = "local_commit_pending"
			}
			continue
		}
		if event.CleanupOperationID != row.OperationID || event.Target != run.Target || event.RemoteID != row.RemoteID ||
			event.CleanupConfigVersion != Version(run.ConfigRevision) || event.CleanupPolicyVersion != run.PolicyRevision {
			continue
		}
		switch event.State {
		case "deleted":
			switch event.Code {
			case "cleanup_accepted":
				row.VerificationCode = "delete_confirmed"
			case "absence_confirmed":
				row.VerificationCode = event.Code
			}
		case "accepted", "quota_pending", "verified":
			// A denied or unsent deletion restores its owner's earlier upload
			// state. ReadCleanupAttempt ties that release to this delete intent,
			// including when a later operation owns the current projection.
			row.VerificationCode = event.Code
		}
	}
}

func (s *Service) recoverCPACleanup(ctx context.Context, run *Run) {
	s.checkCPACleanupEvidence(ctx, run)
	pending := run.Pending
	for n := range run.CleanupResults {
		row := &run.CleanupResults[n]
		if row.Outcome != "unknown" || row.VerificationCode == "" || row.VerificationCode == "local_commit_pending" {
			continue
		}
		switch row.VerificationCode {
		case "delete_confirmed", "absence_confirmed":
			row.Outcome = "deleted"
		case "management_unauthorized", "management_forbidden", "management_locked", "management_denied", "delete_rejected":
			row.Outcome = "rejected"
		default:
			row.Outcome = "not_sent"
		}
		row.Code, row.VerificationCode = row.VerificationCode, ""
		pending--
	}
	cleanupTotals(run)
	run.Pending = max(pending, run.Pending)
}
