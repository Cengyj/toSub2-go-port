package jobs

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func rotationSelection(j *Job) RotationSelection {
	return RotationSelection{ID: j.ID, Email: j.Email, CreatedAt: j.CreatedAt, RotationAt: j.RotationAt}
}

func TestPlanRotationDefaultsOnceAtAccountCreation(t *testing.T) {
	m, st, vault := trashManager(t)
	defer m.cancel()
	first, err := m.Submit(Spec{ID: "direct-import", Email: "direct-import@example.test", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	second, created, err := m.SubmitUniqueEmail(Spec{Email: "unique-import@example.test", ImportOnly: true})
	if err != nil || !created {
		t.Fatal("unique import did not create an account", err)
	}
	for _, j := range []*Job{first, second} {
		if j.RotationAt != j.CreatedAt.UTC().Add(5*time.Hour).Format(time.RFC3339Nano) ||
			j.ManualExpiresAt != "" || j.SubscriptionExpiresAt != "" || j.PlanDegraded ||
			j.Status != StatusImported || j.Attempts != 0 || len(m.pending) != 0 {
			t.Fatal("new account did not get an independent five-hour reminder")
		}
	}
	if _, err := m.SetRotationChecked(t.Context(), second.ID, nil, rotationSelection(second)); err != nil {
		t.Fatal(err)
	}
	reopened := NewManager(t.Context(), 1, st, nil)
	defer reopened.cancel()
	reopened.SetCredentialStore(vault)
	if err := reopened.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		job  *Job
		want string
	}{{first, first.RotationAt}, {second, ""}} {
		current, ok := reopened.Get(row.job.ID)
		if !ok || current.RotationAt != row.want {
			t.Fatal("restart reset the initial reminder or a long-term selection")
		}
		for _, input := range []map[string]any{nil, {"password": "synthetic-new-profile"}} {
			got, created, err := reopened.SubmitUniqueEmail(Spec{Email: row.job.Email, ImportOnly: true, Input: input})
			if err != nil || created || got.ID != row.job.ID || got.RotationAt != row.want || got.ManualExpiresAt != "" {
				t.Fatal("reimport reset the reminder, long-term choice or account expiry", err)
			}
		}
	}
}

func TestPlanRotationIndependentOfExpiryAndSubscription(t *testing.T) {
	m, st, job, digest := subscriptionManagerFixture(t)
	if job.ManualExpiresAt == "" || job.SubscriptionExpiresAt == "" || job.RotationAt != job.CreatedAt.Add(5*time.Hour).Format(time.RFC3339Nano) {
		t.Fatal("existing expiry changed the default reminder")
	}
	lease := accountQueryLease(t, m, t.Context(), job.ID)
	label, err := m.SetPlanDegradedChecked(t.Context(), job.ID, true, planLabelSelection(job))
	if err != nil {
		t.Fatal(err)
	}
	// Changing a label must not invalidate an independently selected reminder.
	at := time.Date(2032, 1, 1, 5, 30, 0, 123456789, time.FixedZone("fixture", 8*3600))
	const want = "2031-12-31T21:30:00.123456789Z"
	edited, err := m.SetRotationChecked(t.Context(), job.ID, &at, rotationSelection(job))
	if err != nil || edited.RotationAt != want || edited.AccountVersion() != job.AccountVersion() || !lease.Valid() {
		t.Fatal("rotation did not preserve query identity or timestamp precision", err)
	}
	compare := *edited
	compare.RotationAt, compare.UpdatedAt, compare.displayUpdate = label.RotationAt, label.UpdatedAt, label.displayUpdate
	if !reflect.DeepEqual(&compare, label) || len(m.pending) != 0 {
		t.Fatal("rotation changed account state, expiry, label or queue")
	}
	if _, err := m.SetRotationChecked(t.Context(), job.ID, &at, rotationSelection(job)); !errors.Is(err, ErrRotationChanged) {
		t.Fatal("stale original reminder acknowledged even for a same-value write", err)
	}
	if current, err := m.SetManualExpiryContext(t.Context(), job.ID, nil); err != nil || current.RotationAt != want {
		t.Fatal("clearing manual expiry changed rotation", err)
	}
	expiry := "2034-02-02T19:00:00Z"
	observation := subscriptionObservationFixture()
	observation.ExpiresAt = &expiry
	updated, err := lease.CommitSubscription(t.Context(), observation, digest)
	lease.Release()
	if err != nil || updated.RotationAt != want || updated.SubscriptionExpiresAt != expiry || !updated.PlanDegraded {
		t.Fatal("subscription refresh changed local metadata", err)
	}
	if date, source := EffectiveExpiry(updated); date != expiry || source != "subscription" {
		t.Fatal("rotation overrode subscription expiry")
	}
	reloaded := NewManager(t.Context(), 1, st, nil)
	defer reloaded.cancel()
	if err := reloaded.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, created, err := reloaded.SubmitUniqueEmail(Spec{Email: job.Email, ImportOnly: true})
	if err != nil || created || current.RotationAt != want || current.ManualExpiresAt != "" || current.SubscriptionExpiresAt != expiry {
		t.Fatal("restart or reimport lost reminder or changed expiry", err)
	}
	manual := at.Add(24 * time.Hour)
	if _, err := reloaded.SetManualExpiryContext(t.Context(), job.ID, &manual); err != nil {
		t.Fatal(err)
	}
	cleared, err := reloaded.SetRotationChecked(t.Context(), job.ID, nil, rotationSelection(current))
	if err != nil || cleared.RotationAt != "" || !cleared.PlanDegraded || cleared.SubscriptionExpiresAt != expiry ||
		cleared.ManualExpiresAt != manual.UTC().Format(time.RFC3339Nano) || cleared.AccountVersion() != job.AccountVersion() {
		t.Fatal("long-term selection changed expiry, operation or label", err)
	}
}

func TestPlanRotationRejectsStaleInvalidOrCanceledEdits(t *testing.T) {
	m, _ := accountQueryManager(t)
	j := accountQueryJob(t, m, "rotation-rejected", "rotation-rejected@example.test")
	at := time.Date(2030, 10, 11, 12, 13, 0, 0, time.UTC)
	for _, change := range []func(*RotationSelection){
		func(s *RotationSelection) { s.ID = "different" },
		func(s *RotationSelection) { s.Email = "different@example.test" },
		func(s *RotationSelection) { s.CreatedAt = s.CreatedAt.Add(time.Nanosecond) },
		func(s *RotationSelection) { s.RotationAt = at.Format(time.RFC3339) },
	} {
		expected := rotationSelection(j)
		change(&expected)
		if _, err := m.SetRotationChecked(t.Context(), j.ID, &at, expected); !errors.Is(err, ErrRotationChanged) {
			t.Fatal("stale rotation edit accepted", err)
		}
	}
	for _, invalid := range []time.Time{{}, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if _, err := m.SetRotationChecked(t.Context(), j.ID, &invalid, rotationSelection(j)); err == nil {
			t.Fatal("invalid rotation was saved")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.SetRotationChecked(ctx, j.ID, &at, rotationSelection(j)); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled rotation edit accepted", err)
	}
	if got, _ := m.Get(j.ID); !reflect.DeepEqual(got, j) {
		t.Fatal("failed edit modified the record")
	}
}

func TestPlanRotationLegacyAndInvalidMetadataRemainLongTerm(t *testing.T) {
	for _, extra := range []string{"", `,"rotation_at":null`, `,"rotation_at":123`, `,"rotation_at":"invalid"`} {
		job, ok := decodeJobRecord([]byte(`{"id":"old","email":"old@example.test","manual_expires_at":"2031-02-01T00:00:00Z"` + extra + `}`))
		if !ok || job.RotationAt != "" || job.ManualExpiresAt != "2031-02-01T00:00:00Z" {
			t.Fatal("missing or malformed reminder discarded history or inferred rotation")
		}
	}
	if SanitizeJobForPublic(&Job{RotationAt: "synthetic-invalid"}).RotationAt != "" {
		t.Fatal("public reminder contained arbitrary text")
	}
}

func TestPlanRotationSurvivesProfileReimportAndTrash(t *testing.T) {
	m, st, vault := trashManager(t)
	defer m.cancel()
	job, err := m.Submit(Spec{ID: "rotation-owner", Email: "rotation-owner@example.test", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2032, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := m.SetRotationChecked(t.Context(), job.ID, &at, rotationSelection(job)); err != nil {
		t.Fatal(err)
	}
	updated, created, err := m.SubmitUniqueEmail(Spec{Email: job.Email, ImportOnly: true, Input: map[string]any{"password": "synthetic-updated-profile"}})
	if err != nil || created || updated.ID != job.ID || updated.RotationAt != at.Format(time.RFC3339) || updated.ManualExpiresAt != "" {
		t.Fatal("profile reimport lost the reminder or created an expiry", err)
	}
	if value, source := EffectiveExpiry(updated); value != "" || source != "unknown" {
		t.Fatal("rotation alone produced an account expiry")
	}
	if n, err := m.TrashAccounts(t.Context(), []string{job.ID}); err != nil || n != 1 {
		t.Fatal("trash failed", err)
	}
	restored := NewManager(t.Context(), 1, st, nil)
	defer restored.cancel()
	restored.SetCredentialStore(vault)
	if err := restored.Restore(t.Context()); err != nil || len(restored.ListTrash()) != 1 {
		t.Fatal("trash did not survive restart", err)
	}
	if n, err := restored.RestoreTrash(t.Context(), []string{restored.ListTrash()[0].ID}); err != nil || n != 1 {
		t.Fatal("restore failed", err)
	}
	if got, ok := restored.Get(job.ID); !ok || got.RotationAt != updated.RotationAt || got.ManualExpiresAt != "" || len(restored.pending) != 0 {
		t.Fatal("restoring history lost the reminder, changed expiry or queued work")
	}
}
