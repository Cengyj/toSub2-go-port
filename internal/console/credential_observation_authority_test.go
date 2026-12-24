package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
)

const observationCredentialFixture = "credential:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func observationAuthorityFixture(t *testing.T) *Server {
	t.Helper()
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	return s
}

func observationModeBody(t *testing.T, s *Server, mode, target string) map[string]any {
	t.Helper()
	body := unifiedPoolPolicyBody(t, s, mode, target)
	if mode == "accounts" {
		body["enabled"] = false
	} else {
		policy := body["inventoryPolicy"].(replenish.Policy)
		policy.Enabled, policy.CleanupEnabled, policy.RefreshEnabled = false, false, false
		body["inventoryPolicy"] = policy
	}
	return body
}

func observationPipelineBody(t *testing.T, s *Server, target string, enabled bool) map[string]any {
	t.Helper()
	body := pipelinePoolPolicyBody(t, s, target, enabled)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.AutoReloginEnabled = false
	body["automationPolicy"] = automation
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.Enabled, policy.CleanupEnabled, policy.RefreshEnabled = false, false, false
	body["inventoryPolicy"] = policy
	return body
}

func TestCredentialObservationAuthorityUnifiedTargetsKeepIndependentSwitches(t *testing.T) {
	s := observationAuthorityFixture(t)
	before := s.insights.Settings()
	for _, target := range []string{"sub2api", "cpa"} {
		for _, enabled := range []bool{false, true} {
			applyUnifiedPool(t, s, observationPipelineBody(t, s, target, enabled))
			if s.poolMonitor.Version != 3 || s.poolMonitor.Mode != "" || s.poolMonitor.Target != target {
				t.Fatal("fixture did not publish the unified target policy")
			}
			var releases []func()
			for _, id := range []string{"existing-account.1", observationCredentialFixture} {
				if !s.observationAutomaticAllowed(id) {
					t.Fatalf("unified target %s/%v suppressed independent observation %s", target, enabled, id)
				}
				release, err := s.guardAutomaticObservation(t.Context(), id)
				if err != nil || release == nil {
					t.Fatal("both subjects could not share bounded observation admission", err)
				}
				defer release()
				releases = append(releases, release)
			}
			for _, release := range releases {
				release()
				release()
			}
			if s.maintenance.Status().ActiveRequests != 0 || !reflect.DeepEqual(before, s.insights.Settings()) {
				t.Fatal("target save changed observation settings or leaked admission")
			}
		}
	}
}

