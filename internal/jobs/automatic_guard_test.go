package jobs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
	"tosub2-go-port/internal/store"
)

func TestAutomaticGuardRefusesQueuedWorkWithoutCancelingManualJobs(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(t.Context(), 1, st, nil)
	prior, err := m.Submit(Spec{ID: "blocked", Email: "guard@example.invalid"})
	if err != nil || !m.Cancel(prior.ID) {
		t.Fatal("fixture admission", err)
	}
	if _, err := m.QueueAutoRepair(prior.ID, []int{1}, "synthetic"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Submit(Spec{ID: "manual", Email: "guard@example.invalid"}); err != nil {
		t.Fatal(err)
	}
	var attempts, blocked atomic.Int32
	m.SetAutoRepairGuard(func(_ context.Context, target string) (func(), error) {
		if target != "sub2api" {
			t.Error("wrong target", target)
		}
		// A veto must run outside the manager mutex.
		_ = m.ActivitySnapshot()
		blocked.Add(1)
		return nil, errors.New("private-fixture-reason")
	})
	done := make(chan string, 2)
	m.SetRunner(func(_ context.Context, j *Job, _ func(JobEvent)) error { attempts.Add(1); done <- j.ID; return nil })
	m.Start()
	defer m.Shutdown(context.Background())
	select {
	case id := <-done:
		if id != "manual" {
			t.Fatal("vetoed job reached runner", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("manual operation stalled")
	}
	out, _ := m.Get(prior.ID)
	if out.Status != StatusCanceled || out.OperationStatus != "skipped" || out.AutoRepairSkippedReason == "" || out.AutoRepairSkippedReason == "private-fixture-reason" || attempts.Load() != 1 || blocked.Load() != 1 {
		t.Fatal("did not preserve the manual action and deny the automatic one", out.Status, out.OperationStatus, attempts.Load(), blocked.Load())
	}
}

func TestAutomaticGuardHeldThroughCancellationAndFinalCommit(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(t.Context(), 1, st, nil)
	prior, err := m.Submit(Spec{ID: "lease", Email: "lease@example.invalid"})
	if err != nil || !m.Cancel(prior.ID) {
		t.Fatal("fixture admission", err)
	}
	if _, err := m.QueueAutoRepair(prior.ID, []int{1}, "synthetic"); err != nil {
		t.Fatal(err)
	}
	var open atomic.Bool
	released := make(chan struct{})
	m.SetAutoRepairGuard(func(context.Context, string) (func(), error) {
		open.Store(true)
		return func() {
			job, _ := m.Get(prior.ID)
			if job.Status == StatusRunning || job.FinishedAt == nil {
				t.Error("released before terminal state")
			}
			open.Store(false)
			close(released)
		}, nil
	})
	start, drain := make(chan struct{}), make(chan struct{})
	m.SetRunner(func(ctx context.Context, _ *Job, _ func(JobEvent)) error {
		close(start)
		<-ctx.Done()
		<-drain
		return ctx.Err()
	})
	m.Start()
	defer m.Shutdown(context.Background())
	select {
	case <-start:
	case <-time.After(5 * time.Second):
		close(drain)
		t.Fatal("runner not started")
	}
	if !m.Cancel(prior.ID) || !open.Load() {
		close(drain)
		t.Fatal("cancel dropped a live worker's lease")
	}
	close(drain)
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("lease never released")
	}
}
