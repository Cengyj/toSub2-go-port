package inventory

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"tosub2-go-port/internal/protocol"
)

func validTarget(target, instance string) bool {
	u, err := url.Parse(instance)
	return (target == "sub2api" || target == "cpa") && err == nil && u.Hostname() != "" &&
		(u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}
func validClaim(target, instance string, version, policy int64, opID string) bool {
	return validTarget(target, instance) && version >= 1 && policy >= 0 && operationPattern.MatchString(opID)
}
func eligible(i Item, target string, allowRefresh bool) bool {
	return i.RemovalRequestedAt.IsZero() && (i.State == "available" || allowRefresh && i.State == "needs_update" && i.Code != "refresh_rejected") &&
		(!i.ScopedReferences || i.UseTargetSettings) && slices.Contains(i.Compatible, target)
}

// CanPlan uses the public projection. Claim rechecks the revision, expiry and
// protected material while holding the item's lease before granting ownership.
func (i Item) CanPlan(target string, allowRefresh bool, now time.Time) bool {
	return eligible(i, target, allowRefresh) && i.UserID != "" &&
		(allowRefresh || i.ExpiresAt.IsZero() || now.Before(i.ExpiresAt))
}

func (i *Item) queueTime() time.Time {
	if i.LastClaimAt.After(i.EnabledAt) {
		return i.LastClaimAt
	}
	return i.EnabledAt
}

// CompareCandidates is the automatic queue order used by both planning and
// claiming. A previously attempted identity yields to older untried entries.
func CompareCandidates(a, b Item) int { return a.CompareCandidate(&b) }

// CompareCandidate orders pointers without copying the two public projections
// for every comparison in a large planning or claim queue.
func (a *Item) CompareCandidate(b *Item) int {
	if order := a.queueTime().Compare(b.queueTime()); order != 0 {
		return order
	}
	if order := a.ImportedAt.Compare(b.ImportedAt); order != 0 {
		return order
	}
	return strings.Compare(a.ID, b.ID)
}

// ClaimCandidate claims one public snapshot selected by the policy planner.
// Revision and material generation are checked under the same item lease as
// the automatic queue and protected-material checks. Unlike ClaimSelected,
// this never grants manual permission to use paused or previously sent stock.
func (r *Repository) ClaimCandidate(ctx context.Context, target, instance string, version, policy int64, opID string, candidate Item, allowRefresh bool) (Item, error) {
	if !validClaim(target, instance, version, policy, opID) || !validID(candidate.ID) || candidate.Revision < 1 || candidate.Generation < 1 {
		return Item{}, ErrInvalid
	}
	if !r.Available() {
		return Item{}, ErrUnavailable
	}
	return r.claimOne(ctx, Selection{ID: candidate.ID}, target, instance, version, policy, opID, allowRefresh, &candidate)
}

// Claim revalidates a candidate under its per-identity OS lease. No target
// can win a second claim. Scanning and material reads run outside shared
// inventory locks so other accounts can proceed independently.
func (r *Repository) Claim(ctx context.Context, target, instance string, version, policy int64, opID string, allowRefresh ...bool) (Item, error) {
	if !validClaim(target, instance, version, policy, opID) {
		return Item{}, ErrInvalid
	}
	if !r.Available() {
		return Item{}, ErrUnavailable
	}
	refresh := len(allowRefresh) > 0 && allowRefresh[0]
	all, err := r.scanRecords(ctx)
	if err != nil {
		return Item{}, err
	}
	queue := all[:0]
	for _, row := range all {
		if eligible(row.Item, target, refresh) {
			queue = append(queue, row)
		}
	}
	slices.SortFunc(queue, func(a, b *record) int { return a.Item.CompareCandidate(&b.Item) })
	busy := false
	for _, row := range queue {
		item, err := r.claimOne(ctx, Selection{ID: row.Item.ID}, target, instance, version, policy, opID, refresh, nil)
		if errors.Is(err, ErrConflict) {
			busy = true
			continue
		}
		if errors.Is(err, ErrEmpty) {
			continue
		}
		return item, err
	}
	if busy {
		return Item{}, ErrConflict
	}
	return Item{}, ErrEmpty
}

// SelectionError is a public, token-free reason a particular selection cannot
// be claimed. A stale selection must be reviewed against the new revision.
type SelectionError string

func (e SelectionError) Error() string { return string(e) }

func queueState(state string) bool {
	switch state {
	case "pending", "paused", "available", "needs_update":
		return true
	}
	return false
}

func manualClaimable(state string) bool {
	switch state {
	case "pending", "paused", "available", "accepted", "verified", "quota_pending", "existing", "deleted", "upload_unknown", "delete_unknown", "quarantined":
		return true
	}
	return false
}

// ActionsForLocalMaterial describes local commands without opening the protected
// file. Each command still checks the selected revision and the material it uses.
func (i Item) ActionsForLocalMaterial() LocalActions {
	if !i.RemovedAt.IsZero() {
		return LocalActions{}
	}
	if !i.RemovalRequestedAt.IsZero() {
		return LocalActions{Remove: true}
	}
	a := LocalActions{Download: true, Remove: true, Activate: queueState(i.State), Upload: manualClaimable(i.State)}
	switch i.State {
	case "refreshing":
		a.CurrentUnconfirmed = true
		fallthrough
	case "claimed", "dispatching", "deleting":
		a.Remove, a.RemoveReason = false, "REMOVAL_BUSY"
	case "accepted", "verified", "quota_pending", "existing", "deleted", "upload_unknown", "delete_unknown":
		a.RepeatUpload = true
	case "refresh_unknown", "refresh_save_pending":
		a.CurrentUnconfirmed = true
	case "quarantined":
		a.CurrentUnconfirmed = i.Code == "LEGACY_REFRESH_INTENT" || i.Code == "IDENTITY_CONFLICT"
		a.RepeatUpload = i.Code == "LEGACY_UPLOAD_INTENT" || i.Binding != "" || i.RemoteID != ""
	}
	switch i.State {
	case "save_pending":
		a.Recover = true
	case "claimed", "refreshing", "refresh_unknown", "refresh_save_pending", "dispatching", "upload_unknown", "deleting", "delete_unknown":
		a.Recover = i.OperationID != "" && (i.Target == "cpa" || i.Target == "sub2api")
	}
	return a
}

// ClaimSelected checks exactly one user-selected revision. Permission to use
// target settings for this upload does not activate the automatic queue.
func (r *Repository) ClaimSelected(ctx context.Context, target, instance string, version, policy int64, opID string, selection Selection) (Item, error) {
	if !validClaim(target, instance, version, policy, opID) || !selection.valid() {
		return Item{}, ErrInvalid
	}
	if !r.Available() {
		return Item{}, ErrUnavailable
	}
	return r.claimOne(ctx, selection, target, instance, version, policy, opID, false, nil)
}

func (r *Repository) claimOne(ctx context.Context, selection Selection, target, instance string, version, policy int64, opID string, refresh bool, candidate *Item) (Item, error) {
	release, err := r.lock("item/" + selection.ID)
	if err != nil {
		return Item{}, err
	}
	defer release()
	rec, err := r.load(ctx, selection.ID)
	if err != nil {
		return Item{}, err
	}
	i := &rec.Item
	if candidate != nil && (i.Revision != candidate.Revision || i.Generation != candidate.Generation) {
		return *i, ErrConflict
	}
	manual := selection.Revision > 0
	if manual {
		switch {
		case i.Revision != selection.Revision:
			return *i, SelectionError("revision_conflict")
		case !selection.matchesState(i.State) || !i.ActionsForLocalMaterial().Upload:
			return *i, SelectionError("state_conflict")
		case !slices.Contains(i.Compatible, target):
			return *i, SelectionError("target_incompatible")
		case i.ScopedReferences && !i.UseTargetSettings && !selection.UseTargetSettings:
			return *i, SelectionError("source_mapping_required")
		}
	} else if !eligible(*i, target, refresh) {
		return Item{}, ErrEmpty
	}
	reject := func(state, code string, reason error) (Item, error) {
		saved, err := r.save(ctx, rec, state, code)
		if err != nil {
			return Item{}, err
		}
		if manual || candidate != nil {
			return saved, reason
		}
		return Item{}, ErrEmpty
	}
	if !refresh && !i.ExpiresAt.IsZero() && !r.clock().Before(i.ExpiresAt) {
		// needs_update belongs to the enabled automatic refresh queue.
		if manual && i.State != "available" {
			return *i, SelectionError("authorization_expired")
		}
		return reject("needs_update", "authorization_expired", SelectionError("authorization_expired"))
	}
	if i.UserID == "" {
		return reject("quarantined", "USER_IDENTITY_UNKNOWN", SelectionError("user_identity_unknown"))
	}
	material, err := r.currentMaterial(ctx, rec)
	if errors.Is(err, ErrConflict) {
		return reject("quarantined", "IDENTITY_CONFLICT", SelectionError("identity_conflict"))
	}
	var blocked string
	if err == nil {
		blocked, err = r.priorMaterialUse(ctx, *i, material)
	}
	if err != nil {
		if errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
			return Item{}, err
		}
		return reject("quarantined", err.Error(), err)
	}
	if blocked != "" && !(manual && (blocked == "LEGACY_UPLOAD_INTENT" || blocked == "LEGACY_UPLOAD_SAVED")) {
		return reject("quarantined", blocked, SelectionError(strings.ToLower(blocked)))
	}
	if manual {
		// Older binaries must not recover an unfinished manual claim to
		// their automatic queue. Only this intermediate state needs schema 2.
		rec.Schema = 2
		rec.ManualClaimFrom = i.State
	}
	// Binding and digest identify a single request. The previous operation
	// remains in History and its receipt file throughout a manual resubmission.
	if n := len(i.History); n > 0 && !i.UploadedAt.IsZero() {
		i.History[n-1].UploadedAt, i.History[n-1].UploadTimeSource = i.UploadedAt, i.UploadTimeSource
	}
	i.UploadedAt, i.UploadTimeSource = time.Time{}, ""
	i.Binding, i.Digest, i.RemoteID = "", "", ""
	i.CleanupOperationID, i.CleanupConfigVersion, i.CleanupPolicyVersion = "", 0, 0
	i.Target, i.Instance, i.OperationID, i.ConfigVersion, i.PolicyVersion = target, instance, opID, version, policy
	return r.save(ctx, rec, "claimed", "CLAIMED")
}

