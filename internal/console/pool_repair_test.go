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
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

func configurePoolRepairFixture(t *testing.T, s *Server, base, target string) poolPipelineConfiguration {
	t.Helper()
	connectSharedMonitors(t, s, base, base)
	body := pipelinePoolPolicyBody(t, s, target, true)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.AutoReloginEnabled, automation.ReloginFirst, automation.CooldownMinutes = true, true, 0
	automation.ExcludedPlanTypes = []string{"free"}
	body["automationPolicy"] = automation
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.Enabled, policy.CleanupEnabled = false, false
	body["inventoryPolicy"] = policy
	applyUnifiedPool(t, s, body)
	configuration, err := s.pipelineConfiguration(t.Context())
	if err != nil || configuration.Version != 3 || !configuration.AutoReloginEnabled {
		t.Fatal("repair policy unavailable", err)
	}
	return configuration
}

func poolRepairRef(configuration poolPipelineConfiguration, id string) jobs.AutomationRef {
	return jobs.AutomationRef{CycleID: "pool-repair-fixture-cycle", ChildID: id, Purpose: jobs.AutomaticPurposeRepair401,
		PolicyRevision: configuration.Revision, Target: configuration.Target, ConfigRevision: configuration.ConfigRevision}
}

func TestPoolRepairPlanReadsOnlyVerifiedCPA401Accounts(t *testing.T) {
	s, manager := sharedMonitorFixture(t)
	ready, eligible := cpaRepairFixture(t, s, manager, "pool-repair-ready")
	_, free := cpaRepairFixture(t, s, manager, "pool-repair-free")
	free["id_token"].(map[string]any)["plan_type"] = "free"
	manual, interactive := cpaRepairFixture(t, s, manager, "pool-repair-manual")
	manager.RecordAuthorization(manual.ID, false, "manual", nil)
	_, quota := cpaRepairFixture(t, s, manager, "pool-repair-quota")
	quota["status_message"] = "429 quota_exceeded"
	wrong := map[string]any{"name": "other-workspace@example.invalid.json", "note": cpa.WorkspaceMarker(ready.Email, "old-workspace"), "type": "codex", "email": ready.Email,
		"status": "error", "status_message": "invalid_grant", "id_token": map[string]any{"chatgpt_account_id": "old-workspace"}}
	credentialEmail := "pure-credential@example.test"
	credential := map[string]any{"name": authmaterial.EmailFilename(credentialEmail), "note": cpa.WorkspaceMarker(credentialEmail, "credential-workspace"),
		"type": "codex", "email": credentialEmail, "status": "error", "status_message": "401 unauthorized"}
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v0/management/auth-files" {
			t.Errorf("unexpected discovery request: %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{wrong, eligible, free, interactive, quota, credential}})
	}))
	defer remote.Close()
	configuration := configurePoolRepairFixture(t, s, remote.URL, "cpa")
	before, _ := manager.Get(ready.ID)
	plan, err := s.planPoolRepairs(t.Context(), configuration)
	if err != nil || plan.Capability != poolRepairCapabilityCPA || len(plan.Candidates) != 1 || plan.Candidates[0].JobID != ready.ID || calls.Load() != 1 {
		t.Fatal("wrong discovery result", plan, err, calls.Load())
	}
	if plan.Summary != (cpaMonitorSummary{Checked: 6, Missing: 1, ExcludedPlan: 1, Ineligible: 2}) {
		t.Fatal("read-only discovery lost the original exclusion counts", plan.Summary)
	}
	after, _ := manager.Get(ready.ID)
	if after.Status != before.Status || !after.LastOperationAt.Equal(before.LastOperationAt) || after.AutoRepairLastAttemptAt != nil || after.Automation.ChildID != "" {
		t.Fatal("read-only plan admitted a repair")
	}
	if _, err := os.Stat(filepath.Join(s.cfg.OutputRoot, "pool-children-v1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("planning created an admission journal", err)
	}
	if _, ok := manager.FindByEmail(credentialEmail); ok {
		t.Fatal("pure credential became a login account")
	}
	encoded, _ := json.Marshal(plan)
	for _, private := range []string{ready.Email, eligible["name"].(string), "account-" + ready.ID, "shared-cpa-test-key", "cpa-private", "synthetic-password", "invalid_grant"} {
		if strings.Contains(string(encoded), private) {
			t.Fatal("candidate journal exposes private discovery material")
		}
	}
	configuration.AutoReloginEnabled = false
	disabled, err := s.planPoolRepairs(t.Context(), configuration)
	if err != nil || disabled.Capability != poolRepairCapabilityDisabled || len(disabled.Candidates) != 0 || calls.Load() != 1 {
		t.Fatal("independent relogin switch caused a management request", err)
	}
}

