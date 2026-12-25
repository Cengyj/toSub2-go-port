package console

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestMonitorTickPreservesCallerDeadlineDuringObservation(t *testing.T) {
	for _, bounded := range []bool{false, true} {
		s, _ := newMonitorTestServer(t)
		remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeScopedList(w)
		}))
		defer remote.Close()
		activateScheduledSub2(t, s, remote.URL)
		ctx := context.Background()
		if bounded {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
		}
		want, wantBounded := ctx.Deadline()
		maintain := s.poolPipeline.deps.StartMaintenance
		called := false
		s.poolPipeline.deps.StartMaintenance = func(inner context.Context, cfg poolPipelineConfiguration, op string) (poolPipelineMaintenance, error) {
			called = true
			if got, bounded := inner.Deadline(); bounded != wantBounded || !got.Equal(want) {
				t.Error("monitor changed the caller's deadline")
			}
			return maintain(inner, cfg, op)
		}
		if err := s.poolPipeline.Tick(ctx); err != nil || !called {
			t.Fatal("monitor did not reach the configured observation", err)
		}
	}
}

func TestMonitorTickCancelsWithCaller(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	activateScheduledSub2(t, s, "http://127.0.0.1:1")
	called := false
	s.poolPipeline.deps.StartMaintenance = func(inner context.Context, _ poolPipelineConfiguration, _ string) (poolPipelineMaintenance, error) {
		called = true
		cancel()
		select {
		case <-inner.Done():
			return poolPipelineMaintenance{}, inner.Err()
		case <-time.After(time.Second):
			t.Fatal("monitor lost caller cancellation")
			return poolPipelineMaintenance{}, nil
		}
	}
	if err := s.poolPipeline.Tick(ctx); !errors.Is(err, context.Canceled) || !called {
		t.Fatal("monitor cancellation did not propagate", err)
	}
}
