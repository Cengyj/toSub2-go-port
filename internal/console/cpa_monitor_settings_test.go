package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/replenish"
)

func cpaPolicyRequest(t *testing.T, s *Server, enabled bool) map[string]any {
	t.Helper()
	body := pipelinePoolPolicyBody(t, s, "cpa", enabled)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.AutoReloginEnabled, automation.CooldownMinutes = true, 30
	automation.ExcludedPlanTypes = []string{"free", "unknown"}
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.IntervalMinutes = 15
	body["automationPolicy"], body["inventoryPolicy"] = automation, policy
	return body
}

func TestCPAMonitorPolicySavePreservesConnectionAndUploadParameters(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer remote.Close()
	w := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{"baseUrl": remote.URL, "adminApiKey": "private-policy-canary", "revision": 0, "priority": 42, "weight": 0}, s.token)
	if w.Code != http.StatusOK {
		t.Fatal("connection fixture failed", w.Code)
	}
	connection := s.cpa.cpaStoredSettings
	path := filepath.Join(s.cfg.OutputRoot, "cpa-settings.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor", cpaPolicyRequest(t, s, true), s.token)
	var state struct {
		Enabled, Configured bool
		CPARevision         int64
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &state) != nil || !state.Enabled || !state.Configured || state.CPARevision != connection.Revision {
		t.Fatal("policy save did not confirm the selected connection", w.Code)
	}
	if strings.Contains(w.Body.String(), "private-policy-canary") || strings.Contains(w.Body.String(), "adminApiKey") || strings.Contains(w.Body.String(), remote.URL) || calls.Load() != 0 {
		t.Fatal("saving policy disclosed connection or performed an immediate remote check")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("policy save rewrote service connection", err)
	}
	restored := &Server{cfg: s.cfg, monitorVault: s.monitorVault}
	restored.initializeCPA()
	cfg, err := restored.configuredCPA()
	if err != nil || cfg.BaseURL != remote.URL || cfg.APIKey != "private-policy-canary" || cfg.Priority != 42 || cfg.EffectiveWeight() != 0 || restored.cpa.cpaStoredSettings != connection {
		t.Fatal("policy save changed connection, credential reference or scheduling", err)
	}
	stale := cpaPolicyRequest(t, s, false)
	rules := s.poolMonitor.clone()
	w = frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{"baseUrl": remote.URL, "revision": connection.Revision, "priority": 7}, s.token)
	if w.Code != http.StatusOK || !reflect.DeepEqual(rules, s.poolMonitor) {
		t.Fatal("connection edit reset monitor policy", w.Code)
	}
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor", stale, s.token)
	if w.Code != http.StatusConflict || !reflect.DeepEqual(rules, s.poolMonitor) || s.cpa.Priority != 7 {
		t.Fatal("stale monitor editor overwrote a newer connection edit", w.Code)
	}
}

func TestCPAStandaloneMonitorRoutesRemoved(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	saveCPAFixture(t, s, "https://cpa.synthetic.invalid")
	path := filepath.Join(s.cfg.OutputRoot, "cpa-settings.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	policy := s.poolMonitor.clone()
	for _, request := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/cpa/monitor", nil},
		{http.MethodPost, "/api/cpa/monitor", map[string]any{"revision": 1, "enabled": true, "excludedPlanTypes": []string{"free"}, "intervalMinutes": 15, "cooldownMinutes": 30}},
		{http.MethodPost, "/api/cpa/monitor/check", nil},
	} {
		w := frontendRequest(s, request.method, request.path, request.body, s.token)
		after, err := os.ReadFile(path)
		if w.Code != http.StatusNotFound || err != nil || !bytes.Equal(after, before) || !reflect.DeepEqual(policy, s.poolMonitor) || s.poolPipeline.Status().CycleID != "" {
			t.Fatal("standalone monitor endpoint accepted", request.method, request.path, w.Code, err)
		}
	}
}

