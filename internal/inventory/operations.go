package inventory

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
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

func (i Item) queueTime() time.Time {
	if i.LastClaimAt.After(i.EnabledAt) {
		return i.LastClaimAt
	}
	return i.EnabledAt
}

// Claim revalidates a candidate under its per-identity OS lease. No target
// can win a second claim. Scanning and keychain access run outside shared
// inventory locks. Other accounts may proceed while a keychain is busy.
func (r *Repository) Claim(ctx context.Context, target, instance string, version, policy int64, opID string, allowRefresh ...bool) (Item, error) {
	if !validClaim(target, instance, version, policy, opID) {
		return Item{}, ErrInvalid
	}
	if !r.Available() {
		return Item{}, ErrUnavailable
	}
	refresh := len(allowRefresh) > 0 && allowRefresh[0]
	all, err := r.scan(ctx)
	if err != nil {
		return Item{}, err
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		queuedA, queuedB := a.queueTime(), b.queueTime()
		if queuedA.Equal(queuedB) {
			if a.ImportedAt.Equal(b.ImportedAt) {
				return a.ID < b.ID
			}
			return a.ImportedAt.Before(b.ImportedAt)
		}
		return queuedA.Before(queuedB)
	})
	busy := false
	for _, i := range all {
		if !eligible(i, target, refresh) {
			continue
		}
		item, err := r.claimOne(ctx, Selection{ID: i.ID}, target, instance, version, policy, opID, refresh)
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

func manualClaimable(state string) bool {
	return state == "pending" || state == "paused" || state == "available"
}

// ClaimSelected checks exactly one user-selected revision. Permission to use
// target settings for this upload does not activate the automatic queue.
func (r *Repository) ClaimSelected(ctx context.Context, target, instance string, version, policy int64, opID string, selection Selection) (Item, error) {
	if !validClaim(target, instance, version, policy, opID) || !validID(selection.ID) || selection.Revision < 1 {
		return Item{}, ErrInvalid
	}
	if !r.Available() {
		return Item{}, ErrUnavailable
	}
	return r.claimOne(ctx, selection, target, instance, version, policy, opID, false)
}

func (r *Repository) claimOne(ctx context.Context, selection Selection, target, instance string, version, policy int64, opID string, refresh bool) (Item, error) {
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
	manual := selection.Revision > 0
	if manual {
		switch {
		case i.Revision != selection.Revision:
			return *i, SelectionError("revision_conflict")
		case !i.RemovalRequestedAt.IsZero():
			return *i, SelectionError("state_conflict")
		case !manualClaimable(i.State):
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
		if manual {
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
	material, err := r.readMaterial(ctx, i.ID, i.Generation, rec.MaterialOp)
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
	if blocked != "" {
		return reject("quarantined", blocked, SelectionError(strings.ToLower(blocked)))
	}
	if manual {
		// Older binaries must not recover an unfinished manual claim to
		// their automatic queue. Only this intermediate state needs schema 2.
		rec.Schema = 2
		rec.ManualClaimFrom = i.State
	}
	i.Target, i.Instance, i.OperationID, i.ConfigVersion, i.PolicyVersion = target, instance, opID, version, policy
	return r.save(ctx, rec, "claimed", "CLAIMED")
}

var transitions = map[string][]string{
	"claimed":        {"available", "paused", "quarantined", "existing", "needs_update", "refreshing", "dispatching"},
	"refreshing":     {"refresh_unknown", "needs_update", "quarantined"},
	"dispatching":    {"accepted", "upload_unknown", "quarantined"},
	"upload_unknown": {"accepted", "quarantined"},
	"accepted":       {"verified", "quota_pending", "deleting", "quarantined"},
	"quota_pending":  {"verified", "deleting", "quarantined"},
	"verified":       {"quota_pending", "deleting", "quarantined"},
	"deleting":       {"delete_unknown", "deleted", "quarantined"},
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
	return ev.Schema == 1 && i.ID == ev.ID && i.OperationID == ev.Operation && i.Generation == ev.MaterialVersion &&
		i.Target == ev.Target && i.Instance == ev.Instance && i.ConfigVersion == ev.ConfigVersion && i.PolicyVersion == ev.PolicyVersion &&
		i.Digest == ev.Digest && i.Binding == ev.Binding && i.CleanupOperationID == ev.CleanupOperation &&
		i.CleanupConfigVersion == ev.CleanupConfigVersion && i.CleanupPolicyVersion == ev.CleanupPolicyVersion
}
func (r *Repository) Transition(ctx context.Context, id, opID string, u Update) (Item, error) {
	if !validID(id) || !operationPattern.MatchString(opID) || !operationPattern.MatchString(u.Code) || !validReference(u.RemoteID) || !validReference(u.Binding) ||
		u.Digest != "" && !validID(u.Digest) || u.CleanupOperationID != "" && !operationPattern.MatchString(u.CleanupOperationID) {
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
	i := &rec.Item
	qualityEvent := i.State == "claimed" && u.State == "claimed" && slices.Contains([]string{"quality_probe_started", "quality_probe_blocked", "quality_probe_passed", "quality_probe_failed_allowed", "quality_probe_degraded_allowed"}, u.Code) && u.Digest == "" && u.Binding == "" && u.RemoteID == "" && u.CleanupOperationID == ""
	if !i.RemovalRequestedAt.IsZero() || i.OperationID != opID || !qualityEvent && !slices.Contains(transitions[i.State], u.State) {
		return Item{}, ErrConflict
	}
	if rec.ManualClaimFrom != "" && u.State != "claimed" {
		switch u.State {
		case "refreshing":
			return Item{}, ErrConflict
		case "available":
			// Unsent work (including a restart) releases the original queue state.
			u.State = rec.ManualClaimFrom
		case "paused", "needs_update":
			// The automatic refresh worker can claim needs_update. Only a
			// previously enabled selection may enter that state.
			if rec.ManualClaimFrom != "available" {
				u.State = rec.ManualClaimFrom
			}
		}
		rec.ManualClaimFrom = ""
		rec.Schema = 1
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
	if u.State == "accepted" || u.State == "deleted" {
		path := r.receiptPath(*i, u.State)
		ev := receipt{
			Schema: 1, ID: id, Operation: opID, MaterialVersion: i.Generation, Target: i.Target, Instance: i.Instance,
			ConfigVersion: i.ConfigVersion, PolicyVersion: i.PolicyVersion, Binding: i.Binding, Digest: i.Digest,
			CleanupOperation: i.CleanupOperationID, CleanupConfigVersion: i.CleanupConfigVersion, CleanupPolicyVersion: i.CleanupPolicyVersion, Update: u,
		}
		if u.State == "accepted" {
			// Record the local confirmation before a projection write or restart
			// can separate it from the original response or binding check.
			ev.ConfirmedAt = r.clock()
		}
		var old receipt
		_, err := r.readRecord(ctx, path, &old)
		switch {
		case errors.Is(err, ErrNotFound):
			if err = r.writeRecord(ctx, path, ev); err != nil {
				return Item{}, ErrUncertain
			}
		case err != nil:
			return Item{}, err
		case !matchesReceipt(*i, old) || old.Update.State != u.State || old.Update.RemoteID != u.RemoteID:
			return Item{}, ErrConflict
		default:
			ev = old
			if r.syncDirectory(filepath.Dir(path)) != nil {
				return Item{}, ErrUncertain
			}
		}
		return r.applyReceipt(ctx, rec, ev)
	}
	return r.apply(ctx, rec, u)
}

func (r *Repository) applyReceipt(ctx context.Context, rec record, ev receipt) (Item, error) {
	if ev.Update.State == "accepted" {
		rec.Item.UploadedAt = ev.ConfirmedAt
		rec.Item.UploadTimeSource = "confirmation"
		if ev.ConfirmedAt.IsZero() {
			// A legacy receipt proves acceptance but has no response timestamp.
			rec.Item.UploadedAt = r.clock()
		} else if ev.Update.Code == "remote_accepted" {
			rec.Item.UploadTimeSource = "receipt"
		}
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
	if i.OperationID != opID {
		return Item{}, ErrConflict
	}
	state := ""
	switch i.State {
	case "dispatching", "upload_unknown":
		state = "accepted"
	case "deleting", "delete_unknown":
		state = "deleted"
	default:
		return Item{}, ErrConflict
	}
	var ev receipt
	path := r.receiptPath(i, state)
	if _, err = r.readRecord(ctx, path, &ev); err != nil {
		return Item{}, err
	}
	if !matchesReceipt(i, ev) || ev.Update.State != state {
		return Item{}, ErrConflict
	}
	if err = r.syncDirectory(filepath.Dir(path)); err != nil {
		return Item{}, ErrUncertain
	}
	return r.applyReceipt(ctx, rec, ev)
}

// Sub2API's Codex importer can fall back to the workspace for a refreshable
// grant. Two known, different members of a shared workspace never match at
// that step. Exact token aliases are checked separately by BeginLegacyUpload.
func (r *Repository) HasScopedImportConflict(ctx context.Context, instance, workspace, user string) (bool, error) {
	if r == nil || workspace == "" {
		return false, nil
	}
	hasBinding := func(i Item) bool {
		return i.Target == "sub2api" && i.Instance == instance && i.State != "deleted" &&
			(i.RemoteID != "" || i.State == "dispatching" || i.State == "upload_unknown")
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
	rows, err := r.scan(ctx)
	if err != nil {
		return false, err
	}
	for _, item := range rows {
		if item.Workspace == workspace && hasBinding(item) {
			return true, nil
		}
	}
	return false, nil
}

// Owned checks local historical ownership before an older workflow mutates a
// target resource. Claims that may have reached the wire and ambiguous bindings
// block same-email actions as well. Merely importing a grant adds no ownership.
func (r *Repository) Owned(ctx context.Context, email, target, instance string, remoteIDs ...string) (bool, error) {
	rows, err := r.scan(ctx)
	if err != nil {
		return false, err
	}
	for _, i := range rows {
		if i.Target != target || instance != "" && i.Instance != instance {
			continue
		}
		if i.State == "pending" || i.State == "available" || i.State == "paused" || i.State == "needs_update" || i.State == "save_pending" {
			continue
		}
		if strings.EqualFold(email, i.Email) && email != "" || i.RemoteID != "" && slices.Contains(remoteIDs, i.RemoteID) {
			return true, nil
		}
	}
	return false, nil
}
