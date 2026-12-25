package replenish

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/privatefile"
)

// The reference identifies the scheduled journal even after a preview replaces
// last.json. The journal owns the result, completion time and next due time.
type inspectionReference struct {
	OperationID     string `json:"operationId"`
	IntervalMinutes int    `json:"intervalMinutes"`
}

func (s *Service) inspectionReference(target string) (inspectionReference, error) {
	var ref inspectionReference
	err := read(s.path(target, "scheduled-operation"), &ref)
	if err == nil && (!ValidID(ref.OperationID) || ref.IntervalMinutes < 1 || ref.IntervalMinutes > 10080) {
		err = ErrStorage
	}
	return ref, err
}

// Only the standalone scheduler writes the marker. The monitor's own
// auto-maintain children have a separate owner and must never move this clock.
func (r *Run) IsScheduledMaintenance() bool {
	return r.Action == "auto-maintain" && r.Scheduled
}

// Both maintenance owners record two stages and the policy interval. Only
// a finished standalone inspection publishes its own deadline.
func (r *Run) validMaintenance() bool {
	if r.Action != "auto-maintain" || r.At.IsZero() || r.CleanupStage == nil || r.ReplenishStage == nil ||
		r.PolicySnapshot == nil || r.PolicySnapshot.IntervalMinutes < 1 || r.PolicySnapshot.IntervalMinutes > 10080 {
		return false
	}
	if !r.Scheduled || r.FinishedAt.IsZero() {
		return r.NextInspectionAt.IsZero()
	}
	due := r.FinishedAt.Add(time.Duration(r.PolicySnapshot.IntervalMinutes) * time.Minute)
	return !r.FinishedAt.Before(r.At) && r.NextInspectionAt.Equal(due)
}

func (r *Run) validSchedule() bool {
	return r.Scheduled && r.validMaintenance()
}

func (ref inspectionReference) matches(r *Run) bool {
	return r.OperationID == ref.OperationID && r.validSchedule() && r.PolicySnapshot.IntervalMinutes == ref.IntervalMinutes
}

// ScheduleState is a read-only view of the standalone scheduler's journal.
func (s *Service) ScheduleState(ctx context.Context, target string) (Run, error) {
	r, err := s.scheduleJournal(ctx, target)
	if err != nil {
		return Run{}, err
	}
	if !r.FinishedAt.IsZero() {
		// A schedule must see the same proof as an exact-ID receipt.
		s.checkCompletionEvidence(ctx, &r)
	}
	return r, ctx.Err()
}

// ConfirmSchedule rechecks ownership of an exact-ID control receipt.
// The journal and pointer must still agree. Only the original receipt
// supplies delivery evidence, so this check never repeats inventory reads.
func (s *Service) ConfirmSchedule(ctx context.Context, prior *Run) (time.Time, error) {
	if prior == nil || !prior.validSchedule() || !ValidID(prior.OperationID) {
		return time.Time{}, ErrPolicy
	}
	current, err := s.scheduleJournal(ctx, prior.Target)
	if err != nil {
		return time.Time{}, err
	}
	if current.OperationID != prior.OperationID || current.PolicyRevision != prior.PolicyRevision || current.ConfigRevision != prior.ConfigRevision ||
		!current.At.Equal(prior.At) || !current.FinishedAt.Equal(prior.FinishedAt) || !prior.FinishedAt.IsZero() && current.Code != prior.Code ||
		current.PolicySnapshot.IntervalMinutes != prior.PolicySnapshot.IntervalMinutes || !current.NextInspectionAt.Equal(prior.NextInspectionAt) {
		return time.Time{}, ErrStorage
	}
	return current.NextInspectionAt, nil
}

func (s *Service) scheduleJournal(ctx context.Context, target string) (Run, error) {
	if !validTarget(target) {
		return Run{}, ErrPolicy
	}
	if err := ctx.Err(); err != nil {
		return Run{}, err
	}
	ref, err := s.inspectionReference(target)
	if errors.Is(err, os.ErrNotExist) {
		return Run{}, nil
	}
	if err != nil {
		return Run{}, err
	}
	r, err := s.loadControlRun(target, ref.OperationID)
	if err != nil {
		return Run{}, err
	}
	if !ref.matches(&r) {
		return Run{}, ErrStorage
	}
	return r, ctx.Err()
}

