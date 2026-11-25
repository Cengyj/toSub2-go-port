package inventory

import (
	"context"
	"encoding/json"
	"errors"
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
}

func (r *Repository) legacyUploadPath(key string) string {
	return filepath.Join(r.root, "legacy-uploads", key+".json")
}

func (r *Repository) hasLegacyUpload(ctx context.Context, key string) (bool, error) {
	return r.hasLegacyIntent(ctx, r.legacyUploadPath(key), key)
}

func (r *Repository) hasLegacyIntent(ctx context.Context, path, key string) (bool, error) {
	var saved legacyUploadIntent
	_, err := r.readRecord(ctx, path, &saved)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil || saved.Schema != 1 || saved.Reference != key || saved.At.IsZero() {
		return false, ErrUnavailable
	}
	return true, nil
}

func (r *Repository) recordLegacyIntent(ctx context.Context, path, key string) error {
	known, err := r.hasLegacyIntent(ctx, path, key)
	if err != nil {
		return err
	}
	if !known {
		return r.writeRecord(ctx, path, legacyUploadIntent{Schema: 1, Reference: key, At: r.clock()})
	}
	if err := r.syncDirectory(filepath.Dir(path)); err != nil {
		return ErrUncertain
	}
	return nil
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
	for _, key := range keys {
		used, err := r.hasLegacyUpload(ctx, key)
		if err != nil {
			return "", err
		}
		if used {
			return "LEGACY_UPLOAD_INTENT", nil
		}
	}
	used, err := r.hasLegacyIntent(ctx, r.legacyRefreshPath(refresh), refresh)
	if used {
		return "LEGACY_REFRESH_INTENT", nil
	}
	return "", err
}

// CheckLegacyUpload checks material as well as target-specific resource checks.
// Only BeginLegacyUpload, after read-only preparation, records a possible send.
func (r *Repository) CheckLegacyUpload(ctx context.Context, account map[string]any) error {
	return r.fenceLegacyUpload(ctx, account, false)
}

func (r *Repository) BeginLegacyUpload(ctx context.Context, account map[string]any) error {
	return r.fenceLegacyUpload(ctx, account, true)
}

func (r *Repository) fenceLegacyUpload(ctx context.Context, account map[string]any, sending bool) error {
	if r == nil {
		return nil
	}
	keys, id := legacyUploadAliases(account)
	if len(keys) == 0 {
		return nil
	}
	if id != "" {
		keys = append(keys, hashParts("legacy-identity", id))
	}
	unlock, err := r.aliasLocks(keys)
	if err != nil {
		return err
	}
	defer unlock()
	exact := false
	for _, key := range keys {
		var a alias
		_, err := r.readRecord(ctx, r.aliasPath(key), &a)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil || a.Schema != 1 || !validID(a.ID) {
			return ErrUnavailable
		}
		if id != "" && id != a.ID {
			return ErrGrantOwned
		}
		id, exact = a.ID, true
	}
	var existing record
	if id != "" {
		release, err := r.lock("item/" + id)
		if err != nil {
			return err
		}
		defer release()
		existing, err = r.load(ctx, id)
		if err != nil && (exact || !errors.Is(err, ErrNotFound)) {
			return ErrUnavailable
		}
	}
	if existing.Item.ID != "" && (!existing.Item.RemovalRequestedAt.IsZero() || existing.Item.Generation != 1 || existing.Item.State != "pending" && existing.Item.State != "paused") {
		return ErrGrantOwned
	}
	if !sending {
		return nil
	}
	// The markers predate the network call. They also fence a first import
	// after a legacy upload, a lost response or a process exit. Legacy-only
	// accounts retain their normal manual synchronization workflow.
	for _, key := range keys {
		if err := r.recordLegacyIntent(ctx, r.legacyUploadPath(key), key); err != nil {
			return err
		}
	}
	if existing.Item.ID != "" {
		_, err = r.save(ctx, existing, "quarantined", "LEGACY_UPLOAD_INTENT")
	}
	return err
}