func TestCredentialObservationAuthorityUnifiedLeaseHeldThroughCancellationAndTargetSave(t *testing.T) {
	s := observationAuthorityFixture(t)
	applyUnifiedPool(t, s, observationPipelineBody(t, s, "cpa", false))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	account, err := s.guardAutomaticObservation(ctx, "running-account")
	if err != nil {
		t.Fatal(err)
	}
	defer account()
	credential, err := s.guardAutomaticObservation(t.Context(), observationCredentialFixture)
	if err != nil {
		t.Fatal("credential observation could not coexist with an account observation", err)
	}
	defer credential()
	body := observationPipelineBody(t, s, "sub2api", true)
	before, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	assertBusy := func() {
		t.Helper()
		response := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
		after, err := os.ReadFile(s.poolMonitorFile())
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"busy"`) || err != nil || !bytes.Equal(before, after) {
			t.Fatal("target save changed an admitted observation's authority", response.Code, response.Body.String(), err)
		}
	}
	assertBusy()
	cancel()
	assertBusy()
	account()
	assertBusy()
	credential()
	applyUnifiedPool(t, s, body)
	for _, id := range []string{"running-account", observationCredentialFixture} {
		release, err := s.guardAutomaticObservation(t.Context(), id)
		if err != nil {
			t.Fatal("target change revoked an independent queued observation", err)
		}
		release()
	}
	if release, err := s.guardAutomaticObservation(ctx, observationCredentialFixture); !errors.Is(err, context.Canceled) || release != nil {
		if release != nil {
			release()
		}
		t.Fatal("cancelled query acquired unified authority", err)
	}
	if s.maintenance.Status().ActiveRequests != 0 {
		t.Fatal("unified observation release leaked maintenance admission")
	}
}

func TestCredentialObservationAuthorityUnifiedDurabilityRestartAndPeerChange(t *testing.T) {
	s := observationAuthorityFixture(t)
	applyUnifiedPool(t, s, observationPipelineBody(t, s, "cpa", false))
	before, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	assertDenied := func(server *Server) {
		t.Helper()
		for _, id := range []string{"queued-account", observationCredentialFixture} {
			if release, err := server.guardAutomaticObservation(t.Context(), id); err == nil || release != nil {
				if release != nil {
					release()
				}
				t.Fatal("unconfirmed unified authority admitted an observation", id)
			}
		}
		if server.maintenance.Status().ActiveRequests != 0 {
			t.Fatal("failed unified authority check leaked maintenance admission")
		}
	}
	for _, damage := range [][]byte{[]byte("{"), append(bytes.Clone(before), []byte("{}")...)} {
		if err := privatefile.Write(t.Context(), s.poolMonitorFile(), damage); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"queued-account", observationCredentialFixture} {
			if !s.observationAutomaticAllowed(id) {
				t.Fatal("cheap eligibility unexpectedly performed a durable read", id)
			}
		}
		assertDenied(s)
	}
	if err := privatefile.Write(t.Context(), s.poolMonitorFile(), before); err != nil {
		t.Fatal(err)
	}
	s.poolMonitorMu.Lock()
	s.poolMonitorUncertain = true
	s.poolMonitorMu.Unlock()
	assertDenied(s)
	s.poolMonitorMu.Lock()
	s.poolMonitorUncertain = false
	s.poolMonitorMu.Unlock()
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	defer restored.Close()
	for _, id := range []string{"queued-account", observationCredentialFixture} {
		release, err := restored.guardAutomaticObservation(t.Context(), id)
		if err != nil {
			t.Fatal("restart lost independently admitted subject", id, err)
		}
		release()
	}
	applyUnifiedPool(t, s, observationPipelineBody(t, s, "sub2api", true))
	assertDenied(restored)
	for _, id := range []string{"queued-account", observationCredentialFixture} {
		release, err := s.guardAutomaticObservation(t.Context(), id)
		if err != nil {
			t.Fatal("current publisher lost observation authority", id, err)
		}
		release()
	}
}

func TestCredentialObservationAuthorityFourCombinationsKeepIndependentSwitches(t *testing.T) {
	s := observationAuthorityFixture(t)
	before := s.insights.Settings()
	for _, mode := range []string{"accounts", "inventory"} {
		for _, target := range []string{"sub2api", "cpa"} {
			applyUnifiedPool(t, s, observationModeBody(t, s, mode, target))
			if s.poolMonitorGate.Load().Enabled {
				t.Fatal("fixture unexpectedly enabled a pool automation switch")
			}
			for _, subject := range []struct{ id, mode string }{{"existing-account.1", "accounts"}, {observationCredentialFixture, "inventory"}} {
				want := subject.mode == mode
				if got := s.observationAutomaticAllowed(subject.id); got != want {
					t.Fatalf("cheap veto for %s/%s/%s: got %v", mode, target, subject.mode, got)
				}
				release, err := s.guardAutomaticObservation(t.Context(), subject.id)
				if (err == nil) != want || (release != nil) != want {
					if release != nil {
						release()
					}
					t.Fatalf("durable guard for %s/%s/%s: %v", mode, target, subject.mode, err)
				}
				if release != nil {
					release()
					release()
				}
			}
		}
	}
	if !reflect.DeepEqual(before, s.insights.Settings()) {
		t.Fatal("mode admission changed independent observation settings")
	}
	for _, invalid := range []string{"", ".", "..", "account:existing", "credential:a", "credential:" + strings.Repeat("A", 64), "credential:" + strings.Repeat("g", 64), "../existing", "unknown:existing"} {
		if s.observationAutomaticAllowed(invalid) {
			t.Fatalf("invalid subject gained admission: %q", invalid)
		}
		if release, err := s.guardAutomaticObservation(t.Context(), invalid); err == nil || release != nil {
			if release != nil {
				release()
			}
			t.Fatal("invalid subject acquired an automatic lease")
		}
	}
}

func TestCredentialObservationAuthorityRunningLeasePreventsModeSaveUntilRelease(t *testing.T) {
	s := observationAuthorityFixture(t)
	applyUnifiedPool(t, s, observationModeBody(t, s, "accounts", "cpa"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	one, err := s.guardAutomaticObservation(ctx, "running-one")
	if err != nil {
		t.Fatal(err)
	}
	defer one()
	two, err := s.guardAutomaticObservation(t.Context(), "running-two")
	if err != nil {
		t.Fatal("same-mode bounded workers could not share admission", err)
	}
	defer two()
	before, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	body := observationModeBody(t, s, "inventory", "sub2api")
	assertBusy := func() {
		t.Helper()
		response := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
		after, err := os.ReadFile(s.poolMonitorFile())
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"busy"`) || err != nil || !bytes.Equal(before, after) {
			t.Fatal("mode save changed an admitted query's authority", response.Code, response.Body.String(), err)
		}
	}
	assertBusy()
	cancel()
	assertBusy() // A cancelled transport may still be using its grant.
	one()
	assertBusy() // Its independent sibling still owns the old mode.
	two()
	applyUnifiedPool(t, s, body)
	if s.maintenance.Status().ActiveRequests != 0 {
		t.Fatal("observation release leaked maintenance admission")
	}
	if release, err := s.guardAutomaticObservation(t.Context(), "running-one"); err == nil || release != nil {
		if release != nil {
			release()
		}
		t.Fatal("old mode regained admission after release")
	}
	if release, err := s.guardAutomaticObservation(ctx, observationCredentialFixture); !errors.Is(err, context.Canceled) || release != nil {
		t.Fatal("cancelled queued query acquired a lease", err)
	}
}

