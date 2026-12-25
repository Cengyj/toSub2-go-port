package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
)

func configureCPAMonitorFixture(t *testing.T, s *Server, base string, enabled bool, excluded []string) {
	t.Helper()
	w := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
		"baseUrl": base, "adminApiKey": "cpa-monitor-private-key", "revision": s.publicCPASettings()["revision"],
	}, s.token)
	if w.Code != http.StatusOK {
		t.Fatalf("configure CPA connection: %d %s", w.Code, w.Body)
	}
	body := pipelinePoolPolicyBody(t, s, "cpa", enabled)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.AutoReloginEnabled, automation.ReloginFirst = true, true
	automation.ExcludedPlanTypes, automation.CooldownMinutes = append([]string{}, excluded...), 3
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.IntervalMinutes = 2
	body["automationPolicy"], body["inventoryPolicy"] = automation, policy
	applyPoolV3(t, s, body)
}

func cpaPoolCheck(s *Server) map[string]any {
	return map[string]any{
		"revision": s.poolMonitor.Revision, "target": "cpa",
		"configRevision": s.inventoryConnection("cpa").Revision, "pipelineRevision": s.poolPipeline.Status().Revision,
	}
}

func cpaRepairFixture(t *testing.T, s *Server, m *jobs.Manager, id string) (*jobs.Job, map[string]any) {
	t.Helper()
	j := cpaAccountFixture(t, s, m, id, protocol.DefaultCodexClientID)
	m.UpdateStoredCredentials(j.ID, credentials.Credentials{Password: "synthetic-password"})
	m.RecordAuthorization(j.ID, true, "fixture", map[string]bool{"password": true})
	j, _ = m.Get(j.ID)
	prepared, err := s.prepareCPAAccount(t.Context(), j)
	if err != nil {
		t.Fatal(err)
	}
	return j, map[string]any{"name": prepared.file.Filename, "note": cpa.WorkspaceMarker(j.Email, "account-"+id), "type": "codex", "email": j.Email,
		"status": "error", "status_message": "invalid_grant", "id_token": map[string]any{"chatgpt_account_id": "account-" + id, "plan_type": "plus"}}
}

func TestCPAMonitorPolicyLivesOnlyInPoolSettings(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	if initial := readPoolV3Editor(t, s); initial.Enabled || initial.AutomationPolicies["cpa"].AutoReloginEnabled {
		t.Fatal("new CPA policy enabled automatic work")
	}
	configureCPAMonitorFixture(t, s, "https://cpa.synthetic.invalid", true, []string{"free", "PLUS", "free"})
	path := filepath.Join(s.cfg.OutputRoot, "cpa-settings.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]any
	if json.Unmarshal(before, &persisted) != nil {
		t.Fatal("invalid connection file")
	}
	public := s.publicCPASettings()
	for field, value := range map[string]any{
		"monitorEnabled": false, "excludedPlanTypes": []string{}, "intervalMinutes": 5, "cooldownMinutes": 0,
	} {
		if _, found := persisted[field]; found {
			t.Fatalf("connection duplicated policy field %s", field)
		}
		if _, found := public[field]; found {
			t.Fatalf("connection API exposed policy field %s", field)
		}
		w := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
			"baseUrl": public["baseUrl"], "revision": public["revision"], field: value,
		}, s.token)
		after, err := os.ReadFile(path)
		if w.Code != http.StatusBadRequest || err != nil || string(after) != string(before) {
			t.Fatal("policy field accepted by connection writer", field, w.Code, err)
		}
	}
	s.initializeCPA()
	s.initializePoolMonitor()
	restored := readPoolV3Editor(t, s)
	rules := restored.AutomationPolicies["cpa"]
	if !restored.Enabled || !rules.AutoReloginEnabled || rules.CooldownMinutes != 3 || restored.InventoryPolicies["cpa"].IntervalMinutes != 2 ||
		strings.Join(rules.ExcludedPlanTypes, ",") != "free,plus" || s.publicCPASettings()["configured"] != true {
		t.Fatal("independent service and pool settings were not restored")
	}
}

func TestCPAMonitorDisabledCheckReportsDefiniteRejection(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	configureCPAMonitorFixture(t, s, "https://cpa.synthetic.invalid", false, nil)
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", cpaPoolCheck(s), s.token)
	var got struct {
		Outcome   string
		Uncertain bool
		Pipeline  poolPipelineStatus
	}
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Outcome != "failed" || got.Uncertain || got.Pipeline.CycleID != "" {
		t.Fatalf("disabled check appeared to have an unknown result: %d", w.Code)
	}
}

