package console

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

type transferPlanCalls struct {
	reads     atomic.Int32
	mutations atomic.Int32
}

func (c *transferPlanCalls) total() int32 {
	return c.reads.Load() + c.mutations.Load()
}

func transferPlanAccount(method, plan string) map[string]any {
	clientID := protocol.DefaultCodexClientID
	if method == "foreign" {
		clientID = "other-client"
	}
	return map[string]any{
		"id": 61, "name": "oauth---transfer@example.test", "platform": "openai", "type": "oauth", "status": "error",
		"credentials": map[string]any{"email": "transfer@example.test", "access_token": "synthetic-transfer-access", "refresh_token": "synthetic-transfer-refresh", "client_id": clientID, "chatgpt_account_id": "synthetic-workspace", "plan_type": plan},
		"extra":       map[string]any{"plan_type": plan},
	}
}

func transferPlanRemote(t *testing.T, mutationHook ...func(http.ResponseWriter, *http.Request) bool) (*httptest.Server, *transferPlanCalls) {
	t.Helper()
	calls := &transferPlanCalls{}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveActiveScopedAccount(w, r, 61) {
			calls.reads.Add(1)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		calls.mutations.Add(1)
		if len(mutationHook) > 0 && mutationHook[0](w, r) {
			return
		}
		writeScopedReceipt(w, "updated", 61)
	}))
	t.Cleanup(remote.Close)
	return remote, calls
}

func transferPlanJob(t *testing.T, srv *Server, manager *jobs.Manager, backend, method, cachedPlan, exportPlan string) *jobs.Job {
	t.Helper()
	job, err := manager.Submit(jobs.Spec{ID: "plan-transfer", Email: "transfer@example.test", Input: map[string]any{"authorizationMethod": method}})
	if err != nil {
		t.Fatal(err)
	}
	manager.Cancel(job.ID)
	writeMonitorOutputFixture(t, srv.cfg.OutputRoot, job.ID, []map[string]any{transferPlanAccount(method, cachedPlan)})
	manager.UpdateResult(job.ID, true, "new grant saved")
	manager.Emit(jobs.JobEvent{JobID: job.ID, Status: jobs.StatusSucceeded})
	manager.UpdateAutoRepair(job.ID, []int{61}, backend, "", false)
	writeMonitorOutputFixture(t, srv.cfg.OutputRoot, job.ID, []map[string]any{transferPlanAccount(method, exportPlan)})
	current, _ := manager.Get(job.ID)
	if current.PlanType != cachedPlan || !current.ResultSaved || current.Status != jobs.StatusSucceeded {
		t.Fatal("fixture did not retain the cached plan before fresh export inspection")
	}
	return current
}

func assertTransferPaused(t *testing.T, manager *jobs.Manager, job *jobs.Job, backend string) *jobs.Job {
	t.Helper()
	current, ok := manager.Get(job.ID)
	if !ok || current.Status != jobs.StatusSucceeded || !current.ResultSaved || current.AutoRepairSkippedReason == "" || current.AutoRepairLastSuccessAt != nil || current.AutoRepairBackend != backend || !reflect.DeepEqual(current.AutoRepairPendingAccountIDs, []int{61}) {
		t.Fatalf("policy pause discarded authorization/targets or reported completion: %+v", jobs.SanitizeJobForPublic(current))
	}
	return current
}

