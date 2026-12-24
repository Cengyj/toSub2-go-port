package inventory

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
)

// QueryRevision describes the committed authorization, not the inventory's
// presentation or operation revision. A generation is immutable; metadata
// changes and pausing an automatic queue must not invalidate an observation.
// Acquisition separately authenticates the protected material and fingerprint.
func QueryRevision(item Item) string {
	if !validID(item.ID) || item.Generation < 1 {
		return ""
	}
	return hashParts("inventory-query-v1", item.ID, strconv.FormatInt(item.Generation, 10),
		item.Source, item.ClientID, item.UserID, item.Workspace, strings.ToLower(strings.TrimSpace(item.Email)))
}

// QueryUnavailableReason is a public metadata preflight. An empty reason is
// permission to attempt acquisition, not evidence that protected material is
// readable. It never opens a grant or starts an authentication workflow.
func QueryUnavailableReason(item Item) string {
	return queryUnavailableReasonAt(item, time.Now())
}

func queryUnavailableReasonAt(item Item, now time.Time) string {
	switch {
	case !validID(item.ID) || !item.RemovalRequestedAt.IsZero() || !item.RemovedAt.IsZero():
		return "not_found"
	case item.Generation < 1 || item.Revision < 1:
		return "authorization_unavailable"
	case item.Code == "IDENTITY_CONFLICT":
		return "invalid_credentials"
	case item.Code == "LEGACY_REFRESH_INTENT" || item.ActionsForLocalMaterial().CurrentUnconfirmed:
		return "recovery_pending"
	}
	switch item.State {
	case "claimed", "dispatching", "deleting":
		return "busy"
	case "pending", "paused", "available", "needs_update", "local_only", "accepted", "verified",
		"quota_pending", "existing", "deleted", "upload_unknown", "delete_unknown", "quarantined":
		// A remote upload or deletion does not itself rotate the local grant.
	default:
		return "authorization_unavailable"
	}
	if !item.ExpiresAt.IsZero() && !now.Before(item.ExpiresAt) {
		return "authorization_expired"
	}
	return ""
}

// QuerySubject is a detached metadata lookup. Its item may be unavailable for
// a new query while still identifying retained observation history.
type QuerySubject struct {
	Item                  Item
	AuthorizationRevision string
}

func (r *Repository) QuerySubject(ctx context.Context, id string) (QuerySubject, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	item, err := r.GetState(ctx, id)
	if err != nil {
		return QuerySubject{}, err
	}
	return QuerySubject{Item: item, AuthorizationRevision: QueryRevision(item)}, nil
}

