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

// Rotate only accepts a response for a previously committed refresh intent.
// First seal a recoverable generation, then verify the returned identities and
// update aliases + item projection. The previous ownership record remains in
// place throughout. A caller may never resend an ambiguous remote refresh.
func (r *Repository) Rotate(ctx context.Context, id, opID string, tokens protocol.TokenSet) (Item, error) {
	if !validID(id) || !operationPattern.MatchString(opID) || tokens.AccessToken == "" {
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
	if i.State != "refreshing" || i.OperationID != opID {
		return Item{}, ErrConflict
	}
	receipt := rotationReceipt{Schema: 1, ID: id, Operation: opID, Generation: i.Generation, Previous: rec.MaterialOp, Fingerprint: rec.Fingerprint, ReceivedAt: r.clock(), Tokens: tokens}
	key := r.rotationPath(i)
	// Keep returned material encrypted while local persistence is unavailable.
	// This cache is process-local; a sealed disk receipt survives a restart.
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
	next, err := r.finishRotation(ctx, rec)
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
			return rotationReceipt{}, ErrDecrypt
		}
	case errors.Is(err, os.ErrNotExist):
		v, ok := r.rotationCache.Load(path)
		if !ok {
			return rotationReceipt{}, ErrMaterialMissing
		}
		raw, err = r.rotationProtector.OpenContext(ctx, i.ID, v.([]byte), []byte(path))
		if err != nil {
			return rotationReceipt{}, ErrDecrypt
		}
	default:
		return rotationReceipt{}, ErrUnavailable
	}
	var receipt rotationReceipt
	if json.Unmarshal(raw, &receipt) != nil || receipt.Schema != 1 || receipt.ID != i.ID || receipt.Operation != i.OperationID || receipt.Generation != i.Generation || receipt.Fingerprint != rec.Fingerprint || receipt.Previous != rec.MaterialOp || receipt.Tokens.AccessToken == "" || receipt.ReceivedAt.IsZero() {
		return rotationReceipt{}, ErrDecrypt
	}
	if b.Schema == 0 {
		if err := r.registry.WriteJSON(ctx, path, rotationPurpose, i.ID, i.OperationID, receipt); err != nil {
			return rotationReceipt{}, ErrUncertain
		}
		// Confirm actual encrypted readback, independently of the memory copy.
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
	tokens := receipt.Tokens
	m, err = r.readMaterial(ctx, id, i.Generation, rec.MaterialOp)
	if err != nil {
		return Item{}, err
	}
	account, err := m.Account()
	if err != nil {
		return Item{}, err
	}
	creds, ok := account["credentials"].(map[string]any)
	if !ok {
		return Item{}, ErrDecrypt
	}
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
	m.Generation, m.OperationID = i.Generation+1, opID
	m.Current, err = json.Marshal(account)
	if err != nil {
		return Item{}, ErrInvalid
	}
	if err = r.seal(ctx, m); err != nil {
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
	return r.save(ctx, rec, "claimed", "ROTATION_CONFIRMED")
}

func (r *Repository) quarantineRotation(ctx context.Context, rec record, code string) (Item, error) {
	i, err := r.save(ctx, rec, "quarantined", code)
	if err != nil {
		return i, err
	}
	return i, ErrConflict
}
