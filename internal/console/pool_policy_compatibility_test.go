package console

import (
	"bytes"
	"embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/replenish"
)

// V1 could schedule a single active inventory policy without an explicit
// selection file. Display that target, but don't manufacture a saved selection
// before the first explicit apply.
func TestPoolPolicyV1ImplicitInventorySelection(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			s, _ := sharedMonitorFixture(t)
			connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
			account := "sub2api"
			if target == "sub2api" {
				account = "cpa"
			}
			path, policyBytes := safetyInventoryPolicy(t, s, target, target == "cpa", target == "sub2api")
			legacy := s.poolMonitor.clone()
			legacy.Target, legacy.Enabled, legacy.IntervalMinutes = account, false, 41
			before := writeSafetyDocument(t, s.poolMonitorFile(), legacy)
			s.initializePoolMonitor()
			if s.poolMonitor.Mode != "inventory" || s.poolMonitor.InventoryTarget != target {
				t.Fatal("sole active v1 inventory target was not inferred")
			}
			view := readPoolV3Editor(t, s)
			if view.Target != target || !view.Enabled || !view.MigrationRequired || view.AutomationPolicies[target].AutoReloginEnabled {
				t.Errorf("editor changed v1 intent: target=%q enabled=%t", view.Target, view.Enabled)
			}
			selection, err := s.replenish.AutomaticTarget()
			if err != nil || selection != (replenish.AutomaticTarget{}) || !bytes.Equal(before, poolV3FileBytes(t, s.poolMonitorFile())) {
				t.Fatal("reading an implicit selection published a target or changed the v1 authority")
			}
			applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, target, true))
			selection, err = s.replenish.AutomaticTarget()
			if err != nil || selection != (replenish.AutomaticTarget{Target: target, Revision: 1}) {
				t.Fatal("first explicit choice did not advance the stored selection revision", selection, err)
			}
			p := s.poolMonitor.InventoryPolicies[target]
			if !s.poolMonitor.Enabled || p.Enabled != (target == "cpa") || p.CleanupEnabled != (target == "sub2api") ||
				!p.RefreshEnabled || p.IntervalMinutes == legacy.IntervalMinutes || p.Revision != 19 {
				t.Fatal("migration changed independent inventory settings")
			}
			if !bytes.Equal(before, s.poolMonitor.LegacyConfiguration) || !bytes.Equal(policyBytes, poolV3FileBytes(t, path)) {
				t.Fatal("migration lost historical evidence")
			}
			restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
			defer restored.Close()
			if !reflect.DeepEqual(restored.poolMonitor, s.poolMonitor) {
				t.Fatal("restart changed the migrated authority")
			}
		})
	}
}

// V3 inventory intervals allow a full week. The legacy CPA connection file
// only accepts 1-1440 minutes, even when its own scheduler is disabled.
func TestPoolPolicyWeeklyIntervalDoesNotInvalidateCPAConnection(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			s, _ := sharedMonitorFixture(t)
			connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
			body := pipelinePoolPolicyBody(t, s, target, true)
			p := body["inventoryPolicy"].(replenish.Policy)
			p.IntervalMinutes = 10080
			body["inventoryPolicy"] = p
			applyPoolV3(t, s, body)
			before := s.poolMonitor.clone()
			settings := s.publicCPASettings()
			if interval := settings["intervalMinutes"].(int); interval < 1 || interval > 1440 {
				t.Errorf("v3 interval escaped into the legacy CPA connection: %d", interval)
			}
			response := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
				"baseUrl": settings["baseUrl"], "revision": settings["revision"], "priority": 2,
			}, s.token)
			if response.Code != http.StatusOK {
				t.Fatalf("valid week-long inventory schedule blocked a CPA connection edit: HTTP %d", response.Code)
			}
			restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
			defer restored.Close()
			for _, server := range []*Server{s, restored} {
				cfg, err := server.pipelineConfiguration(t.Context())
				if err != nil || !reflect.DeepEqual(server.poolMonitor, before) || cfg.Policy.IntervalMinutes != 10080 ||
					cfg.Target != target || server.cpa.Priority != 2 || server.cpa.MonitorEnabled {
					t.Fatal("connection save altered the v3 schedule or activated the legacy scheduler", err)
				}
			}
		})
	}
}

