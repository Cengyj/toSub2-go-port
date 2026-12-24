package jobs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/privatefile"
)

func TestAutomaticChildConfirmationAfterUncertainWriteRequiresReliableReadback(t *testing.T) {
	m, _, _, request := automaticChildFixture(t)
	var runs atomic.Int32
	m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { runs.Add(1); return nil })
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.automaticChildWriter = func(context.Context, string, []byte) error { return os.ErrPermission }
	m.mu.Unlock()
	t.Cleanup(func() { m.mu.Lock(); m.automaticChildWriter = nil; m.mu.Unlock() })
	m.Start()
	waitAutomaticChild(t, m, request.Ref, func(state AutomaticChildState) bool { return state.ExecutionDone && !state.PersistenceConfirmed })
	var writes atomic.Int32
	m.mu.Lock()
	m.automaticChildWriter = func(ctx context.Context, path string, data []byte) error {
		writes.Add(1)
		if err := privatefile.Write(ctx, path, data); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	m.mu.Unlock()
	uncertain, err := m.ConfirmAutomaticChild(t.Context(), request.Ref)
	if !errors.Is(err, privatefile.ErrDurabilityUncertain) || uncertain.Settled || uncertain.PersistenceConfirmed || !uncertain.NeedsReview || !uncertain.ExecutionDone {
		t.Fatal("an uncertain replacement was acknowledged as confirmed", uncertain, err)
	}
	// The next local read verifies the new file and syncs its directory. It
	// confirms the retained outcome without rewriting or replaying a runner.
	confirmed, err := m.ConfirmAutomaticChild(t.Context(), request.Ref)
	if err != nil || !confirmed.Settled || !confirmed.PersistenceConfirmed || writes.Load() != 1 || runs.Load() != 1 || !m.ActivitySnapshot().Drained {
		t.Fatal("local readback replayed work or failed to confirm the receipt", confirmed, err, writes.Load(), runs.Load())
	}
}

func TestAutomaticChildConfirmationCannotWriteAfterMaintenanceDrained(t *testing.T) {
	m, disk, _, request := automaticChildFixture(t)
	m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { return nil })
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.automaticChildWriter = func(context.Context, string, []byte) error { return os.ErrPermission }
	m.mu.Unlock()
	t.Cleanup(func() { m.mu.Lock(); m.automaticChildWriter = nil; m.mu.Unlock() })
	m.Start()
	waitAutomaticChild(t, m, request.Ref, func(state AutomaticChildState) bool { return state.ExecutionDone && !state.PersistenceConfirmed })
	path := m.automaticChildPath(request.Ref.ChildID)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	m.mu.Lock()
	m.automaticChildWriter = func(ctx context.Context, path string, data []byte) error {
		writes.Add(1)
		return privatefile.Write(ctx, path, data)
	}
	m.mu.Unlock()
	coordinator := maintenance.New(disk.Root)
	t.Cleanup(func() {
		if err := coordinator.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := coordinator.Change(t.Context(), true, 0); err != nil {
		t.Fatal(err)
	}
	if held, err := coordinator.HoldDrained(m.ActivitySnapshot().Drained); !held || err != nil {
		t.Fatal("fixture did not hold maintenance drain", held, err)
	}
	if _, err := m.ConfirmAutomaticChild(t.Context(), request.Ref); !errors.Is(err, maintenance.ErrPaused) {
		t.Fatal("local confirmation crossed maintenance drain", err)
	}
	state, err := m.AutomaticChild(t.Context(), request.Ref)
	if err != nil || state.Settled || state.PersistenceConfirmed || writes.Load() != 0 {
		t.Fatal("read-only status wrote an unconfirmed receipt during maintenance", state, err, writes.Load())
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("maintenance status changed child evidence", err)
	}
}