// QueryRetainedIDs includes tombstones. Removing local material does not grant
// permission to erase historical observations, including during startup.
func (r *Repository) QueryRetainedIDs(ctx context.Context) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	all, err := r.scanRecords(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(all))
	for _, saved := range all {
		ids = append(ids, saved.Item.ID)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

// QueryLease retains the nonblocking, cross-process item lease until the
// caller finishes its HTTP request and guarded result commit. Cancellation
// invalidates use but intentionally does not release ownership early. The
// application acquires the account/email lease before acquiring this lease.
// The object and its material are private and must never enter an API or log.
type QueryLease struct {
	repo     *Repository
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	released bool
	unlock   func() error
	record   record
	material Material
}

// AcquireQuery reads one already committed generation without changing its
// queue state, target, journal, or material. Positive revision and generation
// values are optional compare-and-swap guards; zero omits the corresponding
// guard. The held item lease excludes removal, activation, import and rotation.
func (r *Repository) AcquireQuery(ctx context.Context, id string, revision, generation int64) (_ *QueryLease, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validID(id) || revision < 0 || generation < 0 {
		return nil, ErrInvalid
	}
	if !r.Available() {
		return nil, ErrUnavailable
	}
	unlock, err := r.lock("item/" + id)
	if err != nil {
		return nil, err
	}
	leaseCtx, cancel := context.WithCancel(ctx)
	lease := &QueryLease{repo: r, ctx: leaseCtx, cancel: cancel, unlock: unlock}
	defer func() {
		if err != nil {
			lease.Release()
		}
	}()
	saved, err := r.load(leaseCtx, id)
	if err != nil {
		return nil, err
	}
	if revision != 0 && saved.Item.Revision != revision || generation != 0 && saved.Item.Generation != generation {
		return nil, ErrConflict
	}
	if err := queryItemAvailable(saved.Item, r.clock()); err != nil {
		return nil, err
	}
	material, err := r.currentMaterial(leaseCtx, saved)
	if err != nil {
		return nil, err
	}
	if err := r.queryRefreshSafety(leaseCtx, material); err != nil {
		return nil, err
	}
	if err := leaseCtx.Err(); err != nil {
		return nil, err
	}
	lease.record, lease.material = saved, material
	return lease, nil
}

func queryItemAvailable(item Item, now time.Time) error {
	switch queryUnavailableReasonAt(item, now) {
	case "":
		return nil
	case "not_found":
		return ErrNotFound
	default:
		return ErrConflict
	}
}

// An older workflow may leave a refresh marker outside the item record. An
// item lock excludes new legacy senders, but existing evidence must still be
// checked on acquisition and commit. Upload ownership is not a read barrier.
func (r *Repository) queryRefreshSafety(ctx context.Context, material Material) error {
	account, err := material.Account()
	if err != nil {
		return err
	}
	credentials, ok := account["credentials"].(map[string]any)
	if !ok || textField(credentials, "refresh_token") == "" {
		return ErrDecrypt
	}
	key := hashParts("refresh", textField(credentials, "refresh_token"))
	intent, err := r.readLegacyIntent(ctx, r.legacyRefreshPath(key), key)
	if err != nil {
		return err
	}
	if intent.Schema != 0 {
		return ErrConflict
	}
	return ctx.Err()
}

func (l *QueryLease) Context() context.Context {
	if l == nil || l.ctx == nil {
		return context.Background()
	}
	return l.ctx
}

func (l *QueryLease) Item() Item {
	if l == nil {
		return Item{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	item := copyItem(l.record.Item)
	item.Actions = item.ActionsForLocalMaterial()
	return item
}

func (l *QueryLease) Material() Material {
	if l == nil {
		return Material{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released || l.ctx == nil || l.ctx.Err() != nil {
		return Material{}
	}
	m := l.material
	m.Source = append([]byte(nil), m.Source...)
	m.Container = append([]byte(nil), m.Container...)
	m.Current = append([]byte(nil), m.Current...)
	return m
}

func (l *QueryLease) AuthorizationRevision() string { return QueryRevision(l.Item()) }

// Validate rechecks the current metadata, protected material and recovery
// evidence under the already held lease. It must never acquire the item lock
// again: callers hold this lease through their final result write.
func (l *QueryLease) Validate() error {
	if l == nil {
		return ErrConflict
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err := l.currentLocked(l.Context(), true)
	return err
}

func sameQueryLifecycle(before, after record) bool {
	a, b := before.Item, after.Item
	return before.Schema == after.Schema && before.ManualClaimFrom == after.ManualClaimFrom &&
		before.Fingerprint == after.Fingerprint && before.MaterialOp == after.MaterialOp &&
		QueryRevision(a) == QueryRevision(b) && a.State == b.State && a.Code == b.Code &&
		a.OperationID == b.OperationID && a.Target == b.Target && a.Instance == b.Instance &&
		a.RemoteID == b.RemoteID && a.Binding == b.Binding && a.Digest == b.Digest &&
		a.ConfigVersion == b.ConfigVersion && a.PolicyVersion == b.PolicyVersion &&
		a.CleanupOperationID == b.CleanupOperationID && a.CleanupConfigVersion == b.CleanupConfigVersion && a.CleanupPolicyVersion == b.CleanupPolicyVersion &&
		a.ExpiresAt.Equal(b.ExpiresAt) && a.RemovalRequestedAt.Equal(b.RemovalRequestedAt) && a.RemovedAt.Equal(b.RemovedAt)
}

func (l *QueryLease) currentLocked(ctx context.Context, checkRevision bool) (record, error) {
	if l.released || l.repo == nil || l.ctx == nil {
		return record{}, ErrConflict
	}
	if err := l.ctx.Err(); err != nil {
		return record{}, err
	}
	if ctx == nil {
		ctx = l.ctx
	}
	if err := ctx.Err(); err != nil {
		return record{}, err
	}
	current, err := l.repo.load(ctx, l.record.Item.ID)
	if err != nil {
		return record{}, err
	}
	if !sameQueryLifecycle(l.record, current) || checkRevision && current.Item.Revision != l.record.Item.Revision {
		return record{}, ErrConflict
	}
	if err := queryItemAvailable(current.Item, l.repo.clock()); err != nil {
		return record{}, err
	}
	material, err := l.repo.currentMaterial(ctx, current)
	if err != nil {
		return record{}, err
	}
	if !sameMaterial(l.material, material) {
		return record{}, ErrConflict
	}
	if err := l.repo.queryRefreshSafety(ctx, material); err != nil {
		return record{}, err
	}
	if err := l.ctx.Err(); err != nil {
		return record{}, err
	}
	return current, ctx.Err()
}

// withCurrent is the package-internal metadata commit boundary. The callback
// receives detached current metadata and uses the already held item lease.
// Only a successful write with unchanged authorization and operation identity
// advances this lease's revision checkpoint. An uncertain write does not.
func (l *QueryLease) withCurrent(ctx context.Context, fn func(record) error) error {
	if l == nil || fn == nil {
		return ErrInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	current, err := l.currentLocked(ctx, true)
	if err != nil {
		return err
	}
	if err := fn(current); err != nil {
		return err
	}
	current, err = l.currentLocked(ctx, false)
	if err != nil {
		return err
	}
	l.record = current
	return nil
}

func (l *QueryLease) Release() {
	if l == nil {
		return
	}
	if l.cancel != nil {
		l.cancel()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return
	}
	l.released = true
	clear(l.material.Source)
	clear(l.material.Container)
	clear(l.material.Current)
	l.material = Material{}
	if l.unlock != nil {
		_ = l.unlock()
		l.unlock = nil
	}
}
