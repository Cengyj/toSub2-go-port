package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestPlanRotationDefaultsOnceAtInventoryReservation(t *testing.T) {
	r, protector := setup(t)
	now := time.Date(2030, 12, 31, 22, 15, 30, 123456789, time.UTC)
	r.clock = func() time.Time { return now }
	source := account(6306)
	files := []File{wrapped(source)}
	protector.failOpen.Store(true)
	batch, err := r.Import(t.Context(), "rotation-initial", files)
	protector.failOpen.Store(false)
	if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "save_pending" {
		t.Fatal("could not stage an interrupted first import", err)
	}
	initial, err := r.Get(t.Context(), batch.Results[0].ID)
	const want = "2031-01-01T03:15:30.123456789Z"
	if err != nil || !initial.ImportedAt.Equal(now) || initial.RotationAt != want ||
		initial.ManualExpiresAt != "" || initial.SubscriptionExpiresAt != "" || initial.PlanDegraded ||
		initial.Revision != 1 || len(initial.History) != 1 {
		t.Fatal("first reservation did not set exactly one five-hour reminder", err)
	}
	now = now.Add(24 * time.Hour)
	restarted := New(filepath.Dir(filepath.Dir(r.root)), protector)
	restarted.clock = func() time.Time { return now }
	current, err := restarted.ConfirmImport(t.Context(), initial.ID, initial.Revision)
	if err != nil || current.RotationAt != want || current.Revision != 2 || len(current.History) != 2 || current.State != "available" {
		t.Fatal("confirming the reservation restarted its elapsed reminder or changed history", err)
	}
	cleared, err := restarted.SetRotation(t.Context(), current.ID, current.Revision, current.Generation, nil)
	if err != nil || cleared.RotationAt != "" {
		t.Fatal("could not select long-term use", err)
	}
	now = now.Add(24 * time.Hour)
	duplicate, err := restarted.Import(t.Context(), "rotation-repeat", files)
	if err != nil || len(duplicate.Results) != 1 || duplicate.Results[0].Status != "duplicate" {
		t.Fatal("repeat import failed", err)
	}
	got, err := restarted.Get(t.Context(), current.ID)
	if err != nil || !reflect.DeepEqual(got, cleared) {
		t.Fatal("reimport reset an explicit long-term selection", err)
	}
	if removeItem(t, restarted, got).Code != "LOCAL_REMOVED" {
		t.Fatal("fixture removal failed")
	}
	c := source["credentials"].(map[string]any)
	c["access_token"], c["refresh_token"] = "synthetic-replaced-access", "synthetic-replaced-refresh"
	replaced := importSubscriptionFixture(t, restarted, "rotation-replace-long-term", source)
	if replaced.Generation != got.Generation+1 || replaced.RotationAt != "" || replaced.ManualExpiresAt != "" {
		t.Fatal("replacement applied a new default to a long-term identity")
	}
}