var transitions = map[string][]string{
	"claimed":        {"available", "paused", "quarantined", "existing", "needs_update", "refreshing", "dispatching"},
	"refreshing":     {"refresh_unknown", "needs_update", "quarantined"},
	"dispatching":    {"available", "accepted", "upload_unknown", "quarantined"},
	"upload_unknown": {"accepted", "quarantined"},
	"accepted":       {"verified", "quota_pending", "deleting", "quarantined"},
	"quota_pending":  {"verified", "deleting", "quarantined"},
	"verified":       {"quota_pending", "deleting", "quarantined"},
	"deleting":       {"accepted", "quota_pending", "verified", "delete_unknown", "deleted", "quarantined"},
	"delete_unknown": {"deleted", "quarantined"},
}

func validReference(value string) bool {
	return len(value) <= 512 && strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) < 0
}

type receipt struct {
	Schema               int       `json:"schema"`
	ConfirmedAt          time.Time `json:"confirmedAt,omitzero"`
	ID                   string    `json:"id"`
	Operation            string    `json:"operation"`
	MaterialVersion      int64     `json:"materialVersion"`
	Target               string    `json:"target"`
	Instance             string    `json:"instance"`
	ConfigVersion        int64     `json:"configVersion"`
	PolicyVersion        int64     `json:"policyVersion"`
	Binding              string    `json:"binding"`
	Digest               string    `json:"digest"`
	CleanupOperation     string    `json:"cleanupOperation,omitempty"`
	CleanupConfigVersion int64     `json:"cleanupConfigVersion,omitempty"`
	CleanupPolicyVersion int64     `json:"cleanupPolicyVersion,omitempty"`
	Update               Update    `json:"update"`
}