func TestManualUploadFreePlanRemainsAvailableWhileAutomaticTransferExcluded(t *testing.T) {
	for _, method := range []string{"chatgpt", "foreign"} {
		t.Run(method, func(t *testing.T) {
			srv, manager := newMonitorTestServer(t)
			remote, calls := transferPlanRemote(t)
			publishSub2RepairPlans(t, srv, remote.URL, "free")
			job, err := manager.Submit(jobs.Spec{ID: "plan-upload", Email: "transfer@example.test", ImportOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			writeMonitorOutputFixture(t, srv.cfg.OutputRoot, job.ID, []map[string]any{transferPlanAccount(method, "free")})
			manager.UpdateResult(job.ID, true, "")
			manager.Emit(jobs.JobEvent{JobID: job.ID, Status: jobs.StatusSucceeded})
			response := postWithUploadRevision(srv, "/api/sub2api/upload", map[string]any{
				"ids": []string{job.ID}, "config": map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []int{7}},
			}, sub2TestHeader, "1")
			if method == "foreign" {
				if response.Code < 400 || calls.total() != 0 {
					t.Fatal("unsafe import reached restricted endpoint", response.Code, response.Body.String())
				}
				return
			}
			if response.Code != http.StatusOK || calls.mutations.Load() != 1 {
				t.Fatalf("automatic exclusion blocked an explicit upload: HTTP=%d mutations=%d", response.Code, calls.mutations.Load())
			}
			if strings.Contains(response.Body.String(), "synthetic-transfer") || strings.Contains(response.Body.String(), fixtureScopedKey) {
				t.Fatal("manual upload response leaked fixture credentials")
			}
		})
	}
}

func TestPausedManualUploadAcknowledgesConfirmedTargetsAndPreservesManualActions(t *testing.T) {
	for _, method := range []string{"chatgpt", "foreign"} {
		t.Run(method, func(t *testing.T) {
			srv, manager := newMonitorTestServer(t)
			remote, calls := transferPlanRemote(t)
			cfg := sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey}
			backend := sub2api.RepairBackendIdentity(cfg)
			job := transferPlanJob(t, srv, manager, backend, "chatgpt", "free", "free")
			if method == "foreign" {
				writeMonitorOutputFixture(t, srv.cfg.OutputRoot, job.ID, []map[string]any{transferPlanAccount(method, "free")})
			}
			publishSub2RepairPlans(t, srv, remote.URL, "free")
			if _, err := manager.PauseAutoRepairTransfer(job, "historical plan pause"); err != nil {
				t.Fatal(err)
			}
			paused := assertTransferPaused(t, manager, job, backend)
			public := srv.publicJob(paused)
			reason, _ := public["autoRepairEligibilityReason"].(string)
			if public["autoRepairEligible"] != false || !strings.Contains(reason, "套餐") || public["canForceRelogin"] != true || public["canDownload"] != true {
				t.Fatal("plan exclusion hid manual actions or advertised automatic eligibility")
			}
			response := postWithUploadRevision(srv, "/api/sub2api/upload", map[string]any{
				"ids": []string{job.ID}, "config": map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []int{7}},
			}, sub2TestHeader, "1")
			if method == "foreign" {
				if response.Code < 400 || calls.total() != 0 {
					t.Fatal("restricted import accepted foreign grant")
				}
				assertTransferPaused(t, manager, job, backend)
				return
			}
			if response.Code != http.StatusOK || calls.mutations.Load() != 1 {
				t.Fatalf("manual import did not finish: HTTP=%d mutations=%d", response.Code, calls.mutations.Load())
			}
			completed, _ := manager.Get(job.ID)
			if !completed.ResultSaved || completed.Status != jobs.StatusSucceeded || completed.AuthorizationMethod != method || completed.AutoRepairSkippedReason != "" || len(completed.AutoRepairPendingAccountIDs) != 0 || completed.AutoRepairBackend != "" || completed.AutoRepairLastSuccessAt == nil {
				t.Fatal("confirmed manual sync did not acknowledge the paused transfer")
			}
			if count := srv.monitorHooks(cfg).PausedPending(t.Context()); count != 0 || calls.total() != 2 {
				t.Fatal("confirmed ID still pending", count)
			}
		})
	}
}

func TestManualRepairRequiresOwnUpdatedReceipt(t *testing.T) {
	for _, scenario := range []string{"updated", "crossed", "created", "later-failure"} {
		t.Run(scenario, func(t *testing.T) {
			srv, manager := newMonitorTestServer(t)
			var posts atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if serveActiveScopedAccount(w, r, 61) || serveActiveScopedAccount(w, r, 62) {
					return
				}
				var body struct{ Name string }
				if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint || json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Error("unexpected manual upload request")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				posts.Add(1)
				switch body.Name {
				case "transfer@example.test":
					switch scenario {
					case "crossed":
						writeScopedReceipt(w, "updated", 62)
					case "created":
						writeScopedReceipt(w, "created", 61)
					default:
						writeScopedReceipt(w, "updated", 61)
					}
				case "other@example.test":
					switch scenario {
					case "crossed":
						writeScopedReceipt(w, "updated", 61)
					case "later-failure":
						w.WriteHeader(http.StatusForbidden)
					default:
						writeScopedReceipt(w, "updated", 62)
					}
				default:
					t.Error("unknown grant")
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer remote.Close()
			cfg := sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey}
			backend := sub2api.RepairBackendIdentity(cfg)
			job := transferPlanJob(t, srv, manager, backend, "chatgpt", "plus", "plus")
			if _, err := manager.PauseAutoRepairTransfer(job, "synthetic pause"); err != nil {
				t.Fatal(err)
			}
			other, err := manager.Submit(jobs.Spec{ID: "other-transfer", Email: "other@example.test"})
			if err != nil {
				t.Fatal(err)
			}
			manager.Cancel(other.ID)
			account := transferPlanAccount("chatgpt", "plus")
			creds := account["credentials"].(map[string]any)
			creds["email"], creds["chatgpt_account_id"] = other.Email, "other-workspace"
			creds["access_token"], creds["refresh_token"] = "synthetic-other-access", "synthetic-other-refresh"
			writeMonitorOutputFixture(t, srv.cfg.OutputRoot, other.ID, []map[string]any{account})
			manager.UpdateResult(other.ID, true, "synthetic grant")
			manager.Emit(jobs.JobEvent{JobID: other.ID, Status: jobs.StatusSucceeded})

			config := map[string]any{"baseUrl": cfg.BaseURL, "adminApiKey": cfg.APIKey}
			saveSub2UploadSettings(t, srv.integrationSettings, 0, config)
			post := func(ids ...string) *httptest.ResponseRecorder {
				return postWithUploadRevision(srv, "/api/sub2api/upload", map[string]any{
					"ids": ids, "config": config,
				}, sub2TestHeader, "1")
			}
			if invalid := post(job.ID, job.ID, other.ID); invalid.Code != http.StatusBadRequest || posts.Load() != 0 {
				t.Fatal("duplicate confirmation reached the remote", invalid.Code, posts.Load())
			}
			assertTransferPaused(t, manager, job, backend)
			response := post(job.ID, other.ID)
			want := http.StatusOK
			if scenario == "later-failure" {
				want = http.StatusBadGateway
			}
			if response.Code != want || posts.Load() != 2 || strings.Contains(response.Body.String(), "@example.test") {
				t.Fatal("unexpected batch response, disclosure or duplicate write", response.Code, posts.Load())
			}
			if scenario != "updated" {
				assertTransferPaused(t, manager, job, backend)
			} else if current, _ := manager.Get(job.ID); len(current.AutoRepairPendingAccountIDs) != 0 || current.AutoRepairLastSuccessAt == nil {
				t.Fatal("the matching update did not settle its repair")
			}
		})
	}
}

