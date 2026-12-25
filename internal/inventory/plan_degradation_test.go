package inventory

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

func TestPlanDegradationPreservesLocalMetadataAndGrant(t *testing.T) {
	r, protector := setup(t)
	source := account(6301)
	// Source extensions must not be able to set the local label.
	source["planDegraded"] = true
	item := importSubscriptionFixture(t, r, "label-import", source)
	if item.PlanDegraded {
		t.Fatal("label derived from an imported document")
	}
	manual := time.Date(2035, 2, 3, 4, 5, 6, 0, time.UTC)
	item, err := r.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, &manual)
	if err != nil {
		t.Fatal(err)
	}
	opens, seals := protector.openCalls.Load(), protector.sealCalls.Load()
	protector.failOpen.Store(true)
	got, err := r.SetPlanDegraded(t.Context(), item.ID, item.Revision, item.Generation, true)
	protector.failOpen.Store(false)
	if err != nil || !got.PlanDegraded || got.Revision != item.Revision+1 || QueryRevision(got) != QueryRevision(item) {
		t.Fatal("local label did not advance only the item revision", err)
	}
	compare := got
	compare.PlanDegraded, compare.Revision = false, item.Revision
	if !reflect.DeepEqual(item, compare) || protector.openCalls.Load() != opens || protector.sealCalls.Load() != seals {
		t.Fatal("label edit changed the operation, history, reminder or protected material")
	}
	lease := acquireQuery(t, r, got)
	if _, err := r.SetPlanDegraded(t.Context(), got.ID, got.Revision, got.Generation, false); !errors.Is(err, ErrConflict) {
		t.Fatal("label edit bypassed the item lease", err)
	}
	updated, err := lease.CommitSubscription(t.Context(), subscriptionObservation(got, "pro"))
	lease.Release()
	if err != nil || updated.Plan != "pro" || !updated.PlanDegraded || updated.ManualExpiresAt != item.ManualExpiresAt {
		t.Fatal("subscription update lost the local label or reminder", err)
	}
	duplicate, err := r.Import(t.Context(), "label-duplicate", []File{wrapped(source)})
	if err != nil || len(duplicate.Results) != 1 || duplicate.Results[0].Status != "duplicate" {
		t.Fatal("duplicate import failed", err)
	}
	restarted := New(filepath.Dir(filepath.Dir(r.root)), protector)
	current, err := restarted.Get(t.Context(), item.ID)
	if err != nil || !reflect.DeepEqual(current, updated) {
		t.Fatal("duplicate import or restart lost the local label", err)
	}
	for _, operation := range []string{"label-restore", "label-replace"} {
		if removeItem(t, restarted, current).Code != "LOCAL_REMOVED" {
			t.Fatal("fixture removal failed")
		}
		removed, err := restarted.Get(t.Context(), current.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := restarted.SetPlanDegraded(t.Context(), removed.ID, removed.Revision, removed.Generation, false); !errors.Is(err, ErrConflict) {
			t.Fatal("removed item accepted a label edit", err)
		}
		if operation == "label-replace" {
			c := source["credentials"].(map[string]any)
			c["access_token"], c["refresh_token"] = "synthetic-new-access", "synthetic-new-refresh"
		}
		current = importSubscriptionFixture(t, restarted, operation, source)
		if current.ID != item.ID || !current.PlanDegraded || current.ManualExpiresAt != item.ManualExpiresAt {
			t.Fatal("restoring the same identity lost its local labels")
		}
	}
	if current.Generation != item.Generation+1 {
		t.Fatal("fixture did not exercise a new generation")
	}
}

func TestPlanDegradationStorageFailureAndUncertainty(t *testing.T) {
	r, _ := setup(t)
	item := importItem(t, r, 6302)
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		return io.ErrShortWrite
	}
	if result, err := r.SetPlanDegraded(t.Context(), item.ID, item.Revision, item.Generation, true); !errors.Is(err, ErrUnavailable) || result.ID != "" {
		t.Fatal("definite write failure reported as success", err)
	}
	if current, err := r.Get(t.Context(), item.ID); err != nil || !reflect.DeepEqual(current, item) {
		t.Fatal("failed label edit changed stored data", err)
	}
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if err := write(ctx, path, data); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	if result, err := r.SetPlanDegraded(t.Context(), item.ID, item.Revision, item.Generation, true); !errors.Is(err, ErrUncertain) || result.ID != "" {
		t.Fatal("uncertain label edit acknowledged", err)
	}
	current, err := r.Get(t.Context(), item.ID)
	if err != nil || !current.PlanDegraded || current.Revision != item.Revision+1 {
		t.Fatal("readback lost the visible replacement", err)
	}
	if _, err := r.SetPlanDegraded(t.Context(), item.ID, item.Revision, item.Generation, false); !errors.Is(err, ErrConflict) {
		t.Fatal("stale edit overwrote an unconfirmed label", err)
	}
}