func (r *Repository) receiptPath(i Item, state string) string {
	return filepath.Join(r.root, "receipts", i.ID, hashParts(i.OperationID, state, i.CleanupOperationID)+".json")
}
func matchesReceipt(i Item, ev receipt) bool {
	return matchesReceiptEvent(i.ID, i.event(time.Time{}, i.State, i.Code), ev)
}

func matchesReceiptEvent(id string, i Event, ev receipt) bool {
	return ev.Schema == 1 && id == ev.ID && i.OperationID == ev.Operation && i.Generation == ev.MaterialVersion &&
		i.Target == ev.Target && i.Instance == ev.Instance && i.ConfigVersion == ev.ConfigVersion && i.PolicyVersion == ev.PolicyVersion &&
		i.Digest == ev.Digest && i.Binding == ev.Binding && i.CleanupOperationID == ev.CleanupOperation &&
		i.CleanupConfigVersion == ev.CleanupConfigVersion && i.CleanupPolicyVersion == ev.CleanupPolicyVersion
}

// The response and the public projection are separate durable commits.
// Confirm the original operation and directory entry before reporting or
// applying any outcome, including a rejection which releases the claim.
func (r *Repository) readOutcome(ctx context.Context, id string, event Event, state string) (receipt, error) {
	path := r.receiptPath(Item{ID: id, OperationID: event.OperationID, CleanupOperationID: event.CleanupOperationID}, state)
	var ev receipt
	if _, err := r.readRecord(ctx, path, &ev); err != nil {
		return receipt{}, err
	}
	if ev.Update.State != state || !matchesReceiptEvent(id, event, ev) || !validReceiptUpdate(event, ev.Update) ||
		!ev.ConfirmedAt.IsZero() && (state != "accepted" || event.CleanupOperationID != "") {
		return receipt{}, ErrConflict
	}
	if err := r.syncDirectory(filepath.Dir(path)); err != nil {
		return receipt{}, ErrUncertain
	}
	return ev, nil
}

