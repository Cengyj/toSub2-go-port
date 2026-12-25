package console

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

func TestPoolRepairPeerConnectionUpdateRejectsStaleReadsAndWrites(t *testing.T) {
	for _, change := range []string{"key", "destination", "options", "same-revision-fields"} {
		t.Run(change, func(t *testing.T) {
			s, manager := sharedMonitorFixture(t)
			_, entry := cpaRepairFixture(t, s, manager, "peer-connection-account")
			var requests atomic.Int32
			serve := func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{entry}})
			}
			oldRemote := httptest.NewServer(http.HandlerFunc(serve))
			defer oldRemote.Close()
			newRemote := httptest.NewServer(http.HandlerFunc(serve))
			defer newRemote.Close()
			configuration := configurePoolRepairFixture(t, s, oldRemote.URL, "cpa")
			if !s.inventoryConnection("cpa").Configured {
				t.Fatal("runtime policy projection invalidated the real saved connection")
			}
			plan, err := s.planPoolRepairs(t.Context(), configuration)
			if err != nil || len(plan.Candidates) != 1 {
				t.Fatal("missing pre-edit candidate", err)
			}
			peer := NewServer(s.cfg, manager, embed.FS{}, nil, s.monitorVault)
			t.Cleanup(peer.Close)
			path := filepath.Join(s.cfg.OutputRoot, "cpa-settings.json")
			if change == "same-revision-fields" {
				data, err := os.ReadFile(path)
				var saved cpaStoredSettings
				if err != nil || json.Unmarshal(data, &saved) != nil {
					t.Fatal("saved connection unavailable", err)
				}
				saved.Priority++
				data, _ = json.Marshal(saved)
				if err := privatefile.Write(t.Context(), path, data); err != nil {
					t.Fatal(err)
				}
			} else {
				update := map[string]any{"baseUrl": oldRemote.URL, "revision": peer.cpa.Revision}
				switch change {
				case "key":
					update["adminApiKey"] = "new-peer-private-key"
				case "destination":
					update["baseUrl"], update["adminApiKey"] = newRemote.URL, "new-peer-private-key"
				case "options":
					update["weight"] = 2
				}
				response := frontendRequest(peer, http.MethodPost, "/api/cpa/settings", update, peer.token)
				if response.Code != http.StatusOK {
					t.Fatal("peer connection update failed", response.Code, response.Body)
				}
			}
			beforeRequests := requests.Load()
			if s.inventoryConnection("cpa").Configured {
				t.Fatal("stale in-memory connection remained inventory authority")
			}
			public := s.publicCPASettings()
			if public["configured"] != false || public["hasApiKey"] != false || public["error"] == "" {
				t.Fatal("stale connection appeared configured", public)
			}
			if _, err := s.planPoolRepairs(t.Context(), configuration); !errors.Is(err, errPoolRepairNotAdmitted) {
				t.Fatal("stale peer discovered new repair candidates", err)
			}
			state, err := s.dispatchPoolRepair(t.Context(), configuration, plan.Candidates[0], poolRepairRef(configuration, "peer-stale-child"))
			if !errors.Is(err, errPoolRepairNotAdmitted) || state.Admitted || requests.Load() != beforeRequests {
				t.Fatal("stale peer used the old management connection", state, err, requests.Load())
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			response := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
				"baseUrl": oldRemote.URL, "adminApiKey": "stale-replacement-private-key", "revision": s.cpa.Revision,
			}, s.token)
			after, err := os.ReadFile(path)
			if response.Code != http.StatusConflict || err != nil || !bytes.Equal(before, after) || strings.Contains(response.Body.String(), "private-key") {
				t.Fatal("stale peer overwrote a durable connection generation", response.Code, err)
			}
		})
	}
}