// A caller may have observed the old reference before acquiring the target
// lease. Confirm ownership again before resuming or explicitly closing a
// journal. Never infer schedule ownership from an incomplete snapshot.
func (s *Service) resumeInterval(r *Run) (int, error) {
	if !r.FinishedAt.IsZero() {
		return 0, nil
	}
	if !r.IsScheduledMaintenance() {
		if r.Scheduled || r.Action == "auto-maintain" && !r.validMaintenance() {
			return 0, ErrStorage
		}
		return 0, nil
	}
	ref, err := s.inspectionReference(r.Target)
	if err != nil || !ref.matches(r) {
		return 0, ErrStorage
	}
	return r.PolicySnapshot.IntervalMinutes, nil
}

// A crash between the initial journal and reference commits can leave a
// marked operation without its pointer. Recover only that scheduler's journal.
func (s *Service) restoreInspectionReference(ctx context.Context, target string) (inspectionReference, error) {
	var ref inspectionReference
	entries, err := os.ReadDir(s.runDir(target))
	if errors.Is(err, os.ErrNotExist) {
		return ref, nil
	}
	if err != nil {
		return ref, ErrStorage
	}
	var latest Run
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return ref, err
		}
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !ValidID(id) {
			continue
		}
		run, err := s.loadRun(target, id)
		if err != nil {
			return ref, err
		}
		if run.Scheduled &&
			(latest.OperationID == "" || run.At.After(latest.At)) {
			latest = run
		}
	}
	if latest.OperationID == "" {
		return ref, nil
	}
	if !latest.validSchedule() {
		return ref, ErrStorage
	}
	ref = inspectionReference{latest.OperationID, latest.PolicySnapshot.IntervalMinutes}
	return ref, commit(ctx, s.path(target, "scheduled-operation"), ref)
}

// Caller owns the target run lock. Recover an abandoned operation from its
// receipts and a bounded check of an uncertain send, then grant the full interval.
func (s *Service) previousInspection(ctx context.Context, target string) (Run, error) {
	ref, err := s.inspectionReference(target)
	if errors.Is(err, os.ErrNotExist) {
		ref, err = s.restoreInspectionReference(ctx, target)
	}
	if err != nil || ref.OperationID == "" {
		return Run{}, err
	}
	r, err := s.loadRun(target, ref.OperationID)
	if err != nil || !ref.matches(&r) || privatefile.SyncDirectory(s.runDir(target)) != nil {
		return Run{}, ErrStorage
	}
	if !r.FinishedAt.IsZero() {
		return r, nil
	}
	// A peer may have suspended a child between ScheduledStep's initial
	// read and this target lease. Only Continue may advance that wait.
	if r.Code == "waiting_account" {
		return r, ErrBusy
	}
	// This tick has a new request ID, but recovery writes the old journal.
	// On contention leave it due for the next normal scheduler check.
	release, err := s.lock(target, "operation/"+ref.OperationID)
	if err != nil {
		return Run{}, err
	}
	defer release()
	if err := s.checkInterruptedDelivery(ctx, &r); err != nil {
		return Run{}, err
	}
	return s.finishRun(ctx, r, r.PolicySnapshot.IntervalMinutes)
}

