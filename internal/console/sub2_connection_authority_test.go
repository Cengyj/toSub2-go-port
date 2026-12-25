package console

import (
	"bytes"
	"embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/settings"
	"tosub2-go-port/internal/sub2api"
)

func isolatedPoolPolicyFixture(t *testing.T) *Server {
	t.Helper()
	s, _ := newMonitorTestServer(t)
	return s
}

func applySavedSub2Fixture(t *testing.T, s *Server) *httptest.ResponseRecorder {
	t.Helper()
	saved, err := s.integrationSettings.Load(t.Context(), settings.Sub2API)
	if err != nil || saved.Revision == 0 {
		t.Fatal("expected saved connection", err)
	}
	return frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"protectedRevision": saved.Revision}, s.token)
}

func setSub2FixtureConnection(t *testing.T, s *Server, group int) {
	t.Helper()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("connection check contacted the remote")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(remote.Close)
	w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []int{group}, "concurrency": 12})
	if w.Code != http.StatusOK {
		t.Fatalf("service connection failed: %d", w.Code)
	}
}

func TestSub2ConnectionPeerChangesInvalidatePriorGeneration(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 7)
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
	before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
	original, err := s.pipelineConfiguration(t.Context())
	if err != nil || original.ConfigRevision == "" {
		t.Fatal("missing initial durable connection", err)
	}
	draft := pipelinePoolPolicyBody(t, s, "sub2api", true)
	peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(peer.Close)
	setSub2FixtureConnection(t, peer, 8)
	updated := peer.inventoryConnection("sub2api")
	if !updated.Configured || original.ConfigRevision == updated.Revision {
		t.Fatal("peer configuration did not change")
	}
	peerData := poolV3FileBytes(t, s.monitorFile())
	if _, _, ok := s.confirmedSub2Settings(); ok {
		t.Error("stale process advertised its superseded application receipt")
	}
	if release, err := s.guardPoolPipeline(t.Context(), original); err == nil {
		release()
		t.Error("peer change did not stop admission of the old connection")
	}
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", draft, s.token)
	if w.Code != http.StatusConflict {
		t.Errorf("stale policy save admitted: status %d", w.Code)
	}
	assertPoolV3Unchanged(t, s, before, data)
	if !bytes.Equal(peerData, poolV3FileBytes(t, s.monitorFile())) {
		t.Fatal("authority check overwrote a peer's connection")
	}
	s.initializeMonitor()
	if _, current, ok := s.confirmedSub2Settings(); !ok || !slices.Equal(current.GroupIDs, []int{8}) || current.CredentialRef != peer.monitor.Configuration().CredentialRef {
		t.Fatal("an explicit reload did not adopt the peer's current connection")
	}
}

func TestSub2ConnectionComparesBindingIndependentlyOfMonitorHistory(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 7)
	original := s.monitor.Configuration()
	path := s.monitorFile()
	before := poolV3FileBytes(t, path)
	for _, tc := range []struct {
		name    string
		matches bool
		edit    func(map[string]any)
	}{
		{"obsolete-version", false, func(v map[string]any) { v["version"] = 1 }},
		{"unversioned", false, func(v map[string]any) { delete(v, "version") }},
		{"nested", false, func(v map[string]any) { v["config"] = map[string]any{"baseUrl": v["baseUrl"]} }},
		{"inline-key", false, func(v map[string]any) { v["adminApiKey"] = fixtureScopedKey }},
		{"groups", false, func(v map[string]any) { v["groupIds"] = []int{8} }},
		{"upload-settings", false, func(v map[string]any) { v["inventoryUploadOptions"].(map[string]any)["concurrency"] = 14 }},
		{"address", false, func(v map[string]any) { v["baseUrl"] = "https://other.synthetic.invalid" }},
		{"reference", false, func(v map[string]any) {
			v["credentialRef"] = monitorCredentialID(v["baseUrl"].(string)) + "-00112233445566778899aabbccddeeff"
		}},
		{"timezone", false, func(v map[string]any) { v["openaiRequestTimezone"] = "Asia/Shanghai" }},
		{"history", true, func(v map[string]any) {
			v["enabled"] = true
			v["excludedPlanTypes"] = []string{"team"}
			v["lastError"] = "previous failure"
			v["extension"] = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var value map[string]any
			if err := json.Unmarshal(before, &value); err != nil {
				t.Fatal(err)
			}
			tc.edit(value)
			writeSafetyDocument(t, path, value)
			_, current, ok := s.confirmedSub2Settings()
			if ok != tc.matches || (ok && current.CredentialRef != original.CredentialRef) {
				t.Errorf("unexpected binding comparison, configured=%t", ok)
			}
		})
	}
	if err := privatefile.Write(t.Context(), path, before); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.confirmedSub2Settings(); !ok {
		t.Fatal("restored original binding failed verification")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.confirmedSub2Settings(); ok {
		t.Fatal("missing authority reused the prior connection")
	}
}

