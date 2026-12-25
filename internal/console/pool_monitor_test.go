package console

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

func sharedMonitorFixture(t *testing.T) (*Server, *jobs.Manager) {
	t.Helper()
	return newMonitorTestServer(t)
}

// Use the full current editor response for every successful policy write.
func pipelinePoolPolicyBody(t *testing.T, s *Server, target string, enabled bool) map[string]any {
	t.Helper()
	reply := frontendRequest(s, http.MethodGet, "/api/pool-monitor", nil, s.token)
	var editor struct {
		CPARevision        int64                           `json:"cpaRevision"`
		EditorVersion      int                             `json:"editorVersion"`
		Revision           int64                           `json:"revision"`
		AutomationPolicies map[string]poolAutomationPolicy `json:"automationPolicies"`
		InventoryPolicies  map[string]replenish.Policy     `json:"inventoryPolicies"`
	}
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &editor) != nil || editor.EditorVersion != 3 || len(editor.AutomationPolicies) != 2 || len(editor.InventoryPolicies) != 2 {
		t.Fatalf("pipeline editor unavailable: HTTP %d %s", reply.Code, reply.Body)
	}
	automation, ok := editor.AutomationPolicies[target]
	if !ok {
		t.Fatal("pipeline editor omitted automation target", target)
	}
	policy, ok := editor.InventoryPolicies[target]
	if !ok {
		t.Fatal("pipeline editor omitted inventory target", target)
	}
	policy.ConfigRevision = s.inventoryConnection(target).Revision
	body := map[string]any{"version": 3, "revision": editor.Revision, "target": target, "enabled": enabled,
		"automationPolicy": automation, "inventoryPolicy": policy}
	if target == "cpa" {
		body["cpaRevision"] = editor.CPARevision
	}
	return body
}
func savePoolPolicy(t *testing.T, s *Server, target string, enabled bool) {
	t.Helper()
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, target, enabled))
}

func connectSharedMonitors(t *testing.T, s *Server, sub2URL, cpaURL string) {
	t.Helper()
	w := applyTestSub2Connection(t, s, map[string]any{"baseUrl": sub2URL, "adminApiKey": fixtureScopedKey, "groupIds": []int{7}})
	if w.Code != http.StatusOK {
		t.Fatal("Sub2API service connection", w.Code)
	}
	w = frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
		"baseUrl": cpaURL, "adminApiKey": "shared-cpa-test-key", "revision": s.publicCPASettings()["revision"], "priority": 11, "weight": 0,
	}, s.token)
	if w.Code != http.StatusOK {
		t.Fatal("CPA service connection", w.Code)
	}
}

func TestPoolMonitorOnePolicySelectionRestartAndConnectionSaves(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	reference := s.cpa.CredentialRef
	for _, target := range []string{"sub2api", "cpa"} {
		savePoolPolicy(t, s, target, true)
		if !s.inventoryAutomaticAllowed(target) || s.inventoryAutomaticAllowed("sub2api") == s.inventoryAutomaticAllowed("cpa") {
			t.Fatal("more than one target was admitted", target)
		}
	}
	before := s.poolMonitor.clone()
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	if !reflect.DeepEqual(before, s.poolMonitor) || s.cpa.Priority != 11 || s.cpa.Weight != 0 || s.cpa.CredentialRef == reference {
		t.Fatal("service save changed rules or reused the connection generation")
	}
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(restored.Close)
	if !reflect.DeepEqual(before, restored.poolMonitor) || !restored.inventoryAutomaticAllowed("cpa") || restored.inventoryAutomaticAllowed("sub2api") {
		t.Fatal("restart changed policy or reactivated another target")
	}
	state := restored.publicPoolMonitorState()
	targets := state["targets"].(map[string]any)
	if state["target"] != "cpa" || state["enabled"] != true || targets["sub2api"].(map[string]any)["configured"] != true || targets["cpa"].(map[string]any)["configured"] != true {
		t.Fatal("shared state lacks selected policy or both connections")
	}
	if bytesContainSecret(poolV3FileBytes(t, s.poolMonitorFile())) {
		t.Fatal("shared policy contains credentials")
	}
}

