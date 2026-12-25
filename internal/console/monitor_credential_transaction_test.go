package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/sub2api"
)

func TestMonitorStartupPreservesV2FileAndAppliesRuntimeDefaults(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	base := "https://monitor.synthetic.invalid"
	reference := monitorCredentialID(base) + "-00112233445566778899aabbccddeeff"
	s.monitorVault.(*monitorMemoryVault).values[reference] = credentials.Credentials{Password: fixtureScopedKey}
	// Missing optional fingerprint mode is normalized in memory. Historical
	// values, exact numeric extensions and the original timestamp stay on disk
	// until an explicit configuration change or a new monitor result commits.
	before := []byte(`{"version":2,"enabled":true,"baseUrl":"` + base + `","credentialRef":"` + reference + `","openaiRequestTimezone":"Asia/Shanghai","excludedPlanTypes":[],"updatedAt":"2026-11-01T00:00:00Z","lastError":"previous failed request","permanent":{"blocked@example.test":"old block"},"retained_extension":9007199254740993}`)
	if err := privatefile.Write(t.Context(), s.monitorFile(), before); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		s.initializeMonitor()
		after, err := os.ReadFile(s.monitorFile())
		cfg := s.monitor.Configuration()
		if err != nil || !bytes.Equal(before, after) || cfg.CredentialRef != reference || cfg.CodexFingerprintMode != "session" || cfg.OpenAIRequestTimezone != "Asia/Shanghai" || cfg.Enabled || s.monitorConfig.APIKey != fixtureScopedKey {
			t.Fatal("startup rewrote confirmed state or lost normalized runtime configuration", err)
		}
	}
}

func TestMonitorStartupRejectsObsoleteInlineKeyWithoutMigration(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	before := []byte(`{"version":1,"enabled":true,"config":{"baseUrl":"https://legacy.synthetic.invalid","adminApiKey":"` + fixtureScopedKey + `","groupIds":[7]}}`)
	if err := privatefile.Write(t.Context(), s.monitorFile(), before); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUB2API_ADMIN_API_KEY", rotatedScopedKey)
	for range 2 {
		s.initializeMonitor()
		after, err := os.ReadFile(s.monitorFile())
		if err != nil || !bytes.Equal(before, after) || !s.monitorUncertain || s.monitorKeyPersistent || s.monitorConfig.APIKey != "" || s.monitorConfig.BaseURL != "" || len(s.monitorVault.(*monitorMemoryVault).values) != 0 {
			t.Fatal("startup reused or rewrote a retired credential", err)
		}
		if err := s.monitor.Save(); !errors.Is(err, sub2api.ErrMonitorStateUnavailable) {
			t.Fatal("background save accepted an obsolete source", err)
		}
	}
}

type monitorFaultVault struct {
	*monitorMemoryVault
	wrongRead bool
}

