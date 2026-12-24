package jobs

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"
)

// An admitted writer can still own mu when Shutdown cancels the root.
// Its failed commit must survive the successful closing checkpoint.
func TestShutdownPreservesFailureWhileWaitingForManagerLock(t *testing.T) {
	m, _ := accountQueryManager(t)
	accountQueryJob(t, m, "close-wait", "close-wait@example.test")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	calls := 0
	m.metadataWriter = func(context.Context, string, any) error {
		calls++
		if calls == 1 {
			return syscall.ENOSPC
		}
		return nil
	}
	done := make(chan error, 1)
	m.mu.Lock()
	go func() { done <- m.Shutdown(ctx) }()
	select {
	case <-m.rootCtx.Done():
	case <-ctx.Done():
		m.mu.Unlock()
		t.Fatal("did not start shutdown")
	}
	failed := m.persistLocked()
	m.mu.Unlock()
	if !errors.Is(failed, syscall.ENOSPC) {
		t.Fatal("missing original failure")
	}
	if err := <-done; !errors.Is(err, syscall.ENOSPC) || calls != 2 {
		t.Fatal("the closing checkpoint hid an admitted write failure", calls, err)
	}
	if err := m.Shutdown(ctx); err != nil || calls != 3 {
		t.Fatal("a later retry inherited an earlier failure", calls, err)
	}
}