func assertSub2EditorConnection(t *testing.T, s *Server, runtime, editor bool) {
	t.Helper()
	state := s.publicPoolMonitorState()
	target := state["targets"].(map[string]any)["sub2api"].(map[string]any)
	if target["configured"] != editor || state["target"] != "sub2api" || state["configured"] != runtime {
		t.Errorf("Sub2API connection availability: runtime=%v editor=%v, want %t and %t", state["configured"], target["configured"], runtime, editor)
	}
}

func TestSub2ConnectionEditorUsesSavedSettings(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	cfg := map[string]any{"baseUrl": "https://protected.synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{7}}
	w := frontendRequest(s, http.MethodPut, "/api/integration-settings/sub2api", map[string]any{"revision": 0, "config": cfg}, s.token)
	if w.Code != http.StatusOK || !s.inventoryConnection("sub2api").Configured || s.publicMonitorState()["configured"] == true {
		t.Fatal("expected independent saved settings without an applied connection")
	}
	assertSub2EditorConnection(t, s, true, true)
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
	if _, err := s.pipelineConfiguration(t.Context()); err != nil {
		t.Fatal("configured protected target rejected by the controller", err)
	}
}

func TestSub2ConnectionIncompleteServiceSettingsCannotReuseMonitorBinding(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 7)
	if _, err := s.integrationSettings.Save(t.Context(), settings.Sub2API, 1, json.RawMessage(`{"groupIds":[8]}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.confirmedSub2Settings(); !ok {
		t.Fatal("test requires a separate applied monitor binding")
	}
	assertSub2EditorConnection(t, s, false, false)
	if s.inventoryConnection("sub2api").Configured {
		t.Fatal("incomplete service settings fell back to an older connection")
	}
}

func TestSub2EnvironmentCannotAuthorizeInventoryOrOverridePeer(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	t.Setenv("SUB2API_BASE_URL", "https://runtime.synthetic.invalid")
	t.Setenv("SUB2API_ADMIN_API_KEY", fixtureScopedKey)
	s.initializeMonitor()
	if s.inventoryConnection("sub2api").Configured || s.monitor.Configuration().Enabled || s.monitorConfig.APIKey != fixtureScopedKey {
		t.Fatal("an environment-only connection started work or was lost")
	}
	if !s.sub2ConnectionMatchesLocked(s.monitor.Configuration()) {
		t.Fatal("environment-only connection was rejected")
	}
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(peer.Close)
	setSub2FixtureConnection(t, peer, 8)
	if s.sub2ConnectionMatchesLocked(s.monitor.Configuration()) {
		t.Fatal("environment-only connection escaped a peer's newly published binding")
	}
}

func TestSub2ConnectionWithoutOutputRootStaysInMemory(t *testing.T) {
	t.Setenv("SUB2API_BASE_URL", "https://runtime.synthetic.invalid")
	t.Setenv("SUB2API_ADMIN_API_KEY", fixtureScopedKey)
	s := &Server{monitorVault: credentials.NewMemoryStore()}
	s.initializeMonitor()
	if !s.sub2ConnectionMatchesLocked(s.monitor.Configuration()) || s.monitor.Configuration().Enabled || s.monitorConfig.APIKey != fixtureScopedKey {
		t.Fatal("in-memory monitor lost the environment configuration")
	}
	for _, group := range []int{7, 9} {
		cfg := s.monitorConfig
		cfg.GroupIDs = []int{group}
		if err := s.configureMonitorContext(t.Context(), cfg, sub2api.UploadOptions{}); err != nil {
			t.Fatal("in-memory connection was not editable", err)
		}
		if _, _, durable := s.confirmedSub2Settings(); durable {
			t.Fatal("a runtime-only update granted an inventory connection")
		}
	}
}

func TestSub2ConnectionKeepsLargeHistoryAndRejectsChangedFiles(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 7)
	path := s.monitorFile()
	before := poolV3FileBytes(t, path)
	data := append(bytes.Clone(before), bytes.Repeat([]byte(" "), 128<<10)...)
	if err := privatefile.Write(t.Context(), path, data); err != nil {
		t.Fatal(err)
	}
	s.initializeMonitor()
	if _, _, ok := s.confirmedSub2Settings(); !ok || !bytes.Equal(data, poolV3FileBytes(t, path)) {
		t.Fatal("reading historical connection metadata changed the file or rejected a valid large history")
	}
	for _, bad := range [][]byte{
		append(bytes.Clone(before), []byte("{}")...),
		bytes.Replace(before, []byte(`"baseUrl"`), []byte(`"BaseURL":"https://other.invalid","baseUrl"`), 1),
		[]byte("{"),
	} {
		if err := privatefile.Write(t.Context(), path, bad); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := s.confirmedSub2Settings(); ok {
			t.Fatal("unreadable or ambiguous monitor state reused credentials")
		}
	}
}

func TestSub2ConnectionRejectsStaleSavesBeforeVaultWrite(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	vault := s.monitorVault.(*monitorMemoryVault)
	setSub2FixtureConnection(t, s, 7)
	peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, vault)
	t.Cleanup(peer.Close)
	setSub2FixtureConnection(t, peer, 8)
	saved, count := poolV3FileBytes(t, s.monitorFile()), len(vault.values)
	for _, revision := range []int{1, 2} {
		w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"protectedRevision": revision}, s.token)
		if w.Code != http.StatusConflict || len(vault.values) != count || !bytes.Equal(saved, poolV3FileBytes(t, s.monitorFile())) {
			t.Fatalf("stale connection write altered the peer's binding or staged a key, HTTP %d", w.Code)
		}
		if _, _, ok := s.confirmedSub2Settings(); ok {
			t.Fatal("stale write displaced the current generation")
		}
		if _, _, ok := peer.confirmedSub2Settings(); !ok {
			t.Fatal("stale write invalidated the peer's connection")
		}
	}
}

func TestSub2ConnectionRejectsRetiredSources(t *testing.T) {
	base := "https://legacy.synthetic.invalid"
	for name, document := range map[string]string{
		"implicit": `{"enabled":true,"baseUrl":"` + base + `","groupIds":[7]}`,
		"explicit": `{"version":1,"baseUrl":"` + base + `","groupIds":[7],"enabled":true}`,
		"nested":   `{"baseUrl":"https://unused.synthetic.invalid","groupIds":[9],"config":{"baseUrl":"` + base + `","groupIds":[7]}}`,
		"mixed":    `{"version":2,"baseUrl":"` + base + `","config":{"apiKey":"` + fixtureScopedKey + `"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := isolatedPoolPolicyFixture(t)
			if err := s.monitorVault.Save(monitorCredentialID(base), credentials.Credentials{Password: fixtureScopedKey}); err != nil {
				t.Fatal(err)
			}
			if err := privatefile.Write(t.Context(), s.monitorFile(), []byte(document)); err != nil {
				t.Fatal(err)
			}
			s.initializeMonitor()
			if string(poolV3FileBytes(t, s.monitorFile())) != document || s.monitorConfig.APIKey != "" || s.monitorConfig.BaseURL != "" || !s.monitorUncertain {
				t.Fatal("startup reused or changed retired settings")
			}
			if err := os.Remove(s.monitorFile()); err != nil {
				t.Fatal(err)
			}
			w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": base, "adminApiKey": rotatedScopedKey, "groupIds": []int{8}})
			if _, err := os.Stat(s.monitorFile()); w.Code != http.StatusConflict || !os.IsNotExist(err) {
				t.Fatal("stale save recreated a deleted connection", w.Code)
			}
		})
	}
}

func TestSub2ConnectionRepairRequiresUnchangedBrokenSource(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	broken := []byte(`{"version":2,"baseUrl":"https://legacy.synthetic.invalid","credentialRef":"bad"}`)
	if err := privatefile.Write(t.Context(), s.monitorFile(), broken); err != nil {
		t.Fatal(err)
	}
	s.initializeMonitor()
	if !s.monitorUncertain {
		t.Fatal("broken binding loaded")
	}
	w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"groupIds": []int{8}}, s.token)
	if w.Code != http.StatusBadRequest || !bytes.Equal(broken, poolV3FileBytes(t, s.monitorFile())) {
		t.Fatal("partial settings erased a broken source")
	}
	peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(peer.Close)
	setSub2FixtureConnection(t, peer, 8)
	latest := poolV3FileBytes(t, s.monitorFile())
	w = applySavedSub2Fixture(t, s)
	if w.Code != http.StatusConflict || !bytes.Equal(latest, poolV3FileBytes(t, s.monitorFile())) || !peer.inventoryConnection("sub2api").Configured {
		t.Fatal("previously broken source allowed replacement of a peer's repair")
	}
}