func (i Item) needsReceipt(next string) bool {
	switch i.State {
	case "dispatching":
		return next == "accepted" || next == "available"
	case "upload_unknown":
		return next == "accepted"
	case "deleting", "delete_unknown":
		return next == "deleted"
	}
	return false
}

// Remote responses belong to an operation. A concurrent local reader can
// hold the item lease, so protect receipt publication separately from the
// projection. A competing confirmation must agree with the first receipt.
func (r *Repository) publishReceipt(ctx context.Context, i Item, u Update) (receipt, error) {
	event := i.event(time.Time{}, i.State, i.Code)
	if !validReceiptUpdate(event, u) {
		return receipt{}, ErrInvalid
	}
	unlock, err := r.lock("receipt/" + i.ID + "/" + i.OperationID)
	if err != nil {
		return receipt{}, err
	}
	defer unlock()
	cleanup := i.CleanupOperationID != ""
	if cleanup {
		// The direct rejection path commits just the item under this lease.
		// A delayed success must not follow an already committed rejection.
		current, err := r.load(ctx, i.ID)
		if err != nil {
			return receipt{}, err
		}
		live := current.Item
		if live.State != "deleting" && live.State != "delete_unknown" ||
			!sameIntentIdentity(event, live.event(time.Time{}, live.State, live.Code)) {
			return receipt{}, ErrConflict
		}
		i = live
	}
	ev, origin, err := r.pendingReceipt(ctx, &i, event)
	if cleanup && u.State != "deleted" && errors.Is(err, ErrNotFound) && u.State != origin.State {
		return receipt{}, ErrConflict
	}
	if err == nil {
		if ev.Update.State != u.State || ev.Update.RemoteID != u.RemoteID || (u.State == "available" || cleanup && u.State != "deleted") && ev.Update.Code != u.Code {
			return receipt{}, ErrConflict
		}
		return ev, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return receipt{}, err
	}
	ev = receipt{
		Schema: 1, ID: i.ID, Operation: i.OperationID, MaterialVersion: i.Generation, Target: i.Target, Instance: i.Instance,
		ConfigVersion: i.ConfigVersion, PolicyVersion: i.PolicyVersion, Binding: i.Binding, Digest: i.Digest,
		CleanupOperation: i.CleanupOperationID, CleanupConfigVersion: i.CleanupConfigVersion, CleanupPolicyVersion: i.CleanupPolicyVersion, Update: u,
	}
	if u.State == "accepted" && !cleanup {
		ev.ConfirmedAt = r.clock()
	}
	if err := r.writeRecord(ctx, r.receiptPath(i, u.State), ev); err != nil {
		return receipt{}, ErrUncertain
	}
	return ev, nil
}

