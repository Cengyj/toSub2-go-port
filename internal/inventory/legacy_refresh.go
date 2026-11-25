package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
)

var ErrGrantOwned = errors.New("INVENTORY_GRANT_OWNED: 此授权已加入凭证库存、交给目标或有未决操作")

func (r *Repository) legacyRefreshPath(key string) string {
	return filepath.Join(r.root, "legacy-refreshes", key+".json")
}

// CheckLegacyRefresh is a read-only preflight for a runner about to initialize
// its network transport. The sender performs HoldLegacyRefresh again on the
// actual material immediately before the token request.
func (r *Repository) CheckLegacyRefresh(ctx context.Context, email, token string, account map[string]any) error {
	release, err := r.legacyRefreshFence(ctx, email, token, account, false)
	if err == nil {
		release()
	}
	return err
}

// HoldLegacyRefresh is called with the account/email OS lease already held.
// The short identity lookup does not require a material decryption key.
// A per-token lease excludes simultaneous import. An explicitly requested old
// workflow may consume an inactive original grant; isolate that copy before
// the request so it cannot later enter auto-refresh, including after a crash.
func (r *Repository) HoldLegacyRefresh(ctx context.Context, email, token string, account map[string]any) (func(), error) {
	return r.legacyRefreshFence(ctx, email, token, account, true)
}
func (r *Repository) legacyRefreshFence(ctx context.Context, email, token string, account map[string]any, sending bool) (func(), error) {
	if token == "" {
		return nil, ErrInvalid
	}
	k := hashParts("refresh", token)
	release, err := r.aliasLocks([]string{k})
	if err != nil {
		return nil, err
	}
	// A legacy refresh may predate the first inventory import. Retain only
	// an exact token fingerprint so the returned generation can still be
	// imported while its predecessor cannot be automatically consumed again.
	allow := func() (func(), error) {
		if sending {
			if err := r.recordLegacyIntent(ctx, r.legacyRefreshPath(k), k); err != nil {
				release()
				return nil, err
			}
		}
		return release, nil
	}
	var entry alias
	_, err = r.readRecord(ctx, r.aliasPath(k), &entry)
	exact := err == nil
	if !exact && !errors.Is(err, ErrNotFound) || exact && (entry.Schema != 1 || !validID(entry.ID)) {
		release()
		return nil, ErrUnavailable
	}
	id := entry.ID
	if !exact {
		// Another token may be a rotation of a handed-off grant. Use a
		// validated person/workspace/client binding, never just the email.
		source, err := json.Marshal(account)
		if err != nil {
			release()
			return nil, ErrInvalid
		}
		c, _ := parseEntry(source, nil)
		if c == nil || c.item.UserID == "" {
			return allow()
		}
		id = c.item.ID
	}
	unlock, err := r.lock("item/" + id)
	if err != nil {
		release()
		return nil, err
	}
	defer unlock()
	rec, err := r.load(ctx, id)
	if errors.Is(err, ErrNotFound) && !exact {
		return allow()
	}
	if err != nil {
		release()
		return nil, ErrUnavailable
	}
	if !rec.Item.RemovalRequestedAt.IsZero() || !strings.EqualFold(email, rec.Item.Email) || rec.Item.Generation != 1 ||
		(rec.Item.State != "pending" && rec.Item.State != "paused") {
		release()
		return nil, ErrGrantOwned
	}
	if !exact || !sending {
		return allow()
	}
	if _, err := r.save(ctx, rec, "quarantined", "LEGACY_REFRESH_INTENT"); err != nil {
		release()
		return nil, err
	}
	return allow()
}
