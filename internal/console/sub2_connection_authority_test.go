package console

import (
	"bytes"
	"embed"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"testing"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/settings"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/sub2api"
)

func isolatedPoolPolicyFixture(t *testing.T) *Server {
	t.Helper()
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	root := t.TempDir()
	st, err := store.New(root)
	if err != nil {
		t.Fatal(err)
	}
	manager := jobs.NewManager(t.Context(), 1, st, slog.Default())
	manager.SetCredentialStore(credentials.NewMemoryStore())
	s := NewServer(config.Config{OutputRoot: root, StartupToken: "test"}, manager, embed.FS{}, nil, credentials.NewMemoryStore())
	t.Cleanup(s.Close)
	return s
}

func setSub2FixtureConnection(t *testing.T, s *Server, group int) {
	t.Helper()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("connection check contacted the remote")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(remote.Close)
	body := map[string]any{"config": map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []int{group}, "concurrency": 12}}
	w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", body, s.token)
	if w.Code != http.StatusOK {
		t.Fatalf("service connection failed: %d", w.Code)
	}
}

func TestSub2ConnectionPeerChangesStopOldMonitor(t *testing.T) {
	for _, version := range []string{"v1", "v2", "v3"} {
		t.Run(version, func(t *testing.T) {
			s := isolatedPoolPolicyFixture(t)
			setSub2FixtureConnection(t, s, 7)
			switch version {
			case "v1":
				p := s.poolMonitor.clone()
				p.Target, p.Enabled = "sub2api", true
				writeSafetyDocument(t, s.poolMonitorFile(), p)
				s.initializePoolMonitor()
			case "v2":
				savePoolPolicy(t, s, "sub2api", true)
			case "v3":
				applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
			}
			before, data := s.poolMonitor.clone(), poolV3FileBytes(t, s.poolMonitorFile())
			original := s.inventoryConnection("sub2api")
			if !original.Configured {
				t.Fatal("missing initial durable connection")
			}
			draft := pipelinePoolPolicyBody(t, s, "sub2api", true)
			peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
			t.Cleanup(peer.Close)
			setSub2FixtureConnection(t, peer, 8)
			updated := peer.inventoryConnection("sub2api")
			if !updated.Configured || original.Revision == updated.Revision {
				t.Fatal("peer configuration did not change")
			}
			peerData := poolV3FileBytes(t, s.monitorFile())
			if old := s.inventoryConnection("sub2api"); old.Configured || old.Revision != "" || old.Adapter != nil {
				t.Errorf("stale monitor still reported an inventory connection")
			}
			assertSub2EditorConnection(t, s, false, false)
			if version == "v3" {
				if _, err := s.pipelineConfiguration(t.Context()); err == nil {
					t.Error("old pipeline configuration remained active")
				}
			} else if release, err := s.guardAccountMonitor(t.Context(), "sub2api"); err == nil {
				release()
				t.Error("peer change did not stop the old monitor")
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
			if current := s.inventoryConnection("sub2api"); !current.Configured || current.Revision != updated.Revision {
				t.Fatal("an explicit reload did not adopt the peer's current connection")
			}
		})
	}
}

func TestSub2ConnectionComparesBindingIndependentlyOfMonitorHistory(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 7)
	original := s.inventoryConnection("sub2api")
	path := s.monitorFile()
	before := poolV3FileBytes(t, path)
	for _, tc := range []struct {
		name    string
		matches bool
		edit    func(map[string]any)
	}{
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
			current := s.inventoryConnection("sub2api")
			if current.Configured != tc.matches || (current.Revision == original.Revision) != tc.matches {
				t.Errorf("unexpected binding comparison, configured=%t", current.Configured)
			}
		})
	}
	if err := privatefile.Write(t.Context(), path, before); err != nil {
		t.Fatal(err)
	}
	if !s.inventoryConnection("sub2api").Configured {
		t.Fatal("restored original binding failed verification")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if s.inventoryConnection("sub2api").Configured {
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

func TestSub2ConnectionEditorUsesProtectedSettingsWithoutLegacyApply(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setProtectedSub2Fixture(t, s)
	assertSub2EditorConnection(t, s, false, true)
	savePoolPolicy(t, s, "sub2api", false)
	assertSub2EditorConnection(t, s, false, true)
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
	assertSub2EditorConnection(t, s, true, true)
	if _, err := s.pipelineConfiguration(t.Context()); err != nil {
		t.Fatal("configured protected target rejected by the controller", err)
	}
}

func TestSub2ConnectionLegacyRuntimeIndependentOfIncompleteEditorSettings(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 7)
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	s.integrationSettings = settings.New(s.cfg.OutputRoot, protector)
	// A restored private configuration need not be a complete upload
	// connection. Only the legacy scheduler owns the original monitor key.
	if _, err := s.integrationSettings.Save(t.Context(), settings.Sub2API, 0, json.RawMessage(`{"groupIds":[8]}`)); err != nil {
		t.Fatal(err)
	}
	p := s.poolMonitor.clone()
	p.Target, p.Enabled = "sub2api", true
	writeSafetyDocument(t, s.poolMonitorFile(), p)
	s.initializePoolMonitor()
	assertSub2EditorConnection(t, s, true, false)
	savePoolPolicy(t, s, "sub2api", true)
	assertSub2EditorConnection(t, s, true, false)
}

func setProtectedSub2Fixture(t *testing.T, s *Server) {
	t.Helper()
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	s.integrationSettings = settings.New(s.cfg.OutputRoot, protector)
	body := map[string]any{"revision": 0, "config": map[string]any{"baseUrl": "https://protected.synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{7}}}
	w := frontendRequest(s, http.MethodPut, "/api/integration-settings/sub2api", body, s.token)
	if w.Code != http.StatusOK || !s.inventoryConnection("sub2api").Configured || s.publicMonitorState()["configured"] == true {
		t.Fatal("expected independently saved protected settings without an applied legacy connection")
	}
}

func TestSub2ConnectionRuntimeOnlyLegacyMonitorRespectsFirstPeerBinding(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	t.Setenv("SUB2API_BASE_URL", "https://runtime.synthetic.invalid")
	t.Setenv("SUB2API_ADMIN_API_KEY", fixtureScopedKey)
	s.initializeMonitor()
	savePoolPolicy(t, s, "sub2api", true)
	if s.inventoryConnection("sub2api").Configured {
		t.Fatal("an environment-only legacy connection gained an inventory writer")
	}
	release, err := s.guardAccountMonitor(t.Context(), "sub2api")
	if err != nil {
		t.Fatal("environment-only legacy connection was rejected", err)
	}
	release()
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(peer.Close)
	setSub2FixtureConnection(t, peer, 8)
	if release, err := s.guardAccountMonitor(t.Context(), "sub2api"); err == nil {
		release()
		t.Fatal("environment-only monitor escaped a peer's newly published binding")
	}
}

func TestSub2ConnectionWithoutOutputRootStaysInMemory(t *testing.T) {
	t.Setenv("SUB2API_BASE_URL", "https://runtime.synthetic.invalid")
	t.Setenv("SUB2API_ADMIN_API_KEY", fixtureScopedKey)
	s := &Server{monitorVault: credentials.NewMemoryStore()}
	s.initializeMonitor()
	if !s.legacySub2ConnectionCurrentLocked() || !s.monitor.Configuration().Enabled {
		t.Fatal("in-memory monitor lost the environment configuration")
	}
	for _, group := range []int{7, 9} {
		cfg := s.monitorConfig
		cfg.GroupIDs = []int{group}
		if err := s.configureMonitor(cfg, true, true); err != nil {
			t.Fatal("in-memory connection was not editable", err)
		}
		if _, _, durable := s.confirmedSub2Settings(); durable {
			t.Fatal("a runtime-only update granted an inventory connection")
		}
	}
}

func TestSub2ConnectionKeepsLargeLegacyHistoryAndRejectsChangedFiles(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 7)
	path := s.monitorFile()
	before := poolV3FileBytes(t, path)
	data := append(bytes.Clone(before), bytes.Repeat([]byte(" "), 128<<10)...)
	if err := privatefile.Write(t.Context(), path, data); err != nil {
		t.Fatal(err)
	}
	s.initializeMonitor()
	if !s.inventoryConnection("sub2api").Configured || !bytes.Equal(data, poolV3FileBytes(t, path)) {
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
		if s.inventoryConnection("sub2api").Configured {
			t.Fatal("unreadable or ambiguous monitor state reused credentials")
		}
	}
}

func TestSub2ConnectionRejectsStaleSavesBeforeVaultWrite(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	vault := &monitorMemoryVault{values: map[string]credentials.Credentials{}}
	s.monitorVault = vault
	setSub2FixtureConnection(t, s, 7)
	peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, vault)
	t.Cleanup(peer.Close)
	setSub2FixtureConnection(t, peer, 8)
	saved, count := poolV3FileBytes(t, s.monitorFile()), len(vault.values)
	current := peer.inventoryConnection("sub2api")
	for _, body := range []map[string]any{
		{"groupIds": []int{9}},
		{"adminApiKey": rotatedScopedKey},
	} {
		w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", body, s.token)
		if w.Code != http.StatusConflict || len(vault.values) != count || !bytes.Equal(saved, poolV3FileBytes(t, s.monitorFile())) {
			t.Fatalf("stale connection write altered the peer's binding or staged a key, HTTP %d", w.Code)
		}
		if active := peer.inventoryConnection("sub2api"); !active.Configured || active.Revision != current.Revision || s.inventoryConnection("sub2api").Configured {
			t.Fatal("stale write displaced the current generation")
		}
	}
}

func TestSub2ConnectionProtectedV1StartupAndDeletion(t *testing.T) {
	base := "https://legacy.synthetic.invalid"
	for name, document := range map[string]string{
		"implicit": `{"enabled":true,"baseUrl":"` + base + `","groupIds":[7],"extension":9007199254740993}`,
		"explicit": `{"version":1,"baseUrl":"` + base + `","groupIds":[7],"enabled":true}`,
		"nested":   `{"baseUrl":"https://unused.synthetic.invalid","groupIds":[9],"config":{"baseUrl":"` + base + `","groupIds":[7]}}`,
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
			if string(poolV3FileBytes(t, s.monitorFile())) != document || s.monitorConfig.APIKey != fixtureScopedKey || !slices.Equal(s.monitorConfig.GroupIDs, []int{7}) || !s.legacySub2ConnectionCurrentLocked() {
				t.Fatal("v1 loading changed original bytes or rejected a protected binding")
			}
			s.initializeMonitor()
			if err := os.Remove(s.monitorFile()); err != nil {
				t.Fatal(err)
			}
			if s.legacySub2ConnectionCurrentLocked() {
				t.Fatal("deleted v1 binding mistaken for an environment connection")
			}
			w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"groupIds": []int{8}}, s.token)
			if _, err := os.Stat(s.monitorFile()); w.Code != http.StatusConflict || !os.IsNotExist(err) {
				t.Fatal("stale save recreated a deleted connection")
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
	if w.Code != http.StatusConflict || !bytes.Equal(broken, poolV3FileBytes(t, s.monitorFile())) {
		t.Fatal("partial settings erased a broken source")
	}
	peer := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(peer.Close)
	setSub2FixtureConnection(t, peer, 8)
	latest := poolV3FileBytes(t, s.monitorFile())
	body := map[string]any{"baseUrl": "https://stale.synthetic.invalid", "adminApiKey": rotatedScopedKey}
	w = frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", body, s.token)
	if w.Code != http.StatusConflict || !bytes.Equal(latest, poolV3FileBytes(t, s.monitorFile())) || !peer.inventoryConnection("sub2api").Configured {
		t.Fatal("previously broken source allowed replacement of a peer's repair")
	}
}

func TestSub2ConnectionMigrationRespectsMaintenanceAndPeerLeases(t *testing.T) {
	for _, block := range []string{"maintenance", "peer", "none"} {
		t.Run(block, func(t *testing.T) {
			s := isolatedPoolPolicyFixture(t)
			vault := &monitorMemoryVault{values: map[string]credentials.Credentials{}}
			s.monitorVault = vault
			source := []byte(`{"version":1,"config":{"baseUrl":"https://legacy.synthetic.invalid","apiKey":"` + fixtureScopedKey + `","groupIds":[7]}}`)
			if err := privatefile.Write(t.Context(), s.monitorFile(), source); err != nil {
				t.Fatal(err)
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
			s.initializeMonitor()
			if release != nil {
				if err := release(); err != nil {
					t.Fatal(err)
				}
				if !s.monitorUncertain || len(vault.values) != 0 || !bytes.Equal(source, poolV3FileBytes(t, s.monitorFile())) {
					t.Fatal("blocked migration altered the source or published a credential")
				}
				w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"groupIds": []int{7}}, s.token)
				if w.Code != http.StatusOK {
					t.Fatalf("explicit migration recovery failed, HTTP %d", w.Code)
				}
			}
			saved := s.monitor.Configuration()
			if saved.Version != 2 || vault.values[saved.CredentialRef].Password != fixtureScopedKey || bytes.Contains(poolV3FileBytes(t, s.monitorFile()), []byte(fixtureScopedKey)) || !s.inventoryConnection("sub2api").Configured {
				t.Fatal("migration did not bind the verified protected credential")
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
	setProtectedSub2Fixture(t, s)
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
	state := s.publicPoolMonitorState()
	if s.publicMonitorState()["configurationError"] == "" || state["configured"] != true || state["configurationError"] != "" || state["uncertain"] != false {
		t.Fatal("healthy protected connection inherited the independent legacy key warning")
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
	w = frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"groupIds": []int{7}}, s.token)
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
	w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"adminApiKey": rotatedScopedKey}, s.token)
	s.monitorConfigure = nil
	if w.Code != http.StatusServiceUnavailable || !s.monitorUncertain {
		t.Fatalf("expected unconfirmed Sub2API replacement, HTTP %d", w.Code)
	}
}

func TestSub2ConnectionLegacyInventoryHonorsPendingConfirmation(t *testing.T) {
	for _, version := range []int{1, 2} {
		for _, target := range []string{"sub2api", "cpa"} {
			t.Run("v"+strconv.Itoa(version)+"/"+target, func(t *testing.T) {
				f := newPoolV3LegacyFixture(t, version, "inventory", target)
				s := f.server
				protector, err := credentials.NewMemoryStateProtector()
				if err != nil {
					t.Fatal(err)
				}
				s.integrationSettings = settings.New(s.cfg.OutputRoot, protector)
				cfg, err := json.Marshal(map[string]any{"baseUrl": "https://protected.synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{7}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.integrationSettings.Save(t.Context(), settings.Sub2API, 0, cfg); err != nil {
					t.Fatal(err)
				}
				check := func(want bool) {
					t.Helper()
					allowed := s.inventoryAutomaticAllowed(target)
					end, err := s.guardInventoryMonitor(t.Context(), target)
					if err == nil {
						end()
					}
					if allowed != want || (err == nil) != want {
						t.Errorf("inventory admission should be %t, timer=%t guard=%t", want, allowed, err == nil)
					}
				}
				check(true)
				replaceSub2ConnectionWithoutConfirmation(t, s)
				if !s.inventoryConnection("sub2api").Configured {
					t.Fatal("a separate protected binding should remain readable")
				}
				check(target == "cpa")
				// Reapplying old inventory switches cannot confirm a connection.
				if version == 2 {
					applyUnifiedPool(t, s, unifiedPoolPolicyBody(t, s, "inventory", target))
					check(target == "cpa")
				}
				w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"groupIds": []int{7}}, s.token)
				if w.Code != http.StatusOK || s.monitorUncertain {
					t.Fatal("explicit confirmation failed", w.Code)
				}
				check(true)
				if s.poolMonitor.Version != version || f.remoteRequests.Load() != 0 {
					t.Fatal("approval checks migrated a legacy policy or contacted a service")
				}
				assertPoolV3HistoricalFiles(t, f, version == 1)
			})
		}
	}
}