func TestSub2ConnectionReplacementRequiresExplicitSaveAndLease(t *testing.T) {
	for _, block := range []string{"maintenance", "peer", "none"} {
		t.Run(block, func(t *testing.T) {
			s := isolatedPoolPolicyFixture(t)
			vault := s.monitorVault.(*monitorMemoryVault)
			source := []byte(`{"version":1,"config":{"baseUrl":"https://legacy.synthetic.invalid","apiKey":"` + fixtureScopedKey + `","groupIds":[7]}}`)
			if err := privatefile.Write(t.Context(), s.monitorFile(), source); err != nil {
				t.Fatal(err)
			}
			s.initializeMonitor()
			if !s.monitorUncertain || len(vault.values) != 0 || !bytes.Equal(source, poolV3FileBytes(t, s.monitorFile())) {
				t.Fatal("unsupported source changed without an explicit replacement")
			}
			config := map[string]any{"baseUrl": "https://new.synthetic.invalid", "adminApiKey": rotatedScopedKey, "groupIds": []int{8}}
			w := frontendRequest(s, http.MethodPut, "/api/integration-settings/sub2api", map[string]any{"revision": 0, "config": config}, s.token)
			if w.Code != http.StatusOK {
				t.Fatal("replacement settings were refused", w.Code)
			}
			var release func() error
			switch block {
			case "maintenance":
				if err := s.maintenance.Change(t.Context(), true, 0); err != nil {
					t.Fatal(err)
				}
				release = func() error { return s.maintenance.Change(t.Context(), false, 1) }
			case "peer":
				identity, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
				if err != nil {
					t.Fatal(err)
				}
				release, err = accountlock.AcquireShared("https://pool-monitor-interlock.invalid", identity)
				if err != nil {
					t.Fatal(err)
				}
			}
			if release != nil {
				w = applySavedSub2Fixture(t, s)
				if err := release(); err != nil {
					t.Fatal(err)
				}
				if w.Code != http.StatusConflict && w.Code != http.StatusServiceUnavailable || !s.monitorUncertain || len(vault.values) != 0 || !bytes.Equal(source, poolV3FileBytes(t, s.monitorFile())) {
					t.Fatal("blocked replacement changed the source or published a key", w.Code)
				}
			}
			w = applySavedSub2Fixture(t, s)
			saved := s.monitor.Configuration()
			if w.Code != http.StatusOK || saved.Version != 2 || vault.values[saved.CredentialRef].Password != rotatedScopedKey || bytes.Contains(poolV3FileBytes(t, s.monitorFile()), []byte(fixtureScopedKey)) || s.monitorUncertain {
				t.Fatal("explicit replacement did not bind the newly saved key", w.Code)
			}
			s.initializeMonitor()
			if _, active, ok := s.confirmedSub2Settings(); !ok || active.CredentialRef != saved.CredentialRef || s.monitorConfig.APIKey != rotatedScopedKey {
				t.Fatal("replacement lost its new binding after restart")
			}
			if state := s.publicMonitorState(); state["lastError"] != "" || state["configurationError"] != "" || state["uncertain"] != false {
				t.Fatal("a rejected document's load warning survived explicit repair")
			}
		})
	}
}

