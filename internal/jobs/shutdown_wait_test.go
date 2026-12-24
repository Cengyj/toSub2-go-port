package jobs

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestShutdownTimeoutRetainsSingleWaiter(t *testing.T) {
	m, _ := accountQueryManager(t)
	j := accountQueryJob(t, m, "shutdown-wait", "example@example.test")
	lease := accountQueryLease(t, m, t.Context(), j.ID)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var waiter chan struct{}
	for range 32 {
		if err := m.Shutdown(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal("query still owns its lease", err)
		}
		if waiter == nil {
			waiter = m.drained
		}
		if waiter == nil || waiter != m.drained {
			t.Fatal("close replaced the shared drain waiter")
		}
	}
	lease.Release()
	timeout, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := m.Shutdown(timeout); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownRetainsOwnCommitErrorAfterAnotherClose(t *testing.T) {
	m, _ := accountQueryManager(t)
	job := accountQueryJob(t, m, "close-order", "close@example.test")
	lease := accountQueryLease(t, m, t.Context(), job.ID)
	release := true
	defer func() {
		if release {
			lease.Release()
		}
	}()
	first := make(chan struct{})
	count := 0
	failure := errors.New("synthetic first commit failure")
	m.metadataWriter = func(context.Context, string, any) error {
		count++
		if count == 1 {
			close(first)
			return failure
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wait := make(chan error, 1)
	go func() { wait <- m.Shutdown(ctx) }()
	select {
	case <-first:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	expired, stop := context.WithCancel(ctx)
	stop()
	if err := m.Shutdown(expired); !errors.Is(err, context.Canceled) {
		t.Fatal("second call with outstanding lease", err)
	}
	lease.Release()
	release = false
	if err := <-wait; !errors.Is(err, failure) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("later close erased the first failed write", err)
	}
	if err := m.Shutdown(ctx); err != nil {
		t.Fatal("legal retry failed", err)
	}
}

func TestShutdownSlowCommitRetainsCancellationAndFailure(t *testing.T) {
	m, _ := accountQueryManager(t)
	accountQueryJob(t, m, "slow-disk", "slow@example.test")
	started, release := make(chan struct{}), make(chan struct{})
	releasePending := true
	defer func() {
		if releasePending {
			close(release)
		}
	}()
	failure := errors.New("synthetic slow disk rejection")
	m.metadataWriter = func(ctx context.Context, _ string, _ any) error {
		close(started)
		<-release
		if ctx.Err() != nil {
			return errors.New("write inherited reader cancellation")
		}
		return failure
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- m.Shutdown(ctx) }()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	select {
	case <-started:
	case <-timeout.C:
		t.Fatal("shutdown did not start persistence")
	}
	stop()
	select {
	case <-done:
		t.Fatal("shutdown reported completion with an outstanding write")
	default:
	}
	close(release)
	releasePending = false
	select {
	case err := <-done:
		if !errors.Is(err, failure) || !errors.Is(err, context.Canceled) {
			t.Fatal("lost shutdown outcome", err)
		}
	case <-timeout.C:
		t.Fatal("shutdown did not drain the released write")
	}
	m.metadataWriter = nil
	if err := m.Shutdown(t.Context()); err != nil {
		t.Fatal("shutdown did not recover", err)
	}
}
