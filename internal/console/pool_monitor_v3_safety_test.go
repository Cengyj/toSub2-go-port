package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	f := newPoolV3LegacyFixture(t, 2, "inventory", "cpa")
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
	for _, field := range []string{"revision", "target", "enabled", "automationPolicy", "inventoryPolicy"} {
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
	assertPoolV3HistoricalFiles(t, f, false)
}

func TestPoolMonitorV3LegacyClientsAndEntrypointsCannotDowngradeAuthority(t *testing.T) {
	f := newPoolV3LegacyFixture(t, 2, "inventory", "cpa")
	s := f.server
	legacyAccount := unifiedPoolPolicyBody(t, s, "accounts", "sub2api")
	legacyInventory := unifiedPoolPolicyBody(t, s, "inventory", "sub2api")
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
			if w.Code != http.StatusConflict {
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
			if w.Code != http.StatusConflict {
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
	assertPoolV3HistoricalFiles(t, f, false)
	if f.remoteRequests.Load() != 0 {
		t.Fatal("obsolete policy writes or local reads contacted a remote service")
	}
}

func TestPoolMonitorV3FirstMigrationFailureAndUnknownRetainExactLegacyArchive(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(map[int]string{1: "v1", 2: "v2"}[version], func(t *testing.T) {
			f := newPoolV3LegacyFixture(t, version, "accounts", "cpa")
			s := f.server
			before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
			body := pipelinePoolPolicyBody(t, s, "cpa", true)
			var writes atomic.Int32
			s.poolMonitorWrite = func(context.Context, string, []byte) error {
				writes.Add(1)
				return errors.New("synthetic migration failure before replacement")
			}
			w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
			if w.Code != http.StatusInternalServerError || writes.Load() != 1 {
				t.Fatal("migration did not report its single pre-replacement failure", w.Code, writes.Load())
			}
			assertPoolV3Unchanged(t, s, before, data)
			assertPoolV3HistoricalFiles(t, f, true)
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
				t.Fatalf("uncertain migration lost its acknowledgement: HTTP %d %s", w.Code, w.Body)
			}
			if s.poolMonitor.Version != 3 || !s.poolMonitorUncertain || s.poolMonitorGate.Load().Enabled || !bytes.Equal(s.poolMonitor.LegacyConfiguration, data) {
				t.Fatal("unknown migration activated work or lost the original archive")
			}
			for _, target := range []string{"cpa", "sub2api"} {
				for _, inventory := range []bool{false, true} {
					if release, err := s.guardMonitor(t.Context(), target, inventory); err == nil {
						release()
						t.Fatal("unknown migration admitted automatic work", target, inventory)
					}
				}
			}
			readPoolV3Editor(t, s)
			if !s.poolMonitorUncertain || writes.Load() != 2 {
				t.Fatal("GET cleared an unknown migration or replayed the write")
			}
			assertPoolV3HistoricalFiles(t, f, false)
			s.poolMonitorWrite = nil
			applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
			if s.poolMonitorUncertain || s.poolMonitorError != "" || !bytes.Equal(s.poolMonitor.LegacyConfiguration, data) {
				t.Fatal("explicit repair did not settle v3 or rewrote the original archive")
			}
			restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
			defer restored.Close()
			if restored.poolMonitor.Version != 3 || restored.poolMonitorUncertain || !bytes.Equal(restored.poolMonitor.LegacyConfiguration, data) {
				t.Fatal("restart lost the confirmed migration and original archive")
			}
		})
	}
}

func TestPoolMonitorV3FirstMigrationAndLegacyWriterSerializeWithoutDowngrade(t *testing.T) {
	for _, first := range []string{"legacy", "v3"} {
		t.Run(first+"-first", func(t *testing.T) {
			f := newPoolV3LegacyFixture(t, 1, "accounts", "cpa")
			s := f.server
			peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
			defer peer.Close()
			oldBody := poolPolicyBody(s, "cpa", false)
			newBody := pipelinePoolPolicyBody(t, s, "sub2api", false)
			firstBody, secondBody := oldBody, newBody
			if first == "v3" {
				firstBody, secondBody = newBody, oldBody
			}
			entered, finish := make(chan struct{}), make(chan struct{})
			var once sync.Once
			end := func() { once.Do(func() { close(finish) }) }
			t.Cleanup(end)
			s.poolMonitorWrite = func(ctx context.Context, path string, data []byte) error {
				close(entered)
				<-finish
				return privatefile.Write(ctx, path, data)
			}
			result := make(chan *httptest.ResponseRecorder, 1)
			go func() { result <- frontendRequest(s, http.MethodPost, "/api/pool-monitor", firstBody, s.token) }()
			select {
			case <-entered:
			case w := <-result:
				t.Fatalf("first writer did not reach durable commit: HTTP %d %s", w.Code, w.Body)
			case <-time.After(5 * time.Second):
				t.Fatal("first writer failed to enter commit")
			}
			blocked := frontendRequest(peer, http.MethodPost, "/api/pool-monitor", secondBody, peer.token)
			if blocked.Code != http.StatusConflict || !bytes.Equal(poolV3FileBytes(t, s.poolMonitorFile()), f.files[s.poolMonitorFile()]) {
				t.Fatal("competing legacy/v3 writer bypassed the shared transaction lease", blocked.Code)
			}
			end()
			select {
			case w := <-result:
				if w.Code != http.StatusOK {
					t.Fatalf("first serialized writer failed: HTTP %d %s", w.Code, w.Body)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("first writer did not finish after release")
			}
			s.poolMonitorWrite = nil
			committed := poolV3FileBytes(t, s.poolMonitorFile())
			stale := frontendRequest(peer, http.MethodPost, "/api/pool-monitor", secondBody, peer.token)
			if stale.Code != http.StatusConflict || !bytes.Equal(committed, poolV3FileBytes(t, s.poolMonitorFile())) {
				t.Fatal("stale peer overwrote a newly committed migration", stale.Code)
			}
			peer.initializePoolMonitor()
			if first == "legacy" {
				applyPoolV3(t, peer, pipelinePoolPolicyBody(t, peer, "sub2api", false))
				if !bytes.Equal(peer.poolMonitor.LegacyConfiguration, committed) {
					t.Fatal("migration archived the stale pre-edit document")
				}
			} else {
				oldBody["revision"] = peer.poolMonitor.Revision
				w := frontendRequest(peer, http.MethodPost, "/api/pool-monitor", oldBody, peer.token)
				if w.Code != http.StatusConflict || !bytes.Equal(committed, poolV3FileBytes(t, s.poolMonitorFile())) {
					t.Fatal("a refreshed legacy client downgraded schema 3", w.Code)
				}
			}
			assertPoolV3HistoricalFiles(t, f, false)
			if f.remoteRequests.Load() != 0 {
				t.Fatal("configuration contention issued remote requests")
			}
		})
	}
}
