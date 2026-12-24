package inventory

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestManualExpiryIsMetadataOnlyForPausedOrExpiredGrants(t *testing.T) {
	for _, state := range []string{"available", "paused", "refresh_save_pending", "upload_unknown"} {
		t.Run(state, func(t *testing.T) {
			r, protector := setup(t)
			item := importItem(t, r, 6201)
			rec, err := r.load(t.Context(), item.ID)
			if err != nil {
				t.Fatal(err)
			}
			rec.Item.State, rec.Item.Code, rec.Item.OperationID = state, "existing-recovery-code", "existing-operation"
			rec.Item.ExpiresAt = time.Now().Add(-time.Hour)
			rec.Item.SubscriptionExpiresAt = "2032-01-01T00:00:00Z"
			if err := r.writeRecord(t.Context(), r.itemPath(item.ID), rec); err != nil {
				t.Fatal(err)
			}
			item, err = r.Get(t.Context(), item.ID)
			if err != nil {
				t.Fatal(err)
			}
			beforeMaterial, _ := os.ReadFile(r.materialPath(item.ID, item.Generation))
			opens := protector.openCalls.Load()
			protector.failOpen.Store(true)
			expires := time.Date(2034, 2, 3, 12, 5, 6, 0, time.FixedZone("fixture", 8*60*60))
			updated, err := r.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, &expires)
			if err != nil || updated.ManualExpiresAt != "2034-02-03T04:05:06Z" || updated.Revision != item.Revision+1 || protector.openCalls.Load() != opens {
				t.Fatal("manual expiry required protected material or was not stored", err)
			}
			compare := updated
			compare.ManualExpiresAt, compare.Revision = item.ManualExpiresAt, item.Revision
			if !reflect.DeepEqual(compare, item) {
				t.Fatal("manual expiry changed queue, recovery evidence, grant or subscription")
			}
			if _, err := r.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, nil); !errors.Is(err, ErrConflict) {
				t.Fatal("stale revision overwrote metadata", err)
			}
			if _, err := r.SetManualExpiry(t.Context(), item.ID, updated.Revision, item.Generation+1, nil); !errors.Is(err, ErrConflict) {
				t.Fatal("wrong generation overwrote metadata", err)
			}
			cleared, err := r.SetManualExpiry(t.Context(), item.ID, updated.Revision, item.Generation, nil)
			if err != nil || cleared.ManualExpiresAt != "" || cleared.SubscriptionExpiresAt != item.SubscriptionExpiresAt || !cleared.ExpiresAt.Equal(item.ExpiresAt) || cleared.Revision != item.Revision+2 {
				t.Fatal("clear erased subscription date or token lifetime", err)
			}
			afterMaterial, _ := os.ReadFile(r.materialPath(item.ID, item.Generation))
			if !bytes.Equal(beforeMaterial, afterMaterial) {
				t.Fatal("manual deadline rewrote authorization")
			}
		})
	}
}

func TestManualExpiryRejectsUnsettledRemovedInvalidAndCanceledWrites(t *testing.T) {
	for _, scenario := range []string{"save-pending", "removal-pending", "removed", "zero-date", "out-of-range-date", "cancelled", "revision-overflow"} {
		t.Run(scenario, func(t *testing.T) {
			r, _ := setup(t)
			item := importItem(t, r, 6202)
			rec, err := r.load(t.Context(), item.ID)
			if err != nil {
				t.Fatal(err)
			}
			expires := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch scenario {
			case "save-pending":
				rec.Item.State = "save_pending"
			case "removal-pending":
				rec.Item.RemovalRequestedAt = time.Now().UTC()
			case "removed":
				rec.Item.RemovalRequestedAt, rec.Item.RemovedAt = time.Now().UTC(), time.Now().UTC()
			case "zero-date":
				expires = time.Time{}
			case "out-of-range-date":
				expires = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
			case "cancelled":
				cancel()
			case "revision-overflow":
				rec.Item.Revision = math.MaxInt64
			}
			if err := r.writeRecord(t.Context(), r.itemPath(item.ID), rec); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(r.itemPath(item.ID))
			if updated, err := r.SetManualExpiry(ctx, item.ID, rec.Item.Revision, rec.Item.Generation, &expires); err == nil || updated.ID != "" {
				t.Fatal("invalid manual metadata update accepted", scenario)
			}
			after, _ := os.ReadFile(r.itemPath(item.ID))
			if !bytes.Equal(before, after) {
				t.Fatal("rejected metadata update rewrote item")
			}
		})
	}
}