// A crashed sender may leave only the material's write intent and the parent
// claim. Recover that exact operation's generation for one bounded read, then
// close it even when the target still cannot establish the outcome.
func (s *Service) checkInterruptedDelivery(ctx context.Context, r *Run) (resultErr error) {
	if r.HasPendingTransfer() || !r.validInterruptedPending() {
		return ErrStorage
	}
	if err := r.validateAccountReceipts(); err != nil {
		return err
	}
	defer func() {
		if resultErr == nil && len(r.AccountAttempts) > 0 {
			resultErr = s.recoverAccountDeliveries(ctx, r)
		}
	}()
	if err := s.repairEarlierResults(ctx, r); err != nil {
		return err
	}
	if err := s.verifySub2Pending(ctx, r); err != nil {
		return err
	}
	// Confirmation is checkpointed before the cooldown and before the final
	// stage totals, including during repair of a local_commit_pending row.
	if check := r.UploadReadback; check != nil && check.Code == "remote_binding_confirmed" {
		return s.restoreConfirmedReadback(ctx, r)
	}
	// Reconstruct only a pre-confirmation checkpoint. Neither a tick nor a
	// same-ID retry may publish a temporary failure as a new delivery result.
	// At a pre-claim review every earlier delivery already finished
	// its own cooldown. The last saved advance may still have only its
	// reservation row. There is no current claim to settle in this case.
	review := r.ReviewProgress != nil && r.UploadReadback == nil
	if r.Code == "started" {
		original := *r
		if err := retryLocalRecord(ctx, func() error {
			current := s.interrupted(original)
			if localReceiptPending(current) {
				return ErrStorage
			}
			*r = current
			return nil
		}); err != nil {
			return err
		}
	}
	if !review {
		if done, err := s.recoveredDelivery(ctx, r); done || err != nil {
			return err
		}
	}
	if r.Code != "interrupted_check_receipts" && r.Code != "upload_result_unknown" {
		return nil
	}
	for n := range r.Claims {
		claim := &r.Claims[n]
		var unknown bool
		for _, row := range r.Results {
			if row.ID == claim.ID && row.OperationID == claim.OperationID && row.Outcome == "unknown" {
				unknown = true
				break
			}
		}
		if !unknown {
			continue
		}
		attempt, err := s.repo.ReadUploadAttempt(ctx, claim.ID, claim.OperationID)
		if errors.Is(err, inventory.ErrNotFound) || err == nil && !attempt.Intent {
			continue
		}
		if err != nil {
			return ErrStorage
		}
		if err := s.checkReadbackOwner(ctx, r, *claim, attempt.Result); err != nil {
			return err
		}
		if r.UploadReadback != nil && !r.UploadReadback.CheckedAt.IsZero() {
			continue
		}
		// Refresh can commit a new generation after the parent claim was
		// recorded. Only the original operation's durable intent identifies it.
		claim.Generation = attempt.Result.Generation
		r.UploadReadback = &UploadReadback{ClaimRef: *claim, Code: "interrupted_check_receipts"}
		if err := commit(ctx, s.runPath(r.Target, r.OperationID), *r); err != nil {
			return err
		}
		result := s.verifyUnansweredCreate(ctx, s.deps.Connection(r.Target), r)
		if result == "local_commit_pending" {
			return ErrStorage
		}
		r.recordRecoveryResult(result)
		// The first uncertain send ends the round. Recovery never sends.
		return nil
	}
	return nil
}

// An interrupted readback checkpoint already includes the preceding
// observation's holds and any cleanup holds outside that observation.
// Do not rebuild a contradictory checkpoint from today's inventory.
func (r *Run) validInterruptedPending() bool {
	if r.Code != "interrupted_check_receipts" || r.UploadReadback == nil {
		return true
	}
	required := 0
	if r.UploadReadback.Code != "remote_binding_confirmed" {
		required++
	}
	for _, check := range r.ReceiptChecks {
		if check.State == "pending" {
			required++
		}
	}
	if r.CleanupStage != nil && r.ReplenishStage != nil {
		required += maintenancePending(r) - r.ReplenishStage.Pending
	}
	return r.Pending >= required
}