func TestManualUploadDoesNotClearUnconfirmedOrUnrelatedPausedTransfers(t *testing.T) {
	for _, scenario := range []string{"other-backend", "other-key", "address-only", "address-digest", "incomplete-ids", "no-confirmed-ids", "stale-snapshot", "new-operation", "rejected", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			srv, manager := newMonitorTestServer(t)
			var job *jobs.Job
			var backend string
			remote, calls := transferPlanRemote(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch scenario {
				case "rejected":
					w.WriteHeader(http.StatusBadRequest)
					return true
				case "unknown":
					w.WriteHeader(http.StatusServiceUnavailable)
					return true
				case "stale-snapshot":
					manager.UpdateAutoRepair(job.ID, []int{62}, backend, "", false)
					newer, _ := manager.Get(job.ID)
					if _, err := manager.PauseAutoRepairTransfer(newer, "newer plan pause"); err != nil {
						t.Error(err)
					}
				case "new-operation":
					// The scheduler is not started: queue only a synthetic newer
					// user intent while the older upload mutation is in flight.
					// Drain the body so net/http can observe the client closing
					// the connection while this handler is waiting for cancellation.
					if _, err := io.Copy(io.Discard, r.Body); err != nil {
						t.Error(err)
					}
					if _, err := manager.QueueOperation(job.ID, "relogin", nil); err != nil {
						t.Error(err)
					}
					// Wait for the lease cancellation before returning so this
					// test deterministically retains the unconfirmed outcome.
					select {
					case <-r.Context().Done():
					case <-time.After(2 * time.Second):
						t.Error("new account operation did not cancel the in-flight upload")
					}
					return true
				}
				return false
			})
			cfg := sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey}
			backend = sub2api.RepairBackendIdentity(cfg)
			switch scenario {
			case "other-backend":
				backend = sub2api.RepairBackendIdentity(sub2api.Config{BaseURL: "https://other-backend.example.test", APIKey: fixtureScopedKey})
			case "other-key":
				backend = sub2api.RepairBackendIdentity(sub2api.Config{BaseURL: remote.URL, APIKey: rotatedScopedKey})
			case "address-only":
				backend = remote.URL
			case "address-digest":
				backend = sub2api.BackendIdentity(remote.URL)
			}
			job = transferPlanJob(t, srv, manager, backend, "chatgpt", "free", "free")
			pending := []int{61}
			if scenario == "incomplete-ids" {
				pending = []int{61, 62}
				manager.UpdateAutoRepair(job.ID, pending, backend, "", false)
				job, _ = manager.Get(job.ID)
			}
			paused, err := manager.PauseAutoRepairTransfer(job, "free plan pause")
			if err != nil {
				t.Fatal(err)
			}
			if counted := srv.monitorHooks(cfg).PausedPending(t.Context()); (counted == 1) != (backend == sub2api.RepairBackendIdentity(cfg)) {
				t.Fatal("pending transfer count used another connection")
			}
			if scenario == "no-confirmed-ids" {
				if err := srv.finishManualRepairTransfers([]*jobs.Job{paused}, nil); err != nil {
					t.Fatal(err)
				}
				current := assertTransferPaused(t, manager, job, backend)
				if current.AutoRepairSkippedReason != paused.AutoRepairSkippedReason || calls.total() != 0 {
					t.Fatal("aggregate success without confirmed IDs acknowledged the pause")
				}
				return
			}
			config := map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey}
			body := map[string]any{"ids": []string{job.ID}, "config": config}
			saveSub2UploadSettings(t, srv.integrationSettings, 0, config)
			response := postWithUploadRevision(srv, "/api/sub2api/upload", body, sub2TestHeader, "1")
			wantStatus := http.StatusOK
			if scenario == "rejected" || scenario == "unknown" || scenario == "new-operation" {
				wantStatus = http.StatusBadGateway
			}
			if response.Code != wantStatus || calls.mutations.Load() != 1 {
				t.Fatalf("fixture did not reach expected manual result: HTTP=%d mutations=%d", response.Code, calls.mutations.Load())
			}
			wantReason := paused.AutoRepairSkippedReason
			if scenario == "stale-snapshot" {
				pending, wantReason = []int{62}, "newer plan pause"
			}
			current, _ := manager.Get(job.ID)
			if scenario == "new-operation" {
				var result struct {
					Outcome   string
					Uncertain bool
					Result    struct{ Success, Updated, Unknown float64 }
				}
				if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if result.Outcome != "unknown" || !result.Uncertain || result.Result.Updated != 0 || result.Result.Success != 0 || result.Result.Unknown != 1 {
					t.Fatal("canceled mutation lost confirmed progress or unconfirmed outcome", response.Body.String())
				}
				if current.Status != jobs.StatusQueued || current.Operation != "relogin" || current.AutoRepairLastSuccessAt != nil || !current.ResultSaved || manager.QueuePosition(job.ID) <= 0 {
					t.Fatal("old upload acknowledgement overwrote the queued newer operation")
				}
				return
			}
			if !current.ResultSaved || current.AutoRepairBackend != backend || !reflect.DeepEqual(current.AutoRepairPendingAccountIDs, pending) || current.AutoRepairSkippedReason != wantReason || current.AutoRepairLastSuccessAt != nil {
				t.Fatal("manual result cleared an unrelated, unconfirmed, or superseded repair intent")
			}
		})
	}
}

