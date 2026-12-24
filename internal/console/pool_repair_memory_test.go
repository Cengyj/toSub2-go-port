package console

import (
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/replenish"
)

func TestPoolRepairMemoryOnlyKeepsReadAndRepairWithoutInventoryAuthority(t *testing.T) {
	s, manager := sharedMonitorFixture(t)
	job, entry := cpaRepairFixture(t, s, manager, "pool-memory-only-account")
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v0/management/auth-files" {
			t.Errorf("runtime-only repair sent an inventory mutation: %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{entry}})
	}))
	defer remote.Close()
	s.monitorVault = nil
	response := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
		"baseUrl": remote.URL, "adminApiKey": "runtime-only-private-cpa-key", "revision": s.publicCPASettings()["revision"],
	}, s.token)
	if response.Code != http.StatusOK || s.publicCPASettings()["credentialPersistence"] != "memory_only" || s.inventoryConnection("cpa").Configured {
		t.Fatal("runtime-only configuration gained inventory authority", response.Code, response.Body)
	}
	body := pipelinePoolPolicyBody(t, s, "cpa", true)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.AutoReloginEnabled, automation.CooldownMinutes = true, 0
	body["automationPolicy"] = automation
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.Enabled, policy.CleanupEnabled = false, false
	body["inventoryPolicy"] = policy
	applyUnifiedPool(t, s, body)
	configuration, err := s.pipelineConfiguration(t.Context())
	if err != nil || !configuration.RepairOnly || configuration.ConfigRevision == "" {
		t.Fatal("legacy memory-only repair was lost", configuration, err)
	}
	plan, err := s.planPoolRepairs(t.Context(), configuration)
	if err != nil || len(plan.Candidates) != 1 || plan.Candidates[0].JobID != job.ID || calls.Load() != 1 {
		t.Fatal("runtime-only repair could not safely discover", err, calls.Load())
	}
	summary, err := s.observePoolRepairOnly(t.Context(), configuration)
	if err != nil || summary.Checked != 1 || summary.Started != 0 || calls.Load() != 2 {
		t.Fatal("runtime-only observation was not a fresh read", summary, err, calls.Load())
	}
	for _, switchName := range []string{"replenish", "cleanup"} {
		body := pipelinePoolPolicyBody(t, s, "cpa", true)
		policy := body["inventoryPolicy"].(replenish.Policy)
		policy.Enabled, policy.CleanupEnabled = switchName == "replenish", switchName == "cleanup"
		body["inventoryPolicy"] = policy
		before := s.poolMonitor.Revision
		response := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
		if response.Code < 400 || s.poolMonitor.Revision != before || calls.Load() != 2 {
			t.Fatal("runtime-only credential enabled an inventory writer", switchName, response.Code)
		}
	}
	body = pipelinePoolPolicyBody(t, s, "cpa", true)
	automation = body["automationPolicy"].(poolAutomationPolicy)
	automation.AutoReloginEnabled = false
	body["automationPolicy"] = automation
	applyUnifiedPool(t, s, body)
	configuration, err = s.pipelineConfiguration(t.Context())
	if err != nil || !configuration.RepairOnly || configuration.AutoReloginEnabled {
		t.Fatal("independent read-only policy unavailable", err)
	}
	before := calls.Load()
	if summary, err := s.observePoolRepairOnly(t.Context(), configuration); err != nil || summary.Checked != 1 || calls.Load() != before+1 {
		t.Fatal("disabled login also disabled the independent observation", summary, err)
	}
	if plan, err := s.planPoolRepairs(t.Context(), configuration); err != nil || len(plan.Candidates) != 0 || calls.Load() != before+1 {
		t.Fatal("disabled relogin generated candidates", plan, err)
	}
	current, _ := manager.Get(job.ID)
	if current.AutoRepairLastAttemptAt != nil || current.Automation.ChildID != "" {
		t.Fatal("read-only observation queued a login")
	}
	before = calls.Load()
	restored := NewServer(s.cfg, manager, embed.FS{}, nil, nil)
	t.Cleanup(restored.Close)
	if _, err := restored.pipelineConfiguration(t.Context()); err == nil {
		t.Fatal("restart recovered a management key that was never persisted")
	}
	if _, err := restored.observePoolRepairOnly(t.Context(), configuration); !errors.Is(err, errPoolRepairNotAdmitted) || calls.Load() != before {
		t.Fatal("missing runtime key performed remote work", err, calls.Load())
	}
	// Supplying the same key in a different process does not authorize an
	// intent recorded under the old runtime-only connection epoch.
	restored.cpaMu.Lock()
	restored.cpa.key = "runtime-only-private-cpa-key"
	restored.cpaMu.Unlock()
	newConfiguration, err := restored.pipelineConfiguration(t.Context())
	if err != nil || !newConfiguration.RepairOnly || newConfiguration.ConfigRevision == configuration.ConfigRevision {
		t.Fatal("runtime-only epoch was reused after restart", err)
	}
	if _, err := restored.observePoolRepairOnly(t.Context(), configuration); !errors.Is(err, errPoolRepairNotAdmitted) || calls.Load() != before {
		t.Fatal("old runtime epoch performed a request", err)
	}
}