func TestPoolRepairDispatchRevalidatesAndReplaysOnlyReceipt(t *testing.T) {
	s, manager := sharedMonitorFixture(t)
	job, entry := cpaRepairFixture(t, s, manager, "pool-repair-dispatch")
	// Historical listings can omit email; a verified filename and marker are
	// still sufficient only when the current local workspace also matches.
	delete(entry, "email")
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{entry}})
	}))
	defer remote.Close()
	configuration := configurePoolRepairFixture(t, s, remote.URL, "cpa")
	plan, err := s.planPoolRepairs(t.Context(), configuration)
	if err != nil || len(plan.Candidates) != 1 {
		t.Fatal("candidate unavailable", err)
	}
	ref := poolRepairRef(configuration, "pool-repair-dispatch-child")
	var guards atomic.Int32
	manager.SetAutomaticChildGuard(func(ctx context.Context, got jobs.AutomationRef) (func(), error) {
		guards.Add(1)
		if got != ref {
			return nil, errors.New("unexpected parent intent")
		}
		return func() {}, nil
	})
	state, err := s.dispatchPoolRepair(t.Context(), configuration, plan.Candidates[0], ref)
	if err != nil || !state.Admitted || !state.PersistenceConfirmed || state.Settled || calls.Load() != 2 || guards.Load() != 1 {
		t.Fatal("verified child was not admitted", state, err, calls.Load(), guards.Load())
	}
	queued, _ := manager.Get(job.ID)
	input, _ := manager.InputCopy(job.ID)
	if queued.Status != jobs.StatusQueued || queued.Automation != ref || !queued.UploadAfterRelogin || queued.UploadTarget != jobs.UploadTargetCPA ||
		input["cpaRepairAccountId"] != "account-"+job.ID || input["cpaRepairFilename"] != entry["name"] || len(queued.AutoRepairPendingAccountIDs) != 0 {
		t.Fatal("repair lost frozen identity or parent binding")
	}
	replay, err := s.dispatchPoolRepair(t.Context(), configuration, plan.Candidates[0], ref)
	if err != nil || replay.Ref != state.Ref || replay.JobID != state.JobID || !replay.OperationAt.Equal(state.OperationAt) ||
		replay.OAuthResultID != state.OAuthResultID || !replay.Admitted || calls.Load() != 2 || guards.Load() != 1 {
		t.Fatal("replay performed another discovery or admission", replay, err, calls.Load(), guards.Load())
	}
	other := plan.Candidates[0]
	other.JobID = "another-local-account"
	conflict, err := s.dispatchPoolRepair(t.Context(), configuration, other, ref)
	if !errors.Is(err, jobs.ErrAutomaticChildChanged) || definiteRepairRefusal(err) || conflict != (jobs.AutomaticChildState{}) ||
		calls.Load() != 2 || guards.Load() != 1 {
		t.Fatal("an existing child for a different account was classified as a local refusal", err)
	}
}

