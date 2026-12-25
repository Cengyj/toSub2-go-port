package inventory

import (
	"context"
	"time"
)

// ExpirationUnavailableReason concerns local display metadata only. An expired
// token or paused automatic stock does not prevent editing a manual deadline.
func ExpirationUnavailableReason(item Item) string {
	if !item.RemovedAt.IsZero() || !item.RemovalRequestedAt.IsZero() {
		return "凭证已删除或正在删除，不能修改到期时间"
	}
	if item.State == "save_pending" {
		return "凭证导入尚未完成，请先核实本地保存结果"
	}
	return ""
}

func (r *Repository) SetManualExpiry(ctx context.Context, id string, revision, generation int64, value *time.Time) (Item, error) {
	expires := ""
	if value != nil {
		var ok bool
		expires, ok = subscriptionExpiry(value.UTC().Format(time.RFC3339Nano))
		if !ok {
			return Item{}, ErrInvalid
		}
	}
	return r.editLocalDisplay(ctx, id, revision, generation, func(item *Item) {
		item.ManualExpiresAt = expires
	})
}

// SetRotation only edits the user's reminder. It never rotates a credential
// or changes the account, subscription, or token expiry.
func (r *Repository) SetRotation(ctx context.Context, id string, revision, generation int64, value *time.Time) (Item, error) {
	rotationAt := ""
	if value != nil {
		var ok bool
		rotationAt, ok = subscriptionExpiry(value.UTC().Format(time.RFC3339Nano))
		if !ok {
			return Item{}, ErrInvalid
		}
	}
	return r.editLocalDisplay(ctx, id, revision, generation, func(item *Item) {
		item.RotationAt = rotationAt
	})
}

// SetPlanDegraded stores a manual label without reading the protected material
// or changing the grant, probe results, operation history, or queue state.
func (r *Repository) SetPlanDegraded(ctx context.Context, id string, revision, generation int64, degraded bool) (Item, error) {
	return r.editLocalDisplay(ctx, id, revision, generation, func(item *Item) {
		item.PlanDegraded = degraded
	})
}

func (r *Repository) editLocalDisplay(ctx context.Context, id string, revision, generation int64, update func(*Item)) (Item, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Item{}, err
	}
	if !validID(id) || revision < 1 || generation < 1 {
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
	if rec.Item.Revision != revision || rec.Item.Generation != generation || ExpirationUnavailableReason(rec.Item) != "" {
		return Item{}, ErrConflict
	}
	update(&rec.Item)
	return r.saveDisplayMetadata(ctx, rec)
}