func TestCPAMonitorPolicyRejectsUnsafeOrInvalidWrites(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	saveCPAFixture(t, s, "https://cpa.synthetic.invalid")
	connection := s.cpa.cpaStoredSettings
	before, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []struct {
		field string
		value any
	}{
		{"revision", -1}, {"enabled", nil}, {"excludedPlanTypes", nil}, {"excludedPlanTypes", []string{"typo"}},
		{"intervalMinutes", 0}, {"intervalMinutes", 1.5}, {"cooldownMinutes", 1441},
		{"baseUrl", "https://different.synthetic.invalid"}, {"adminApiKey", "misplaced-key"}, {"priority", 7}, {"weight", 0},
	} {
		raw, err := json.Marshal(cpaPolicyRequest(t, s, true))
		var body map[string]any
		if err != nil || json.Unmarshal(raw, &body) != nil {
			t.Fatal("invalid CPA policy fixture")
		}
		switch mutation.field {
		case "intervalMinutes":
			body["inventoryPolicy"].(map[string]any)[mutation.field] = mutation.value
		case "excludedPlanTypes", "cooldownMinutes":
			body["automationPolicy"].(map[string]any)[mutation.field] = mutation.value
		default:
			body[mutation.field] = mutation.value
		}
		w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
		after, err := os.ReadFile(s.poolMonitorFile())
		if w.Code < 400 || w.Code >= 500 || err != nil || !bytes.Equal(after, before) || s.cpa.cpaStoredSettings != connection {
			t.Fatal("invalid policy changed saved configuration", mutation.field, w.Code, err)
		}
	}
	unauthorized := frontendRequest(s, http.MethodPost, "/api/pool-monitor", cpaPolicyRequest(t, s, true), "wrong-token")
	if unauthorized.Code != http.StatusForbidden {
		t.Fatal("policy save did not enforce console authorization", unauthorized.Code)
	}
}

func TestCPAMonitorPolicyCanBePreparedBeforeConnectionAndKeepsFailedSave(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", cpaPolicyRequest(t, s, true), s.token)
	if w.Code < 400 || w.Code >= 500 || s.poolMonitor.Enabled || s.cpa.Revision != 0 {
		t.Fatal("unconfigured CPA monitor enabled", w.Code)
	}
	view := applyPoolV3(t, s, cpaPolicyRequest(t, s, false))
	if s.cpa.Revision != 0 || view.InventoryPolicies["cpa"].IntervalMinutes != 15 || view.Enabled {
		t.Fatal("disabled policy could not be prepared without a connection")
	}
	before := s.poolMonitor.clone()
	s.poolMonitorWrite = func(context.Context, string, []byte) error { return errors.New("synthetic write error") }
	body := cpaPolicyRequest(t, s, false)
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.IntervalMinutes = 9
	body["inventoryPolicy"] = policy
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	if w.Code != http.StatusInternalServerError || !reflect.DeepEqual(before, s.poolMonitor) || !strings.Contains(w.Body.String(), `"outcome":"failed"`) || !strings.Contains(w.Body.String(), `"uncertain":false`) {
		t.Fatal("failed policy save changed live state or reported unknown", w.Code)
	}
}

func TestMonitorServiceConnectionSavePreservesRepairSwitchAndExclusions(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		s, _ := newMonitorTestServer(t)
		connection := map[string]any{"baseUrl": "https://sub2.synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{7}}
		if w := applyTestSub2Connection(t, s, connection); w.Code != http.StatusOK {
			t.Fatal("Sub2 connection fixture failed", w.Code)
		}
		body := pipelinePoolPolicyBody(t, s, "sub2api", enabled)
		rules := body["automationPolicy"].(poolAutomationPolicy)
		rules.AutoReloginEnabled, rules.ExcludedPlanTypes = true, []string{"free", "pro"}
		body["automationPolicy"] = rules
		applyPoolV3(t, s, body)
		connection["groupIds"], connection["openaiRequestTimezone"] = []int{8}, "UTC"
		w := applyTestSub2Connection(t, s, connection)
		cfg := s.monitor.Configuration()
		if w.Code != http.StatusOK || s.poolMonitor.Enabled != enabled || !reflect.DeepEqual(s.poolMonitor.AutomationPolicies["sub2api"], rules) || !reflect.DeepEqual(cfg.GroupIDs, []int{8}) || cfg.OpenAIRequestTimezone != "UTC" {
			t.Fatal("service-only edit changed monitor rules", enabled, w.Code)
		}
		body = pipelinePoolPolicyBody(t, s, "sub2api", !enabled)
		rules.ExcludedPlanTypes = []string{"team"}
		body["automationPolicy"] = rules
		applyPoolV3(t, s, body)
		cfg = s.monitor.Configuration()
		if s.poolMonitor.Enabled == enabled || !reflect.DeepEqual(s.poolMonitor.AutomationPolicies["sub2api"], rules) || cfg.BaseURL != connection["baseUrl"] || !reflect.DeepEqual(cfg.GroupIDs, []int{8}) {
			t.Fatal("monitor-only edit lost service connection or groups", enabled)
		}
	}
}