func TestPoolRepairDispatchRejectsChangedRemoteAndLocalEvidence(t *testing.T) {
	for _, scenario := range []string{"healthy", "workspace", "excluded", "removed", "manual-operation", "operation-at-admission", "connection", "policy", "guard"} {
		t.Run(scenario, func(t *testing.T) {
			s, manager := sharedMonitorFixture(t)
			job, entry := cpaRepairFixture(t, s, manager, "pool-repair-changed")
			var changed atomic.Bool
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				current := make(map[string]any, len(entry))
				for key, value := range entry {
					current[key] = value
				}
				if changed.Load() {
					switch scenario {
					case "healthy":
						current["status"], current["status_message"] = "active", ""
					case "workspace":
						current["id_token"] = map[string]any{"chatgpt_account_id": "another-workspace", "plan_type": "plus"}
					case "excluded":
						current["id_token"] = map[string]any{"chatgpt_account_id": "account-" + job.ID, "plan_type": "free"}
					case "removed":
						_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}})
						return
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{current}})
			}))
			defer remote.Close()
			configuration := configurePoolRepairFixture(t, s, remote.URL, "cpa")
			plan, err := s.planPoolRepairs(t.Context(), configuration)
			if err != nil || len(plan.Candidates) != 1 {
				t.Fatal("candidate unavailable", err)
			}
			manualOperation := func() {
				if _, err := manager.QueueOperation(job.ID, "relogin", nil); err != nil {
					t.Fatal("manual operation fixture", err)
				}
				manager.Cancel(job.ID)
			}
			manager.SetAutomaticChildGuard(func(ctx context.Context, ref jobs.AutomationRef) (func(), error) {
				if scenario == "guard" {
					return nil, errors.New("parent intent unavailable")
				}
				if scenario == "operation-at-admission" {
					manualOperation()
				}
				return func() {}, nil
			})
			changed.Store(true)
			switch scenario {
			case "manual-operation":
				manualOperation()
			case "connection":
				w := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
					"baseUrl": remote.URL, "adminApiKey": "new-private-management-key", "revision": s.publicCPASettings()["revision"],
				}, s.token)
				if w.Code != http.StatusOK {
					t.Fatal("connection replacement fixture", w.Code, w.Body)
				}
			case "policy":
				body := pipelinePoolPolicyBody(t, s, "cpa", true)
				automation := body["automationPolicy"].(poolAutomationPolicy)
				automation.AutoReloginEnabled = false
				body["automationPolicy"] = automation
				applyUnifiedPool(t, s, body)
			}
			state, err := s.dispatchPoolRepair(t.Context(), configuration, plan.Candidates[0], poolRepairRef(configuration, "pool-repair-changed-child"))
			if !errors.Is(err, errPoolRepairNotAdmitted) || state.Admitted {
				t.Fatal("stale evidence admitted or reported unknown", state, err)
			}
			current, _ := manager.Get(job.ID)
			if current.Status == jobs.StatusQueued || current.AutoRepairLastAttemptAt != nil || current.Automation.ChildID != "" {
				t.Fatal("stale plan queued automatic authentication")
			}
		})
	}
}

func TestPoolRepairScopedSub2ReadsEvidenceWithoutLoginOrWrite(t *testing.T) {
	s, manager := sharedMonitorFixture(t)
	job, _ := cpaRepairFixture(t, s, manager, "pool-repair-sub2")
	var requests, guards atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet {
			t.Error("evidence check attempted a mutation")
		}
		writeScopedList(w, map[string]any{"id": 7, "platform": "openai", "type": "oauth", "status": "error", "name": job.Email, "group_ids": []int{7}, "credentials": map[string]any{"model_mapping": map[string]any{}}})
	}))
	defer remote.Close()
	configuration := configurePoolRepairFixture(t, s, remote.URL, "sub2api")
	manager.SetAutomaticChildGuard(func(context.Context, jobs.AutomationRef) (func(), error) {
		guards.Add(1)
		return func() {}, nil
	})
	before, _ := manager.Get(job.ID)
	plan, err := s.planPoolRepairs(t.Context(), configuration)
	if err != nil || plan.Capability != poolRepairCapabilitySub2 || len(plan.Candidates) != 0 || plan.Summary.Ineligible != 1 {
		t.Fatal("scoped capability was overstated", plan, err)
	}
	_, err = s.dispatchPoolRepair(t.Context(), configuration, poolRepairCandidate{JobID: job.ID, RemoteID: "forged", Identity: "forged", CandidateRevision: "forged"}, poolRepairRef(configuration, "pool-repair-sub2-child"))
	if !errors.Is(err, errPoolRepairNotAdmitted) || requests.Load() == 0 || guards.Load() != 0 {
		t.Fatal("scoped inspection admitted a login", err, requests.Load(), guards.Load())
	}
	after, _ := manager.Get(job.ID)
	if after.Status != before.Status || after.Attempts != before.Attempts || !after.LastOperationAt.Equal(before.LastOperationAt) || after.AutoRepairLastAttemptAt != nil {
		t.Fatal("unsupported repair changed the local authorization")
	}
}