func TestPoolPolicyTargetSpecificRepairProjection(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	for _, rules := range []struct {
		target, plan string
		cooldown     int
	}{{"sub2api", "free", 0}, {"cpa", "team", 7}} {
		body := pipelinePoolPolicyBody(t, s, rules.target, false)
		a := body["automationPolicy"].(poolAutomationPolicy)
		a.CooldownMinutes = rules.cooldown
		a.ExcludedPlanTypes = []string{rules.plan}
		body["automationPolicy"] = a
		applyPoolV3(t, s, body)
	}
	check := func() {
		t.Helper()
		sub2 := s.monitor.Configuration()
		if sub2.Enabled || sub2.Cooldown != 0 || !reflect.DeepEqual(sub2.ExcludedPlanTypes, []string{"free"}) ||
			s.cpa.MonitorEnabled || s.cpa.CooldownMinutes != 7 || !reflect.DeepEqual(s.cpa.ExcludedPlanTypes, []string{"team"}) {
			t.Error("legacy account views mixed the two targets' independent repair rules")
		}
	}
	check()
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	check()
}

func TestPoolPolicyIncompleteRequestsCannotUseLegacyDefaults(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	for _, test := range []struct {
		name string
		edit func(map[string]any, map[string]any)
	}{
		{"unknown-review-field", func(_, p map[string]any) { p["preUploadReview"].(map[string]any)["unknownOption"] = true }},
		{"null-cased-connection", func(_, p map[string]any) { p["ConfigRevision"] = nil }},
		{"null-cased-group", func(_, p map[string]any) { p["GroupId"] = nil }},
		{"null-cpa-revision", func(body, _ map[string]any) { body["cpaRevision"] = nil }},
		{"negative-cpa-revision", func(body, _ map[string]any) { body["cpaRevision"] = -1 }},
		{"null-legacy-interval", func(body, _ map[string]any) { body["intervalMinutes"] = nil }},
		{"empty-scope", func(_, p map[string]any) { p["sourceScope"] = "" }},
		{"legacy-advance", func(_, p map[string]any) { p["advanceVersion"] = 0 }},
		{"implicit-cleanup-mode", func(_, p map[string]any) { delete(p, "cpaCleanupMode") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
			body := poolV3JSONBody(t, pipelinePoolPolicyBody(t, s, "cpa", false))
			test.edit(body, body["inventoryPolicy"].(map[string]any))
			reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
			if reply.Code != http.StatusBadRequest {
				t.Errorf("partial v3 policy accepted: HTTP %d", reply.Code)
			}
			assertPoolV3Unchanged(t, s, before, data)
		})
	}
}

func TestPoolPolicyNullVersionIsNotALegacyClient(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
	body := poolPolicyBody(s, "sub2api", false)
	body["version"] = nil
	reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	if reply.Code != http.StatusBadRequest {
		t.Errorf("explicit null version entered the old client path: HTTP %d", reply.Code)
	}
	assertPoolV3Unchanged(t, s, before, data)
}

func TestPoolPolicyLegacyCPAEnableRequiresCurrentBinding(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	savePoolPolicy(t, s, "cpa", false)
	before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
	draft := poolPolicyBody(s, "cpa", true)
	peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	defer peer.Close()
	w := frontendRequest(peer, http.MethodPost, "/api/cpa/settings", map[string]any{
		"baseUrl": "https://peer.synthetic.invalid", "adminApiKey": "synthetic-peer-key", "revision": peer.publicCPASettings()["revision"],
	}, peer.token)
	if w.Code != http.StatusOK {
		t.Fatal("peer could not replace CPA settings", w.Code)
	}
	if s.publicPoolMonitorState()["configured"] != false {
		t.Error("legacy CPA reported superseded binding as usable")
	}
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor", draft, s.token)
	if w.Code < 400 {
		t.Fatal("legacy enable ignored the superseded connection")
	}
	assertPoolV3Unchanged(t, s, before, data)
}