func TestSub2ConnectionProtectedV3HidesOnlySupersededKeyWarning(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 7)
	if err := s.monitorVault.Delete(s.monitor.Configuration().CredentialRef); err != nil {
		t.Fatal(err)
	}
	s.initializeMonitor()
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
	state := s.publicPoolMonitorState()
	if s.publicMonitorState()["configurationError"] == "" || state["configured"] != true || state["configurationError"] != "" || state["uncertain"] != false {
		t.Fatal("healthy protected connection inherited the superseded key warning")
	}
	s.poolMonitorError, s.poolMonitorUncertain = "synthetic policy error", true
	state = s.publicPoolMonitorState()
	if state["configurationError"] != s.poolMonitorError || state["uncertain"] != true {
		t.Fatal("protected connection concealed policy uncertainty")
	}
	s.poolMonitorError, s.poolMonitorUncertain = "", false
	replaceSub2ConnectionWithoutConfirmation(t, s)
	state = s.publicPoolMonitorState()
	if state["uncertain"] != true || state["configurationError"] == "" || s.poolMonitorGate.Load().Enabled {
		t.Fatal("protected connection concealed an unconfirmed replacement or resumed the scheduler")
	}
	assertSub2EditorConnection(t, s, false, false)
	before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "sub2api", true), s.token)
	if w.Code != http.StatusBadRequest || !s.monitorUncertain || s.poolMonitorGate.Load().Enabled {
		t.Fatalf("policy-only save resumed an unconfirmed connection, HTTP %d", w.Code)
	}
	assertPoolV3Unchanged(t, s, before, data)
	// Reapplying an already-enabled policy is also possible without an
	// editor save. Neither the published gate nor the controller may resume.
	s.poolMonitorMu.Lock()
	err := s.applyPoolMonitorLocked(false)
	s.poolMonitorMu.Unlock()
	if err != nil || s.poolMonitorGate.Load().Enabled || s.inventoryAutomaticAllowed("sub2api") {
		t.Fatal("reapplying policy reopened the unconfirmed automatic target", err)
	}
	if _, err := s.pipelineConfiguration(t.Context()); err == nil {
		t.Fatal("pipeline selected an unconfirmed connection")
	}
	w = applySavedSub2Fixture(t, s)
	if w.Code != http.StatusOK || s.publicPoolMonitorState()["uncertain"] != false || !s.poolMonitorGate.Load().Enabled {
		t.Fatal("explicit confirmation of the visible generation did not resume the scheduler")
	}
	assertSub2EditorConnection(t, s, true, true)
}

