package jobs

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/store"
)

func TestSubmitUniqueEmailRejectsInvalidIDBeforeAccountLookup(t *testing.T) {
	for _, test := range []struct {
		name, state string
		importOnly  bool
		input       map[string]any
	}{
		{name: "lookup"},
		{name: "same-import", importOnly: true, input: map[string]any{"password": "synthetic-original-password"}},
		{name: "update", input: map[string]any{"password": "synthetic-replacement-password"}},
		{name: "import-update", importOnly: true, input: map[string]any{"password": "synthetic-replacement-password"}},
		{name: "expiry-only", input: map[string]any{"manualExpiresAt": "2030-01-02T00:00:00Z"}},
		{name: "queued", state: StatusQueued, input: map[string]any{"password": "synthetic-replacement-password"}},
		{name: "waiting", state: "email_otp", input: map[string]any{"password": "synthetic-replacement-password"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			disk, err := store.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			m := NewManager(t.Context(), 1, disk, nil)
			t.Cleanup(m.cancel)
			vault := &credentialWriteCounter{Store: credentials.NewMemoryStore()}
			m.SetCredentialStore(vault)
			original, created, err := m.SubmitUniqueEmail(Spec{ID: "legacy.account-1", Email: "same@example.test", ImportOnly: true,
				Input: map[string]any{"password": "synthetic-original-password"}})
			if err != nil || !created {
				t.Fatal("prepare imported account", err)
			}
			attempt, cancel := context.WithCancel(t.Context())
			defer cancel()
			m.mu.Lock()
			if test.state != "" {
				m.jobs[original.ID].Status = test.state
				if test.state == StatusQueued {
					m.pending = append(m.pending, m.jobs[original.ID])
				} else {
					m.active[original.ID] = &executionAttempt{ctx: attempt, cancel: cancel}
				}
			}
			err = m.persistLocked()
			m.mu.Unlock()
			if err != nil {
				t.Fatal("persist initial account", err)
			}
			before, _ := m.Get(original.ID)
			metadataPath := filepath.Join(disk.Root, "job-meta.json")
			metadata, err := os.ReadFile(metadataPath)
			if err != nil {
				t.Fatal(err)
			}
			events, unsubscribe := m.Subscribe(1)
			defer unsubscribe()
			pending, active, wake := len(m.pending), len(m.active), len(m.wake)
			saves, deletes := vault.saves, vault.deletes
			result, created, err := m.SubmitUniqueEmail(Spec{
				ID: "credential:" + strings.Repeat("a", 64), Email: " SAME@EXAMPLE.TEST ",
				ImportOnly: test.importOnly, Input: test.input,
			})
			if err == nil || err.Error() != "invalid job id" || result != nil || created {
				t.Fatal("invalid resource reference was not rejected")
			}
			after, _ := m.Get(original.ID)
			retained, readErr := os.ReadFile(metadataPath)
			if !reflect.DeepEqual(before, after) || readErr != nil || !bytes.Equal(metadata, retained) ||
				vault.saves != saves || vault.deletes != deletes || len(m.List()) != 1 ||
				len(m.pending) != pending || len(m.active) != active || len(m.wake) != wake || len(events) != 0 ||
				m.restart[original.ID] || attempt.Err() != nil {
				t.Fatal("rejected reference changed account state, storage, or accepted work")
			}
		})
	}
}

func TestSubmitUniqueEmailRejectsInvalidIDBeforeAdmission(t *testing.T) {
	m := NewManager(t.Context(), 1, nil, nil)
	t.Cleanup(m.cancel)
	vault := &credentialWriteCounter{Store: credentials.NewMemoryStore()}
	m.SetCredentialStore(vault)
	leases := 0
	m.SetAccountOperationLease(func(string) (func() error, error) {
		leases++
		return func() error { return nil }, nil
	})
	for _, id := range []string{"credential:" + strings.Repeat("a", 64), " leading", "trailing ", "../account", ".", "..", strings.Repeat("a", 129)} {
		result, created, err := m.SubmitUniqueEmail(Spec{ID: id, Email: "new@example.test", Input: map[string]any{"password": "synthetic-password"}})
		if err == nil || err.Error() != "invalid job id" || result != nil || created {
			t.Fatal("invalid account identity was not rejected")
		}
	}
	if leases != 0 || vault.saves != 0 || vault.deletes != 0 || len(m.List()) != 0 || len(m.pending) != 0 || len(m.wake) != 0 {
		t.Fatal("invalid identity reached account admission")
	}
}

func TestSubmitUniqueEmailPreservesValidLegacyIDs(t *testing.T) {
	for _, id := range []string{"", "Legacy.account-1_2", ".legacy", strings.Repeat("a", 64), strings.Repeat("z", 128)} {
		m := NewManager(t.Context(), 1, nil, nil)
		t.Cleanup(m.cancel)
		original, created, err := m.SubmitUniqueEmail(Spec{ID: id, Email: "legacy@example.test", ImportOnly: true})
		if err != nil || !created || original == nil || !safeID(original.ID) || id != "" && original.ID != id {
			t.Fatal("valid historical account identity was changed", err)
		}
		repeated, created, err := m.SubmitUniqueEmail(Spec{ID: "another-valid-id", Email: " LEGACY@EXAMPLE.TEST ", ImportOnly: true})
		if err != nil || created || repeated == nil || repeated.ID != original.ID || len(m.List()) != 1 || len(m.pending) != 0 {
			t.Fatal("valid account email deduplication changed", err)
		}
	}
}
