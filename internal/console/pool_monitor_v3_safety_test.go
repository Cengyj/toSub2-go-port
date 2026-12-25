package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

func poolV3JSONBody(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func assertPoolV3Unchanged(t *testing.T, s *Server, before poolMonitorSettings, data []byte) {
	t.Helper()
	if !reflect.DeepEqual(before, s.poolMonitor) || !bytes.Equal(data, poolV3FileBytes(t, s.poolMonitorFile())) {
		t.Fatal("rejected write changed a target policy, archive, revision, or persisted authority")
	}
}

func TestPoolMonitorV3IncompleteRequestsCannotDefaultSavedSwitches(t *testing.T) {
	f := newPoolV3Fixture(t, "cpa")
	s := f.server
	body := pipelinePoolPolicyBody(t, s, "cpa", false)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.AutoReloginEnabled, automation.ReloginFirst = true, false
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.SourcePreference = replenish.AccountsFirst
	body["automationPolicy"], body["inventoryPolicy"] = automation, policy
	applyPoolV3(t, s, body)
	before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
	complete := pipelinePoolPolicyBody(t, s, "cpa", false)
	for _, field := range []string{"version", "revision", "cpaRevision", "target", "enabled", "automationPolicy", "inventoryPolicy"} {
		for _, null := range []bool{false, true} {
			name := field + "/missing"
			if null {
				name = field + "/null"
			}
			t.Run(name, func(t *testing.T) {
				request := poolV3JSONBody(t, complete)
				if null {
					request[field] = nil
				} else {
					delete(request, field)
				}
				w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", request, s.token)
				if w.Code != http.StatusBadRequest {
					t.Fatalf("incomplete v3 request was not rejected: HTTP %d %s", w.Code, w.Body)
				}
				assertPoolV3Unchanged(t, s, before, data)
			})
		}
	}
	for _, field := range []string{"autoReloginEnabled", "reloginFirst", "excludedPlanTypes", "cooldownMinutes"} {
		for _, null := range []bool{false, true} {
			name := "automation/" + field + "/missing"
			if null {
				name = "automation/" + field + "/null"
			}
			t.Run(name, func(t *testing.T) {
				request := poolV3JSONBody(t, complete)
				part := request["automationPolicy"].(map[string]any)
				if null {
					part[field] = nil
				} else {
					delete(part, field)
				}
				w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", request, s.token)
				if w.Code != http.StatusBadRequest {
					t.Fatalf("missing automation scalar became a default: HTTP %d %s", w.Code, w.Body)
				}
				assertPoolV3Unchanged(t, s, before, data)
			})
		}
	}
	for _, scenario := range []string{"missing", "null", "empty", "unknown"} {
		t.Run("sourcePreference/"+scenario, func(t *testing.T) {
			request := poolV3JSONBody(t, complete)
			part := request["inventoryPolicy"].(map[string]any)
			switch scenario {
			case "missing":
				delete(part, "sourcePreference")
			case "null":
				part["sourcePreference"] = nil
			case "empty":
				part["sourcePreference"] = ""
			case "unknown":
				part["sourcePreference"] = "all"
			}
			w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", request, s.token)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("invalid source priority silently changed saved order: HTTP %d %s", w.Code, w.Body)
			}
			assertPoolV3Unchanged(t, s, before, data)
		})
	}
	for _, field := range []string{"mode", "excludedPlanTypes", "intervalMinutes", "cooldownMinutes"} {
		t.Run("mixed-contract/"+field, func(t *testing.T) {
			request := poolV3JSONBody(t, complete)
			request[field] = map[string]any{"mode": "accounts", "excludedPlanTypes": []string{}, "intervalMinutes": 1, "cooldownMinutes": 1}[field]
			w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", request, s.token)
			if w.Code != http.StatusBadRequest {
				t.Fatal("mixed old and new policy authority was accepted", field, w.Code)
			}
			assertPoolV3Unchanged(t, s, before, data)
		})
	}

}

