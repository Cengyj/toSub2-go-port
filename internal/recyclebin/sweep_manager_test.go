package recyclebin

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
)

func TestRetentionBusyPrefixCommitsOnlyFreeAccountAcrossRestart(t *testing.T) {
	disk, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deleted := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	entries := make([]map[string]any, 0, 21)
	for i := 1; i <= 21; i++ {
		email := fmt.Sprintf("account-%02d@example.test", i)
		entries = append(entries, map[string]any{
			"id": fmt.Sprintf("group-%02d", i), "email": email, "deletedAt": deleted, "state": jobs.TrashStateTrashed,
			"jobs": []map[string]any{{"id": fmt.Sprintf("job-%02d", i), "email": email, "status": jobs.StatusImported}},
		})
	}
	if err := disk.WriteJSON(t.Context(), "job-meta.json", map[string]any{"version": 2, "jobs": []any{}, "trash": entries}); err != nil {
		t.Fatal(err)
	}
	manager := jobs.NewManager(t.Context(), 1, disk, nil)
	if err := manager.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	attempts, cleanups := 0, 0
	manager.SetAccountOperationLease(func(email string) (func() error, error) {
		attempts++
		if email != "account-21@example.test" {
			return nil, accountlock.ErrBusy
		}
		return func() error { return nil }, nil
	})
	manager.SetTrashPurgeHook(func(ctx context.Context, entry *jobs.TrashEntry) error {
		cleanups++
		if entry.ID != "group-21" {
			t.Fatalf("cleanup of occupied group %q", entry.ID)
		}
		var committed struct{ Trash []jobs.TrashEntry }
		if err := disk.ReadJSON(ctx, "job-meta.json", &committed); err != nil {
			t.Fatal(err)
		}
		for _, row := range committed.Trash {
			if row.ID == entry.ID && row.State == jobs.TrashStatePurging && row.PurgeStartedAt != nil {
				return nil
			}
		}
		t.Fatal("cleanup started without committed tombstone")
		return nil
	})
	service, err := New(disk.Root, manager)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Update(t.Context(), Settings{SchemaVersion: 1, Revision: 1, RetentionDays: 1}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if err := service.Sweep(t.Context(), deleted.Add(24*time.Hour)); !errors.Is(err, jobs.ErrTrashBusy) || attempts != 20*(i+1) {
			t.Fatalf("round %d attempts=%d err=%v", i+1, attempts, err)
		}
		if i == 0 && cleanups != 0 || i > 0 && cleanups != 1 {
			t.Fatalf("round %d total cleanups=%d", i+1, cleanups)
		}
	}
	if err := service.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := manager.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	restarted := jobs.NewManager(t.Context(), 1, disk, nil)
	if err := restarted.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	remaining := restarted.ListTrash()
	if len(restarted.List()) != 0 || len(remaining) != 20 || restarted.HasAnyTrash("group-21") {
		t.Fatal("cleanup lost or resurrected an account across restart")
	}
	for _, entry := range remaining {
		if entry.State != jobs.TrashStateTrashed || entry.PurgeStartedAt != nil {
			t.Fatalf("occupied group no longer restorable: %q", entry.ID)
		}
	}
}
