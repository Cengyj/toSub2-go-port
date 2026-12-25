package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"tosub2-go-port/internal/privatestate"
	"tosub2-go-port/internal/protocol"
)

// Refresh holds the item lease from publishing the one-use refresh intent
// through the provider response and local settlement. A competing activation,
// import or removal cannot take that lease between receiving and saving a grant.
func (r *Repository) Refresh(ctx context.Context, id, opID string, request func(Item) (protocol.TokenSet, error)) (Item, error) {
	if !validID(id) || !operationPattern.MatchString(opID) || request == nil {
		return Item{}, ErrInvalid
	}
	if !r.Available() {
		return Item{}, ErrUnavailable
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
	if i.State != "claimed" || rec.ManualClaimFrom != "" || i.OperationID != opID || !i.RemovalRequestedAt.IsZero() {
		return Item{}, ErrConflict
	}
	// After a successful rotation this operation returns to claimed so the
	// upload can proceed. Only its original generation may request a refresh.
	if origin := i.UploadAttempt(opID).origin; origin.Generation != i.Generation {
		return Item{}, ErrConflict
	}
	rec.Item, err = r.save(ctx, rec, "refreshing", "refresh_intent")
	if err != nil {
		return Item{}, err
	}
	tokens, requestErr := request(rec.Item)
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if requestErr != nil || tokens.AccessToken == "" {
		state, reason := "refresh_unknown", "refresh_result_unknown"
		var rejected *protocol.TokenEndpointError
		switch {
		case errors.Is(requestErr, ErrRefreshUnsent):
			state, reason = "needs_update", "refresh_unsent"
		case errors.As(requestErr, &rejected) && rejected.Status == 400 && rejected.Code == "invalid_grant":
			state, reason = "needs_update", "refresh_rejected"
		}
		return r.save(finish, rec, state, reason)
	}
	return r.saveRotation(finish, rec, tokens)
}

func (r *Repository) saveRotation(ctx context.Context, rec record, tokens protocol.TokenSet) (Item, error) {
	i := rec.Item
	id, opID := i.ID, i.OperationID
	receipt := rotationReceipt{Schema: 1, ID: id, Operation: opID, Generation: i.Generation, Previous: rec.MaterialOp, Fingerprint: rec.Fingerprint, ReceivedAt: r.clock(), Tokens: tokens}
	key := r.rotationPath(i)
	// Keep returned material encrypted while local persistence is unavailable.
	// This cache is process-local; a private disk receipt survives a restart.
	plain, err := json.Marshal(receipt)
	if err != nil {
		return Item{}, ErrInvalid
	}
	sealed, err := r.rotationProtector.SealContext(ctx, id, plain, []byte(key))
	clear(plain)
	if err != nil {
		return Item{}, ErrUncertain
	}
	if _, already := r.rotationCache.LoadOrStore(key, sealed); already {
		// A previous accepted callback owns this operation's recovery material.
		return Item{}, ErrConflict
	}
	// Protect the provider's answer before inspecting the next material file.
	// Even a damaged destination must leave this receipt recoverable on disk.
	receipt, err = r.loadRotationReceipt(ctx, rec)
	var next Item
	if err == nil {
		next, err = r.applyRotationReceipt(ctx, rec, receipt)
	}
	if err != nil && next.State != "quarantined" {
		// Even if this projection write fails, the original intent remains
		// non-claimable and recovery can still locate the receipt by operation.
		current, readErr := r.load(ctx, id)
		if readErr == nil && current.Item.Revision == rec.Item.Revision && current.Item.Generation == i.Generation {
			if pending, e := r.save(ctx, current, "refresh_save_pending", "REFRESH_SAVE_PENDING"); e == nil {
				next = pending
			}
		}
	}
	return next, err
}

type rotationReceipt struct {
	Schema      int               `json:"schema"`
	ID          string            `json:"id"`
	Operation   string            `json:"operation"`
	Generation  int64             `json:"generation"`
	Previous    string            `json:"previous"`
	Fingerprint string            `json:"fingerprint"`
	ReceivedAt  time.Time         `json:"receivedAt"`
	Tokens      protocol.TokenSet `json:"tokens"`
}

const rotationPurpose = "inventory-refresh-receipt-v1"

func (r *Repository) rotationPath(i Item) string {
	return filepath.Join(r.root, "refreshes", i.ID, i.OperationID+".json")
}
func (r *Repository) loadRotationReceipt(ctx context.Context, rec record) (rotationReceipt, error) {
	i := rec.Item
	path := r.rotationPath(i)
	raw, b, err := r.registry.ReadJSONWithBinding(ctx, path, rotationPurpose, privatestate.MaxPlaintextBytes)
	switch {
	case err == nil:
		if b.Schema != privatestate.Schema || b.Identity != privatestate.Identity(i.ID) || b.Operation != i.OperationID {
			return rotationReceipt{}, ErrMaterialUnreadable
		}
	case errors.Is(err, os.ErrNotExist):
		v, ok := r.rotationCache.Load(path)
		if !ok {
			return rotationReceipt{}, ErrMaterialMissing
		}
		raw, err = r.rotationProtector.OpenContext(ctx, i.ID, v.([]byte), []byte(path))
		if err != nil {
			return rotationReceipt{}, ErrMaterialUnreadable
		}
	default:
		return rotationReceipt{}, ErrUnavailable
	}
	var receipt rotationReceipt
	if json.Unmarshal(raw, &receipt) != nil || receipt.Schema != 1 || receipt.ID != i.ID || receipt.Operation != i.OperationID || receipt.Generation != i.Generation || receipt.Fingerprint != rec.Fingerprint || receipt.Previous != rec.MaterialOp || receipt.Tokens.AccessToken == "" || receipt.ReceivedAt.IsZero() {
		return rotationReceipt{}, ErrMaterialUnreadable
	}
	if b.Schema == 0 {
		if err := r.registry.WriteJSON(ctx, path, rotationPurpose, i.ID, i.OperationID, receipt); err != nil {
			return rotationReceipt{}, ErrUncertain
		}
		// Confirm actual persisted readback, independently of the memory copy.
		raw, b, err = r.registry.ReadJSONWithBinding(ctx, path, rotationPurpose, privatestate.MaxPlaintextBytes)
		var check rotationReceipt
		if err != nil || b.Schema != privatestate.Schema || b.Identity != privatestate.Identity(i.ID) || b.Operation != i.OperationID || json.Unmarshal(raw, &check) != nil ||
			check.Tokens != receipt.Tokens || check.ReceivedAt != receipt.ReceivedAt || check.ID != i.ID || check.Operation != i.OperationID || check.Generation != i.Generation || check.Fingerprint != rec.Fingerprint || check.Previous != rec.MaterialOp {
			return rotationReceipt{}, ErrUncertain
		}
	}
	if err := r.syncDirectory(filepath.Dir(path)); err != nil {
		return rotationReceipt{}, ErrUncertain
	}
	r.rotationCache.Delete(path)
	return receipt, nil
}
func (r *Repository) finishRotation(ctx context.Context, rec record) (Item, error) {
	i := rec.Item
	id, opID := i.ID, i.OperationID
	m, err := r.readMaterial(ctx, id, i.Generation+1, opID)
	if err == nil {
		if err = r.syncDirectory(filepath.Dir(r.materialPath(id, m.Generation))); err != nil {
			return Item{}, ErrUncertain
		}
		return r.commitRotation(ctx, rec, m)
	}
	if !errors.Is(err, ErrMaterialMissing) {
		return Item{}, err
	}
	receipt, err := r.loadRotationReceipt(ctx, rec)
	if err != nil {
		return Item{}, err
	}
	return r.applyRotationReceipt(ctx, rec, receipt)
}

func (r *Repository) applyRotationReceipt(ctx context.Context, rec record, receipt rotationReceipt) (Item, error) {
	i := rec.Item
	tokens := receipt.Tokens
	m, err := r.currentMaterial(ctx, rec)
	if err != nil {
		return Item{}, err
	}
	account, err := m.Account()
	if err != nil {
		return Item{}, err
	}
	creds, ok := account["credentials"].(map[string]any)
	if !ok {
		return Item{}, ErrMaterialUnreadable
	}
	updateRotatedSubscription(account, tokens)
	creds["access_token"] = tokens.AccessToken
	if tokens.RefreshToken != "" {
		creds["refresh_token"] = tokens.RefreshToken
	}
	if tokens.IDToken != "" {
		creds["id_token"] = tokens.IDToken
	}
	delete(creds, "expires_at")
	metadata := protocol.ExtractOAuthTokenMetadata(tokens)
	if metadata.ExpiresAt > 0 {
		creds["expires_at"] = metadata.ExpiresAt
	} else if tokens.ExpiresIn > 0 {
		creds["expires_at"] = receipt.ReceivedAt.Unix() + int64(tokens.ExpiresIn)
	}
	m.Generation, m.OperationID = i.Generation+1, i.OperationID
	m.Current, err = json.Marshal(account)
	if err != nil {
		return Item{}, ErrInvalid
	}
	if err = r.writeMaterial(ctx, m); err != nil {
		return Item{}, err
	}
	return r.commitRotation(ctx, rec, m)
}
func (r *Repository) RecoverRotation(ctx context.Context, id, opID string) (Item, error) {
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
	if !i.RemovalRequestedAt.IsZero() || (i.State != "refreshing" && i.State != "refresh_unknown" && i.State != "refresh_save_pending") || i.OperationID != opID {
		return Item{}, ErrConflict
	}
	return r.finishRotation(ctx, rec)
}

// ReadRecoveredRotation proves both the deferred generation change and the
// return of that unsent claim. A later claim cannot stand in for the return.
// No material is opened and no recovery is initiated here.
func (r *Repository) ReadRecoveredRotation(ctx context.Context, id, operation string) (Event, error) {
	if !operationPattern.MatchString(operation) {
		return Event{}, ErrInvalid
	}
	rec, err := r.readItem(ctx, id)
	if err != nil {
		return Event{}, err
	}
	var result Event
	history := rec.Item.History
	for n := range history {
		event := &history[n]
		if event.OperationID != operation {
			continue
		}
		switch event.State {
		case "claimed":
			if event.Code != "ROTATION_CONFIRMED" {
				continue
			}
			// The item lease covers claim refresh through the failed
			// publication. Recovery changes only the generation.
			if n < 3 || result.OperationID != "" || event.Generation > rec.Item.Generation {
				return Event{}, ErrConflict
			}
			claim, intent, pending := history[n-3], history[n-2], history[n-1]
			if claim.State != "claimed" || claim.Code != "CLAIMED" || claim.Generation < 1 ||
				!validClaim(claim.Target, claim.Instance, claim.ConfigVersion, claim.PolicyVersion, operation) ||
				intent.State != "refreshing" || intent.Code != "refresh_intent" || !sameIntentIdentity(claim, intent) ||
				pending.State != "refresh_save_pending" || pending.Code != "REFRESH_SAVE_PENDING" ||
				!sameIntentIdentity(intent, pending) || event.Generation != pending.Generation+1 {
				return Event{}, ErrConflict
			}
			pending.Generation = event.Generation
			if !sameIntentIdentity(pending, *event) {
				return Event{}, ErrConflict
			}
			// RecoverRotation publishes claimed before the service returns
			// the item. A crash between those writes still needs local work.
			if n+1 == len(history) {
				return Event{}, ErrNotFound
			}
			released := history[n+1]
			if !queueState(released.State) || !sameIntentIdentity(*event, released) {
				return Event{}, ErrConflict
			}
			result = *event
		case "dispatching":
			return Event{}, ErrConflict
		}
	}
	if result.OperationID == "" {
		return Event{}, ErrNotFound
	}
	if err := r.syncDirectory(filepath.Dir(r.itemPath(id))); err != nil {
		return Event{}, ErrUncertain
	}
	return result, nil
}

func (r *Repository) commitRotation(ctx context.Context, rec record, m Material) (Item, error) {
	c, code := parseEntry(m.Current, nil)
	i := &rec.Item
	if c == nil || c.item.ID != i.ID || c.item.Email != i.Email || c.item.UserID != i.UserID || c.item.Workspace != i.Workspace {
		if c != nil {
			code = "IDENTITY_CONFLICT"
		}
		return r.quarantineRotation(ctx, rec, code)
	}
	unlock, err := r.aliasLocks(c.aliases)
	if err != nil {
		return Item{}, err
	}
	defer unlock()
	id, fresh, err := r.resolveAliases(ctx, c)
	if errors.Is(err, ErrConflict) {
		return r.quarantineRotation(ctx, rec, "IDENTITY_CONFLICT")
	}
	if err != nil {
		return Item{}, err
	}
	if id != i.ID {
		return r.quarantineRotation(ctx, rec, "IDENTITY_CONFLICT")
	}
	if err = r.recordAliases(ctx, id, fresh); err != nil {
		return Item{}, err
	}
	rec.Fingerprint, rec.MaterialOp = c.fingerprint, m.OperationID
	i.Generation, i.ExpiresAt = m.Generation, c.item.ExpiresAt
	invalidateSubscription(&rec, c.item)
	return r.save(ctx, rec, "claimed", "ROTATION_CONFIRMED")
}

func (r *Repository) quarantineRotation(ctx context.Context, rec record, code string) (Item, error) {
	i, err := r.save(ctx, rec, "quarantined", code)
	if err != nil {
		return i, err
	}
	return i, ErrConflict
}