func TestCredentialObservationAuthorityQueuedWorkUsesAppliedModeAndDurableFile(t *testing.T) {
	s := observationAuthorityFixture(t)
	applyUnifiedPool(t, s, observationModeBody(t, s, "accounts", "sub2api"))
	if !s.observationAutomaticAllowed("queued-account") {
		t.Fatal("initial account queue was not eligible")
	}
	applyUnifiedPool(t, s, observationModeBody(t, s, "inventory", "cpa"))
	if release, err := s.guardAutomaticObservation(t.Context(), "queued-account"); err == nil || release != nil {
		if release != nil {
			release()
		}
		t.Fatal("queued account used its pre-switch eligibility")
	}
	before, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	for _, damage := range [][]byte{[]byte("{"), append(bytes.Clone(before), []byte("{}")...)} {
		if err := privatefile.Write(t.Context(), s.poolMonitorFile(), damage); err != nil {
			t.Fatal(err)
		}
		if !s.observationAutomaticAllowed(observationCredentialFixture) {
			t.Fatal("cheap gate unexpectedly performed a durable read")
		}
		if release, err := s.guardAutomaticObservation(t.Context(), observationCredentialFixture); err == nil || release != nil {
			if release != nil {
				release()
			}
			t.Fatal("unconfirmed authority admitted a credential query")
		}
	}
	if err := privatefile.Write(t.Context(), s.poolMonitorFile(), before); err != nil {
		t.Fatal(err)
	}
	s.poolMonitorMu.Lock()
	s.poolMonitorUncertain = true
	s.poolMonitorMu.Unlock()
	if release, err := s.guardAutomaticObservation(t.Context(), observationCredentialFixture); err == nil || release != nil {
		if release != nil {
			release()
		}
		t.Fatal("visible but unconfirmed policy admitted a query")
	}
	s.poolMonitorMu.Lock()
	s.poolMonitorUncertain = false
	s.poolMonitorMu.Unlock()
	release, err := s.guardAutomaticObservation(t.Context(), observationCredentialFixture)
	if err != nil {
		t.Fatal("failed authority read leaked its lease", err)
	}
	release()
	if s.maintenance.Status().ActiveRequests != 0 {
		t.Fatal("failed authority read leaked maintenance admission")
	}
}

