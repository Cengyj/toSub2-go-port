package console

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
)

type cpaDestinationVault struct {
	*monitorMemoryVault
	unbound string
	loads   int
}

func (v *cpaDestinationVault) Load(id string) (credentials.Credentials, error) {
	if id == v.unbound {
		v.loads++
	}
	return v.monitorMemoryVault.Load(id)
}

func TestCPAConnectionUnboundReferenceRequiresExplicitRepair(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	saved := s.cpa.cpaStoredSettings
	if saved.CredentialRef == "" {
		t.Fatal("fixture needs a stored reference")
	}
	vault := &cpaDestinationVault{monitorMemoryVault: s.monitorVault.(*monitorMemoryVault), unbound: saved.CredentialRef}
	s.monitorVault = vault
	saved.BaseURL = ""
	path := filepath.Join(s.cfg.OutputRoot, "cpa-settings.json")
	before, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Write(t.Context(), path, before); err != nil {
		t.Fatal(err)
	}

	// A valid format alone cannot identify the destination of a reference.
	// Reading the public status must leave the original file and vault intact.
	s.initializeCPA()
	current := s.publicCPASettings()
	if vault.loads != 0 || current["error"] == "" || current["hasApiKey"] != false || current["configured"] != false || s.cpa.CredentialRef != "" {
		t.Fatal("an unbound reference was loaded or became an available connection")
	}
	if _, err := s.readCPAConnectionAuthority(t.Context()); err == nil {
		t.Fatal("unbound reference accepted by admission")
	}

	selected := applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
	if !selected.Enabled || selected.Target != "sub2api" {
		t.Fatal("unrelated target could not save its valid policy")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) || vault.loads != 0 {
		t.Fatal("other target or read modified the damaged CPA source")
	}

	repair := map[string]any{"baseUrl": "https://repaired.synthetic.invalid", "revision": current["revision"], "adminApiKey": "fixture-repair"}
	w := frontendRequest(s, http.MethodPost, "/api/cpa/settings", repair, s.token)
	after := readPoolV3Editor(t, s)
	if w.Code != http.StatusOK || !after.Enabled || after.Target != selected.Target || after.Revision != selected.Revision || s.cpa.CredentialRef == "" || s.cpa.CredentialRef == vault.unbound {
		t.Fatal("explicit CPA repair failed or changed the selected target", w.Code)
	}
	restored := &Server{cfg: s.cfg, monitorVault: vault}
	restored.initializeCPA()
	got := restored.publicCPASettings()
	if got["error"] != "" || got["configured"] != true || got["baseUrl"] != repair["baseUrl"] || vault.loads != 0 {
		t.Fatal("repair was not readable on restart or reused the unbound reference")
	}
	if _, ok := vault.values[vault.unbound]; !ok {
		t.Fatal("repair deleted a reference without proven ownership")
	}
}

func TestCPAConnectionDisconnectedMetadataRemainsRepairable(t *testing.T) {
	for _, tc := range []struct{ name, base string }{
		{"cleared", ""},
		{"memory_only_restart", "https://memory.synthetic.invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newMonitorTestServer(t)
			data, err := json.Marshal(map[string]any{"version": 1, "revision": 7, "baseUrl": tc.base, "priority": 0, "weight": 1})
			if err != nil {
				t.Fatal(err)
			}
			if err := privatefile.Write(t.Context(), filepath.Join(s.cfg.OutputRoot, "cpa-settings.json"), data); err != nil {
				t.Fatal(err)
			}
			s.initializeCPA()
			current := s.publicCPASettings()
			if current["revision"] != int64(7) || current["baseUrl"] != tc.base || current["hasApiKey"] != false || current["configured"] != false || current["error"] != "" {
				t.Fatal("connection metadata without a stored reference was rejected")
			}
			w := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{"baseUrl": "https://repaired.synthetic.invalid", "revision": 7, "adminApiKey": "fixture-repair"}, s.token)
			if w.Code != http.StatusOK || s.publicCPASettings()["configured"] != true || s.cpa.Revision != 8 {
				t.Fatal("explicit replacement of disconnected settings did not settle", w.Code)
			}
		})
	}
}
