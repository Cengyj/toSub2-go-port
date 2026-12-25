package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/replenish"
)

func activateScheduledSub2(t *testing.T, s *Server, address string) {
	t.Helper()
	w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": address, "adminApiKey": fixtureScopedKey})
	if w.Code != http.StatusOK {
		t.Fatal("failed to apply test connection", w.Code)
	}
	body := pipelinePoolPolicyBody(t, s, "sub2api", true)
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.Enabled, policy.CleanupEnabled, policy.IntervalMinutes = false, false, 17
	body["inventoryPolicy"] = policy
	applyPoolV3(t, s, body)
}

func TestMonitorSchedulingUsesOnlyPublishedPoolInterval(t *testing.T) {
	t.Setenv("SUB2API_MONITOR_INTERVAL_MS", "1000")
	t.Setenv("SUB2API_AUTO_REPAIR_COOLDOWN_MS", "120")
	s, _ := newMonitorTestServer(t)
	entered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" {
			t.Error("unexpected request during observation")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-released:
			case <-r.Context().Done():
				return
			}
		}
		writeScopedList(w)
	}))
	defer remote.Close()
	defer s.Close()
	defer release()
	activateScheduledSub2(t, s, remote.URL)
	if s.monitor.Configuration().Enabled || s.monitor.Configuration().Cooldown != 5*time.Minute || s.poolPipeline.SchedulerRunning() {
		t.Fatal("service settings started a standalone scheduler or selected obsolete timing")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.StartMonitor(ctx)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the enabled v3 policy did not start its observation")
	}
	s.StartMonitor(ctx)
	if !s.poolPipeline.SchedulerRunning() || !s.poolPipeline.Status().NextInspectionAt.IsZero() || s.publicMonitorState()["nextCheckAt"] != nil {
		t.Fatal("an unfinished observation exposed a deadline or a second timer")
	}
	release()
	for deadline := time.Now().Add(5 * time.Second); ; {
		state := s.poolPipeline.Status()
		if state.State == "settled" && !state.Active {
			if state.NextInspectionAt.Sub(state.FinishedAt) != 17*time.Minute || state.Target != "sub2api" || calls.Load() != 1 {
				t.Fatal("the pool deadline does not follow the published target interval", calls.Load())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the v3 observation did not settle", state.State, state.Reason)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	s.stopMonitor()
	if s.poolPipeline.SchedulerRunning() {
		t.Fatal("scheduler survived cancellation")
	}
	if err := s.poolPipeline.Tick(t.Context()); err != nil || calls.Load() != 1 {
		t.Fatal("a new scheduler pass bypassed the persisted deadline", err, calls.Load())
	}
	s.StartMonitor(t.Context())
	if !s.poolPipeline.SchedulerRunning() {
		t.Fatal("canceled owner prevented a fresh scheduler generation")
	}
	s.Close()
	if s.poolPipeline.SchedulerRunning() || calls.Load() != 1 {
		t.Fatal("scheduler restart replayed a completed observation or survived close")
	}
}
