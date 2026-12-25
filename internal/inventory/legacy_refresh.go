package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
)

var ErrGrantOwned = errors.New("INVENTORY_GRANT_OWNED: 此授权已加入凭证库存、交给目标或有未决操作")
var ErrLegacyRefreshUsed = errors.New("LEGACY_REFRESH_USED: 此 refresh token 已提交，不能再次使用；请恢复本地回执或使用新授权")

type LegacyRefreshOutcome int

const (
	LegacyRefreshUnknown LegacyRefreshOutcome = iota
	LegacyRefreshRejected
	LegacyRefreshReusable
)

func (r *Repository) legacyRefreshPath(key string) string {
	return filepath.Join(r.root, "legacy-refreshes", key+".json")
}

// A refresh fence must identify the attempt whose receipt can release it.
// Neither an upload marker nor an unbound confirmation permits a retry.
func (r *Repository) readRefreshIntent(ctx context.Context, key string) (legacyUploadIntent, error) {
	intent, err := r.readLegacyIntent(ctx, r.legacyRefreshPath(key), key)
	if err == nil && intent.Schema != 0 && !operationPattern.MatchString(intent.Operation) {
		return legacyUploadIntent{}, ErrUnavailable
	}
	return intent, err
}

// CheckLegacyRefresh is a read-only preflight for a runner about to initialize
// its network transport. The sender performs StartLegacyRefresh again on the
// actual material immediately before the token request.
func (r *Repository) CheckLegacyRefresh(ctx context.Context, email, token string, account map[string]any) error {
	finish, err := r.legacyRefreshFence(ctx, email, token, account, "")
	if err == nil {
		return finish(LegacyRefreshUnknown)
	}
	return err
}

// StartLegacyRefresh is called with the account/email OS lease already held.
// The short identity lookup does not open the grant material.
// A per-token lease excludes simultaneous import. An explicitly requested old
// workflow may consume an inactive original grant; isolate that copy before
// the request so it cannot later enter auto-refresh, including after a crash.
// Finish retains the intent when the token may have been consumed. Only a
// definite rejection or proof of no send can release this attempt for retry.
func (r *Repository) StartLegacyRefresh(ctx context.Context, email, token string, account map[string]any, operation string) (func(LegacyRefreshOutcome) error, error) {
	if !operationPattern.MatchString(operation) {
		return nil, ErrInvalid
	}
	return r.legacyRefreshFence(ctx, email, token, account, operation)
}

// ConfirmReusableLegacyRefresh is called only after a saved grant has been
// validated and its output read back. It completes a response that explicitly
// retained the old token; it cannot infer success from the source file alone.
func (r *Repository) ConfirmReusableLegacyRefresh(ctx context.Context, token, operation string) error {
	if token == "" || !operationPattern.MatchString(operation) {
		return ErrInvalid
	}
	key := hashParts("refresh", token)
	release, err := r.aliasLocks([]string{key})
	if err != nil {
		return err
	}
	defer release()
	intent, err := r.readRefreshIntent(ctx, key)
	if err != nil {
		return err
	}
	if intent.Schema == 0 {
		return ErrUncertain
	}
	if intent.Operation != operation {
		return nil // An older accepted grant cannot release a later attempt.
	}
	intent.Confirmed = true
	return r.writeRecord(ctx, r.legacyRefreshPath(key), intent)
}

func (r *Repository) legacyRefreshFence(ctx context.Context, email, token string, account map[string]any, operation string) (func(LegacyRefreshOutcome) error, error) {
	sending := operation != ""
	if token == "" {
		return nil, ErrInvalid
	}
	k := hashParts("refresh", token)
	release, err := r.aliasLocks([]string{k})
	if err != nil {
		return nil, err
	}
	path := r.legacyRefreshPath(k)
	previous, err := r.readRefreshIntent(ctx, k)
	if err != nil || previous.Schema != 0 && !previous.Confirmed {
		release()
		if err != nil {
			return nil, err
		}
		return nil, ErrLegacyRefreshUsed
	}
	var original *record
	// The caller holds the item lease while admitting the request; completion
	// takes that lease again. Only our unchanged isolation may be released.
	restoreInventory := func(ctx context.Context, code string) error {
		if original == nil {
			return nil
		}
		current, err := r.load(ctx, original.Item.ID)
		if err != nil {
			return err
		}
		if current.Item.Revision != original.Item.Revision+1 || current.Item.Generation != original.Item.Generation ||
			current.Item.State != "quarantined" || current.Item.Code != "LEGACY_REFRESH_INTENT" || !current.Item.RemovalRequestedAt.IsZero() {
			return nil
		}
		_, err = r.save(ctx, current, original.Item.State, code)
		return err
	}
	restoreMarker := func(ctx context.Context) error {
		if previous.Schema != 0 {
			return r.writeRecord(ctx, path, previous)
		}
		return r.removeFile(ctx, path)
	}
	// A legacy refresh may predate the first inventory import. Retain only
	// an exact token fingerprint so the returned generation can still be
	// imported while its predecessor cannot be automatically consumed again.
	allow := func() (func(LegacyRefreshOutcome) error, error) {
		intent := legacyUploadIntent{Schema: 1, Reference: k, At: r.clock(), Operation: operation}
		if sending {
			if err := r.writeRecord(ctx, path, intent); err != nil {
				finishCtx := context.WithoutCancel(ctx)
				var restoreErr error
				if original != nil {
					restoreErr = restoreInventory(finishCtx, original.Item.Code)
				}
				if restoreErr == nil {
					restoreErr = restoreMarker(finishCtx)
				}
				release()
				if restoreErr != nil {
					return nil, errors.Join(err, ErrUncertain)
				}
				return nil, err
			}
		}
		var once sync.Once
		var result error
		return func(outcome LegacyRefreshOutcome) error {
			once.Do(func() {
				defer release()
				if !sending || outcome == LegacyRefreshUnknown {
					return
				}
				finishCtx := context.WithoutCancel(ctx)
				if outcome == LegacyRefreshReusable {
					// OAuth may return the same refresh token, or omit it. A
					// confirmed grant permits an explicit later refresh while
					// still fencing imports of the old source generation.
					intent.Confirmed = true
					result = r.writeRecord(finishCtx, path, intent)
				} else {
					if original != nil {
						unlock, err := r.lock("item/" + original.Item.ID)
						if err != nil {
							result = ErrUncertain
							return
						}
						defer unlock()
						result = restoreInventory(finishCtx, "refresh_rejected")
					}
					// Keep the token fence until the restored inactive projection
					// is durable. A failed settlement must not admit another use.
					if result == nil {
						result = restoreMarker(finishCtx)
					}
				}
				if result != nil {
					result = ErrUncertain
				}
			})
			return result
		}, nil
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
	original = &rec
	if _, err := r.save(ctx, rec, "quarantined", "LEGACY_REFRESH_INTENT"); err != nil {
		restoreErr := restoreInventory(context.WithoutCancel(ctx), rec.Item.Code)
		release()
		if restoreErr != nil {
			return nil, errors.Join(err, ErrUncertain)
		}
		return nil, err
	}
	return allow()
}