func TestManualUploadAcknowledgementDiskFailureRetainsPauseAndReportsPartial(t *testing.T) {
	srv, manager := newMonitorTestServer(t)
	metadata := filepath.Join(srv.cfg.OutputRoot, "job-meta.json")
	backup := filepath.Join(srv.cfg.OutputRoot, "job-meta-before-upload.json")
	var injected atomic.Bool
	remote, calls := transferPlanRemote(t, func(_ http.ResponseWriter, r *http.Request) bool {
		if injected.CompareAndSwap(false, true) {
			if err := os.Rename(metadata, backup); err != nil {
				t.Error(err)
				return false
			}
			if err := os.Mkdir(metadata, 0700); err != nil {
				t.Error(err)
			}
		}
		return false
	})
	t.Cleanup(func() {
		if injected.Load() {
			if info, err := os.Lstat(metadata); err == nil && info.IsDir() {
				_ = os.Remove(metadata)
			}
			if _, err := os.Stat(backup); err == nil {
				_ = os.Rename(backup, metadata)
			}
		}
	})
	backend := sub2api.RepairBackendIdentity(sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey})
	job := transferPlanJob(t, srv, manager, backend, "chatgpt", "free", "free")
	paused, err := manager.PauseAutoRepairTransfer(job, "free plan pause")
	if err != nil {
		t.Fatal(err)
	}
	config := map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey}
	saveSub2UploadSettings(t, srv.integrationSettings, 0, config)
	response := postWithUploadRevision(srv, "/api/sub2api/upload", map[string]any{
		"ids": []string{job.ID}, "config": config,
	}, sub2TestHeader, "1")
	var result map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !injected.Load() || response.Code != http.StatusBadGateway || result["outcome"] != "partial" || !strings.Contains(response.Body.String(), "无需重新授权") || calls.mutations.Load() != 1 {
		t.Fatalf("failed local acknowledgement misreported remote completion: HTTP=%d mutations=%d", response.Code, calls.mutations.Load())
	}
	current := assertTransferPaused(t, manager, job, backend)
	if current.AutoRepairSkippedReason != paused.AutoRepairSkippedReason {
		t.Fatal("failed metadata write erased the retained pause reason")
	}
}