func TestCPAMonitorQueuesOnlyOwnedEligibleNonexcludedAuthorizations(t *testing.T) {
	s, m := newMonitorTestServer(t)
	m.SetCredentialStore(credentials.NewMemoryStore())
	ready, eligible := cpaRepairFixture(t, s, m, "cpa-monitor-ready")
	_, excluded := cpaRepairFixture(t, s, m, "cpa-monitor-excluded")
	excluded["id_token"].(map[string]any)["plan_type"] = "free"
	manual, ineligible := cpaRepairFixture(t, s, m, "cpa-monitor-manual")
	m.RecordAuthorization(manual.ID, false, "manual", nil)
	_, limited := cpaRepairFixture(t, s, m, "cpa-monitor-limited")
	limited["status_message"] = "429 quota_exceeded"
	// An old workspace with the same email must not suppress the matching file.
	wrong := map[string]any{"name": "other-workspace@example.invalid.json", "note": cpa.WorkspaceMarker(ready.Email, "old-workspace"), "type": "codex", "email": ready.Email, "status": "error", "status_message": "invalid_grant", "id_token": map[string]any{"chatgpt_account_id": "old-workspace"}}
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet {
			t.Error("monitor mutated CPA directly")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{wrong, eligible, excluded, ineligible, limited}})
	}))
	defer remote.Close()
	configureCPAMonitorFixture(t, s, remote.URL, true, []string{"free"})
	err := s.poolPipeline.Tick(t.Context())
	status := s.poolPipeline.Status()
	summary := status.RepairSummary
	if err != nil || summary.Checked != 5 || summary.Started != 1 || summary.ExcludedPlan != 1 || summary.Ineligible != 2 || calls.Load() != 2 {
		t.Fatal("wrong candidates", summary, err, calls.Load())
	}
	j, _ := m.Get(ready.ID)
	input, _ := m.InputCopy(ready.ID)
	if j.Status != jobs.StatusQueued || j.Automation.CycleID != status.CycleID || j.Automation.ChildID == "" || j.UploadTarget != jobs.UploadTargetCPA || !j.UploadAfterRelogin || len(j.AutoRepairPendingAccountIDs) > 0 || input["cpaRepairAccountId"] != "account-"+ready.ID {
		t.Fatal("CPA repair not isolated/frozen", j.Status, j.UploadTarget)
	}
	if err := s.poolPipeline.Tick(t.Context()); err != nil || s.poolPipeline.Status().CycleID != status.CycleID || calls.Load() != 2 {
		t.Fatal("queued repair was replayed", err)
	}
	w := frontendRequest(s, http.MethodGet, "/api/pool-monitor", nil, s.token)
	if strings.Contains(w.Body.String(), "private-key") || strings.Contains(w.Body.String(), ready.Email) || strings.Contains(w.Body.String(), "invalid_grant") {
		t.Fatal("private metadata exposed", w.Body.String())
	}
}

func TestCPAMonitorMatchesFilenameWhenCPAOmitsEmail(t *testing.T) {
	s, m := newMonitorTestServer(t)
	j, entry := cpaRepairFixture(t, s, m, "cpa-monitor-no-email")
	delete(entry, "email")
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{entry}})
	}))
	defer remote.Close()
	configureCPAMonitorFixture(t, s, remote.URL, true, nil)
	err := s.poolPipeline.Tick(t.Context())
	summary := s.poolPipeline.Status().RepairSummary
	if err != nil || summary.Started != 1 {
		t.Fatal("stable filename was not matched", summary, err, j.ID)
	}
}

