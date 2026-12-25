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
	"time"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
)

func poolSub2RepairFixture(t *testing.T, s *Server, manager *jobs.Manager, id string, remoteID int) (*jobs.Job, map[string]any) {
	t.Helper()
	job, _ := cpaRepairFixture(t, s, manager, id)
	path := filepath.Join(s.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	creds := doc["accounts"].([]any)[0].(map[string]any)["credentials"].(map[string]any)
	creds["chatgpt_user_id"], creds["plan_type"] = "member-"+id, "plus"
	data, _ = json.Marshal(doc)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return job, map[string]any{"id": remoteID, "name": "untrusted display name", "platform": "openai", "type": "oauth",
		"status": "error", "error_message": "Token revoked (401): synthetic", "group_ids": []int{7}, "updated_at": "2026-12-01T00:00:00Z",
		"credentials": map[string]any{"email": job.Email, "client_id": protocol.DefaultCodexClientID,
			"chatgpt_user_id": "member-" + id, "chatgpt_account_id": "account-" + id, "plan_type": "plus"}}
}

func TestPoolSub2RepairUsesSavedConnectionAfterKeyRotation(t *testing.T) {
	s, manager := sharedMonitorFixture(t)
	job, row := poolSub2RepairFixture(t, s, manager, "sub2-rotated", 61)
	rotated := "adm_sc_" + strings.Repeat("b", 24) + "_" + strings.Repeat("c", 64)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != rotated {
			t.Error("repair used superseded connection")
		}
		if r.URL.Path == "/api/v1/admin/accounts" {
			writeScopedList(w, row)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": row})
	}))
	defer remote.Close()
	configurePoolRepairFixture(t, s, remote.URL, "sub2api")
	response := frontendRequest(s, http.MethodPut, "/api/integration-settings/sub2api", map[string]any{
		"revision": 1, "config": map[string]any{"baseUrl": remote.URL, "adminApiKey": rotated, "groupIds": []int{7}},
	}, "test")
	if response.Code != http.StatusOK {
		t.Fatal("rotation rejected", response.Code)
	}
	configuration, err := s.pipelineConfiguration(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	plan, err := s.planPoolRepairs(t.Context(), configuration)
	if err != nil || len(plan.Candidates) != 1 {
		t.Fatal("rotated connection did not discover candidate", plan, err)
	}
	ref := poolRepairRef(configuration, "sub2-rotated-child")
	manager.SetAutomaticChildGuard(func(context.Context, jobs.AutomationRef) (func(), error) { return func() {}, nil })
	var logins atomic.Int32
	manager.SetRunner(application.ReloginUploadRunner(manager, func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
		logins.Add(1)
		return errors.New("synthetic login rejected before authorization")
	}, func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
		t.Error("failed login reached upload")
		return errors.New("unexpected upload")
	}))
	state, err := s.dispatchPoolRepair(t.Context(), configuration, plan.Candidates[0], ref)
	if err != nil || !state.Admitted {
		t.Fatal("rotated child not admitted", state, err)
	}
	manager.Start()
	waitConsoleState(t, manager, job.ID, func(j *jobs.Job) bool {
		return j.OperationStatus == "failed" && len(j.AutoRepairPendingAccountIDs) == 0
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		state, err = manager.AutomaticChild(t.Context(), ref)
		if err == nil && state.Settled {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if logins.Load() != 1 || err != nil || !state.ExecutionDone || !state.Settled || state.AuthorizationSaved || state.UploadStatus != "skipped" {
		t.Fatal("fresh connection was blocked by stale policy or failed login never settled", logins.Load(), state, err)
	}
}

func TestPoolSub2RepairPlanAndIdempotentDispatch(t *testing.T) {
	s, manager := sharedMonitorFixture(t)
	job, row := poolSub2RepairFixture(t, s, manager, "sub2-full-mode", 41)
	var reads atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Method != http.MethodGet {
			t.Error("discovery wrote remotely")
		}
		if r.URL.Path == "/api/v1/admin/accounts" {
			writeScopedList(w, row)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": row})
	}))
	defer remote.Close()
	configuration := configurePoolRepairFixture(t, s, remote.URL, "sub2api")
	plan, err := s.planPoolRepairs(t.Context(), configuration)
	if err != nil || len(plan.Candidates) != 1 || plan.Candidates[0].JobID != job.ID || plan.Capability != poolRepairCapabilitySub2 {
		t.Fatal("full-access 401 did not produce one candidate", plan, err)
	}
	before, _ := manager.Get(job.ID)
	if before.Status == jobs.StatusQueued || before.AutoRepairLastAttemptAt != nil {
		t.Fatal("discovery admitted a login")
	}
	encoded, _ := json.Marshal(plan)
	for _, secret := range []string{job.Email, "member-", "account-", fixtureScopedKey, "Token revoked"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatal("public candidate contains discovery details")
		}
	}
	ref := poolRepairRef(configuration, "sub2-full-child")
	manager.SetAutomaticChildGuard(func(_ context.Context, got jobs.AutomationRef) (func(), error) {
		if got != ref {
			return nil, errors.New("wrong child")
		}
		return func() {}, nil
	})
	state, err := s.dispatchPoolRepair(t.Context(), configuration, plan.Candidates[0], ref)
	if err != nil || !state.Admitted || !state.PersistenceConfirmed {
		t.Fatal("dispatch failed", state, err)
	}
	queued, _ := manager.Get(job.ID)
	input, _ := manager.InputCopy(job.ID)
	if queued.UploadTarget != jobs.UploadTargetSub2API || !queued.UploadAfterRelogin || len(queued.AutoRepairPendingAccountIDs) != 1 ||
		queued.AutoRepairPendingAccountIDs[0] != 41 || input["sub2RepairID"] != 41 || input["sub2RepairIdentity"] != plan.Candidates[0].Identity {
		t.Fatal("child lost original ID and identity binding")
	}
	count := reads.Load()
	if _, err := s.dispatchPoolRepair(t.Context(), configuration, plan.Candidates[0], ref); err != nil || reads.Load() != count {
		t.Fatal("replay did not use the original child receipt", err)
	}
}

