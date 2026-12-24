package inventory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalRemovalClockRegression(t *testing.T) {
	ctx := t.Context()
	r, protector := setup(t)
	i := importItem(t, r, 307)
	start := time.Now().UTC().Add(time.Second)
	wall := start
	r.clock = func() time.Time { return wall }
	remove := r.removeFile
	r.removeFile = func(ctx context.Context, path string) error {
		err := remove(ctx, path)
		wall = start.Add(-time.Minute)
		return err
	}
	first := removeItem(t, r, i)
	reader := New(filepath.Dir(filepath.Dir(r.root)), protector)
	reader.clock = func() time.Time { return wall }
	pending, err := reader.Get(ctx, i.ID)
	if err != nil || pending.RemovalRequestedAt.IsZero() || !pending.RemovedAt.IsZero() || pending.Actions.Download || pending.Actions.Upload || !pending.Actions.Remove || first.Code != ErrUncertain.Error() {
		t.Fatalf("backward clock: result=%s read=%v pending=%t complete=%t", first.Code, err, !pending.RemovalRequestedAt.IsZero(), !pending.RemovedAt.IsZero())
	}
	if _, err := os.Stat(reader.materialPath(i.ID, i.Generation)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("material file still present", err)
	}
	if again := removeItem(t, reader, pending); again.Code != ErrUncertain.Error() || again.Revision != pending.Revision {
		t.Fatal("pending version changed during rollback", again.Code)
	}
	wall = start.Add(time.Second)
	if done := removeItem(t, reader, pending); done.Code != "LOCAL_REMOVED" {
		t.Fatal(done.Code)
	}
	finished, err := reader.Get(ctx, i.ID)
	if err != nil || !finished.RemovedAt.Equal(wall) || !finished.RemovalRequestedAt.Equal(start) || finished.Revision != pending.Revision+1 {
		t.Fatal("final confirmation was not recoverable", err)
	}
}

func TestLocalRemovalRequiresClockBeforePurging(t *testing.T) {
	r, _ := setup(t)
	i := importItem(t, r, 312)
	r.clock = func() time.Time { return time.Time{} }
	got := removeItem(t, r, i)
	if got.Code != ErrUnavailable.Error() {
		t.Fatal("zero admission time was accepted", got.Code)
	}
	current, err := r.Get(t.Context(), i.ID)
	if err != nil || !current.RemovalRequestedAt.IsZero() || current.Revision != i.Revision {
		t.Fatal("zero clock changed the projection", err)
	}
	if _, err := os.Stat(r.materialPath(i.ID, i.Generation)); err != nil {
		t.Fatal("removed material without a valid intent", err)
	}
}
