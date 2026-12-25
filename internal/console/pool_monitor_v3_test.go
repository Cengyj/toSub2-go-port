package console

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/replenish"
)

type poolV3EditorFixture struct {
	Version            int                             `json:"version"`
	EditorVersion      int                             `json:"editorVersion"`
	Revision           int64                           `json:"revision"`
	Target             string                          `json:"target"`
	Enabled            bool                            `json:"enabled"`
	EditorError        string                          `json:"editorError"`
	AutomationPolicies map[string]poolAutomationPolicy `json:"automationPolicies"`
	InventoryPolicies  map[string]replenish.Policy     `json:"inventoryPolicies"`
}

func readPoolV3Editor(t *testing.T, s *Server) poolV3EditorFixture {
	t.Helper()
	w := frontendRequest(s, http.MethodGet, "/api/pool-monitor", nil, s.token)
	var view poolV3EditorFixture
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.Version != 3 || view.EditorVersion != 3 || view.EditorError != "" ||
		len(view.AutomationPolicies) != 2 || len(view.InventoryPolicies) != 2 {
		t.Fatalf("complete v3 editor unavailable: HTTP %d %s", w.Code, w.Body)
	}
	return view
}

func applyPoolV3(t *testing.T, s *Server, body map[string]any) poolV3EditorFixture {
	t.Helper()
	if body["version"] != 3 {
		t.Fatal("v3 fixture attempted to use a legacy write contract")
	}
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	var view poolV3EditorFixture
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.Version != 3 {
		t.Fatalf("v3 save failed: HTTP %d %s", w.Code, w.Body)
	}
	return view
}

func poolV3FileBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type poolV3Fixture struct {
	server         *Server
	remoteRequests *atomic.Int32
}

// Seed both targets through the same v3 transaction as the editor.
func newPoolV3Fixture(t *testing.T, selected string) poolV3Fixture {
	t.Helper()
	s, _ := sharedMonitorFixture(t)
	requests := new(atomic.Int32)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(remote.Close)
	connectSharedMonitors(t, s, remote.URL, remote.URL)
	other := "cpa"
	if selected == "cpa" {
		other = "sub2api"
	}
	for index, target := range []string{other, selected} {
		body := pipelinePoolPolicyBody(t, s, target, false)
		policy := body["inventoryPolicy"].(replenish.Policy)
		policy.SourceScope = replenish.SourceProject
		policy.Enabled, policy.CleanupEnabled, policy.RefreshEnabled = target == "sub2api", target == "cpa", target == "sub2api"
		policy.CountEnabled, policy.QuotaEnabled, policy.AdvanceEnabled = target == "cpa", target == "cpa", target == "sub2api"
		policy.LifetimeMinutes, policy.LeadMinutes, policy.AdvancePercent = 120+index, 20+index, 35+index
		policy.TargetCount, policy.ThresholdPercent = 37+index, 71+index
		policy.IntervalMinutes, policy.CooldownMinutes = 11+index*2, 0
		policy.RoundLimit, policy.TotalLimit, policy.CleanupLimit = 3+index, 200+index, 7+index
		policy.PreUploadReview = replenish.PreUploadReview{Enabled: true, Count: 2, IntervalSeconds: 3}
		if target == "cpa" {
			policy.CPACleanupMode = replenish.CPACleanupUpstream
		}
		body["inventoryPolicy"] = policy
		applyPoolV3(t, s, body)
	}
	return poolV3Fixture{s, requests}
}

func TestPoolMonitorFreshV3HasNoObsoleteAuthority(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	original := poolV3FileBytes(t, s.poolMonitorFile())
	if originalView := readPoolV3Editor(t, s); originalView.Enabled || originalView.Target != "sub2api" || originalView.Revision != 0 {
		t.Fatal("fresh authority was active or already revised")
	}
	for _, target := range []string{"sub2api", "cpa"} {
		if s.poolMonitor.AutomationPolicies[target].AutoReloginEnabled || s.inventoryAutomaticAllowed(target) ||
			s.poolMonitor.InventoryPolicies[target] != replenish.DefaultPolicyForTarget(target) {
			t.Fatal("unexpected defaults", target)
		}
	}
	if reply := frontendRequest(s, http.MethodGet, "/api/pool-monitor", nil, s.token); reply.Code != http.StatusOK ||
		bytes.Contains(reply.Body.Bytes(), []byte("migrationRequired")) || !bytes.Equal(original, poolV3FileBytes(t, s.poolMonitorFile())) {
		t.Fatal("GET offered a migration or mutated the authority")
	}
	for _, name := range []string{"mode", "legacyConfiguration"} {
		if bytes.Contains(original, []byte("\""+name+"\"")) {
			t.Fatal("obsolete field persisted", name)
		}
	}
}

