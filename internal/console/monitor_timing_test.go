package console

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/sub2api"
)

func TestMonitorZeroCooldownPreservesPendingTransfers(t *testing.T) {
	t.Setenv("SUB2API_AUTO_REPAIR_COOLDOWN_MS", "60000")
	s, manager := newMonitorTestServer(t)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("changing the cooldown retried an unconfirmed transfer")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer remote.Close()
	cfg := sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey}
	if w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": cfg.BaseURL, "adminApiKey": cfg.APIKey}); w.Code != http.StatusOK {
		t.Fatal("failed to apply connection", w.Code)
	}
	body := pipelinePoolPolicyBody(t, s, "sub2api", false)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.CooldownMinutes = 0
	body["automationPolicy"] = automation
	applyPoolV3(t, s, body)
	if current := s.monitor.Configuration(); current.Cooldown != 0 || !current.CooldownConfigured {
		t.Fatal("explicit zero became a default cooldown")
	}
	if s.publicMonitorState()["cooldownMinutes"] != float64(0) {
		t.Fatal("public cooldown did not retain explicit zero")
	}
	job, err := manager.Submit(jobs.Spec{Email: "zero-cooldown@example.test", Input: map[string]any{"password": "Synthetic-Password9!"}})
	if err != nil {
		t.Fatal(err)
	}
	manager.Cancel(job.ID)
	manager.RecordAuthorization(job.ID, true, "", map[string]bool{"password": true})
	manager.UpdateAutoRepair(job.ID, nil, sub2api.RepairBackendIdentity(cfg), "previous attempt failed", false)
	manager.Emit(jobs.JobEvent{JobID: job.ID, Status: jobs.StatusSucceeded})
	manager.UpdateResult(job.ID, true, "")
	manager.UpdateAutoRepair(job.ID, []int{7}, sub2api.RepairBackendIdentity(cfg), "previous transfer failed", false)
	if err := writeFlowExport(s.cfg.OutputRoot, job.ID, job.Email); err != nil {
		t.Fatal(err)
	}
	if s.monitorHooks(cfg).PausedPending(t.Context()) != 1 {
		t.Fatal("disabled cooldown released a historical transfer")
	}
	current, _ := manager.Get(job.ID)
	if len(current.AutoRepairPendingAccountIDs) != 1 || current.AutoRepairLastSuccessAt != nil {
		t.Fatal("historical transfer evidence changed")
	}
}
