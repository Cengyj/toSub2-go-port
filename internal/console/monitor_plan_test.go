package console

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"tosub2-go-port/internal/jobs"
)

func publishSub2RepairPlans(t *testing.T, s *Server, address string, excluded ...string) poolPipelineConfiguration {
	t.Helper()
	w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": address, "adminApiKey": fixtureScopedKey, "groupIds": []int{7}})
	if w.Code != http.StatusOK {
		t.Fatal("failed to apply the test connection", w.Code)
	}
	body := pipelinePoolPolicyBody(t, s, "sub2api", true)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.ExcludedPlanTypes = append([]string{}, excluded...)
	automation.AutoReloginEnabled = true
	body["automationPolicy"] = automation
	applyPoolV3(t, s, body)
	cfg, err := s.pipelineConfiguration(t.Context())
	if err != nil || !cfg.AutoReloginEnabled {
		t.Fatal("missing published repair policy", err)
	}
	return cfg
}

func TestMonitorPlanSettingsRoundTripPreserveAndClear(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	setPlans := func(plans []string) []string {
		t.Helper()
		body := pipelinePoolPolicyBody(t, s, "sub2api", false)
		automation := body["automationPolicy"].(poolAutomationPolicy)
		automation.ExcludedPlanTypes = plans
		body["automationPolicy"] = automation
		return applyPoolV3(t, s, body).AutomationPolicies["sub2api"].ExcludedPlanTypes
	}
	want := []string{"plus", "team", "unknown"}
	if got := setPlans([]string{" PLUS ", "business", "team", "unknown"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("save=%v", got)
	}
	setSub2FixtureConnection(t, s, 7)
	s.initializePoolMonitor()
	if got := s.monitor.Configuration().ExcludedPlanTypes; !reflect.DeepEqual(got, want) {
		t.Fatalf("service edits or restart erased plan exclusions: %v", got)
	}
	w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"excludedPlanTypes": []string{}}, s.token)
	if w.Code < 400 || w.Code >= 500 || !reflect.DeepEqual(s.monitor.Configuration().ExcludedPlanTypes, want) {
		t.Fatal("unversioned connection edit changed v3 plan exclusions", w.Code)
	}
	if got := setPlans([]string{}); got == nil || len(got) != 0 {
		t.Fatalf("explicit clear=%v", got)
	}
}

func TestMonitorPlanFallbackExcludesWithoutBlockingManualRelogin(t *testing.T) {
	srv, manager := newMonitorTestServer(t)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeScopedList(w, scopedErrorAccount(1, "plan@example.test"))
	}))
	defer remote.Close()
	job, _ := manager.Submit(jobs.Spec{ID: "plan", Email: "plan@example.test", Input: map[string]any{"password": "fixture-password"}})
	manager.Cancel(job.ID)
	manager.RecordAuthorization(job.ID, true, "", map[string]bool{"password": true})
	writeMonitorOutputFixture(t, srv.cfg.OutputRoot, job.ID, []map[string]any{{"credentials": map[string]any{"email": job.Email, "plan_type": "plus"}}})
	manager.UpdateResult(job.ID, true, "")
	cfg := publishSub2RepairPlans(t, srv, remote.URL, "plus")
	result, err := srv.planPoolRepairs(t.Context(), cfg)
	if err != nil || result.Summary.Ineligible != 1 || result.Summary.ExcludedPlan != 0 || len(result.Candidates) != 0 || result.Capability != poolRepairCapabilitySub2 {
		t.Fatalf("unexpected scoped repair plan: %+v err=%v", result.Summary, err)
	}
	response := currentAccountRequest(srv, http.MethodPost, "/api/jobs/"+job.ID+"/relogin", map[string]any{}, "test")
	if response.Code != http.StatusOK {
		t.Fatalf("excluded plan blocked manual relogin: %d %s", response.Code, response.Body.String())
	}
	current, _ := manager.Get(job.ID)
	if current.Status != jobs.StatusQueued || current.Operation != "relogin" || len(current.AutoRepairPendingAccountIDs) != 0 {
		t.Fatal("manual relogin changed into automatic repair")
	}
}
