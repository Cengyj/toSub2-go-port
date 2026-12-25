package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"testing"

	"tosub2-go-port/internal/store"
)

func planLabelSelection(j *Job) PlanDegradationSelection {
	return PlanDegradationSelection{ID: j.ID, Email: j.Email, CreatedAt: j.CreatedAt, PlanDegraded: j.PlanDegraded}
}

func TestPlanDegradationPreservesOperationReminderAndSubscription(t *testing.T) {
	m, st, job, digest := subscriptionManagerFixture(t)
	vault := &expiryForbiddenVault{}
	m.SetCredentialStore(vault)
	lease := accountQueryLease(t, m, t.Context(), job.ID)
	edited, err := m.SetPlanDegradedChecked(t.Context(), job.ID, true, planLabelSelection(job))
	if err != nil || !edited.PlanDegraded || !edited.UpdatedAt.After(job.UpdatedAt) || edited.AccountVersion() != job.AccountVersion() || !lease.Valid() {
		t.Fatal("label did not advance independently of the active query", err)
	}
	compare := *edited
	compare.PlanDegraded, compare.UpdatedAt, compare.displayUpdate = false, job.UpdatedAt, job.displayUpdate
	if !reflect.DeepEqual(&compare, job) || vault.calls != 0 || len(m.pending) != 0 {
		t.Fatal("label edit modified other account state or touched private data")
	}
	if _, err := m.SetPlanDegradedChecked(t.Context(), job.ID, true, planLabelSelection(job)); !errors.Is(err, ErrPlanDegradationChanged) {
		t.Fatal("stale selection acknowledged as an unchanged save", err)
	}
	refreshed, err := lease.CommitSubscription(t.Context(), subscriptionObservationFixture(), digest)
	lease.Release()
	if err != nil || !refreshed.PlanDegraded || refreshed.ManualExpiresAt != job.ManualExpiresAt || refreshed.PlanType != "pro" {
		t.Fatal("subscription update overwrote a local label or reminder", err)
	}
	restored := NewManager(t.Context(), 1, st, nil)
	defer restored.cancel()
	if err := restored.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, ok := restored.Get(job.ID)
	if !ok || !got.PlanDegraded || got.AccountVersion() != job.AccountVersion() || got.ManualExpiresAt != job.ManualExpiresAt {
		t.Fatal("restart lost the label, reminder or observation version")
	}
	cleared, err := restored.SetManualExpiryContext(t.Context(), job.ID, nil)
	if err != nil || !cleared.PlanDegraded || cleared.ManualExpiresAt != "" {
		t.Fatal("clearing the reminder also cleared the label", err)
	}
}

func TestPlanDegradationReimportAndTrashRestoreRetainEachRecord(t *testing.T) {
	m, st, vault := trashManager(t)
	defer m.cancel()
	const email = "plan-history@example.test"
	for _, id := range []string{"older", "newer"} {
		job, err := m.Submit(Spec{ID: id, Email: email, ImportOnly: true})
		if err != nil || job.PlanDegraded {
			t.Fatal("new accounts must have the default label", err)
		}
	}
	selected, _ := m.Get("newer")
	edited, err := m.SetPlanDegradedChecked(t.Context(), selected.ID, true, planLabelSelection(selected))
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []map[string]any{nil, {"password": "synthetic-updated-profile"}} {
		got, created, err := m.SubmitUniqueEmail(Spec{Email: email, ImportOnly: true, Input: input})
		if err != nil || created || got.ID != edited.ID || !got.PlanDegraded || len(m.pending) != 0 {
			t.Fatal("duplicate import lost label or scheduled work", err)
		}
	}
	if n, err := m.TrashAccounts(t.Context(), []string{edited.ID}); err != nil || n != 1 {
		t.Fatal("trash failed", err)
	}
	if _, err := m.SetPlanDegradedChecked(t.Context(), edited.ID, false, planLabelSelection(edited)); !errors.Is(err, ErrPlanDegradationChanged) {
		t.Fatal("removed account accepted a label edit", err)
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
	old, _ := restored.Get("older")
	newer, _ := restored.Get("newer")
	if old == nil || newer == nil || old.PlanDegraded || !newer.PlanDegraded || len(restored.pending) != 0 {
		t.Fatal("label changed owners or restoration scheduled work")
	}
}

func TestPlanDegradationPersistenceAndCancellation(t *testing.T) {
	m, st := accountQueryManager(t)
	j := accountQueryJob(t, m, "label-write", "label-write@example.test")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.SetPlanDegradedChecked(ctx, j.ID, true, planLabelSelection(j)); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled label edit was not rejected", err)
	}
	writes := 0
	m.metadataWriter = func(ctx context.Context, name string, data any) error {
		writes++
		if writes == 1 {
			return io.ErrShortWrite
		}
		if err := st.WriteBytes(ctx, name, []byte(data.(json.RawMessage))); err != nil {
			return err
		}
		if writes == 2 {
			return store.ErrDurabilityUncertain
		}
		return nil
	}
	for _, want := range []error{ErrAdmissionPersistence, ErrAdmissionUncertain} {
		if result, err := m.SetPlanDegradedChecked(t.Context(), j.ID, true, planLabelSelection(j)); result != nil || !errors.Is(err, want) {
			t.Fatal("failed or uncertain label edit reported success", err)
		}
		visible, _ := m.Get(j.ID)
		if visible.PlanDegraded != (want == ErrAdmissionUncertain) || visible.AccountVersion() != j.AccountVersion() {
			t.Fatal("replacement visibility or operation version changed incorrectly")
		}
	}
	current, _ := m.Get(j.ID)
	for range 2 {
		if _, err := m.SetPlanDegradedChecked(t.Context(), j.ID, true, planLabelSelection(current)); err != nil || writes != 3 {
			t.Fatal("same-value save should flush only an unresolved write", err)
		}
	}
}