func TestPoolMonitorRejectsMixedOrObsoleteFilesWithoutRunningOrOverwriting(t *testing.T) {
	for _, invalid := range []string{"v1", "v2", "future", "mode", "archive", "missingPolicy", "invalidRevision", "activeWithoutSave", "targetAhead", "policyAhead", "unpublishedPolicy"} {
		t.Run(invalid, func(t *testing.T) {
			f := newPoolV3Fixture(t, "cpa")
			s := f.server
			body := pipelinePoolPolicyBody(t, s, "cpa", true)
			applyPoolV3(t, s, body)
			draft := pipelinePoolPolicyBody(t, s, "sub2api", true)
			var file map[string]any
			if err := json.Unmarshal(poolV3FileBytes(t, s.poolMonitorFile()), &file); err != nil {
				t.Fatal(err)
			}
			switch invalid {
			case "v1", "v2":
				delete(file, "automationPolicies")
				if invalid == "v1" {
					file["version"] = 1
					for _, key := range []string{"inventoryTarget", "inventoryPolicies", "inventoryTargetRevision"} {
						delete(file, key)
					}
				} else {
					file["version"] = 2
					file["mode"] = "inventory"
				}
			case "future":
				file["version"] = 4
			case "mode":
				file["mode"] = "accounts"
			case "archive":
				file["legacyConfiguration"] = []byte("{}")
			case "missingPolicy":
				delete(file["inventoryPolicies"].(map[string]any), "sub2api")
			case "invalidRevision":
				file["revision"] = -1
			case "activeWithoutSave":
				file["revision"] = 0
				file["inventoryTargetRevision"] = 0
				for _, policy := range file["inventoryPolicies"].(map[string]any) {
					policy.(map[string]any)["revision"] = 0
				}
			case "targetAhead":
				file["inventoryTargetRevision"] = file["revision"].(float64) + 1
			case "policyAhead":
				file["inventoryPolicies"].(map[string]any)["sub2api"].(map[string]any)["revision"] = file["revision"].(float64) + 1
			case "unpublishedPolicy":
				file["inventoryPolicies"].(map[string]any)["cpa"].(map[string]any)["revision"] = 0
			}
			data := writeSafetyDocument(t, s.poolMonitorFile(), file)
			s.initializePoolMonitor()
			if s.poolMonitorSchemaKnown || s.poolMonitorGate.Load().Enabled || s.poolAccountSourceAvailable() || s.poolMonitorError == "" {
				t.Fatal("unsupported file activated a policy")
			}
			if err := s.poolPipeline.Tick(t.Context()); err == nil {
				t.Fatal("invalid authority scheduled work")
			}
			if _, err := s.replenish.ExportPolicy("cpa"); err == nil {
				t.Fatal("invalid authority allowed an independent policy")
			}
			draft["revision"] = s.poolMonitor.Revision
			if w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", draft, s.token); w.Code != http.StatusConflict {
				t.Fatal("invalid authority was overwritten", w.Code)
			}
			if !bytes.Equal(data, poolV3FileBytes(t, s.poolMonitorFile())) || f.remoteRequests.Load() != 0 {
				t.Fatal("legacy input changed or started remote work")
			}
		})
	}
}

func TestPoolMonitorV3TargetEditsRetainOtherPolicy(t *testing.T) {
	f := newPoolV3Fixture(t, "cpa")
	s := f.server
	for _, target := range []string{"cpa", "sub2api", "cpa"} {
		body := pipelinePoolPolicyBody(t, s, target, target == "sub2api")
		automation := body["automationPolicy"].(poolAutomationPolicy)
		policy := body["inventoryPolicy"].(replenish.Policy)
		automation.AutoReloginEnabled, automation.ReloginFirst = target == "cpa", target != "cpa"
		automation.ExcludedPlanTypes = []string{"team"}
		automation.CooldownMinutes = 0
		policy.Enabled, policy.CleanupEnabled = target == "sub2api", target == "cpa"
		policy.SourcePreference = replenish.AccountsFirst
		body["automationPolicy"], body["inventoryPolicy"] = automation, policy
		other := "sub2api"
		if target == "sub2api" {
			other = "cpa"
		}
		prior := readPoolV3Editor(t, s)
		priorTargetRevision := s.poolMonitor.InventoryTargetRevision
		priorTarget := s.poolMonitor.InventoryTarget
		applyPoolV3(t, s, body)
		if s.poolMonitor.InventoryPolicies[other] != prior.InventoryPolicies[other] || !reflect.DeepEqual(s.poolMonitor.AutomationPolicies[other], prior.AutomationPolicies[other]) {
			t.Fatal("editing the selected target changed the other target", target)
		}
		policy.Revision++
		if s.poolMonitor.InventoryPolicies[target] != policy || !reflect.DeepEqual(s.poolMonitor.AutomationPolicies[target], automation) {
			t.Fatal("overall disabled switch forced an independent saved switch", target)
		}
		wantTargetRevision := priorTargetRevision
		if priorTarget != target {
			wantTargetRevision++
		}
		if s.poolMonitor.InventoryTargetRevision != wantTargetRevision {
			t.Fatal("target selection advanced the wrong epoch")
		}
	}
}
