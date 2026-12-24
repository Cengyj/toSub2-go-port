package console

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

// The unmodified production App uses the production configuration endpoints.
// No schedulers are started. Both configured integrations are a loopback
// sentinel that fails the test if merely browsing or saving calls upstream.
func TestFrontendUnifiedMonitorInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "monitor-unified.jsx")
	for _, width := range []int{1440, 390, 320} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			s := newManualInventoryTestServer(t)
			var remoteCalls, saves atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				remoteCalls.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer remote.Close()
			if err := s.configureMonitor(sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}, false, true); err != nil {
				t.Fatal(err)
			}
			saveCPAFixture(t, s, remote.URL)
			for _, target := range []string{"sub2api", "cpa"} {
				p := replenish.DefaultPolicy()
				p.ConfigRevision = s.inventoryConnection(target).Revision
				p.TargetCount, p.IntervalMinutes = 11, 13
				p.CleanupEnabled, p.RefreshEnabled = target == "sub2api", target == "sub2api"
				if target == "cpa" {
					p.TargetCount, p.IntervalMinutes, p.SourcePreference = 22, 17, replenish.AccountsFirst
				}
				if reply := frontendRequest(s, http.MethodPut, "/api/inventory/targets/"+target+"/policy", p, "test"); reply.Code != http.StatusOK {
					t.Fatal("seed independent policy", target, reply.Code, reply.Body.String())
				}
			}
			// The legacy inventory fixture intentionally removes the shared
			// monitor file. Restore normal startup selection before exercising
			// the unified transaction through the browser.
			s.initializePoolMonitor()
			for _, target := range []string{"cpa", "sub2api"} {
				seed := pipelinePoolPolicyBody(t, s, target, false)
				seed["automationPolicy"] = poolAutomationPolicy{ExcludedPlanTypes: []string{}, CooldownMinutes: 5}
				policy := seed["inventoryPolicy"].(replenish.Policy)
				policy.TargetCount, policy.IntervalMinutes = 11, 13
				policy.Enabled = false
				policy.CleanupEnabled, policy.RefreshEnabled = target == "sub2api", target == "sub2api"
				if target == "cpa" {
					policy.TargetCount, policy.IntervalMinutes, policy.SourcePreference = 22, 17, replenish.AccountsFirst
				}
				seed["inventoryPolicy"] = policy
				if reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", seed, "test"); reply.Code != http.StatusOK {
					t.Fatal("seed unified target", target, reply.Code, reply.Body.String())
				}
			}
			handler := s.Handler()
			inventoryBrowserScenarioWithBudget(t, assets, width, map[bool]string{true: "dark", false: "light"}[width == 390], http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/api/pool-monitor" {
					saves.Add(1)
				}
				if r.Method != http.MethodGet && r.URL.Path != "/api/pool-monitor" {
					t.Error("policy page used a second mutation endpoint", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				handler.ServeHTTP(w, r)
			}), 35000)
			if remoteCalls.Load() != 0 || saves.Load() != 5 { // four original saves and one competing window
				t.Fatalf("remote requests=%d committed policy requests=%d", remoteCalls.Load(), saves.Load())
			}
			reply := frontendRequest(s, http.MethodGet, "/api/pool-monitor", nil, "test")
			var current struct {
				Version, EditorVersion int
				Target                 string
				Enabled                bool
				AutomationPolicies     map[string]poolAutomationPolicy
				InventoryPolicies      map[string]replenish.Policy
			}
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &current) != nil || current.Version != 3 || current.EditorVersion != 3 || current.Target != "sub2api" || current.Enabled {
				t.Fatal("complete policy did not survive the browser flow", reply.Code)
			}
			if current.AutomationPolicies["sub2api"].CooldownMinutes != 31 || !current.AutomationPolicies["sub2api"].AutoReloginEnabled || !current.AutomationPolicies["sub2api"].ReloginFirst ||
				current.AutomationPolicies["cpa"].CooldownMinutes != 46 || !current.AutomationPolicies["cpa"].AutoReloginEnabled || !current.AutomationPolicies["cpa"].ReloginFirst {
				t.Fatal("independent automation rules changed", current.AutomationPolicies)
			}
			for _, target := range []string{"sub2api", "cpa"} {
				reply := frontendRequest(s, http.MethodGet, "/api/inventory/targets/"+target, nil, "test")
				var detail struct{ Policy replenish.Policy }
				if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &detail) != nil {
					t.Fatal("read saved target policy", target, reply.Code)
				}
				p := detail.Policy
				if target == "sub2api" && (p.Enabled || p.TargetCount != 66 || p.IntervalMinutes != 42 || p.SourcePreference != replenish.AccountsFirst || !p.CleanupEnabled || !p.RefreshEnabled) ||
					target == "cpa" && (!p.Enabled || p.TargetCount != 44 || p.IntervalMinutes != 43 || p.SourcePreference != replenish.CredentialsFirst || p.CleanupEnabled || p.RefreshEnabled) {
					t.Fatal("saved target fields or independent switches changed", target)
				}
			}
		})
	}
}