func (r *Repository) Transition(ctx context.Context, id, opID string, u Update) (Item, error) {
	if !validID(id) || !operationPattern.MatchString(opID) || !operationPattern.MatchString(u.Code) || !validReference(u.RemoteID) || !validReference(u.Binding) ||
		u.Digest != "" && !validID(u.Digest) || u.CleanupOperationID != "" && !operationPattern.MatchString(u.CleanupOperationID) {
		return Item{}, ErrInvalid
	}
	// Commit evidence for the live intent before taking the projection
	// lease. For ordinary local updates nothing has to precede that lease.
	if u.State == "accepted" || u.State == "deleted" || u.State == "available" {
		rec, err := r.load(ctx, id)
		if err != nil {
			return Item{}, err
		}
		i := rec.Item
		if i.OperationID != opID || !i.RemovalRequestedAt.IsZero() {
			return Item{}, ErrConflict
		}
		if i.needsReceipt(u.State) {
			if _, err := r.publishReceipt(ctx, i, u); err != nil {
				return Item{}, err
			}
			return r.RecoverReceipt(ctx, id, opID)
		}
	}
	release, err := r.lock("item/" + id)
	if err != nil {
		return Item{}, err
	}
	defer release()
	rec, err := r.load(ctx, id)
	if err != nil {
		return Item{}, err
	}
	i := &rec.Item
	qualityEvent := i.State == "claimed" && u.State == "claimed" && slices.Contains([]string{"quality_probe_started", "quality_probe_blocked", "quality_probe_passed", "quality_probe_failed_allowed", "quality_probe_degraded_allowed"}, u.Code) && u.Digest == "" && u.Binding == "" && u.RemoteID == "" && u.CleanupOperationID == ""
	if !i.RemovalRequestedAt.IsZero() || i.OperationID != opID || i.needsReceipt(u.State) || !qualityEvent && !slices.Contains(transitions[i.State], u.State) {
		return Item{}, ErrConflict
	}
	if i.State == "deleting" && (u.State == "accepted" || u.State == "quota_pending" || u.State == "verified") {
		// The original upload owns its acceptance file and confirmation time.
		// Exclude competing cleanup receipts while restoring it in the journal.
		event := i.event(time.Time{}, i.State, i.Code)
		if !validReceiptUpdate(event, u) {
			return Item{}, ErrInvalid
		}
		unlock, err := r.lock("receipt/" + id + "/" + opID)
		if err != nil {
			return Item{}, err
		}
		defer unlock()
		ev, origin, err := r.pendingReceipt(ctx, i, event)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return Item{}, err
		}
		if origin.State != u.State || err == nil && ev.Update != u {
			return Item{}, ErrConflict
		}
		return r.restoreCleanup(ctx, rec, origin, u)
	}
	if rec.ManualClaimFrom != "" && u.State == "refreshing" {
		return Item{}, ErrConflict
	}
	if u.State == "available" || rec.ManualClaimFrom != "" && (u.State == "paused" || u.State == "needs_update") {
		if origin := i.UploadAttempt(opID).origin; origin.State != "" {
			return r.releaseClaim(ctx, rec, origin, u)
		}
		return Item{}, ErrConflict
	}
	if rec.ManualClaimFrom != "" && u.State != "claimed" {
		// A dispatching operation can recover its origin from the immutable
		// claim event. Its binding belongs exclusively to this operation.
		rec.ManualClaimFrom, rec.Schema = "", 1
	}
	if u.Binding != "" && i.Binding != "" && u.Binding != i.Binding || u.RemoteID != "" && i.RemoteID != "" && u.RemoteID != i.RemoteID || u.Digest != "" && i.Digest != "" && u.Digest != i.Digest {
		return Item{}, ErrConflict
	}
	if u.State == "dispatching" && (u.Digest == "" || u.Binding == "") {
		return Item{}, ErrInvalid
	}
	if u.State == "deleting" && (u.CleanupOperationID == "" || i.Binding == "" || i.RemoteID == "" || u.CleanupConfigVersion < 1 || u.CleanupPolicyVersion < 1) {
		return Item{}, ErrInvalid
	}
	if u.CleanupOperationID != "" || u.CleanupConfigVersion != 0 || u.CleanupPolicyVersion != 0 {
		if u.State != "deleting" {
			return Item{}, ErrInvalid
		}
		i.CleanupOperationID = u.CleanupOperationID
		i.CleanupConfigVersion, i.CleanupPolicyVersion = u.CleanupConfigVersion, u.CleanupPolicyVersion
	}
	return r.apply(ctx, rec, u)
}

func (r *Repository) restoreCleanup(ctx context.Context, rec record, origin Event, u Update) (Item, error) {
	// A historical intent can still be queried after a later claim or
	// reimport. Only the uninterrupted deletion can restore its prior state.
	if _, ok := cleanupOrigin(rec.Item); !ok {
		return Item{}, ErrConflict
	}
	i := &rec.Item
	i.CleanupOperationID, i.CleanupConfigVersion, i.CleanupPolicyVersion = origin.CleanupOperationID, origin.CleanupConfigVersion, origin.CleanupPolicyVersion
	return r.save(ctx, rec, u.State, u.Code)
}

func (r *Repository) applyReceipt(ctx context.Context, rec record, ev receipt, origin Event) (Item, error) {
	if ev.CleanupOperation != "" && ev.Update.State != "deleted" {
		return r.restoreCleanup(ctx, rec, origin, ev.Update)
	}
	if ev.Update.State == "available" {
		if rec.Item.State == "upload_unknown" && queueState(origin.State) {
			// Keep the response under its intent identity before restoring a
			// queue entry whose binding is intentionally empty.
			rec.Item.History = append(rec.Item.History, rec.Item.event(r.clock(), "upload_failed", ev.Update.Code))
		}
		return r.releaseClaim(ctx, rec, origin, ev.Update)
	}
	if ev.Update.State == "accepted" {
		var fallback time.Time
		if ev.ConfirmedAt.IsZero() {
			// A legacy receipt proves acceptance but has no response timestamp.
			fallback = r.clock()
		}
		rec.Item.UploadedAt, rec.Item.UploadTimeSource = ev.uploadClock(fallback)
	}
	return r.apply(ctx, rec, ev.Update)
}