func (r *Run) recordRecoveryResult(result string) {
	// A started checkpoint is written inside perform, before maintenance
	// merges cleanup into the total. Later checkpoints already include it.
	started := r.Code == "started"
	r.Code = result
	if started {
		r.Remaining = max(0, r.Planned-r.Dispatched)
	}
	pending := r.Pending
	if !started && r.CleanupStage != nil && r.ReplenishStage != nil {
		// Subtract only the portion of cleanup not already counted among
		// the replenishment receipt checks.
		pending = max(0, pending-(maintenancePending(r)-r.ReplenishStage.Pending))
	}
	r.Pending = pending
	if r.ReplenishStage == nil {
		return
	}
	r.ReplenishStage = stageResult(r, result, false)
	r.ReplenishStage.Remaining = r.Remaining
	if r.CleanupStage != nil {
		r.Pending = maintenancePending(r)
		if (result == "remote_binding_confirmed" || result == "account_recovery_complete") && r.Action == "auto-maintain" {
			r.Code = r.maintenanceResult()
		}
	}
}

func (s *Service) inspectionStatus(ctx context.Context, target string, state *Status) (Run, error) {
	ref, err := s.inspectionReference(target)
	if errors.Is(err, os.ErrNotExist) {
		return Run{}, nil
	}
	if err != nil {
		return Run{}, err
	}
	r, err := s.loadRun(target, ref.OperationID)
	if err := ctx.Err(); err != nil {
		return Run{}, err
	}
	if err != nil || !ref.matches(&r) {
		return Run{}, ErrStorage
	}
	if r.FinishedAt.IsZero() {
		// Recovery can checkpoint a qualified outcome before finalization.
		// Only the operation lease distinguishes it from an abandoned run.
		current, release, err := s.rereadUnfinished(ctx, r)
		if err != nil {
			if ctx.Err() != nil {
				return Run{}, ctx.Err()
			}
			return Run{}, ErrStorage
		}
		if release != nil {
			defer release()
		}
		if !ref.matches(&current) {
			return Run{}, ErrStorage
		}
		if release == nil {
			// Only starting checkpoints need live phase projection. A recovery
			// checkpoint may already carry newer counters than its old stage.
			if current.Code == "started" {
				current = runningMaintenance(current)
			}
			state.Running, state.ActiveInspection = true, &current
			return Run{}, nil
		}
		if current.FinishedAt.IsZero() {
			state.ScheduleRecoveryOperationID = current.OperationID
			return Run{}, nil
		}
		r = current
	}
	if privatefile.SyncDirectory(s.runDir(target)) != nil {
		return Run{}, ErrStorage
	}
	allowed := s.deps.AutomaticAllowed == nil || s.deps.AutomaticAllowed(target)
	if allowed && (state.Policy.Enabled || state.Policy.CleanupEnabled) {
		selected, err := s.AutomaticTarget()
		if err == nil && selected.allows(target) && state.Connection.Configured {
			state.NextInspectionAt = r.NextInspectionAt
		}
	}
	return r, nil
}

func retryLocalRecord(ctx context.Context, write func() error) error {
	err := write()
	var prior error
	for _, delay := range []time.Duration{25 * time.Millisecond, 100 * time.Millisecond} {
		if err == nil {
			return nil
		}
		prior = errors.Join(prior, err)
		select {
		case <-ctx.Done():
			return errors.Join(prior, ctx.Err())
		case <-time.After(delay):
		}
		err = write()
	}
	if err != nil {
		return errors.Join(prior, err)
	}
	return nil
}

func localReceiptPending(r Run) bool {
	for _, row := range r.Results {
		if row.Code == "local_commit_pending" && row.State == "unconfirmed" {
			return true
		}
	}
	return r.CleanupStage != nil && r.CleanupStage.InspectionCode == "local_commit_pending"
}

// Keep the adapter's actual response under the generation that entered the
// transport. A receipt lock or directory failure can leave just the intent
// in the item journal even though the caller already knows the outcome.
func (s *Service) recordUnsettledDelivery(r *Run, i inventory.Item, result UploadResult) {
	last := len(r.Claims) - 1
	r.Claims[last].Generation = i.Generation
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r.Results = s.claimResults(ctx, r, last)
	r.Results = append(r.Results, result)
}

