package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"time"
)

// Legacy uploads can contain only an access token. A matching token is enough
// to protect an inventory grant even when a legacy DTO omits its identity.
// A complete validated identity also protects other generations of the grant.
func legacyUploadAliases(account map[string]any) (keys []string, id string) {
	credentials, _ := account["credentials"].(map[string]any)
	if access := textField(credentials, "access_token"); access != "" {
		keys = append(keys, hashParts("access", access))
	}
	if refresh := textField(credentials, "refresh_token"); refresh != "" {
		keys = append(keys, hashParts("refresh", refresh))
	}
	if c, _ := legacyUploadCandidate(account); c != nil && c.item.UserID != "" {
		return keys, c.item.ID
	}
	return keys, ""
}

func legacyUploadCandidate(account map[string]any) (*candidate, string) {
	credentials, _ := account["credentials"].(map[string]any)
	// Manual uploads accept null to clear a prior subscription date. Omit
	// only that optional display field from the identity check, preserving
	// the sender's payload and the stricter inventory import contract.
	if value, present := credentials["subscription_expires_at"]; present && value == nil {
		credentials = maps.Clone(credentials)
		delete(credentials, "subscription_expires_at")
	}
	extra, _ := account["extra"].(map[string]any)
	projected := map[string]any{"platform": "openai", "type": "oauth", "credentials": credentials}
	if extra != nil {
		projected["extra"] = extra
	}
	raw, err := json.Marshal(projected)
	if err != nil {
		return nil, "INVALID_ITEM"
	}
	return parseEntry(raw, nil)
}

type legacyUploadIntent struct {
	Schema    int       `json:"schema"`
	Reference string    `json:"reference"`
	At        time.Time `json:"at"`
	Confirmed bool      `json:"confirmed,omitempty"`
	Operation string    `json:"operation,omitempty"` // refresh attempt; absent in legacy evidence
}

func (r *Repository) legacyUploadPath(key string) string {
	return filepath.Join(r.root, "legacy-uploads", key+".json")
}

func (r *Repository) readLegacyIntent(ctx context.Context, path, key string) (legacyUploadIntent, error) {
	var saved legacyUploadIntent
	_, err := r.readRecord(ctx, path, &saved)
	if errors.Is(err, ErrNotFound) {
		return saved, nil
	}
	if err != nil || saved.Schema != 1 || saved.Reference != key || saved.At.IsZero() {
		return legacyUploadIntent{}, ErrUnavailable
	}
	return saved, nil
}

func (r *Repository) hasLegacyIntent(ctx context.Context, path, key string) (bool, error) {
	intent, err := r.readLegacyIntent(ctx, path, key)
	return intent.Schema != 0, err
}

// The item lease serializes these checks with legacy senders that know the
// identity. First import also holds the incoming token aliases for senders
// that can identify an account only by its exact access or refresh token.
func (r *Repository) priorMaterialUse(ctx context.Context, item Item, material Material) (string, error) {
	a, err := material.Account()
	if err != nil {
		return "", ErrDecrypt
	}
	c, ok := a["credentials"].(map[string]any)
	if !ok {
		return "", ErrDecrypt
	}
	refresh := hashParts("refresh", textField(c, "refresh_token"))
	keys := []string{hashParts("access", textField(c, "access_token")), refresh}
	if item.UserID != "" {
		keys = append(keys, hashParts("legacy-identity", item.ID))
	}
	refreshUsed, err := r.hasLegacyIntent(ctx, r.legacyRefreshPath(refresh), refresh)
	if err != nil {
		return "", err
	}
	if refreshUsed {
		return "LEGACY_REFRESH_INTENT", nil
	}
	var prior string
	for _, key := range keys {
		intent, err := r.readLegacyIntent(ctx, r.legacyUploadPath(key), key)
		if err != nil {
			return "", err
		}
		if intent.Confirmed {
			return "LEGACY_UPLOAD_SAVED", nil
		}
		if intent.Schema != 0 {
			prior = "LEGACY_UPLOAD_INTENT"
		}
	}
	return prior, nil
}

type LegacyUploadOutcome int

const (
	LegacyUploadUnknown LegacyUploadOutcome = iota
	LegacyUploadSaved
	LegacyUploadRejected
)

// CheckLegacyUpload is a read-only preflight. The sender obtains the live
// identity and alias leases again immediately before the request.
func (r *Repository) CheckLegacyUpload(ctx context.Context, account map[string]any) error {
	_, err := r.legacyUpload(ctx, account, false)
	return err
}

// StartLegacyUpload holds the identity and alias leases until the upload has
// a result. A definite rejection releases only this attempt's markers. Markers
// from previous successful or uncertain operations continue to fence auto use.
func (r *Repository) StartLegacyUpload(ctx context.Context, account map[string]any) (func(LegacyUploadOutcome) error, error) {
	return r.legacyUpload(ctx, account, true)
}

func (r *Repository) legacyUpload(ctx context.Context, account map[string]any, sending bool) (func(LegacyUploadOutcome) error, error) {
	return r.accountUpload(ctx, account, sending, accountUploadManual)
}

type accountUploadMode int

const (
	accountUploadManual accountUploadMode = iota
	accountUploadAutomatic
	accountUploadLogin
	accountReplenishmentLogin
	accountReplenishmentUpload
)

func (m accountUploadMode) replenishing() bool {
	return m == accountReplenishmentLogin || m == accountReplenishmentUpload
}