func (r *Repository) apply(ctx context.Context, rec record, u Update) (Item, error) {
	i := &rec.Item
	if u.RemoteID != "" {
		i.RemoteID = u.RemoteID
	}
	if u.Binding != "" {
		i.Binding = u.Binding
	}
	if u.Digest != "" {
		i.Digest = u.Digest
	}
	return r.save(ctx, rec, u.State, u.Code)
}

// ReadUploadAttempt reads only local journal and receipt files. The outcome
// file is committed before the item projection and may be the only copy after
// a crash. Match the operation's original intent even if a later operation
// owns the current item or its local material has since been removed.
func (r *Repository) ReadUploadAttempt(ctx context.Context, id, operation string) (UploadAttempt, error) {
	return r.readUploadAttempt(ctx, id, operation, nil)
}

// ReadUploadCheckpoint reads the same durable attempt as ReadUploadAttempt.
// A later health check does not belong to an older run. A recorded health
// label needs an event from this exact binding. With no recorded label,
// reconstruct only the original acceptance, not today's health.
func (r *Repository) ReadUploadCheckpoint(ctx context.Context, id, operation string, prior Update) (UploadAttempt, error) {
	return r.readUploadAttempt(ctx, id, operation, &prior)
}

func (r *Repository) readUploadAttempt(ctx context.Context, id, operation string, prior *Update) (UploadAttempt, error) {
	if !operationPattern.MatchString(operation) {
		return UploadAttempt{}, ErrInvalid
	}
	rec, err := r.readItem(ctx, id)
	if err != nil {
		return UploadAttempt{}, err
	}
	attempt := rec.Item.UploadAttempt(operation)
	event := attempt.Result
	if rec.Item.OperationID == operation && (rec.Item.State == "dispatching" || rec.Item.State == "upload_unknown") && event.State != rec.Item.State {
		return UploadAttempt{}, ErrConflict
	}
	if err := r.syncDirectory(filepath.Dir(r.itemPath(id))); err != nil {
		return UploadAttempt{}, ErrUncertain
	}
	if event.State != "dispatching" && event.State != "upload_unknown" {
		// The run may have crashed after committing the item. Validate its
		// original acceptance without re-reading a now historical file.
		if attempt.Intent && event.State == "accepted" && !validReceiptUpdate(event, Update{State: event.State, Code: event.Code, RemoteID: event.RemoteID}) {
			return UploadAttempt{}, ErrConflict
		}
		if prior != nil && attempt.Intent && event.Target == "cpa" && (event.State == "verified" || event.State == "quota_pending") {
			health, ok := checkpointHealth(rec.Item.History, event, *prior)
			if !ok {
				return UploadAttempt{}, ErrConflict
			}
			attempt.Result = health
		}
		return attempt, nil
	}
	ev, _, err := r.pendingReceipt(ctx, &rec.Item, event)
	if errors.Is(err, ErrNotFound) {
		return attempt, nil
	} else if err != nil {
		return UploadAttempt{}, err
	}
	attempt.Result.State, attempt.Result.Code = ev.Update.State, ev.Update.Code
	if ev.Update.State == "available" {
		attempt.Result.State = "upload_failed"
	} else {
		attempt.Result.RemoteID = ev.Update.RemoteID
		attempt.Result.UploadedAt, attempt.Result.UploadTimeSource = ev.uploadClock(time.Time{})
	}
	return attempt, nil
}

// A projected label can never select an intent, a refusal, or a later
// cleanup result. A different binding is a different delivery.
func checkpointHealth(history []Event, current Event, prior Update) (Event, bool) {
	for n := range history {
		e := &history[n]
		if e.CleanupOperationID != "" || !sameUploadIdentity(*e, current) {
			continue
		}
		switch e.State {
		case "accepted":
			if !validReceiptUpdate(*e, Update{State: e.State, Code: e.Code, RemoteID: e.RemoteID}) {
				continue
			}
			if prior == (Update{}) {
				return *e, true
			}
		case "verified", "quota_pending":
			if e.State == "verified" && e.Code != "remote_verified" || e.State == "quota_pending" && e.Code != "remote_quota_pending" {
				continue
			}
		default:
			continue
		}
		if prior.State == e.State && prior.Code == e.Code && prior.RemoteID == e.RemoteID {
			return *e, true
		}
	}
	// A mismatched historical label cannot override the independently
	// proven current result. An unreadable original acceptance stays open.
	return current, prior != (Update{})
}