func replaceSub2ConnectionWithoutConfirmation(t *testing.T, s *Server) {
	t.Helper()
	s.monitorConfigure = func(client *sub2api.Client, cfg sub2api.MonitorConfig, hooks sub2api.MonitorHooks) error {
		if err := s.monitor.Configure(client, cfg, hooks); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	w := applySavedSub2Fixture(t, s)
	s.monitorConfigure = nil
	if w.Code != http.StatusServiceUnavailable || !s.monitorUncertain {
		t.Fatalf("expected unconfirmed Sub2API replacement, HTTP %d", w.Code)
	}
}

func TestSub2ConnectionUnconfirmedV3AllowsPauseAndIndependentCPA(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 7)
	saveCPAFixture(t, s, "https://cpa.synthetic.invalid")
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
	protected := s.inventoryConnection("sub2api")
	replaceSub2ConnectionWithoutConfirmation(t, s)
	view := readPoolV3Editor(t, s)
	if !protected.Configured || view.InventoryPolicies["sub2api"].ConfigRevision != protected.Revision {
		t.Fatal("unconfirmed monitor replacement discarded the protected revision required to pause")
	}
	pause := pipelinePoolPolicyBody(t, s, "sub2api", false)
	pause["inventoryPolicy"] = view.InventoryPolicies["sub2api"]
	applyPoolV3(t, s, pause)
	if s.poolMonitor.Enabled || s.poolMonitorGate.Load().Enabled || !s.monitorUncertain {
		t.Fatal("pausing the policy cleared connection uncertainty or left the gate open")
	}
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
	replaceSub2ConnectionWithoutConfirmation(t, s)
	state := s.publicPoolMonitorState()
	c, err := s.pipelineConfiguration(t.Context())
	if err != nil || c.Target != "cpa" || !c.Enabled || state["uncertain"] == true || !s.inventoryAutomaticAllowed("cpa") || s.inventoryAutomaticAllowed("sub2api") {
		t.Fatal("an unrelated Sub2API replacement paused CPA or selected Sub2API", err)
	}
	release, err := s.guardPoolPipeline(t.Context(), c)
	if err != nil {
		t.Fatal("independent CPA connection could not acquire admission", err)
	}
	release()
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "sub2api", true), s.token)
	if w.Code != http.StatusBadRequest || !s.inventoryAutomaticAllowed("cpa") {
		t.Fatal("switching targets bypassed an unconfirmed connection or displaced CPA")
	}
	w = applySavedSub2Fixture(t, s)
	if w.Code != http.StatusOK || s.monitorUncertain || !s.inventoryAutomaticAllowed("cpa") {
		t.Fatal("confirming the unselected connection disrupted CPA")
	}
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
	assertSub2EditorConnection(t, s, true, true)
}

