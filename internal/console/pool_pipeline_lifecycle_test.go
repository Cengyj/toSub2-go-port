package console

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitPipelineSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatal("pipeline lifecycle did not reach its checkpoint")
	}
}

func TestPoolPipelineConcurrentStartsKeepSingleOwnerAndCanRestart(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.cfg.Enabled = false
	var calls atomic.Int32
	checked := make(chan struct{}, 16)
	f.p.deps.ContinuePendingManual = func(context.Context) error {
		calls.Add(1)
		checked <- struct{}{}
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var starters sync.WaitGroup
	for range 10 {
		starters.Go(func() { f.p.Start(ctx) })
	}
	starters.Wait()
	waitPipelineSignal(t, checked)
	if calls.Load() != 1 || !f.p.SchedulerRunning() {
		t.Fatal("concurrent starts created more than one initial pass")
	}
	cancel()
	if err := f.p.Stop(t.Context()); err != nil || f.p.SchedulerRunning() {
		t.Fatal("canceled owner did not drain", err)
	}
	f.p.Start(t.Context())
	waitPipelineSignal(t, checked)
	if calls.Load() != 2 || !f.p.SchedulerRunning() {
		t.Fatal("fresh parent could not restart the single coordinator")
	}
	if err := f.p.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.p.Start(t.Context())
	f.p.Wake()
	if f.p.SchedulerRunning() || calls.Load() != 2 {
		t.Fatal("closed coordinator restarted")
	}
}

func TestPoolPipelineRestartWaitsForCanceledOwnerCleanup(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.cfg.Enabled = false
	entered, cleanup, restarted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(cleanup) })
	t.Cleanup(resume)
	var calls atomic.Int32
	f.p.deps.ContinuePendingManual = func(context.Context) error {
		if calls.Add(1) == 1 {
			close(entered)
			<-cleanup // A sender's cleanup may outlive request cancellation.
		} else {
			close(restarted)
		}
		return nil
	}
	first, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.p.Start(first)
	waitPipelineSignal(t, entered)
	cancel()
	started := make(chan struct{})
	go func() { f.p.Start(t.Context()); close(started) }()
	stopCtx, stopCancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer stopCancel()
	if err := f.p.Stop(stopCtx); !errors.Is(err, context.DeadlineExceeded) || calls.Load() != 1 || f.p.Activity() != 1 {
		t.Fatal("cancellation lost the old execution ownership", err)
	}
	select {
	case <-started:
		t.Fatal("restart returned before the old owner drained")
	default:
	}
	resume()
	waitPipelineSignal(t, started)
	waitPipelineSignal(t, restarted)
	if calls.Load() != 2 {
		t.Fatal("cleanup handoff duplicated an initial pass")
	}
	if err := f.p.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestPoolPipelineCloseRejectsRestartWaitingForCanceledOwner(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.cfg.Enabled = false
	entered, cleanup := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(cleanup) })
	t.Cleanup(resume)
	var calls atomic.Int32
	f.p.deps.ContinuePendingManual = func(context.Context) error {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-cleanup
		return nil
	}
	first, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.p.Start(first)
	waitPipelineSignal(t, entered)
	cancel()
	started := make(chan struct{})
	go func() { f.p.Start(t.Context()); close(started) }()
	closeCtx, closeCancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer closeCancel()
	if err := f.p.Close(closeCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("close did not retain ownership of cleanup", err)
	}
	resume()
	waitPipelineSignal(t, started)
	if err := f.p.Close(t.Context()); err != nil || calls.Load() != 1 || f.p.SchedulerRunning() {
		t.Fatal("waiting restart crossed permanent close", err)
	}
}