func TestPoolSub2RepairRejectsChangedEvidenceAndIndependentSwitch(t *testing.T) {
	for _, change := range []string{"identity", "version", "status", "plan", "policy"} {
		t.Run(change, func(t *testing.T) {
			s, manager := sharedMonitorFixture(t)
			job, row := poolSub2RepairFixture(t, s, manager, "sub2-changed", 51)
			var changed atomic.Bool
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, _ := json.Marshal(row)
				var current map[string]any
				_ = json.Unmarshal(data, &current)
				if changed.Load() {
					switch change {
					case "identity":
						current["credentials"].(map[string]any)["chatgpt_user_id"] = "another-member"
					case "version":
						current["updated_at"] = "2026-12-02T00:00:00Z"
					case "status":
						current["status"], current["error_message"] = "active", ""
					case "plan":
						current["credentials"].(map[string]any)["plan_type"] = "free"
					}
				}
				if r.Method != http.MethodGet {
					t.Error("invalid candidate wrote remotely")
				}
				if r.URL.Path == "/api/v1/admin/accounts" {
					writeScopedList(w, current)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": current})
			}))
			defer remote.Close()
			configuration := configurePoolRepairFixture(t, s, remote.URL, "sub2api")
			plan, err := s.planPoolRepairs(t.Context(), configuration)
			if err != nil || len(plan.Candidates) != 1 {
				t.Fatal("missing candidate", plan, err)
			}
			changed.Store(true)
			if change == "policy" {
				body := pipelinePoolPolicyBody(t, s, "sub2api", true)
				a := body["automationPolicy"].(poolAutomationPolicy)
				a.AutoReloginEnabled = false
				body["automationPolicy"] = a
				applyUnifiedPool(t, s, body)
			}
			_, err = s.dispatchPoolRepair(t.Context(), configuration, plan.Candidates[0], poolRepairRef(configuration, "sub2-changed-child"))
			if !errors.Is(err, errPoolRepairNotAdmitted) {
				t.Fatal("stale evidence admitted", err)
			}
			current, _ := manager.Get(job.ID)
			if current.Status == jobs.StatusQueued || current.AutoRepairLastAttemptAt != nil {
				t.Fatal("stale discovery altered account")
			}
		})
	}
}