// ReadCleanupAttempt reads the original deletion's journal and success receipt
// without modifying the current item. A negative acknowledgement returns the
// restored upload state and rejection code with the original cleanup identity.
// A later upload or local removal cannot replace this operation's evidence.
func (r *Repository) ReadCleanupAttempt(ctx context.Context, id, operation string) (Event, error) {
	if !operationPattern.MatchString(operation) {
		return Event{}, ErrInvalid
	}
	rec, err := r.load(ctx, id)
	if err != nil {
		return Event{}, err
	}
	var result Event
	for n, event := range rec.Item.History {
		if event.CleanupOperationID != operation {
			continue
		}
		switch event.State {
		case "deleting", "delete_unknown", "deleted":
			result = event
		}
		if result.State == "deleted" {
			break
		}
		if event.State == "deleting" && n > 0 {
			restored := false
			for _, next := range rec.Item.History[n+1:] {
				if next.State == "delete_unknown" && sameIntentIdentity(event, next) {
					continue
				}
				if restoredCleanup(event, rec.Item.History[n-1], next) {
					// Only this intent's matching unknown entries may separate
					// the deletion from its conclusive restoration.
					result.State, result.Code, result.At = next.State, next.Code, next.At
					restored = true
				}
				break
			}
			if restored {
				break
			}
		}
	}
	if rec.Item.CleanupOperationID == operation && (rec.Item.State == "deleting" || rec.Item.State == "delete_unknown") && result.State != rec.Item.State {
		return Event{}, ErrConflict
	}
	if err := r.syncDirectory(filepath.Dir(r.itemPath(id))); err != nil {
		return Event{}, ErrUncertain
	}
	if result.State != "deleting" && result.State != "delete_unknown" {
		if result.State != "" && !validReceiptUpdate(result, Update{State: result.State, Code: result.Code}) {
			return Event{}, ErrConflict
		}
		return result, nil
	}
	ev, _, err := r.pendingReceipt(ctx, &rec.Item, result)
	if errors.Is(err, ErrNotFound) {
		return result, nil
	} else if err != nil {
		return Event{}, err
	}
	result.State, result.Code = ev.Update.State, ev.Update.Code
	return result, nil
}

func restoredCleanup(intent, prior, next Event) bool {
	if next.State != prior.State || next.State != "accepted" && next.State != "quota_pending" && next.State != "verified" ||
		next.CleanupOperationID != prior.CleanupOperationID || next.CleanupConfigVersion != prior.CleanupConfigVersion || next.CleanupPolicyVersion != prior.CleanupPolicyVersion {
		return false
	}
	for _, event := range []Event{prior, next} {
		if !sameUploadIdentity(event, intent) {
			return false
		}
	}
	return true
}

// RecoverReceipt commits a saved upload or deletion receipt locally. An absent
// receipt leaves the intent in quarantine for independent remote observation.
func (r *Repository) RecoverReceipt(ctx context.Context, id, opID string) (Item, error) {
	if !validID(id) || !operationPattern.MatchString(opID) {
		return Item{}, ErrInvalid
	}
	release, err := r.lock("item/" + id)
	if err != nil {
		return Item{}, err
	}
	defer release()
	rec, err := r.load(ctx, id)
	if err != nil {
		return Item{}, err
	}
	i := rec.Item
	if i.OperationID != opID || !i.RemovalRequestedAt.IsZero() {
		return Item{}, ErrConflict
	}
	ev, origin, err := r.pendingReceipt(ctx, &i, i.event(time.Time{}, i.State, i.Code))
	if err != nil {
		return Item{}, err
	}
	return r.applyReceipt(ctx, rec, ev, origin)
}

