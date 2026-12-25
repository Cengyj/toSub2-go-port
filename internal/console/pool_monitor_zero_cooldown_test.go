package console

import (
	"bytes"
	"embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

func saveZeroCooldownPolicy(t *testing.T, s *Server, target string, cooldown int) {
	t.Helper()
	body := repairAdmissionBody(t, s, target)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.CooldownMinutes = cooldown
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.IntervalMinutes = 1
	body["automationPolicy"], body["inventoryPolicy"] = automation, policy
	applyPoolV3(t, s, body)
}

func TestPoolMonitorZeroCooldownPersistsAcrossTargetsConnectionsAndRestart(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			s, _ := sharedMonitorFixture(t)
			if s.poolMonitor.CooldownMinutes != 5 {
				t.Fatal("unspecified cooldown lost its five-minute default")
			}
			connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
			saveZeroCooldownPolicy(t, s, target, 0)
			before := s.poolMonitor.clone()
			connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
			if !reflect.DeepEqual(before, s.poolMonitor) {
				t.Fatal("connection save replaced zero cooldown")
			}
			t.Setenv("SUB2API_AUTO_REPAIR_COOLDOWN_MS", "600000")
			restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
			t.Cleanup(restored.Close)
			cfg, err := restored.pipelineConfiguration(t.Context())
			if err != nil || !reflect.DeepEqual(before, restored.poolMonitor) || cfg.Target != target ||
				!cfg.AutoReloginEnabled || cfg.ReloginCooldownMinutes != 0 || cfg.Policy.IntervalMinutes != 1 {
				t.Fatal("restart changed zero cooldown or interval", err)
			}
			other := "sub2api"
			if target == other {
				other = "cpa"
			}
			view := readPoolV3Editor(t, restored)
			if view.AutomationPolicies[target].CooldownMinutes != 0 || view.InventoryPolicies[target].IntervalMinutes != 1 ||
				view.AutomationPolicies[other].CooldownMinutes != 5 || view.InventoryPolicies[other].IntervalMinutes != 5 {
				t.Fatal("editor did not preserve the two targets' independent timers")
			}
			data, err := os.ReadFile(restored.poolMonitorFile())
			var saved map[string]any
			if err != nil || json.Unmarshal(data, &saved) != nil || saved["cooldownMinutes"] != float64(0) ||
				saved["intervalMinutes"] != float64(1) {
				t.Fatal("zero cooldown or interval was omitted from durable settings")
			}
		})
	}
}

func TestPoolMonitorZeroCooldownAdmitsRecentAttemptButKeepsBusyGate(t *testing.T) {
	s, manager := sharedMonitorFixture(t)
	job, entry := cpaRepairFixture(t, s, manager, "zero-cooldown-admission")
	var reads atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		switch r.Method + " " + r.URL.Path {
		case "GET /v0/management/auth-files":
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{entry}})
		case "GET /v8/management/credentials":
			_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "page_size": 100, "total": 0, "has_more": false, "observed_at": time.Now().UTC(), "files": []any{}})
		default:
			t.Error("unexpected remote operation", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer remote.Close()
	connectSharedMonitors(t, s, remote.URL, remote.URL)
	saveZeroCooldownPolicy(t, s, "cpa", 5)
	manager.UpdateAutoRepair(job.ID, nil, "", "previous attempt failed", false)
	check := func() poolPipelineStatus {
		t.Helper()
		w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", cpaPoolCheck(s), s.token)
		var state struct{ Pipeline poolPipelineStatus }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &state) != nil {
			t.Fatalf("monitor check failed: %d %s", w.Code, w.Body)
		}
		return state.Pipeline
	}
	if result := check(); result.RepairSummary.Cooldown != 1 || result.RepairSummary.Started != 0 || result.SaveBlocked {
		t.Fatal("positive cooldown did not defer recent attempt", result.RepairSummary)
	}
	saveZeroCooldownPolicy(t, s, "cpa", 0)
	result := check()
	if result.RepairSummary.Cooldown != 0 || result.RepairSummary.Started != 1 || !result.SaveBlocked {
		t.Fatal("zero cooldown did not admit a single pending repair", result.RepairSummary)
	}
	queued, _ := manager.Get(job.ID)
	if queued.Status != jobs.StatusQueued || queued.LastOperationType != "automatic_relogin" || queued.Automation.CycleID != result.CycleID {
		t.Fatal("monitor did not queue the parent-bound automatic relogin")
	}
	before := reads.Load()
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", cpaPoolCheck(s), s.token)
	if w.Code != http.StatusConflict || !bytes.Contains(w.Body.Bytes(), []byte(`"code":"busy"`)) || reads.Load() != before {
		t.Fatal("zero cooldown bypassed the pending parent", w.Code)
	}
	cfg, err := s.pipelineConfiguration(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	plan, err := s.planPoolRepairs(t.Context(), cfg)
	if err != nil || len(plan.Candidates) != 0 || plan.Summary.Busy != 1 {
		t.Fatal("zero cooldown bypassed active account ownership", plan.Summary, err)
	}
}

func TestPoolMonitorIgnoresRetiredTimers(t *testing.T) {
	for _, value := range []string{"0", "1000", "600000"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("SUB2API_AUTO_REPAIR_COOLDOWN_MS", value)
			t.Setenv("SUB2API_MONITOR_INTERVAL_MS", value)
			s, _ := sharedMonitorFixture(t)
			view := readPoolV3Editor(t, s)
			for _, target := range []string{"cpa", "sub2api"} {
				if view.Enabled || view.AutomationPolicies[target].CooldownMinutes != 5 || view.InventoryPolicies[target].IntervalMinutes != 5 {
					t.Fatal("retired environment timer altered a new installation", target)
				}
			}
		})
	}
}

func TestPoolMonitorZeroCooldownStillRejectsInvalidOrMissingValues(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	before, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := json.Marshal(pipelinePoolPolicyBody(t, s, "sub2api", false))
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []any{-1, 1.5, 1441, "0", nil, "missing"} {
		var body map[string]any
		if err := json.Unmarshal(canonical, &body); err != nil {
			t.Fatal(err)
		}
		automation := body["automationPolicy"].(map[string]any)
		if invalid == "missing" {
			delete(automation, "cooldownMinutes")
		} else {
			automation["cooldownMinutes"] = invalid
		}
		w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
		if w.Code != http.StatusBadRequest {
			t.Fatal("invalid cooldown accepted", invalid, w.Code)
		}
	}
	body := pipelinePoolPolicyBody(t, s, "sub2api", false)
	a := body["automationPolicy"].(poolAutomationPolicy)
	a.CooldownMinutes = 0
	p := body["inventoryPolicy"].(replenish.Policy)
	p.IntervalMinutes = 0
	body["automationPolicy"], body["inventoryPolicy"] = a, p
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	if w.Code != http.StatusConflict || !bytes.Contains(w.Body.Bytes(), []byte(`"code":"policy_invalid"`)) {
		t.Fatal("zero cooldown masked invalid interval", w.Code)
	}
	after, err := os.ReadFile(s.poolMonitorFile())
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("invalid input changed persisted policy", err)
	}
}