// The editor's inventory connection revision deliberately remains empty for
// memory-only CPA. The settings revision still changes on every replacement.
func TestPoolPolicyCPADraftRevision(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	peerVault := s.monitorVault
	s.monitorVault = nil
	saveConnection := func(host string) {
		t.Helper()
		r := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
			"baseUrl": host, "adminApiKey": "synthetic-memory-key", "revision": s.publicCPASettings()["revision"],
		}, s.token)
		if r.Code != http.StatusOK || s.inventoryConnection("cpa").Configured {
			t.Fatal("memory-only fixture changed inventory permissions", r.Code)
		}
	}
	draft := func(enabled bool) map[string]any {
		t.Helper()
		body := pipelinePoolPolicyBody(t, s, "cpa", enabled)
		body["cpaRevision"] = s.publicPoolMonitorState()["cpaRevision"]
		if body["inventoryPolicy"].(replenish.Policy).ConfigRevision != "" {
			t.Fatal("memory-only editor assigned an inventory connection")
		}
		return body
	}
	applyPoolV3(t, s, draft(false)) // no configured connection, revision zero
	saveConnection("https://cpa-one.synthetic.invalid")
	body := draft(true)
	before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
	saveConnection("https://cpa-two.synthetic.invalid")
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	var result struct {
		Code, Outcome string
		Uncertain     bool
	}
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &result) != nil ||
		result.Code != "conflict" || result.Outcome != "failed" || result.Uncertain {
		t.Fatal("stale memory-only connection draft did not produce a confirmed conflict", w.Code)
	}
	assertPoolV3Unchanged(t, s, before, data)
	applyPoolV3(t, s, draft(true))
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false)) // older client

	// A peer can publish a new generation without updating this process.
	// A disabled save must still compare the original draft to disk.
	body = draft(false)
	before, data = s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
	peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, peerVault)
	defer peer.Close()
	w = frontendRequest(peer, http.MethodPost, "/api/cpa/settings", map[string]any{
		"baseUrl": "https://cpa-peer.synthetic.invalid", "adminApiKey": "synthetic-peer-key", "revision": peer.publicCPASettings()["revision"],
	}, peer.token)
	if w.Code != http.StatusOK {
		t.Fatal("peer could not replace CPA settings", w.Code)
	}
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	if w.Code != http.StatusConflict {
		t.Fatal("stale local CPA generation overwrote a peer's policy context", w.Code)
	}
	assertPoolV3Unchanged(t, s, before, data)
}

func TestPoolPolicyInventoryRevisionMustRoundTripAfterSave(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
	p := s.poolMonitor.clone()
	i := p.InventoryPolicies["cpa"]
	i.Revision = 1<<53 - 1
	p.InventoryPolicies["cpa"] = i
	data := writeSafetyDocument(t, s.poolMonitorFile(), p)
	s.initializePoolMonitor()
	body := pipelinePoolPolicyBody(t, s, "cpa", false)
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
	if w.Code < 400 {
		t.Errorf("published inventory revision outside the browser's integer range: HTTP %d", w.Code)
	}
	assertPoolV3Unchanged(t, s, p, data)
}

type poolPolicyResponseProbe struct {
	*httptest.ResponseRecorder
	onHeader func()
}

func (w *poolPolicyResponseProbe) WriteHeader(status int) {
	w.onHeader()
	w.ResponseRecorder.WriteHeader(status)
}

// A client receiving the first response can no longer hold up other saves.
// The earlier receipt must remain detached from the second commit.
func TestPoolPolicyReleasesWriterBeforeSendingReceipt(t *testing.T) {
	runPoolEditorVariants(t, func(t *testing.T, build poolPolicyBodyFactory) {
		s, _ := sharedMonitorFixture(t)
		revision := s.poolMonitor.Revision
		data, err := json.Marshal(build(s, "cpa", false))
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/pool-monitor", bytes.NewReader(data))
		req.Host = "127.0.0.1"
		req.Header.Set("X-Console-Token", s.token)
		w := &poolPolicyResponseProbe{ResponseRecorder: httptest.NewRecorder(), onHeader: func() {
			if !s.poolMonitorMu.TryLock() {
				t.Fatal("HTTP response held the monitor publication mutex")
			}
			s.poolMonitorMu.Unlock()
			next := frontendRequest(s, http.MethodPost, "/api/pool-monitor", build(s, "sub2api", false), s.token)
			if next.Code != http.StatusOK {
				t.Fatal("an earlier HTTP response held a policy or target lease", next.Code)
			}
		}}
		s.Handler().ServeHTTP(w, req)
		var response poolV3EditorFixture
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Revision != revision+1 ||
			response.Target != "cpa" || s.poolMonitor.Target != "sub2api" || s.poolMonitor.Revision != revision+2 {
			t.Fatal("the later commit changed an in-flight response")
		}
	})
}