func TestSub2ConnectionValidatesCompleteGroupSelection(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 7)
	before := poolV3FileBytes(t, s.monitorFile())
	for _, raw := range []string{
		`[7.5]`, `[7.0000000000000000001]`, `[7,"x"]`, `[false]`, `[null]`, `[-1]`, `["9007199254740992"]`, `[0]`,
	} {
		w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": s.monitorConfig.BaseURL, "adminApiKey": fixtureScopedKey, "groupIds": json.RawMessage(raw)})
		if w.Code != http.StatusBadRequest || !bytes.Equal(before, poolV3FileBytes(t, s.monitorFile())) {
			t.Fatalf("invalid group selection %s changed settings, HTTP %d", raw, w.Code)
		}
	}
	for _, tc := range []struct {
		raw  string
		want []int
	}{
		{`[7.0,"3",7e0," 8 ","3"]`, []int{7, 3, 8}},
		{`[11]`, []int{11}},
		{`[]`, nil},
	} {
		w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": s.monitorConfig.BaseURL, "adminApiKey": fixtureScopedKey, "groupIds": json.RawMessage(tc.raw)})
		c := s.inventoryConnection("sub2api")
		if w.Code != http.StatusOK || !c.Configured || !slices.Equal(c.Sub2APIUpload.GroupIDs, tc.want) || !slices.Equal(s.monitor.Configuration().GroupIDs, tc.want) {
			t.Fatalf("group selection %s was lost, HTTP %d", tc.raw, w.Code)
		}
	}
}