// Sub2API's Codex importer can fall back to the workspace for a refreshable
// grant. Two known, different members of a shared workspace never match at
// that step. Exact token aliases are checked separately by StartLegacyUpload.
func (r *Repository) HasScopedImportConflict(ctx context.Context, instance, workspace, user string) (bool, error) {
	if r == nil || workspace == "" {
		return false, nil
	}
	hasBinding := func(i Item) bool {
		for range i.TargetUses("sub2api", instance, false) {
			return true
		}
		return false
	}

	if user != "" {
		// Claim requires a known user and workspace. Every live inventory
		// binding for this member therefore has this stable ID.
		record, err := r.load(ctx, IdentityID(protocol.DefaultCodexClientID, user, workspace, ""))
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return hasBinding(record.Item), err
	}
	// Without a member ID the upstream importer may update any member in the
	// same workspace. Only this fallback needs to visit other projections.
	rows, err := r.scanRecords(ctx)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.Item.Workspace == workspace && hasBinding(row.Item) {
			return true, nil
		}
	}
	return false, nil
}

// Owned checks local historical ownership before an older workflow mutates a
// target resource. Claims that may have reached the wire and ambiguous bindings
// block same-email actions as well. Merely importing a grant adds no ownership.
func (r *Repository) Owned(ctx context.Context, email, target, instance string, remoteIDs ...string) (bool, error) {
	rows, err := r.scanRecords(ctx)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		i := &row.Item
		sameEmail := email != "" && strings.EqualFold(email, i.Email)
		if !sameEmail && len(remoteIDs) == 0 {
			continue
		}
		for event := range i.TargetUses(target, instance, true) {
			if sameEmail || event.RemoteID != "" && slices.Contains(remoteIDs, event.RemoteID) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (r *Repository) releaseClaim(ctx context.Context, rec record, origin Event, u Update) (Item, error) {
	i := &rec.Item
	rec.ManualClaimFrom, rec.Schema = "", 1
	state := u.State
	if u.State == "available" || origin.State != "available" {
		state = origin.State
		// A refresh may have replaced an expired grant during this claim.
		if state == "needs_update" && origin.Generation < i.Generation {
			state = "available"
		}
	}
	if !queueState(origin.State) {
		// Record the failed attempt under its own operation, then restore the
		// prior binding for observations and remote cleanup.
		i.History = append(i.History, i.event(r.clock(), "upload_failed", u.Code))
		i.Target, i.Instance, i.OperationID = origin.Target, origin.Instance, origin.OperationID
		i.UploadedAt, i.UploadTimeSource = origin.UploadedAt, origin.UploadTimeSource
		i.ConfigVersion, i.PolicyVersion = origin.ConfigVersion, origin.PolicyVersion
		i.CleanupOperationID, i.CleanupConfigVersion, i.CleanupPolicyVersion = origin.CleanupOperationID, origin.CleanupConfigVersion, origin.CleanupPolicyVersion
	}
	i.Binding, i.Digest, i.RemoteID = origin.Binding, origin.Digest, origin.RemoteID
	if !queueState(origin.State) {
		return r.save(ctx, rec, state, origin.Code)
	}
	return r.save(ctx, rec, state, u.Code)
}

// Earlier releases used the same quarantine codes for upload and cleanup.
// Restore only an identified upload, and give a matching success receipt
// precedence over the legacy error. Ambiguous events keep their original state.
func (r *Repository) restoreRejectedUpload(ctx context.Context, rec *record) {
	i := &rec.Item
	if !validClaim(i.Target, i.Instance, i.ConfigVersion, i.PolicyVersion, i.OperationID) || i.CleanupOperationID != "" {
		return
	}
	events := i.History
	if len(events) < 2 {
		return
	}
	last, previous := events[len(events)-1], events[len(events)-2]
	current := i.event(last.At, i.State, i.Code)
	if last.Code != i.Code || last.State != "quarantined" || previous.State != "dispatching" || previous.Code != "upload_intent" ||
		!sameIntentIdentity(last, current) || !sameIntentIdentity(previous, current) {
		return
	}
	ev, origin, err := r.pendingReceipt(ctx, i, previous)
	if !queueState(origin.State) || origin.Generation != i.Generation || origin.Binding != "" || origin.RemoteID != "" {
		return
	}
	switch {
	case err == nil && ev.Update.State == "accepted":
		i.State, i.Code, i.RemoteID = "accepted", ev.Update.Code, ev.Update.RemoteID
		i.UploadedAt, i.UploadTimeSource = ev.uploadClock(last.At)
	case errors.Is(err, ErrNotFound), err == nil && ev.Update.State == "available" && ev.Update.Code == i.Code:
		i.State = origin.State
		i.Binding, i.Digest, i.RemoteID = "", "", ""
	default:
		return
	}
	restored := i.event(last.At, i.State, i.Code)
	restored.UploadedAt, restored.UploadTimeSource = i.UploadedAt, i.UploadTimeSource
	i.History = append(i.History, restored)
}
