package jobs

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"tosub2-go-port/internal/store"
)

func duplicateExpiryFixture(t *testing.T) (*Manager, *store.Store, *Job) {
	t.Helper()
	m, st := accountQueryManager(t)
	m.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
	j, created, err := m.SubmitUniqueEmail(Spec{ID: "expiry-import", Email: "expiry@example.invalid", ImportOnly: true,
		Input: map[string]any{"proxyUrl": "http://proxy-one.invalid:8080", "manualExpiresAt": "2030-01-01T00:00:00Z"}})
	if err != nil || !created {
		t.Fatal("create an imported account", err)
	}
	return m, st, j
}

func TestDuplicateExpiryImportDistinguishesProfileChanges(t *testing.T) {
	for _, change := range []string{"date", "clear", "same", "profile"} {
		t.Run(change, func(t *testing.T) {
			m, st, job := duplicateExpiryFixture(t)
			// A completed child can still own the row. A real profile change
			// can supersede it, but an expiry reminder must leave it alone.
			j := m.jobs[job.ID]
			j.Automation = AutomationRef{CycleID: "cycle-one", ChildID: "child-one", Purpose: AutomaticPurposeReplenishAccount,
				PolicyRevision: 1, Target: UploadTargetCPA, ConfigRevision: "configuration-one"}
			j.automaticReceiptFinal, j.AutomationResultSaved = true, true
			before := cloneJob(j)
			lease := accountQueryLease(t, m, t.Context(), job.ID)
			writes := 0
			m.metadataWriter = func(ctx context.Context, name string, data any) error {
				writes++
				return st.WriteJSON(ctx, name, data)
			}
			expires, proxy := "2031-02-03T04:05:00Z", job.Input["proxyUrl"]
			switch change {
			case "same":
				expires = job.ManualExpiresAt
			case "clear":
				expires = ""
			case "profile":
				proxy = "http://proxy-two.invalid:8080"
			}
			got, created, err := m.SubmitUniqueEmail(Spec{Email: " EXPIRY@example.invalid ", ImportOnly: true,
				Input: map[string]any{"proxyUrl": proxy, "manualExpiresAt": expires}})
			if err != nil || created || got.ID != job.ID || got.ManualExpiresAt != expires || len(m.jobs) != 1 || len(m.pending) != 0 {
				t.Fatal("duplicate import did not update exactly one record", err)
			}
			if change == "profile" {
				if got.Input["proxyUrl"] != proxy || got.LastOperationType != "account_update" || got.LastOperationAt.Equal(before.LastOperationAt) ||
					got.Automation.ChildID != "" || lease.Valid() || lease.Context().Err() == nil || writes != 1 {
					t.Fatal("a profile replacement was treated as a display edit")
				}
				return
			}
			wantWrites := 1
			if change == "same" {
				wantWrites = 0
			}
			if writes != wantWrites || !lease.Valid() || !got.LastOperationAt.Equal(before.LastOperationAt) || got.Automation != before.Automation {
				t.Fatalf("expiry superseded work: writes=%d, query valid=%t, operation changed=%t, child retained=%t",
					writes, lease.Valid(), !got.LastOperationAt.Equal(before.LastOperationAt), got.Automation == before.Automation)
			}
			got.ManualExpiresAt, got.UpdatedAt, got.displayUpdate = before.ManualExpiresAt, before.UpdatedAt, before.displayUpdate
			if !reflect.DeepEqual(got, before) {
				t.Fatal("importing a display edit changed another field")
			}
		})
	}
}

func TestDuplicateExpiryImportPreservesQueueAndValidatesOtherChanges(t *testing.T) {
	m, _, job := duplicateExpiryFixture(t)
	j := m.jobs[job.ID]
	j.Status, j.OperationStatus = StatusQueued, "queued"
	m.pending = []*Job{j}
	vault := &expiryForbiddenVault{}
	m.SetCredentialStore(vault)
	spec := Spec{Email: job.Email, ImportOnly: true, Input: map[string]any{"proxyUrl": job.Input["proxyUrl"], "manualExpiresAt": "2031-01-01T00:00:00Z"}}
	updated, created, err := m.SubmitUniqueEmail(spec)
	if err != nil || created || !updated.LastOperationAt.Equal(job.LastOperationAt) || updated.ManualExpiresAt != spec.Input["manualExpiresAt"] ||
		vault.calls != 0 || len(m.pending) != 1 || m.pending[0] != j || m.restart[job.ID] {
		t.Fatal("queued display edit touched the queue, operation or credential store", err, vault.calls)
	}
	spec.Input["proxyUrl"] = "http://changed.invalid:8080"
	if _, _, err := m.SubmitUniqueEmail(spec); err == nil || vault.calls != 0 || j.Input["proxyUrl"] != job.Input["proxyUrl"] {
		t.Fatal("queued profile replacement bypassed the busy check")
	}
	m.pending, j.Status = nil, StatusImported
	spec.Input["proxyUrl"], spec.Input["manualExpiresAt"] = job.Input["proxyUrl"], ""
	spec.Input["email"] = "someone-else@example.invalid"
	if _, _, err := m.SubmitUniqueEmail(spec); err == nil || j.ManualExpiresAt != updated.ManualExpiresAt {
		t.Fatal("a conflicting input identity was mistaken for a date edit")
	}
}

func TestDuplicateExpiryImportSameDateRetriesUncertainPersistence(t *testing.T) {
	m, st, job := duplicateExpiryFixture(t)
	lease := accountQueryLease(t, m, t.Context(), job.ID)
	spec := Spec{Email: job.Email, ImportOnly: true, Input: map[string]any{"proxyUrl": job.Input["proxyUrl"], "manualExpiresAt": "2034-02-03T00:00:00Z"}}
	writes := 0
	m.metadataWriter = func(ctx context.Context, name string, data any) error {
		writes++
		if err := st.WriteJSON(ctx, name, data); err != nil {
			return err
		}
		if writes == 1 {
			return store.ErrDurabilityUncertain
		}
		return nil
	}
	if _, _, err := m.SubmitUniqueEmail(spec); !errors.Is(err, ErrAdmissionUncertain) || writes != 1 {
		t.Fatal("first write did not report its uncertainty", err)
	}
	if current, _ := m.Get(job.ID); current.ManualExpiresAt != spec.Input["manualExpiresAt"] || !lease.Valid() {
		t.Fatal("uncertain visible edit rolled back or invalidated the query")
	}
	if _, _, err := m.SubmitUniqueEmail(spec); err != nil || writes != 2 || m.lastPersistError != nil || !lease.Valid() {
		t.Fatal("explicit same-value retry did not confirm the visible edit", err, writes)
	}
	lease.Release()
	reopened := NewManager(t.Context(), 1, st, nil)
	t.Cleanup(reopened.cancel)
	if err := reopened.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	if current, ok := reopened.Get(job.ID); !ok || current.ManualExpiresAt != spec.Input["manualExpiresAt"] ||
		!current.queryUpdatedAt().Equal(job.UpdatedAt) || !current.LastOperationAt.Equal(job.LastOperationAt) {
		t.Fatal("confirmed metadata retry changed the operation or query after restart")
	}
}
