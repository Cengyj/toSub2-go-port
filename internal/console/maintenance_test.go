package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
)

func TestMaintenanceLocalJobNameDoesNotSelectTheModelCatalogue(t *testing.T) {
	s, m := newMonitorTestServer(t)
	for _, id := range []string{"models", "models-local", "ordinary"} {
		if _, err := m.Submit(jobs.Spec{ID: id, Email: id + "@synthetic.invalid"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.maintenance.Change(t.Context(), true, 0); err != nil {
		t.Fatal(err)
	}
	s.applyMaintenance()
	for _, id := range []string{"models", "models-local", "ordinary"} {
		w := frontendRequest(s, http.MethodGet, "/api/jobs/"+id, nil, s.token)
		if w.Code != http.StatusOK {
			t.Errorf("read %s during maintenance returned %d", id, w.Code)
		}
	}
	w := frontendRequest(s, http.MethodGet, "/api/account-quality/models", nil, s.token)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "MAINTENANCE_ACTIVE") {
		t.Fatal("catalogue was not fenced before provider access")
	}
}

func TestMaintenanceHTTPClosesAdmissionAndDrainsExistingPrompt(t *testing.T) {
	s, m := newMonitorTestServer(t)
	ready := make(chan struct{})
	release := make(chan struct{})
	m.SetRunner(func(ctx context.Context, j *jobs.Job, emit func(jobs.JobEvent)) error {
		emit(jobs.JobEvent{JobID: j.ID, Status: "email_otp", Stage: "email_otp"})
		close(ready)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if _, err := m.Submit(jobs.Spec{ID: "maintained", Email: "maintained@synthetic.invalid"}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	defer m.Shutdown(context.Background())
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("runner not started")
	}
	w := frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": true, "revision": 0}, "test")
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	var state maintenanceStatus
	if json.Unmarshal(w.Body.Bytes(), &state) != nil || !state.Enabled || state.Drained || state.Jobs.Running != 1 {
		t.Fatal("active task not reflected", w.Body.String())
	}
	w = frontendRequest(s, http.MethodPost, "/api/jobs/batch", map[string]any{"text": "new@synthetic.invalid"}, "test")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("new batch admitted during maintenance", w.Code)
	}
	j, _ := m.Get("maintained")
	staleAt := j.LastOperationAt.Add(-time.Second)
	req := currentAccountCommand(s, http.MethodPost, "/api/jobs/maintained/input", map[string]any{"action": "email_otp", "value": "123456", "expectation": jobs.InputExpectation{OperationAt: staleAt, Stage: "email_otp"}}, "test")
	req.Header.Set("X-Account-Operation-At", staleAt.Format(time.RFC3339Nano))
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatal("an old prompt generation was accepted during draining", w.Code)
	}
	w = currentAccountRequest(s, http.MethodPost, "/api/jobs/maintained/input", map[string]any{"action": "email_otp", "value": "123456", "expectation": jobs.InputExpectation{OperationAt: j.LastOperationAt, Stage: "email_otp"}}, "test")
	if w.Code != http.StatusOK {
		t.Fatal("existing prompt cannot drain", w.Code, w.Body.String())
	}
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		w = frontendRequest(s, http.MethodGet, "/api/maintenance", nil, "test")
		if json.Unmarshal(w.Body.Bytes(), &state) == nil && state.Drained {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !state.Drained {
		t.Fatal("completed task did not drain", w.Body.String())
	}
	w = frontendRequest(s, http.MethodPost, "/api/jobs/cancel-all", map[string]any{}, "test")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("late mutation crossed drained boundary", w.Code)
	}
	w = frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": false, "revision": 1}, "test")
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestMaintenanceDrainNeedsIdleSampleAndIdleLease(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	c := s.maintenance
	finish, err := c.Enter()
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	if err := c.Change(t.Context(), true, 0); err != nil {
		t.Fatal(err)
	}
	s.applyMaintenance()

	// The last admitted request can enqueue work and return after its
	// destination's activity counter has already been sampled.
	state := maintenanceStatus{Status: c.Status(), Jobs: s.jobs.ActivitySnapshot()}
	finish()
	if state.ActiveRequests != 1 || c.Status().ActiveRequests != 0 {
		t.Fatal("expected a request to finish during the sample")
	}
	if drained, err := c.HoldDrained(state.locallyIdle()); drained || err != nil {
		t.Fatal("busy snapshot declared drained", err)
	}

	// Conversely, a continuation may enter after a quiet first sample.
	state.Status = c.Status()
	resume, err := c.Continue()
	if err != nil {
		t.Fatal(err)
	}
	defer resume()
	if !state.locallyIdle() {
		t.Fatal("new sample should be idle")
	}
	if drained, err := c.HoldDrained(state.locallyIdle()); drained || err != nil {
		t.Fatal("active continuation declared drained", err)
	}
	resume()
	if next := s.maintenanceStatus(); !next.Drained || next.ActiveRequests != 0 {
		t.Fatal("maintenance did not drain after a fresh idle sample")
	}
}