func TestCredentialObservationAuthorityTemporaryWriterDoesNotRevokeQueuedIntent(t *testing.T) {
	s := observationAuthorityFixture(t)
	applyUnifiedPool(t, s, observationModeBody(t, s, "inventory", "sub2api"))
	identity, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := accountlock.Acquire("https://pool-monitor-interlock.invalid", identity)
	if err != nil {
		t.Fatal(err)
	}
	defer writer()
	previousGate := s.poolMonitorGate.Load()
	s.poolMonitorGate.Store(&poolMonitorGate{Unified: true})
	defer s.poolMonitorGate.Store(previousGate)
	if release, err := s.guardAutomaticObservation(t.Context(), observationCredentialFixture); !errors.Is(err, accountinsight.ErrAutomaticAdmissionBusy) || release != nil {
		if release != nil {
			release()
		}
		t.Fatal("temporary writer was treated as a permanent mode denial", err)
	}
	if !s.observationAutomaticAllowed(observationCredentialFixture) || s.maintenance.Status().ActiveRequests != 0 {
		t.Fatal("temporary writer changed eligibility or leaked admission")
	}
	if err := writer(); err != nil {
		t.Fatal(err)
	}
	s.poolMonitorGate.Store(previousGate)
	release, err := s.guardAutomaticObservation(t.Context(), observationCredentialFixture)
	if err != nil {
		t.Fatal("unchanged queued intent could not retry after writer release", err)
	}
	release()
}

func TestCredentialObservationAuthorityRestartAndLegacyModeBoundary(t *testing.T) {
	s := observationAuthorityFixture(t)
	legacy := s.poolMonitor.clone()
	legacy.Version, legacy.Enabled, legacy.Mode = 1, false, "accounts"
	writeSafetyDocument(t, s.poolMonitorFile(), legacy)
	s.initializePoolMonitor()
	release, err := s.guardAutomaticObservation(t.Context(), "legacy-account")
	if err != nil {
		t.Fatal("legacy account observations lost their independent switch", err)
	}
	release()
	if s.observationAutomaticAllowed(observationCredentialFixture) {
		t.Fatal("legacy policy silently added credential periodic traffic")
	}
	safetyInventoryPolicy(t, s, "cpa", true, false)
	s.initializePoolMonitor()
	if s.poolMonitor.Mode != "inventory" {
		t.Fatal("fixture did not restore the sole legacy inventory mode")
	}
	for _, id := range []string{"legacy-account", observationCredentialFixture} {
		if release, err := s.guardAutomaticObservation(t.Context(), id); err == nil || release != nil {
			if release != nil {
				release()
			}
			t.Fatal("legacy inferred mode admitted the wrong or new source")
		}
	}
	applyUnifiedPool(t, s, observationModeBody(t, s, "inventory", "cpa"))
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	defer restored.Close()
	release, err = restored.guardAutomaticObservation(t.Context(), observationCredentialFixture)
	if err != nil {
		t.Fatal("restart lost the explicitly saved credential mode", err)
	}
	release()
	applyUnifiedPool(t, s, observationModeBody(t, s, "accounts", "sub2api"))
	if release, err := restored.guardAutomaticObservation(t.Context(), observationCredentialFixture); err == nil || release != nil {
		if release != nil {
			release()
		}
		t.Fatal("stale process reused authority changed by its peer")
	}
}