func TestSub2ConnectionTimezoneChangesEffectiveInventoryGeneration(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 7)
	before := s.inventoryConnection("sub2api")
	const zone = "Asia/Shanghai"
	w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": s.monitorConfig.BaseURL, "adminApiKey": fixtureScopedKey, "groupIds": []int{7}, "concurrency": 12, "openaiRequestTimezone": zone})
	if w.Code != http.StatusOK {
		t.Fatalf("timezone save failed, HTTP %d", w.Code)
	}
	for range 2 {
		c := s.inventoryConnection("sub2api")
		saved := s.monitor.Configuration()
		if !c.Configured || c.Revision == before.Revision || c.Sub2APIUpload.OpenAIRequestTimezone != zone || saved.InventoryUploadOptions.OpenAIRequestTimezone != zone || c.Sub2APIUpload.Concurrency == nil || *c.Sub2APIUpload.Concurrency != 12 {
			t.Fatal("effective settings and inventory revision diverged after a connection save")
		}
		s.initializeMonitor()
	}
}

func TestSub2ConnectionProtectedScopeRejectsRoundedIDs(t *testing.T) {
	for name, raw := range map[string]string{
		"group": `"groupIds":[7.0000000000000000001]`,
		"proxy": `"proxyId":7.0000000000000000001`,
	} {
		t.Run(name, func(t *testing.T) {
			s := isolatedPoolPolicyFixture(t)
			saved := json.RawMessage(`{"baseUrl":"https://protected.synthetic.invalid","adminApiKey":"` + fixtureScopedKey + `",` + raw + `}`)
			if _, err := s.integrationSettings.Save(t.Context(), settings.Sub2API, 0, saved); err != nil {
				t.Fatal(err)
			}
			curr := s.inventoryConnection("sub2api")
			if curr.Configured || curr.Adapter != nil || curr.Revision != "" {
				t.Error("protected connection rounded a fractional identifier and enabled inventory")
			}
		})
	}
}

func TestSub2ConnectionAmbiguousLegacySourceCannotMigrate(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	v := s.monitorVault.(*monitorMemoryVault)
	before := []byte(`{"version":1,"config":{"baseUrl":"https://old.synthetic.invalid","BaseURL":"https://other.synthetic.invalid","apiKey":"` + fixtureScopedKey + `","groupIds":[7]}}`)
	if err := privatefile.Write(t.Context(), s.monitorFile(), before); err != nil {
		t.Fatal(err)
	}
	s.initializeMonitor()
	if len(v.values) > 0 || !bytes.Equal(before, poolV3FileBytes(t, s.monitorFile())) || s.inventoryConnection("sub2api").Configured || !s.monitorUncertain {
		t.Fatal("ambiguous legacy source was silently rewritten, staged, or admitted")
	}
}

func TestSub2ConnectionAmbiguousBindingExplicitRepair(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	before := []byte(`{"version":2,"baseUrl":"https://old.synthetic.invalid","BaseURL":"https://other.synthetic.invalid","groupIds":[7]}`)
	if err := privatefile.Write(t.Context(), s.monitorFile(), before); err != nil {
		t.Fatal(err)
	}
	s.initializeMonitor()
	w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": "https://repaired.synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{9}})
	if w.Code != http.StatusOK || !s.inventoryConnection("sub2api").Configured {
		t.Errorf("known ambiguous source blocked explicit repair, status %d", w.Code)
	}
}