func TestPlanRotationIndependentOfExpiryAndGrant(t *testing.T) {
	r, protector := setup(t)
	source := account(6303)
	source["rotationAt"] = "2030-01-01T00:00:00Z"
	source["credentials"].(map[string]any)["subscription_expires_at"] = "2031-02-01T00:00:00Z"
	item := importSubscriptionFixture(t, r, "rotation-label-import", source)
	manual := time.Date(2035, 2, 3, 4, 5, 6, 0, time.UTC)
	item, err := r.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, &manual)
	if err != nil || item.RotationAt != item.ImportedAt.UTC().Add(5*time.Hour).Format(time.RFC3339Nano) || item.SubscriptionExpiresAt == "" {
		t.Fatal("source fields or local expiry changed the default reminder", err)
	}
	item, err = r.SetPlanDegraded(t.Context(), item.ID, item.Revision, item.Generation, true)
	if err != nil {
		t.Fatal(err)
	}
	opens, seals := protector.openCalls.Load(), protector.sealCalls.Load()
	protector.failOpen.Store(true)
	at := time.Date(2032, 1, 1, 5, 30, 0, 123456789, time.FixedZone("fixture", 8*3600))
	const want = "2031-12-31T21:30:00.123456789Z"
	got, err := r.SetRotation(t.Context(), item.ID, item.Revision, item.Generation, &at)
	protector.failOpen.Store(false)
	if err != nil || got.RotationAt != want || got.Revision != item.Revision+1 || QueryRevision(got) != QueryRevision(item) {
		t.Fatal("local rotation did not preserve query identity or time precision", err)
	}
	compare := got
	compare.RotationAt, compare.Revision = item.RotationAt, item.Revision
	if !reflect.DeepEqual(item, compare) || protector.openCalls.Load() != opens || protector.sealCalls.Load() != seals {
		t.Fatal("rotation changed unrelated metadata, operation, history or protected material")
	}
	lease := acquireQuery(t, r, got)
	if _, err := r.SetRotation(t.Context(), got.ID, got.Revision, got.Generation, nil); !errors.Is(err, ErrConflict) {
		t.Fatal("reminder bypassed the item lease", err)
	}
	updated, err := lease.CommitSubscription(t.Context(), subscriptionObservation(got, "pro"))
	lease.Release()
	if err != nil || updated.Plan != "pro" || updated.RotationAt != want || !updated.PlanDegraded || updated.ManualExpiresAt != item.ManualExpiresAt {
		t.Fatal("subscription refresh changed local metadata", err)
	}
	dup, err := r.Import(t.Context(), "rotation-label-duplicate", []File{wrapped(source)})
	if err != nil || len(dup.Results) != 1 || dup.Results[0].Status != "duplicate" {
		t.Fatal("duplicate import failed", err)
	}
	restarted := New(filepath.Dir(filepath.Dir(r.root)), protector)
	current, err := restarted.Get(t.Context(), item.ID)
	if err != nil || !reflect.DeepEqual(current, updated) {
		t.Fatal("duplicate import or restart changed reminder or expiry", err)
	}
	if removeItem(t, restarted, current).Code != "LOCAL_REMOVED" {
		t.Fatal("fixture removal failed")
	}
	c := source["credentials"].(map[string]any)
	c["access_token"], c["refresh_token"] = "synthetic-new-access", "synthetic-new-refresh"
	replaced := importSubscriptionFixture(t, restarted, "rotation-label-replacement", source)
	if replaced.Generation != item.Generation+1 || replaced.RotationAt != want || replaced.ManualExpiresAt != item.ManualExpiresAt || !replaced.PlanDegraded {
		t.Fatal("a new generation for the same identity dropped local metadata")
	}
	newManual := manual.Add(time.Hour)
	replaced, err = restarted.SetManualExpiry(t.Context(), replaced.ID, replaced.Revision, replaced.Generation, &newManual)
	if err != nil || replaced.RotationAt != want {
		t.Fatal("manual expiry changed the rotation reminder", err)
	}
	cleared, err := restarted.SetRotation(t.Context(), replaced.ID, replaced.Revision, replaced.Generation, nil)
	if err != nil || cleared.RotationAt != "" || cleared.Revision != replaced.Revision+1 || !cleared.PlanDegraded ||
		cleared.ManualExpiresAt != newManual.Format(time.RFC3339) || cleared.SubscriptionExpiresAt != replaced.SubscriptionExpiresAt || !cleared.ExpiresAt.Equal(replaced.ExpiresAt) {
		t.Fatal("long-term selection changed expiry, label or grant", err)
	}
}

func TestPlanRotationRejectsStaleInvalidOrCanceledEdits(t *testing.T) {
	r, _ := setup(t)
	item := importItem(t, r, 6304)
	at := time.Date(2033, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, pair := range [][2]int64{{item.Revision + 1, item.Generation}, {item.Revision, item.Generation + 1}} {
		if _, err := r.SetRotation(t.Context(), item.ID, pair[0], pair[1], &at); !errors.Is(err, ErrConflict) {
			t.Fatal("stale rotation edit accepted", err)
		}
	}
	for _, invalid := range []time.Time{{}, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if _, err := r.SetRotation(t.Context(), item.ID, item.Revision, item.Generation, &invalid); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid rotation edit accepted", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.SetRotation(ctx, item.ID, item.Revision, item.Generation, &at); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled rotation edit accepted", err)
	}
	if current, err := r.Get(t.Context(), item.ID); err != nil || !reflect.DeepEqual(current, item) {
		t.Fatal("rejected rotation edit changed stored data", err)
	}
}

func TestPlanRotationLegacyAndInvalidMetadataRemainLongTerm(t *testing.T) {
	r, _ := setup(t)
	item := importItem(t, r, 6305)
	record, err := r.load(t.Context(), item.ID)
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(raw(record), &stored); err != nil {
		t.Fatal(err)
	}
	fields := stored["item"].(map[string]any)
	fields["manualExpiresAt"] = "2031-02-01T00:00:00Z"
	delete(fields, "rotationAt")
	for _, invalid := range []bool{false, true} {
		if invalid {
			fields["rotationAt"] = "synthetic-invalid"
		}
		if err := r.writeRecord(t.Context(), r.itemPath(item.ID), stored); err != nil {
			t.Fatal(err)
		}
		got, err := r.Get(t.Context(), item.ID)
		if err != nil || got.RotationAt != "" || got.ManualExpiresAt != fields["manualExpiresAt"] {
			t.Fatal("missing or invalid rotation inferred a reminder or changed manual expiry", err)
		}
	}
}