func TestCPAMonitorConcurrentCheckRejectsConnectionChange(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	entered, released := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(released) }) }
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v0/management/auth-files":
			close(entered)
			<-released
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}})
		case "/v8/management/credentials":
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}, "page": 1, "page_size": 100, "total": 0, "has_more": false, "observed_at": time.Now().UTC()})
		default:
			t.Error("unexpected CPA request", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remote.Close()
	defer release()
	configureCPAMonitorFixture(t, s, remote.URL, true, nil)
	before := s.cpa.cpaStoredSettings
	check := cpaPoolCheck(s)
	result := make(chan error, 1)
	go func() { result <- s.poolPipeline.Tick(t.Context()) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("check did not start")
	}
	if w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", check, s.token); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"busy"`) {
		t.Fatal("parallel check admitted", w.Code)
	}
	update := map[string]any{"baseUrl": remote.URL, "revision": before.Revision, "priority": 16}
	w := frontendRequest(s, http.MethodPost, "/api/cpa/settings", update, s.token)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"SETTINGS_BUSY"`) || s.cpa.cpaStoredSettings != before {
		t.Fatal("in-flight check lost its original connection", w.Code)
	}
	release()
	if err := <-result; err != nil {
		t.Fatal("check did not settle", err)
	}
	w = frontendRequest(s, http.MethodPost, "/api/cpa/settings", update, s.token)
	if w.Code != http.StatusOK || s.cpa.Priority != 16 || s.cpa.Revision != before.Revision+1 {
		t.Fatal("connection could not be updated after the check settled", w.Code)
	}
}

func TestCPAMonitorSchedulerAndExplicitCheckStopOnClose(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		t.Run(map[bool]string{false: "explicit", true: "scheduled"}[scheduled], func(t *testing.T) {
			s, _ := newMonitorTestServer(t)
			entered := make(chan struct{})
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-r.Context().Done() }))
			defer remote.Close()
			defer s.Close()
			configureCPAMonitorFixture(t, s, remote.URL, true, nil)
			finished := make(chan struct{})
			if scheduled {
				s.StartMonitor(context.Background())
				close(finished)
			} else {
				check := cpaPoolCheck(s)
				go func() {
					defer close(finished)
					frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", check, s.token)
				}()
			}
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("monitor did not start")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := s.CloseContext(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case <-finished:
			case <-ctx.Done():
				t.Fatal("explicit request survived close")
			}
			s.StartMonitor(context.Background())
			if !s.cpaMonitor.closed || s.poolPipeline.Status().Active || s.poolPipeline.SchedulerRunning() || !errors.Is(s.poolPipeline.Tick(t.Context()), context.Canceled) {
				t.Fatal("closed monitor restarted")
			}
		})
	}
}

func TestCPAMonitorScheduleReportsRealDeadlineAndStopsOnDisable(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}, "page": 1, "page_size": 100, "total": 0, "has_more": false, "observed_at": time.Now().UTC()})
	}))
	defer remote.Close()
	configureCPAMonitorFixture(t, s, remote.URL, true, nil)
	if !s.poolPipeline.Status().NextInspectionAt.IsZero() {
		t.Fatal("deadline invented before scheduler")
	}
	s.StartMonitor(t.Context())
	deadline := time.Now().Add(3 * time.Second)
	for s.poolPipeline.Status().NextInspectionAt.IsZero() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	s.stopMonitor()
	next := s.poolPipeline.Status().NextInspectionAt
	if next.IsZero() || time.Until(next) > 2*time.Minute || time.Until(next) < time.Minute || calls.Load() != 2 {
		t.Fatal("scheduler not armed", next, calls.Load())
	}
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
	s.poolPipeline.now = func() time.Time { return next.Add(time.Minute) }
	if err := s.poolPipeline.Tick(t.Context()); err != nil || calls.Load() != 2 {
		t.Fatal("disabled scheduler started another check", err, calls.Load())
	}
}

func TestCPAMonitorPublicJobUsesCPAPolicyAndShowsPausedTransfer(t *testing.T) {
	s, m := newMonitorTestServer(t)
	j, _ := cpaRepairFixture(t, s, m, "cpa-public-policy")
	j.UploadTarget, j.LastOperationType = jobs.UploadTargetCPA, "automatic_relogin"
	j.PlanType = "free"
	configureCPAMonitorFixture(t, s, "https://cpa.synthetic.invalid", false, []string{"free"})
	if state := s.publicJob(j); state["autoRepairEligible"] != false || !strings.Contains(state["autoRepairEligibilityReason"].(string), "排除") {
		t.Fatal("CPA task eligibility ignored CPA rules", state["autoRepairEligibilityReason"])
	}
	configureCPAMonitorFixture(t, s, "https://cpa.synthetic.invalid", false, nil)
	j.AutoRepairSyncPaused = true
	if state := s.publicJob(j); state["autoRepairEligible"] != false || state["autoRepairSyncPaused"] != true || !strings.Contains(state["autoRepairEligibilityReason"].(string), "核实") {
		t.Fatal("paused transfer not visible", state["autoRepairEligibilityReason"])
	}
}
