package jobs

import (
	"context"
	"errors"
	"slices"
	"testing"

	"tosub2-go-port/internal/store"
)

func TestTrashActionResultsSeparatePublicationFromConfirmation(t *testing.T) {
	for _, tc := range []struct {
		action    string
		replaced  bool
		wantCount int
		wantIDs   []string
		pending   bool
		onDisk    int
	}{
		{"restore", false, 0, nil, false, 2},
		{"restore", true, 2, []string{"first", "history", "second"}, false, 0},
		{"marker", false, 0, nil, false, 2},
		{"marker", true, 0, nil, true, 2},
		{"second-final", false, 1, []string{"first", "history"}, true, 1},
		{"second-final", true, 1, []string{"first", "history"}, true, 0},
	} {
		stage, wantErr := "before-replacement", ErrTrashPersistence
		if tc.replaced {
			stage, wantErr = "after-replacement", ErrTrashUncertain
		}
		t.Run(tc.action+"/"+stage, func(t *testing.T) {
			m, st, vault := trashManager(t)
			for _, id := range []string{"history", "first", "second"} {
				email := "first@example.test"
				if id == "second" {
					email = "second@example.test"
				}
				if _, err := m.Submit(Spec{ID: id, Email: email, ImportOnly: true}); err != nil {
					t.Fatal(err)
				}
			}
			first, second := trashOne(t, m, "first"), trashOne(t, m, "second")
			selected := []string{first.ID, second.ID}
			m.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
			cleanups := 0
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { cleanups++; return nil })
			m.metadataWriter = func(ctx context.Context, name string, value any) error {
				inject := tc.action == "marker" && len(m.trash) == 2 || tc.action != "marker" && len(m.trash) == 0
				if inject && !tc.replaced {
					return errors.New("synthetic failed replacement")
				}
				if err := st.WriteJSON(ctx, name, value); err != nil {
					return err
				}
				if inject {
					return store.ErrDurabilityUncertain
				}
				return nil
			}
			var result TrashActionResult
			var err error
			if tc.action == "restore" {
				result, err = m.RestoreTrashWithResult(t.Context(), selected)
			} else {
				result, err = m.PurgeTrashWithResult(t.Context(), selected)
			}
			slices.Sort(result.AffectedIDs)
			if !errors.Is(err, wantErr) || result.Count != tc.wantCount || !slices.Equal(result.AffectedIDs, tc.wantIDs) ||
				result.PurgePending != tc.pending || tc.action != "second-final" && cleanups != 0 {
				t.Fatalf("receipt count=%d history=%d pending=%t cleanups=%d error=%v", result.Count, len(result.AffectedIDs), result.PurgePending, cleanups, err)
			}
			if tc.pending {
				if _, err := m.RestoreTrash(t.Context(), []string{second.ID}); !errors.Is(err, ErrTrashPurging) {
					t.Fatal("pending purge was restorable")
				}
			}
			restarted := NewManager(t.Context(), 1, st, nil)
			restarted.SetCredentialStore(vault)
			if err := restarted.Restore(t.Context()); err != nil || len(restarted.ListTrash()) != tc.onDisk {
				t.Fatal("unexpected recovery state", err)
			}
		})
	}
}
