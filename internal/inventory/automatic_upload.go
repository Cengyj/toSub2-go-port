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

// CheckReplenishmentLogin applies the additional no-repeat rule when a
// prior committed authorization already identifies a potential candidate.
func (r *Repository) CheckReplenishmentLogin(ctx context.Context, account map[string]any) error {
	_, err := r.accountUpload(ctx, account, false, accountReplenishmentLogin)
	return err
}

// CheckReplenishmentUpload checks the newly prepared identity before a probe.
func (r *Repository) CheckReplenishmentUpload(ctx context.Context, account map[string]any) error {
	_, err := r.accountUpload(ctx, account, false, accountReplenishmentUpload)
	return err
}

// StartReplenishmentUpload repeats the check while acquiring the transfer
// leases. A confirmed legacy member digest alone can veto a creation even
// if there is no inventory row or project marker for the original operation.
func (r *Repository) StartReplenishmentUpload(ctx context.Context, account map[string]any) (func(LegacyUploadOutcome) error, error) {
	return r.accountUpload(ctx, account, true, accountReplenishmentUpload)
}

// The caller owns the token and identity leases. A repair can use a fresh
// authorization for its original member. Replenishment cannot create it again.
func (r *Repository) checkAutomaticUploadIntents(ctx context.Context, keys []string, id string, mode accountUploadMode) error {
	login := mode == accountUploadLogin || mode == accountReplenishmentLogin
	identityKey := ""
	if id != "" {
		identityKey = hashParts("legacy-identity", id)
	}
	for _, key := range keys {
		intent, err := r.readLegacyIntent(ctx, r.legacyUploadPath(key), key)
		if err != nil {
			return err
		}
		// A legacy sender may have known only a token. The previous
		// authorization is then our last chance to match before login.
		if intent.Schema != 0 && (mode.replenishing() || !intent.Confirmed || !login && key != identityKey) {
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