func (s *Service) settleUploadResponse(ctx context.Context, r *Run, row *UploadResult) error {
	claim := r.Claims[len(r.Claims)-1]
	if row.ID != claim.ID || row.OperationID != claim.OperationID {
		return ErrStorage
	}
	update, err := r.responseUpdate(claim, row)
	if err != nil {
		return err
	}
	item, err := s.repo.Get(ctx, claim.ID)
	if err != nil {
		return err
	}
	if item.OperationID == claim.OperationID && (item.State == "dispatching" || item.State == "upload_unknown") {
		if item.Generation != claim.Generation || item.Target != r.Target || item.PolicyVersion != r.PolicyRevision || item.ConfigVersion != Version(r.ConfigRevision) {
			return ErrStorage
		}
		if row.Outcome == "saved" && (r.Target == "cpa" || item.RemoteID != "") && row.RemoteID != item.RemoteID {
			return ErrStorage
		}
		if row.Outcome == "rejected" {
			_, err = s.repo.RecoverUploadRejection(ctx, item, row.Code)
		} else if item.State != "upload_unknown" || row.Outcome != "unknown" {
			_, err = s.repo.Transition(ctx, claim.ID, claim.OperationID, update)
		}
		if err != nil {
			return err
		}
	}
	attempt, err := s.repo.ReadUploadAttempt(ctx, claim.ID, claim.OperationID)
	if err != nil || !attempt.Intent || attempt.Result.Generation != claim.Generation || attempt.Result.Target != r.Target ||
		attempt.Result.PolicyVersion != r.PolicyRevision || attempt.Result.ConfigVersion != Version(r.ConfigRevision) {
		return ErrStorage
	}
	settled := interruptedUpload(*row, attempt)
	if settled.Outcome != row.Outcome || row.Outcome == "saved" && settled.RemoteID != row.RemoteID ||
		row.Outcome == "rejected" && settled.Code != row.Code {
		return ErrStorage
	}
	// The item proves the save and destination. Its current health may
	// postdate the checkpoint and cannot be paired with the reply's code.
	if row.Outcome == "saved" && row.State == "unconfirmed" {
		row.State = update.State
	} else {
		row.State = settled.State
	}
	return nil
}

// Persist the credential portion of a mixed round under its original claim
// IDs. Later inventory changes must not rewrite this operation's outcome.
func (s *Service) restoreClaimResults(ctx context.Context, r *Run) error {
	if len(r.Claims) == 0 || len(r.Results) != 0 {
		return nil
	}
	results := s.claimResults(ctx, r, len(r.Claims))
	if ctx.Err() != nil {
		return ErrStorage
	}
	r.Results = results
	return nil
}