// A second instance can lose access to the saved connection while the shared
// policy is enabled. It must still be able to pause the master without
// destroying maintenance switches or changing the connection document.
func TestPoolPolicyDisconnectedMasterPause(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			s := isolatedPoolPolicyFixture(t)
			connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
			body := pipelinePoolPolicyBody(t, s, target, true)
			i := body["inventoryPolicy"].(replenish.Policy)
			i.Enabled, i.CleanupEnabled, i.RefreshEnabled = true, true, true
			body["inventoryPolicy"] = i
			a := body["automationPolicy"].(poolAutomationPolicy)
			a.AutoReloginEnabled = true
			body["automationPolicy"] = a
			applyPoolV3(t, s, body)
			before, authority := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
			path := s.monitorFile()
			if target == "cpa" {
				path = filepath.Join(s.cfg.OutputRoot, "cpa-settings.json")
			}
			connection := poolV3FileBytes(t, path)
			peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, credentials.NewMemoryStore())
			t.Cleanup(peer.Close)
			if peer.inventoryConnection(target).Configured {
				t.Fatal("missing connection was configured")
			}
			checkWarning := func(server *Server, want bool) {
				t.Helper()
				for _, endpoint := range []string{"/api/pool-monitor", "/api/" + target + "/monitor"} {
					w := frontendRequest(server, http.MethodGet, endpoint, nil, server.token)
					var state struct{ ConfigurationError string }
					if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &state) != nil || (state.ConfigurationError != "") != want {
						t.Fatalf("unexpected missing credential warning at %s, expected warning=%t", endpoint, want)
					}
				}
			}
			checkWarning(peer, true)
			if !bytes.Equal(connection, poolV3FileBytes(t, path)) {
				t.Fatal("unavailable credentials rewrote the connection on startup")
			}
			reject := func(draft map[string]any) {
				t.Helper()
				w := frontendRequest(peer, http.MethodPost, "/api/pool-monitor", draft, peer.token)
				if w.Code < 400 {
					t.Fatal("accepted a disconnected enable or a stale pause", w.Code)
				}
				assertPoolV3Unchanged(t, peer, before, authority)
			}
			reject(pipelinePoolPolicyBody(t, peer, target, true))
			reject(pipelinePoolPolicyBody(t, s, target, false)) // old connection revision
			draft := pipelinePoolPolicyBody(t, peer, target, false)
			if target == "cpa" {
				draft["cpaRevision"] = peer.publicPoolMonitorState()["cpaRevision"]
			}
			applyPoolV3(t, peer, draft)
			want := before.clone()
			want.Enabled = false
			want.Revision++
			i = want.InventoryPolicies[target]
			i.Revision++
			i.ConfigRevision = ""
			want.InventoryPolicies[target] = i
			restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
			t.Cleanup(restored.Close)
			if !restored.inventoryConnection(target).Configured {
				t.Fatal("connection not restored in original instance")
			}
			for _, server := range []*Server{peer, restored} {
				if !reflect.DeepEqual(server.poolMonitor, want) || server.poolMonitorGate.Load().Enabled {
					t.Fatal("pause changed independent switches, target selection or historical archive")
				}
			}
			if !bytes.Equal(connection, poolV3FileBytes(t, path)) {
				t.Fatal("policy pause rewrote the connection")
			}
			checkWarning(peer, true)
			checkWarning(restored, false)
			connectSharedMonitors(t, peer, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
			checkWarning(peer, false)
			if peer.poolMonitorGate.Load().Enabled {
				t.Fatal("restoring credentials reactivated the paused master")
			}
		})
	}
}