func TestPoolMonitorSchedulesOnlySelectedService(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	var subReads, cpaReads atomic.Int32
	sub2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subReads.Add(1)
		writeScopedList(w)
	}))
	defer sub2.Close()
	cpa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cpaReads.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}, "page": 1, "page_size": 100, "has_more": false, "total": 0, "observed_at": time.Now().UTC()})
	}))
	defer cpa.Close()
	connectSharedMonitors(t, s, sub2.URL, cpa.URL)
	savePoolPolicy(t, s, "cpa", true)
	s.StartMonitor(t.Context())
	deadline := time.After(time.Second)
	for cpaReads.Load() == 0 || s.poolPipeline.Status().Active {
		select {
		case <-deadline:
			t.Fatal("selected CPA scheduler did not run")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	s.stopMonitor()
	if subReads.Load() != 0 || cpaReads.Load() != 1 {
		t.Fatalf("schedulers requested both services: sub2=%d cpa=%d", subReads.Load(), cpaReads.Load())
	}
	savePoolPolicy(t, s, "sub2api", true)
	s.StartMonitor(t.Context())
	deadline = time.After(time.Second)
	for subReads.Load() == 0 || s.poolPipeline.Status().Active {
		select {
		case <-deadline:
			t.Fatal("selected Sub2 scheduler did not run")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	s.stopMonitor()
	if subReads.Load() != 1 || cpaReads.Load() != 1 {
		t.Fatalf("target switch ran an inactive service: sub2=%d cpa=%d", subReads.Load(), cpaReads.Load())
	}
}
func TestPoolMonitorConcurrentRevisionAndUncertainCommitPauseBothEngines(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	stale := pipelinePoolPolicyBody(t, s, "sub2api", true)
	savePoolPolicy(t, s, "cpa", true)
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", stale, "test")
	if w.Code != http.StatusConflict || s.poolMonitor.Target != "cpa" {
		t.Fatal("stale editor replaced selected target")
	}
	before, _ := os.ReadFile(s.poolMonitorFile())
	s.poolMonitorWrite = func(context.Context, string, []byte) error { return errors.New("synthetic pre-rename failure") }
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "sub2api", true), "test")
	after, _ := os.ReadFile(s.poolMonitorFile())
	if w.Code != http.StatusInternalServerError || string(before) != string(after) || !s.inventoryAutomaticAllowed("cpa") {
		t.Fatal("failed save replaced prior policy")
	}
	s.poolMonitorWrite = func(ctx context.Context, path string, data []byte) error {
		if err := privatefile.Write(ctx, path, data); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "sub2api", true), "test")
	if w.Code != http.StatusServiceUnavailable || !s.poolMonitorUncertain || s.inventoryAutomaticAllowed("sub2api") || s.inventoryAutomaticAllowed("cpa") {
		t.Fatal("uncertain shared commit allowed automatic work")
	}
	_ = frontendRequest(s, http.MethodGet, "/api/pool-monitor", nil, "test")
	if !s.poolMonitorUncertain {
		t.Fatal("passive read silently confirmed uncertain storage")
	}
	s.poolMonitorWrite = nil
	savePoolPolicy(t, s, "sub2api", true)
	if s.poolMonitorUncertain || !s.inventoryAutomaticAllowed("sub2api") {
		t.Fatal("explicit re-save failed to confirm policy")
	}
}
func TestPoolMonitorCheckReservationRejectsConcurrentRuleAndConnectionEdits(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}, "page": 1, "page_size": 100, "has_more": false, "total": 0, "observed_at": time.Now().UTC()})
	}))
	defer remote.Close()
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", remote.URL)
	savePoolPolicy(t, s, "cpa", true)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", cpaPoolCheck(s), "test")
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("explicit check did not enter synthetic service")
	}
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "sub2api", true), "test")
	connection := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{"baseUrl": remote.URL, "revision": s.cpa.Revision}, "test")
	if w.Code != http.StatusConflict || connection.Code != http.StatusConflict || s.poolMonitor.Target != "cpa" {
		close(release)
		t.Fatal("in-flight check did not reserve its selected config")
	}
	close(release)
	if w := <-done; w.Code != http.StatusOK {
		t.Fatalf("synthetic check failed: %d %s", w.Code, w.Body.String())
	}
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", map[string]any{"revision": s.poolMonitor.Revision - 1}, "test")
	if w.Code != http.StatusConflict {
		t.Fatal("stale check revision admitted")
	}
}
func bytesContainSecret(data []byte) bool {
	return strings.Contains(string(data), fixtureScopedKey) || strings.Contains(string(data), "shared-cpa-test-key")
}

func TestPoolMonitorSub2UncertainConnectionPausesUntilConnectionResaved(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	savePoolPolicy(t, s, "sub2api", true)
	s.monitorConfigure = func(client *sub2api.Client, config sub2api.MonitorConfig, hooks sub2api.MonitorHooks) error {
		if err := s.monitor.Configure(client, config, hooks); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	body := map[string]any{"protectedRevision": 1}
	w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", body, "test")
	state := s.publicPoolMonitorState()
	if w.Code != http.StatusServiceUnavailable || !s.monitorUncertain || s.inventoryAutomaticAllowed("sub2api") || state["configured"] != false || state["uncertain"] != true || state["configurationError"] == "" {
		t.Fatalf("unconfirmed Sub2 connection kept automatic monitoring: %d %#v", w.Code, state)
	}
	if _, err := s.pipelineConfiguration(t.Context()); err == nil {
		t.Fatal("unconfirmed connection admitted a check")
	}
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "sub2api", true), "test")
	if w.Code != http.StatusBadRequest {
		t.Fatal("rule save bypassed unconfirmed connection")
	}
	s.monitorConfigure = nil
	w = frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", body, "test")
	state = s.publicPoolMonitorState()
	if w.Code != http.StatusOK || s.monitorUncertain || !s.inventoryAutomaticAllowed("sub2api") || state["uncertain"] != false || state["configurationError"] != "" {
		t.Fatal("confirmed connection save did not recover shared policy", w.Code, state)
	}
}
