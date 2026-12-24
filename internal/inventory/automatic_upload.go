package inventory

import "context"

// CheckAutomaticUpload uses the same alias and item ownership as manual
// account transfers. Automatic callers cannot repeat an already used token or
// replace an unresolved transfer with another grant for the same identity.
func (r *Repository) CheckAutomaticUpload(ctx context.Context, account map[string]any) error {
	_, err := r.accountUpload(ctx, account, false, accountUploadAutomatic)
	return err
}

// CheckAutomaticLogin protects a previous authorization before a new login.
// Confirmed transfers permit a fresh authorization; unresolved identity or
// token ownership must be settled before starting another automated login.
func (r *Repository) CheckAutomaticLogin(ctx context.Context, account map[string]any) error {
	_, err := r.accountUpload(ctx, account, false, accountUploadLogin)
	return err
}

// StartAutomaticUpload atomically checks existing transfer evidence and writes
// this attempt's intent under the normal alias/item leases. Keep finish until
// the remote outcome and local receipt have settled. Unknown outcomes retain
// their fence; definite unsent/rejected attempts remove only their own intent.
func (r *Repository) StartAutomaticUpload(ctx context.Context, account map[string]any) (func(LegacyUploadOutcome) error, error) {
	return r.accountUpload(ctx, account, true, accountUploadAutomatic)
}

// The caller owns all token aliases and the optional identity lease. A saved
// identity alone may be reused only with a genuinely new token pair: fresh
// remote duplicate/capacity checks still belong to the unified parent run.
func (r *Repository) checkAutomaticUploadIntents(ctx context.Context, keys []string, id string, login bool) error {
	identityKey := ""
	if id != "" {
		identityKey = hashParts("legacy-identity", id)
	}
	for _, key := range keys {
		intent, err := r.readLegacyIntent(ctx, r.legacyUploadPath(key), key)
		if err != nil {
			return err
		}
		if intent.Schema != 0 && (!intent.Confirmed || !login && key != identityKey) {
			return ErrGrantOwned
		}
		refresh, err := r.readLegacyIntent(ctx, r.legacyRefreshPath(key), key)
		if err != nil {
			return err
		}
		if refresh.Schema != 0 && (!login || !refresh.Confirmed) {
			return ErrGrantOwned
		}
	}
	return nil
}