func TestSub2ConnectionUnconfirmedV3AllowsPauseAndIndependentCPA(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setProtectedSub2Fixture(t, s)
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
	w = frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"groupIds": []int{7}}, s.token)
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
		`{"groupIds":[7.5]}`, `{"groupIds":[7.0000000000000000001]}`, `{"groupIds":[7,"x"]}`,
		`{"groupIds":[false]}`, `{"groupIds":[null]}`, `{"groupIds":[-1]}`, `{"groupIds":["9007199254740992"]}`,
		`{"config":{"groupIds":[0]}}`, `{"config":{"groupIds":[7],"GroupIds":[8]}}`,
	} {
		w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", json.RawMessage(raw), s.token)
		if w.Code != http.StatusBadRequest || !bytes.Equal(before, poolV3FileBytes(t, s.monitorFile())) {
			t.Fatalf("invalid group selection %s changed settings, HTTP %d", raw, w.Code)
		}
	}
	for _, tc := range []struct {
		raw  string
		want []int
	}{
		{`{"config":{"groupIds":[7.0,"3",7e0," 8 ","3"]}}`, []int{7, 3, 8}},
		{`{"groupIds":[],"config":{"groupIds":[8]}}`, []int{8}},
		{`{"groupIds":[],"config":{}}`, nil},
		{`{"groupIds":[11]}`, []int{11}},
		{`{"config":{"groupIds":[]}}`, nil},
	} {
		w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", json.RawMessage(tc.raw), s.token)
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
	w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"openaiRequestTimezone": zone}, s.token)
	if w.Code != http.StatusOK {
		t.Fatalf("timezone save failed, HTTP %d", w.Code)
	}
	for range 2 {
		c := s.inventoryConnection("sub2api")
		saved := s.monitor.Configuration()
		if !c.Configured || c.Revision == before.Revision || c.Sub2APIUpload.OpenAIRequestTimezone != zone || saved.InventoryUploadOptions.OpenAIRequestTimezone != zone || c.Sub2APIUpload.Concurrency == nil || *c.Sub2APIUpload.Concurrency != 12 {
			t.Fatal("effective settings and inventory revision diverged after a partial connection save")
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
			p, err := credentials.NewMemoryStateProtector()
			if err != nil {
				t.Fatal(err)
			}
			s.integrationSettings = settings.New(s.cfg.OutputRoot, p)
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
	v := &monitorMemoryVault{values: map[string]credentials.Credentials{}}
	s.monitorVault = v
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
	w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"baseUrl": "https://repaired.synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{9}}, s.token)
	if w.Code != http.StatusOK || !s.inventoryConnection("sub2api").Configured {
		t.Errorf("known ambiguous source blocked explicit repair, status %d", w.Code)
	}
}