func (r *Repository) accountUpload(ctx context.Context, account map[string]any, sending bool, mode accountUploadMode) (func(LegacyUploadOutcome) error, error) {
	automatic := mode != accountUploadManual
	if r == nil {
		if automatic {
			return nil, ErrUnavailable
		}
		return func(LegacyUploadOutcome) error { return nil }, nil
	}
	keys, id := legacyUploadAliases(account)
	if automatic && id == "" {
		return nil, ErrInvalid
	}
	if len(keys) == 0 {
		if automatic {
			return nil, ErrInvalid
		}
		return func(LegacyUploadOutcome) error { return nil }, nil
	}
	identityKey := ""
	if id != "" {
		identityKey = hashParts("legacy-identity", id)
		keys = append(keys, identityKey)
	}
	unlock, err := r.aliasLocks(keys)
	if err != nil {
		return nil, err
	}
	// Ownership of these leases transfers to finish only after the intent is
	// durable. Failing to prepare the request always releases both leases.
	var releaseItem func() error
	release := func() {
		if releaseItem != nil {
			_ = releaseItem()
		}
		unlock()
	}
	held := false
	defer func() {
		if !held {
			release()
		}
	}()
	exact := false
	for _, key := range keys {
		var a alias
		_, err := r.readRecord(ctx, r.aliasPath(key), &a)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil || a.Schema != 1 || !validID(a.ID) {
			return nil, ErrUnavailable
		}
		if id != "" && id != a.ID {
			return nil, ErrGrantOwned
		}
		id, exact = a.ID, true
	}
	var rec record
	if id != "" {
		releaseItem, err = r.lock("item/" + id)
		if err != nil {
			return nil, err
		}
		rec, err = r.load(ctx, id)
		if err != nil && (exact || !errors.Is(err, ErrNotFound)) {
			return nil, ErrUnavailable
		}
	}
	if i := rec.Item; i.ID != "" {
		if !i.RemovalRequestedAt.IsZero() || i.Generation != 1 {
			return nil, ErrGrantOwned
		}
		// An older transfer may have found this item by token alone,
		// without writing a member marker visible to a fresh token pair.
		if automatic && i.Code == "LEGACY_UPLOAD_INTENT" {
			return nil, ErrGrantOwned
		}
		switch i.State {
		case "claimed", "dispatching", "refreshing", "deleting":
			return nil, ErrConflict
		case "pending", "paused", "available":
		default:
			if i.Code != "LEGACY_UPLOAD_INTENT" && i.Code != "LEGACY_UPLOAD_SAVED" {
				return nil, ErrGrantOwned
			}
		}
		if mode.replenishing() && i.hasUploadEvidence() {
			return nil, ErrGrantOwned
		}
	}
	if automatic {
		if err := r.checkAutomaticUploadIntents(ctx, keys, id, mode); err != nil {
			return nil, err
		}
	}

	if !sending {
		return func(LegacyUploadOutcome) error { return nil }, nil
	}
	// Use a marker even when this grant hasn't been imported yet. After a
	// process exit the released OS lease permits manual recovery/redispatch.
	var created []string
	var unconfirmed []legacyUploadIntent
	var previousIdentity legacyUploadIntent
	removeCreated := func() error {
		cleanCtx := context.WithoutCancel(ctx)
		for _, path := range created {
			if err := r.removeFile(cleanCtx, path); err != nil {
				return ErrUncertain
			}
		}
		if previousIdentity.Schema != 0 {
			if err := r.writeRecord(cleanCtx, r.legacyUploadPath(identityKey), previousIdentity); err != nil {
				return ErrUncertain
			}
		}
		return nil
	}
	for _, key := range keys {
		path := r.legacyUploadPath(key)
		intent, err := r.readLegacyIntent(ctx, path, key)
		if err != nil {
			return nil, errors.Join(err, removeCreated())
		}
		if intent.Schema == 0 {
			intent = legacyUploadIntent{Schema: 1, Reference: key, At: r.clock()}
			created = append(created, path)
			if err = r.writeRecord(ctx, path, intent); err != nil {
				return nil, errors.Join(err, removeCreated())
			}
		}
		if key == identityKey && intent.Confirmed {
			// Both manual and automatic sends can leave the same identity
			// unresolved, even with a new token pair. Retain earlier token
			// receipts and restore the prior identity on definite rejection.
			previousIdentity = intent
			intent.Confirmed, intent.At = false, r.clock()
			if err = r.writeRecord(ctx, path, intent); err != nil {
				return nil, errors.Join(err, removeCreated())
			}
		}
		if !intent.Confirmed {
			unconfirmed = append(unconfirmed, intent)
		}
	}
	held = true
	return func(outcome LegacyUploadOutcome) error {
		defer release()
		if outcome == LegacyUploadRejected {
			return removeCreated()
		}
		finishCtx := context.WithoutCancel(ctx)
		state, code := "upload_unknown", "LEGACY_UPLOAD_INTENT"
		if outcome == LegacyUploadSaved {
			state, code = "accepted", "LEGACY_UPLOAD_SAVED"
			rec.Item.UploadedAt, rec.Item.UploadTimeSource = r.clock(), "receipt"
			for _, intent := range unconfirmed {
				intent.Confirmed = true
				if err := r.writeRecord(finishCtx, r.legacyUploadPath(intent.Reference), intent); err != nil {
					return err
				}
			}
		}
		if rec.Item.ID == "" {
			return nil
		}
		// A previous inventory rejection may have left a target and operation
		// number for its run receipt. This legacy transfer has its own journal.
		i := &rec.Item
		i.OperationID, i.Target, i.Instance = "", "", ""
		i.ConfigVersion, i.PolicyVersion = 0, 0
		i.CleanupOperationID, i.CleanupConfigVersion, i.CleanupPolicyVersion = "", 0, 0
		i.Digest, i.Binding, i.RemoteID = "", "", ""
		_, err := r.save(finishCtx, rec, state, code)
		return err
	}, nil
}