func TestAppliedConnectionRequiresConfirmedActiveCredential(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	cfg := sub2api.Config{BaseURL: "https://private-target.invalid", APIKey: fixtureScopedKey}
	if err := s.configureMonitorContext(t.Context(), cfg, sub2api.UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	_, original, ok := s.confirmedSub2Settings()
	if !ok || s.inventoryConnection("sub2api").Configured {
		t.Fatal("verified monitor binding was not recorded or unexpectedly authorized inventory")
	}
	t.Setenv("SUB2API_ADMIN_API_KEY", rotatedScopedKey)
	s.initializeMonitor()
	if _, _, ok := s.confirmedSub2Settings(); s.monitorConfig.APIKey == cfg.APIKey || ok {
		t.Fatal("runtime override was represented as the saved inventory key")
	}
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	s.initializeMonitor()
	if _, restored, ok := s.confirmedSub2Settings(); !ok || restored.CredentialRef != original.CredentialRef {
		t.Fatal("verified key was not restored")
	}
	s.monitorConfigure = func(client *sub2api.Client, saved sub2api.MonitorConfig, hooks sub2api.MonitorHooks) error {
		if err := s.monitor.Configure(client, saved, hooks); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	cfg.GroupIDs = []int{18}
	if err := s.configureMonitorContext(t.Context(), cfg, sub2api.UploadOptions{}); !errors.Is(err, privatefile.ErrDurabilityUncertain) {
		t.Fatal("unconfirmed connection lost its uncertainty", err)
	}
	if _, _, ok := s.confirmedSub2Settings(); ok {
		t.Fatal("unconfirmed connection reported as applied")
	}
	s.monitorConfigure = nil
	if err := s.configureMonitorContext(t.Context(), cfg, sub2api.UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, repaired, ok := s.confirmedSub2Settings(); !ok || len(repaired.GroupIDs) != 1 || repaired.GroupIDs[0] != 18 {
		t.Fatal("confirmed replacement did not establish the updated group binding")
	}
}

func (v *monitorFaultVault) Load(id string) (credentials.Credentials, error) {
	if v.wrongRead {
		return credentials.Credentials{Password: "different-synthetic-key"}, nil
	}
	return v.monitorMemoryVault.Load(id)
}

func TestMonitorKeyAndPolicyCommitRetainMatchingGeneration(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		t.Run(map[bool]string{false: "before-replacement", true: "after-replacement"}[uncertain], func(t *testing.T) {
			s, _ := newMonitorTestServer(t)
			old := sub2api.Config{BaseURL: "https://monitor.synthetic.invalid", APIKey: fixtureScopedKey, GroupIDs: []int{7}}
			if err := s.configureMonitorContext(t.Context(), old, sub2api.UploadOptions{}); err != nil {
				t.Fatal(err)
			}
			oldRef := s.monitor.Configuration().CredentialRef
			before, err := os.ReadFile(s.monitorFile())
			if err != nil {
				t.Fatal(err)
			}
			s.monitorConfigure = func(client *sub2api.Client, cfg sub2api.MonitorConfig, hooks sub2api.MonitorHooks) error {
				if uncertain {
					if err := s.monitor.Configure(client, cfg, hooks); err != nil {
						return err
					}
					return privatefile.ErrDurabilityUncertain
				}
				return errors.New("synthetic replacement failure")
			}
			next := old
			next.APIKey, next.GroupIDs = rotatedScopedKey, []int{9}
			if err := s.configureMonitorContext(t.Context(), next, sub2api.UploadOptions{}); err == nil || errors.Is(err, privatefile.ErrDurabilityUncertain) != uncertain {
				t.Fatal("configuration lost persistence outcome", err)
			}
			vault := s.monitorVault.(*monitorMemoryVault)
			if vault.values[oldRef].Password != old.APIKey || len(vault.values) != 2 {
				t.Fatal("key replacement overwrote or removed the previous generation")
			}
			after, _ := os.ReadFile(s.monitorFile())
			if !uncertain && string(after) != string(before) {
				t.Fatal("definite policy failure changed stored policy")
			}
			s.monitorConfigure = nil
			s.initializeMonitor()
			want := old
			if uncertain {
				want = next
			}
			if s.monitorConfig.APIKey != want.APIKey || len(s.monitorConfig.GroupIDs) != 1 || s.monitorConfig.GroupIDs[0] != want.GroupIDs[0] {
				t.Fatal("restart mixed policy and credential generations")
			}
		})
	}
}

func TestMonitorKeyReadbackFailureDoesNotPublishPolicy(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	old := sub2api.Config{BaseURL: "https://monitor.synthetic.invalid", APIKey: fixtureScopedKey}
	if err := s.configureMonitorContext(t.Context(), old, sub2api.UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(s.monitorFile())
	s.monitorVault = &monitorFaultVault{monitorMemoryVault: s.monitorVault.(*monitorMemoryVault), wrongRead: true}
	next := old
	next.APIKey = rotatedScopedKey
	if err := s.configureMonitorContext(t.Context(), next, sub2api.UploadOptions{}); err == nil {
		t.Fatal("unverified protected write was published")
	}
	after, _ := os.ReadFile(s.monitorFile())
	if string(after) != string(before) || s.monitorConfig.APIKey != old.APIKey {
		t.Fatal("failed key readback replaced the previous configuration")
	}
}

func TestMonitorCredentialReferenceDoesNotFallbackToLegacyKey(t *testing.T) {
	for _, reference := range []string{"", "missing"} {
		t.Run(reference, func(t *testing.T) {
			s, _ := newMonitorTestServer(t)
			base := "https://monitor.synthetic.invalid"
			ref := ""
			if reference != "" {
				ref = monitorCredentialID(base) + "-00112233445566778899aabbccddeeff"
			}
			data, _ := json.Marshal(sub2api.MonitorState{Version: 2, BaseURL: base, CredentialRef: ref, Enabled: true})
			if err := os.WriteFile(s.monitorFile(), data, 0600); err != nil {
				t.Fatal(err)
			}
			s.monitorVault.(*monitorMemoryVault).values[monitorCredentialID(base)] = credentials.Credentials{Password: "obsolete-synthetic-key"}
			s.initializeMonitor()
			if s.monitorConfig.APIKey != "" || s.monitorKeyPersistent {
				t.Fatal("new configuration silently reused an unrelated historical key")
			}
		})
	}
}

func TestMonitorRejectsUnversionedCredentialID(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	base := "https://monitor.synthetic.invalid"
	data, _ := json.Marshal(sub2api.MonitorState{Version: 1, BaseURL: base, Enabled: true})
	if err := os.WriteFile(s.monitorFile(), data, 0600); err != nil {
		t.Fatal(err)
	}
	s.monitorVault.(*monitorMemoryVault).values[monitorCredentialID(base)] = credentials.Credentials{Password: fixtureScopedKey}
	s.initializeMonitor()
	if s.monitorConfig.APIKey != "" || s.monitorKeyPersistent || !s.monitorUncertain {
		t.Fatal("v1 configuration selected a key from the obsolete backend-derived identifier")
	}
}

func TestMonitorUnreadableSourceCannotBeOverwrittenByEnvironmentOrBackgroundSave(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	t.Setenv("SUB2API_BASE_URL", "https://environment.synthetic.invalid")
	t.Setenv("SUB2API_ADMIN_API_KEY", fixtureScopedKey)
	for _, invalid := range []string{
		`{broken`,
		`{"version":999,"baseUrl":"https://monitor.synthetic.invalid"}`,
		`{"version":2,"baseUrl":"https://monitor.synthetic.invalid","credentialRef":"some-account@example.test"}`,
		`{"version":2,"baseUrl":"https://monitor.synthetic.invalid","credentialRef":"sub2api-monitor-` + sub2api.BackendIdentity("https://other.synthetic.invalid") + `-00112233445566778899aabbccddeeff"}`,
	} {
		if err := os.WriteFile(s.monitorFile(), []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		s.initializeMonitor()
		s.monitor.SetOperationalError("synthetic diagnostic")
		retained, err := os.ReadFile(s.monitorFile())
		if err != nil || string(retained) != invalid || s.monitorConfig.APIKey != "" || !s.monitorUncertain || !errors.Is(s.monitor.Save(), sub2api.ErrMonitorStateUnavailable) {
			t.Fatal("unreadable source was replaced or admitted with unrelated environment credentials", err)
		}
	}
}