func TestPoolMonitorV3LegacyClientsAndEntrypointsCannotDowngradeAuthority(t *testing.T) {
	f := newPoolV3Fixture(t, "cpa")
	s := f.server
	legacyAccount := map[string]any{"mode": "accounts", "target": "sub2api", "enabled": true, "intervalMinutes": 5, "cooldownMinutes": 0, "excludedPlanTypes": []string{}}
	legacyInventory := map[string]any{"mode": "inventory", "target": "sub2api", "inventoryPolicy": s.poolMonitor.InventoryPolicies["sub2api"]}
	body := pipelinePoolPolicyBody(t, s, "cpa", false)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.AutoReloginEnabled = true
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.SourcePreference = replenish.AccountsFirst
	body["automationPolicy"], body["inventoryPolicy"] = automation, policy
	applyPoolV3(t, s, body)
	before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
	legacyAccount["revision"], legacyInventory["revision"] = before.Revision, before.Revision
	omittedMode := poolV3JSONBody(t, legacyAccount)
	delete(omittedMode, "mode")
	explicitVersion := poolV3JSONBody(t, legacyAccount)
	explicitVersion["version"] = 2
	newWithoutVersion := pipelinePoolPolicyBody(t, s, "cpa", false)
	delete(newWithoutVersion, "version")
	for name, request := range map[string]map[string]any{
		"old-accounts": legacyAccount, "old-inventory": legacyInventory, "old-omitted-mode": omittedMode,
		"explicit-old-version": explicitVersion, "new-missing-version": newWithoutVersion,
	} {
		t.Run(name, func(t *testing.T) {
			w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", request, s.token)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("obsolete client could replace v3 authority: HTTP %d %s", w.Code, w.Body)
			}
			assertPoolV3Unchanged(t, s, before, data)
		})
	}
	type oldWrite struct {
		name, method, path string
		body               any
	}
	writes := []oldWrite{
		{"sub2-rule", http.MethodPost, "/api/sub2api/monitor", map[string]any{"enabled": false, "excludedPlanTypes": []string{}}},
		{"cpa-rule", http.MethodPost, "/api/cpa/monitor", map[string]any{"revision": s.publicCPASettings()["revision"], "enabled": false, "excludedPlanTypes": []string{}, "intervalMinutes": 5, "cooldownMinutes": 0}},
		{"cpa-settings-rule", http.MethodPost, "/api/cpa/settings", map[string]any{"baseUrl": s.publicCPASettings()["baseUrl"], "revision": s.publicCPASettings()["revision"], "monitorEnabled": false}},
		{"inventory-target", http.MethodPut, "/api/inventory/automatic-target", map[string]any{"revision": s.poolMonitor.InventoryTargetRevision, "target": "sub2api"}},
	}
	for _, target := range []string{"cpa", "sub2api"} {
		writes = append(writes, oldWrite{"inventory-policy-" + target, http.MethodPut, "/api/inventory/targets/" + target + "/policy", before.InventoryPolicies[target]})
	}
	for _, write := range writes {
		t.Run(write.name, func(t *testing.T) {
			w := frontendRequest(s, write.method, write.path, write.body, s.token)
			want := http.StatusNotFound
			if write.name == "sub2-rule" || write.name == "cpa-settings-rule" {
				want = http.StatusBadRequest
			}
			if w.Code != want {
				t.Fatalf("old endpoint bypassed v3 policy authority: HTTP %d %s", w.Code, w.Body)
			}
			assertPoolV3Unchanged(t, s, before, data)
		})
	}
	for _, target := range []string{"cpa", "sub2api"} {
		if _, err := s.replenish.Save(t.Context(), target, before.InventoryPolicies[target]); !errors.Is(err, replenish.ErrUnifiedControl) {
			t.Fatal("direct legacy service write bypassed v3 authority", target, err)
		}
	}
	for _, path := range []string{"/api/inventory/items?page=1&pageSize=15", "/api/inventory/runs?target=cpa&page=1&pageSize=15", "/api/cpa/settings"} {
		w := frontendRequest(s, http.MethodGet, path, nil, s.token)
		if w.Code != http.StatusOK {
			t.Fatal("rejecting old policy writes removed independent read access", path, w.Code)
		}
	}
	assertPoolV3Unchanged(t, s, before, data)

	if f.remoteRequests.Load() != 0 {
		t.Fatal("obsolete policy writes or local reads contacted a remote service")
	}
}

func TestPoolMonitorV3FailedOrUnknownSaveCannotStartAutomation(t *testing.T) {
	f := newPoolV3Fixture(t, "cpa")
	s := f.server
	before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
	body := pipelinePoolPolicyBody(t, s, "cpa", true)
	var writes atomic.Int32
	s.poolMonitorWrite = func(context.Context, string, []byte) error {
		writes.Add(1)
		return errors.New("synthetic publication failure before replacement")
	}
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	if w.Code != http.StatusInternalServerError || writes.Load() != 1 {
		t.Fatal("publication did not report its single pre-replacement failure", w.Code, writes.Load())
	}
	assertPoolV3Unchanged(t, s, before, data)

	s.poolMonitorWrite = func(ctx context.Context, path string, content []byte) error {
		writes.Add(1)
		if err := privatefile.Write(ctx, path, content); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	var receipt struct {
		Outcome   string `json:"outcome"`
		Code      string `json:"code"`
		Uncertain bool   `json:"uncertain"`
	}
	if w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.Outcome != "unknown" || !receipt.Uncertain || receipt.Code != "save_unknown" || writes.Load() != 2 {
		t.Fatalf("uncertain publication lost its acknowledgement: HTTP %d %s", w.Code, w.Body)
	}
	if s.poolMonitor.Version != 3 || !s.poolMonitorUncertain || s.poolMonitorGate.Load().Enabled {
		t.Fatal("unknown publication activated work")
	}
	for _, target := range []string{"cpa", "sub2api"} {
		for _, inventory := range []bool{false, true} {
			if release, err := s.guardMonitor(t.Context(), target, inventory); err == nil {
				release()
				t.Fatal("unknown publication admitted automatic work", target, inventory)
			}
		}
	}
	readPoolV3Editor(t, s)
	if !s.poolMonitorUncertain || writes.Load() != 2 {
		t.Fatal("GET cleared an unknown publication or replayed the write")
	}

	s.poolMonitorWrite = nil
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
	if s.poolMonitorUncertain || s.poolMonitorError != "" {
		t.Fatal("explicit repair did not settle v3")
	}
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	defer restored.Close()
	if restored.poolMonitor.Version != 3 || restored.poolMonitorUncertain || !reflect.DeepEqual(s.poolMonitor, restored.poolMonitor) {
		t.Fatal("restart lost the confirmed publication")
	}
}