func (s *Service) finishRun(ctx context.Context, r Run, interval int) (Run, error) {
	if r.Code == "waiting_account" {
		return s.suspendAccountRun(ctx, r)
	}
	for n := range r.AccountAttempts {
		attempt := &r.AccountAttempts[n]
		if attempt.TransferPending {
			return r, ErrStorage
		}
		// A fresh observation or preflight can close the gap before an
		// already prepared account has entered its dispatch phase.
		if attempt.terminalReceipt() && !attempt.NeedsReview && attempt.Delivery.Outcome == "" && attempt.Delivery.Digest == "" {
			reason := r.Code
			if r.ReplenishStage != nil {
				reason = r.ReplenishStage.Code
			}
			attempt.Delivery.Outcome, attempt.Delivery.Code = "not_sent", reason
		}
	}
	policyRun := r.Action == "execute" || r.Action == "automatic" || r.Action == "auto-maintain"
	if policyRun && r.Code == "local_commit_pending" && r.UploadReadback != nil {
		// If the readback checkpoint or its cooldown failed, leave the
		// original operation open. An unconfirmed local item response is
		// handled by the settlement path below before any readback.
		if r.UploadReadback.Code == "remote_binding_confirmed" ||
			r.UploadReadback.CheckedAt.IsZero() && len(r.Results) > 0 && r.Results[len(r.Results)-1].State == "upload_unknown" {
			return r, ErrStorage
		}
	}
	if policyRun {
		if err := s.restoreClaimResults(ctx, &r); err != nil {
			return r, err
		}
	}
	// An unreadable local receipt leaves the durable intent open for recovery.
	// A known outcome or explicitly unknown delivery may close under its ID.
	if policyRun && r.Code == "local_commit_pending" && len(r.Claims) > 0 && len(r.Results) > 0 {
		row := &r.Results[len(r.Results)-1]
		if row.State == "unconfirmed" && row.Code != "local_commit_pending" && row.Code != "interrupted_check_receipts" {
			claim := r.Claims[len(r.Claims)-1]
			if response, err := r.claimResponse(claim); err != nil || response != row {
				return r, ErrStorage
			}
			if _, err := r.responseUpdate(claim, row); err != nil {
				return r, ErrStorage
			}
			// Save the response before local repair. A later scheduler can finish
			// it under the target lock without opening material or contacting the target.
			if err := retryLocalRecord(ctx, func() error { return commit(ctx, s.runPath(r.Target, r.OperationID), r) }); err != nil {
				return r, journalFailure(ErrStorage, err)
			}
			owner, err := s.uploadResponseOwner(ctx, r.Target, claim.OperationID)
			if err != nil || owner.OperationID != r.OperationID {
				return r, ErrStorage
			}
			if err := retryLocalRecord(ctx, func() error { return s.settleUploadResponse(ctx, &r, row) }); err != nil {
				return r, journalFailure(ErrStorage, err)
			}
			result := row.Code
			switch row.Outcome {
			case "saved":
				if err := retryLocalRecord(ctx, func() error {
					attempt, err := s.repo.ReadUploadAttempt(ctx, claim.ID, claim.OperationID)
					if err != nil || !attempt.Intent || !r.matchesAttempt(claim, attempt.Result) || attempt.Result.Generation != claim.Generation ||
						deliveryOutcome(attempt.Result.State, attempt.Result.Code) != "saved" || attempt.Result.RemoteID != row.RemoteID {
						return ErrStorage
					}
					return s.ensureDispatchTime(ctx, r.Target, attempt.Result.UploadedAt)
				}); err != nil {
					return r, journalFailure(ErrStorage, err)
				}
			case "unknown":
				result = s.verifyUnansweredCreate(ctx, s.deps.Connection(r.Target), &r)
				if result == "local_commit_pending" {
					return r, ErrStorage
				}
			}
			r.recordRecoveryResult(result)
		}
	}
	// A mixed round can have an earlier account followed by a credential
	// response. Settle that reply first, keeping an outstanding account write
	// or transfer open under the original ID.
	if len(r.AccountAttempts) > 0 && r.Code == "local_commit_pending" {
		return r, ErrStorage
	}
	if (r.Scheduled || policyRun) && localReceiptPending(r) {
		return r, ErrStorage
	}
	return s.publishFinishedRun(ctx, r, interval)
}

func (s *Service) publishFinishedRun(ctx context.Context, r Run, interval int) (Run, error) {
	// Publish the journal and last.json from the same bytes, with independent
	// durability checks for each file.
	var encoded []byte
	err := retryLocalRecord(ctx, func() error {
		r.FinishedAt = time.Now().UTC()
		if r.Scheduled {
			r.NextInspectionAt = r.FinishedAt.Add(time.Duration(interval) * time.Minute)
		}
		var err error
		encoded, err = encodeAndCommit(ctx, s.runPath(r.Target, r.OperationID), r)
		return err
	})
	if err != nil {
		r.FinishedAt, r.NextInspectionAt = time.Time{}, time.Time{}
		return r, journalFailure(ErrStorage, err)
	}
	err = retryLocalRecord(ctx, func() error { return commitEncoded(ctx, s.path(r.Target, "last"), encoded) })
	if s.deps.Completed != nil {
		s.deps.Completed(r)
	}
	if (r.accountWaitIndexed || len(r.AccountAttempts) > 0) && s.clearAccountWait(r.Target, r.OperationID) != nil && err == nil {
		err = ErrRunIndex
	}
	if err != nil {
		return r, journalFailure(ErrRunIndex, err)
	}
	return r, nil
}
