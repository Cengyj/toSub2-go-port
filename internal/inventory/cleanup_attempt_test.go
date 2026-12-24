package inventory

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
)

func TestReadCleanupAttemptUsesOriginalReceiptWithoutChangingItem(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 1)
	i = take(t, r, "upload-for-cleanup")
	i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Digest: hashParts("body"), Binding: "cleanup-binding"})
	i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
	i = move(t, r, i, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "original-cleanup", CleanupConfigVersion: 7, CleanupPolicyVersion: 9})
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if path == r.itemPath(i.ID) {
			return io.ErrShortWrite
		}
		return write(ctx, path, data)
	}
	if _, err := r.Transition(ctx, i.ID, i.OperationID, Update{State: "deleted", Code: "cleanup_accepted"}); err == nil {
		t.Fatal("projection write failure was accepted")
	}
	reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
	reader.writeFile = func(context.Context, string, []byte) error { t.Fatal("read-only lookup wrote a file"); return nil }
	for range 2 {
		event, err := reader.ReadCleanupAttempt(ctx, i.ID, "original-cleanup")
		if err != nil || event.State != "deleted" || event.RemoteID != "42" || event.CleanupOperationID != "original-cleanup" || event.CleanupConfigVersion != 7 || event.CleanupPolicyVersion != 9 {
			t.Fatal("saved receipt was lost", event, err)
		}
	}
	current, err := reader.Get(ctx, i.ID)
	if err != nil || current.State != "deleting" || current.Revision != i.Revision {
		t.Fatal("read applied deletion to current item", current.State, err)
	}
	if other, err := reader.ReadCleanupAttempt(ctx, i.ID, "another-cleanup"); err != nil || other.State != "" {
		t.Fatal("another cleanup borrowed the original receipt", other, err)
	}
	r.writeFile = write
	i, err = r.RecoverReceipt(ctx, i.ID, i.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if changes, err := r.Remove(ctx, []Selection{{ID: i.ID, Revision: i.Revision}}); err != nil || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatal(changes, err)
	}
	if event, err := reader.ReadCleanupAttempt(ctx, i.ID, "original-cleanup"); err != nil || event.State != "deleted" || event.Code != "cleanup_accepted" {
		t.Fatal("local removal replaced cleanup evidence", event, err)
	}
	reader.syncDirectory = func(string) error { return io.ErrShortWrite }
	if _, err := reader.ReadCleanupAttempt(ctx, i.ID, "original-cleanup"); !errors.Is(err, ErrUncertain) {
		t.Fatal("unconfirmed directory durability accepted", err)
	}
}