func TestCPAConnectionAuthorityPreservesExplicitCorruptStartupRepair(t *testing.T) {
	for _, scenario := range []string{"truncated", "unknown-field", "duplicate-field", "public-permissions", "old-policy", "null-weight", "bad-version", "zero-revision", "unsafe-revision"} {
		t.Run(scenario, func(t *testing.T) {
			if scenario == "public-permissions" && runtime.GOOS == "windows" {
				t.Skip("Unix mode fixture; Windows enforces private ACLs")
			}
			s, _ := newMonitorTestServer(t)
			path := filepath.Join(s.cfg.OutputRoot, "cpa-settings.json")
			data := []byte(`{"version":1,"revision":7,"baseUrl":"https://old.synthetic.invalid","priority":0,"weight":1}`)
			switch scenario {
			case "truncated":
				data = []byte(`{"version":1,"revision":`)
			case "unknown-field":
				data = bytes.Replace(data, []byte("}"), []byte(`,"unexpected":true}`), 1)
			case "duplicate-field":
				data = bytes.Replace(data, []byte("}"), []byte(`,"revision":6}`), 1)
			case "old-policy":
				data = bytes.Replace(data, []byte("}"), []byte(`,"monitorEnabled":true,"intervalMinutes":5,"cooldownMinutes":0,"excludedPlanTypes":[]}`), 1)
			case "null-weight":
				data = bytes.Replace(data, []byte(`"weight":1`), []byte(`"weight":null`), 1)
			case "bad-version":
				data = bytes.Replace(data, []byte(`"version":1`), []byte(`"version":2`), 1)
			case "zero-revision":
				data = bytes.Replace(data, []byte(`"revision":7`), []byte(`"revision":0`), 1)
			case "unsafe-revision":
				data = bytes.Replace(data, []byte(`"revision":7`), []byte(`"revision":9007199254740992`), 1)
			}
			if err := privatefile.Write(t.Context(), path, data); err != nil {
				t.Fatal(err)
			}
			if scenario == "public-permissions" {
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			}
			s.initializeCPA()
			if s.cpa.loadError == "" || s.publicCPASettings()["configured"] != false {
				t.Fatal("startup and admission disagreed on invalid authority")
			}
			response := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
				"baseUrl": "https://repaired.synthetic.invalid", "adminApiKey": "replacement-private-key", "revision": s.cpa.Revision,
			}, s.token)
			if response.Code != http.StatusOK || s.publicCPASettings()["configured"] != true || s.publicCPASettings()["error"] != "" {
				t.Fatal("explicit repair of known invalid startup metadata was lost", response.Code, response.Body)
			}
			restored := &Server{cfg: s.cfg, monitorVault: s.monitorVault}
			restored.initializeCPA()
			if restored.cpa.loadError != "" || restored.publicCPASettings()["configured"] != true {
				t.Fatal("repaired authority failed to survive restart")
			}
		})
	}
}

func TestCPAConnectionAuthorityCorruptStartupCannotOverwritePeerRepair(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	path := filepath.Join(s.cfg.OutputRoot, "cpa-settings.json")
	if err := privatefile.Write(t.Context(), path, []byte(`{"version":1,"revision":2,"unexpected":true}`)); err != nil {
		t.Fatal(err)
	}
	s.initializeCPA()
	if s.cpa.loadError == "" {
		t.Fatal("invalid startup fixture was accepted")
	}
	peer := &Server{cfg: s.cfg, monitorVault: s.monitorVault}
	peer.initializeCPA()
	if status, err := peer.commitCPASettings(t.Context(), cpaSettingsRequest{BaseURL: "https://peer-repaired.synthetic.invalid", AdminAPIKey: "peer-private-key", Revision: peer.cpa.Revision}); status != http.StatusOK || err != nil {
		t.Fatal("peer could not explicitly repair its known bad startup document", status, err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	response := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
		"baseUrl": "https://stale.synthetic.invalid", "adminApiKey": "stale-private-key", "revision": s.cpa.Revision,
	}, s.token)
	after, err := os.ReadFile(path)
	if response.Code != http.StatusConflict || err != nil || !bytes.Equal(before, after) {
		t.Fatal("known corrupt startup bypassed peer repair generation", response.Code, err)
	}
}
