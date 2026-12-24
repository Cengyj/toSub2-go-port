package console

import (
	"context"
	"errors"
	"testing"
	"time"

	"tosub2-go-port/internal/maintenance"
)

func TestConsoleCloseFencesLocalDiscoveryBeforeWaitingForWorkers(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	writeSummaryOutput(t, s.cfg.OutputRoot, "close-local", "close-local@example.test")
	// Observe the first cancellation at a deterministic barrier, leaving
	// another component outstanding until the test releases it.
	ctx, stop := context.WithCancel(t.Context())
	s.monitorCancel = stop
	done := make(chan struct{})
	s.monitorDone = done
	timeout, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wait := make(chan error, 1)
	go func() { wait <- s.CloseContext(timeout) }()
	select {
	case <-ctx.Done():
	case <-timeout.Done():
		close(done)
		t.Fatal("monitor was not stopped")
	}
	s.syncOutputs(t.Context(), true)
	if len(s.jobs.List()) != 0 {
		t.Error("local discovery wrote during server close")
	}
	if release, err := s.maintenance.Continue(); !errors.Is(err, maintenance.ErrPaused) {
		if release != nil {
			release()
		}
		t.Error("closed server accepted a new continuation")
	}
	close(done)
	if err := <-wait; err != nil {
		t.Fatal(err)
	}
	s.syncOutputs(t.Context(), true)
	if len(s.jobs.List()) != 0 || s.maintenance.Status().ActiveRequests != 0 {
		t.Error("new discovery started after server close")
	}
}
