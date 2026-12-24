package jobs

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/store"
)

func TestTrashCheckedDirectoryTieAndSameEmailAdmission(t *testing.T) {
	m, _, _ := trashManager(t)
	const email = "group@example.test"
	for _, id := range []string{"a", "b", "z"} {
		if _, err := m.Submit(Spec{ID: id, Email: email, ImportOnly: id != "a"}); err != nil {
			t.Fatal(err)
		}
	}
	// The directory breaks ties by descending ID. A later discovery with
	// older creation time belongs to the group without replacing its head.
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
	m.mu.Lock()
	m.jobs["a"].CreatedAt = at
	m.jobs["b"].CreatedAt = at
	m.jobs["z"].CreatedAt = at.Add(-time.Nanosecond)
	m.mu.Unlock()
	pauses := 0
	m.SetTrashPauseHook(func(context.Context, []*Job) error {
		pauses++
		if _, err := m.Submit(Spec{ID: "conflict", Email: " GROUP@EXAMPLE.TEST ", ImportOnly: true}); err == nil {
			t.Fatal("same-email submission bypassed the move gate")
		}
		_, err := m.Submit(Spec{ID: "unrelated", Email: "other@example.test", ImportOnly: true})
		return err
	})
	stale := TrashAccountIdentity{ID: "a", Email: email, CreatedAt: at}
	move, err := m.TrashAccountsChecked(t.Context(), []string{"a"}, []TrashAccountIdentity{stale})
	if !errors.Is(err, ErrTrashAccountChanged) || move.Moved != 0 || len(move.TargetIDs) != 0 ||
		pauses != 0 || m.QueuePosition("a") != 1 || len(m.ListTrash()) != 0 {
		t.Fatal("stale representative modified queued work or reached the pause hook", err)
	}
	current := TrashAccountIdentity{ID: "b", Email: email, CreatedAt: at}
	move, err = m.TrashAccountsChecked(t.Context(), []string{"b"}, []TrashAccountIdentity{current})
	slices.Sort(move.TargetIDs)
	if err != nil || move.Moved != 1 || !slices.Equal(move.TargetIDs, []string{"a", "b", "z"}) || pauses != 1 {
		t.Fatal("confirmed group did not retain all histories exactly once", err)
	}
	if active := m.List(); len(active) != 1 || active[0].ID != "unrelated" {
		t.Fatal("move blocked or changed the unrelated account")
	}
}

func TestTrashCheckedTargetIDsAndPublicationAreIndependent(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantErr   error
		wantMoved int
	}{
		{"cancellation-persistence", ErrCancellationPersistence, 0},
		{"before-replacement", ErrTrashPersistence, 0},
		{"after-replacement", ErrTrashUncertain, 1},
		{"confirmed", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, st, vault := trashManager(t)
			job, err := m.Submit(Spec{ID: "selected", Email: "selected@example.test", ImportOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			m.SetTrashPauseHook(func(context.Context, []*Job) error { return nil })
			m.metadataWriter = func(ctx context.Context, name string, value any) error {
				final := len(m.trash) != 0
				if tc.name == "cancellation-persistence" || final && tc.name == "before-replacement" {
					return errors.New("synthetic store failure")
				}
				if err := st.WriteJSON(ctx, name, value); err != nil {
					return err
				}
				if final && tc.name == "after-replacement" {
					return store.ErrDurabilityUncertain
				}
				return nil
			}
			selected := []TrashAccountIdentity{{ID: job.ID, Email: job.Email, CreatedAt: job.CreatedAt}}
			move, err := m.TrashAccountsChecked(t.Context(), []string{job.ID}, selected)
			if !errors.Is(err, tc.wantErr) || move.Moved != tc.wantMoved || !slices.Equal(move.TargetIDs, []string{job.ID}) {
				t.Fatalf("move returned count %d, targets %d, err %v", move.Moved, len(move.TargetIDs), err)
			}
			restarted := NewManager(t.Context(), 1, st, nil)
			restarted.SetCredentialStore(vault)
			if err := restarted.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(restarted.ListTrash()) != tc.wantMoved || len(restarted.List()) != 1-tc.wantMoved {
				t.Fatal("restart disagrees with visible publication")
			}
		})
	}
}