func TestCredentialObservationAuthorityManualRequestsIgnoreModeButRespectMaintenance(t *testing.T) {
	for _, version := range []string{"legacy", "unified"} {
		t.Run(version, func(t *testing.T) {
			s := observationAuthorityFixture(t)
			if version == "unified" {
				applyUnifiedPool(t, s, observationPipelineBody(t, s, "sub2api", false))
			} else {
				applyUnifiedPool(t, s, observationModeBody(t, s, "accounts", "sub2api"))
			}
			testCredentialObservationManualMaintenance(t, s)
		})
	}
}

func testCredentialObservationManualMaintenance(t *testing.T, s *Server) {
	t.Helper()
	if err := s.insights.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	queried := make(chan string, 1)
	var automaticAcquisitions atomic.Int32
	revision := inventory.QueryRevision(inventory.Item{
		ID: strings.TrimPrefix(observationCredentialFixture, "credential:"), Revision: 1, Generation: 1,
		Email: "authority-observation@example.test", ClientID: protocol.DefaultCodexClientID, Workspace: "synthetic-workspace", UserID: "synthetic-user",
	})
	service, err := accountinsight.New(t.TempDir(), accountinsight.Provider{
		Accounts: func() []accountinsight.Account {
			return []accountinsight.Account{{ID: observationCredentialFixture, AuthorizationMethod: "chatgpt", Revision: revision, CanQuery: true}}
		},
		AutomaticAllowed: s.observationAutomaticAllowed,
		AcquireAutomatic: func(ctx context.Context, id string) (func(), error) {
			automaticAcquisitions.Add(1)
			return s.guardAutomaticObservation(ctx, id)
		},
		Acquire: func(ctx context.Context, id string) (*accountinsight.Lease, error) {
			return &accountinsight.Lease{Context: ctx, Identity: "synthetic-grant", Validate: ctx.Err, Release: func() {},
				Query: func(context.Context, protocol.InsightsOptions) protocol.InsightResult {
					queried <- id
					return protocol.InsightResult{Usage: &protocol.InsightUsage{Source: "synthetic", ObservedAt: time.Now().UTC()}}
				}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.insights = service
	s.StartAccountInsights(t.Context())
	settings := service.Settings()
	settings.Enabled, settings.Automatic = true, false
	if _, err := service.Update(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	request := map[string]any{"ids": []string{observationCredentialFixture}, "authorizationRevisions": map[string]string{observationCredentialFixture: revision}}
	response := frontendRequest(s, http.MethodPost, "/api/account-insights/refresh", request, s.token)
	var receipt accountinsight.Receipt
	if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &receipt) != nil || len(receipt.Accepted) != 1 {
		t.Fatal("explicit credential query was blocked by account monitor mode", response.Code, response.Body.String())
	}
	select {
	case id := <-queried:
		if id != observationCredentialFixture || automaticAcquisitions.Load() != 0 {
			t.Fatal("manual query acquired automatic mode authority")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("accepted manual credential query never ran")
	}
	state := s.maintenance.Status()
	response = frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": true, "revision": state.Revision}, s.token)
	if response.Code != http.StatusOK {
		t.Fatal("maintenance entry failed", response.Code, response.Body.String())
	}
	if release, err := s.guardAutomaticObservation(t.Context(), "automatic-account"); err == nil || release != nil {
		if release != nil {
			release()
		}
		t.Fatal("maintenance admitted an automatic observation")
	}
	response = frontendRequest(s, http.MethodPost, "/api/account-insights/refresh", request, s.token)
	if response.Code == http.StatusAccepted {
		t.Fatal("maintenance admitted a new manual query")
	}
	if automaticAcquisitions.Load() != 0 {
		t.Fatal("manual query attempted to use automatic authority")
	}
}
