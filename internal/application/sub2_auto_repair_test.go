package application

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
	"tosub2-go-port/internal/transport"
)

func sub2RepairTestGrant(email, version string) map[string]any {
	return map[string]any{"type": "oauth", "platform": "openai", "credentials": map[string]any{
		"email": email, "client_id": protocol.DefaultCodexClientID, "plan_type": "plus",
		"chatgpt_user_id": "synthetic-user", "chatgpt_account_id": "synthetic-workspace",
		"access_token": version + "-private-access", "refresh_token": version + "-private-refresh", "expires_at": "2099-01-01T00:00:00Z",
	}}
}

func sub2RepairTestRow(email string) map[string]any {
	row := sub2RepairTestGrant(email, "old")
	creds := row["credentials"].(map[string]any)
	delete(creds, "access_token")
	delete(creds, "refresh_token")
	row["id"], row["group_ids"], row["schedulable"] = 41, []int{7}, false
	row["status"], row["error_message"], row["updated_at"] = "error", "Token revoked (401): synthetic", "2026-12-01T00:00:00Z"
	return row
}

// Record a different inventory identity bound to the same remote ID. An
// email-only check and a token-alias check would both miss this conflict.
func bindSub2RepairTestID(t *testing.T, root, base string) {
	t.Helper()
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	repo := inventory.New(root, protector)
	account := sub2RepairTestGrant("stock@example.invalid", "unrelated")
	account["credentials"].(map[string]any)["chatgpt_user_id"] = "inventory-user"
	body, _ := json.Marshal(account)
	batch, err := repo.Import(t.Context(), "test-stock", []inventory.File{{Name: "stock.json", Data: body}})
	if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
		t.Fatal("inventory import failed", err)
	}
	item, err := repo.Get(t.Context(), batch.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	item, err = repo.ClaimSelected(t.Context(), "sub2api", base, 1, 1, "stock-upload", inventory.Selection{ID: item.ID, Revision: item.Revision})
	if err != nil {
		t.Fatal(err)
	}
	for _, update := range []inventory.Update{
		{State: "dispatching", Code: "upload_intent", Binding: "stock", Digest: strings.Repeat("a", 64)},
		{State: "accepted", Code: "remote_accepted", RemoteID: "41"},
	} {
		if _, err := repo.Transition(t.Context(), item.ID, item.OperationID, update); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSub2AutomaticRepairUsesBoundAccountOnly(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		reads, writes int32
	}{
		{"confirmed", "succeeded", 3, 1},
		{"new-grant-after-confirmed", "succeeded", 2, 1},
		{"schedule-rejected", "failed", 2, 1},
		{"unconfirmed-scheduling", "recovery_unconfirmed", 3, 1},
		{"reused-grant", "skipped", 0, 0},
		{"previous-unknown", "skipped", 0, 0},
		{"stale-operation", "failed", 0, 0},
		{"wrong-id", "failed", 0, 0},
		{"missing-child", "failed", 0, 0},
		{"wrong-backend", "failed", 0, 0},
		{"local-identity-changed", "skipped", 0, 0},
		{"local-plan-excluded", "skipped", 0, 0},
		{"quality-denied", "skipped", 0, 0},
		{"quality-revoked-before-lock", "skipped", 0, 0},
		{"grant-used-during-read", "skipped", 1, 0},
		{"policy-changed-during-read", "skipped", 1, 0},
		{"inventory-owns-id", "skipped", 1, 0},
		{"remote-changed", "skipped", 1, 0},
		{"rejected", "failed", 1, 1},
		{"unknown", "unknown", 1, 1},
		{"unconfirmed-recovery", "recovery_unconfirmed", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, _, initial, root := workflowPanicFixture(t)
			expected, err := sub2api.InspectRepairAccount(sub2RepairTestRow(initial.Email))
			if err != nil || !expected.NeedsRelogin {
				t.Fatal("invalid synthetic repair target", err)
			}
			account := sub2RepairTestGrant(initial.Email, "new")
			repo := inventory.NewMetadata(root)
			var reads, writes, schedules, gates, probes atomic.Int32
			restoreScheduling := tc.name == "confirmed" || tc.name == "unconfirmed-scheduling" || tc.name == "schedule-rejected"
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				row := sub2RepairTestRow(initial.Email)
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts/41":
					if reads.Add(1) == 1 {
						switch tc.name {
						case "remote-changed":
							row["updated_at"] = "2026-12-02T00:00:00Z"
						case "policy-changed-during-read":
							manager.SetAutoRepairPolicy(jobs.AutoRepairPolicy{})
						case "grant-used-during-read":
							// A different transfer acquired this grant's alias after
							// preflight. The final intent must preserve its evidence.
							finish, err := repo.StartLegacyUpload(r.Context(), account)
							if err != nil || finish(inventory.LegacyUploadUnknown) != nil {
								t.Error("failed to install a competing transfer intent")
							}
						}
					} else if tc.name != "unconfirmed-recovery" {
						row["status"], row["error_message"] = "active", ""
						row["schedulable"] = !restoreScheduling || schedules.Load() == 1 && tc.name == "confirmed"
					}
				case "POST /api/v1/admin/accounts/41/apply-oauth-credentials":
					if writes.Add(1) != 1 || reads.Load() != 1 || gates.Load() != 2 {
						t.Error("repair bypassed preflight or retried a mutation")
					}
					switch tc.name {
					case "rejected":
						w.WriteHeader(http.StatusForbidden)
						_, _ = w.Write([]byte(`{"message":"private-upstream"}`))
						return
					case "unknown":
						_, _ = w.Write([]byte(`{"code":0,"data":null}`))
						return
					}
					row["status"], row["error_message"] = "active", ""
				case "POST /api/v1/admin/accounts/41/schedulable":
					var payload map[string]any
					if !restoreScheduling || schedules.Add(1) != 1 || reads.Load() != 2 || writes.Load() != 1 ||
						json.NewDecoder(r.Body).Decode(&payload) != nil || len(payload) != 1 || payload["schedulable"] != true {
						t.Error("unexpected scheduling request, payload, or order")
					}
					if tc.name == "schedule-rejected" {
						w.WriteHeader(http.StatusForbidden)
						_, _ = w.Write([]byte(`{"message":"private-upstream"}`))
						return
					}
					row["status"], row["error_message"], row["schedulable"] = "active", "", true
				default:
					t.Error("repair attempted import, creation, or another target")
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": row})
			}))
			defer remote.Close()

			switch tc.name {
			case "new-grant-after-confirmed", "reused-grant", "previous-unknown":
				previous := sub2RepairTestGrant(initial.Email, "previous")
				if tc.name == "reused-grant" {
					previous = account
				}
				finish, err := repo.StartLegacyUpload(t.Context(), previous)
				if err != nil {
					t.Fatal(err)
				}
				outcome := inventory.LegacyUploadSaved
				if tc.name == "previous-unknown" {
					outcome = inventory.LegacyUploadUnknown
				}
				if err := finish(outcome); err != nil {
					t.Fatal(err)
				}
				if err := repo.CheckAutomaticLogin(t.Context(), previous); (err != nil) != (tc.name == "previous-unknown") {
					t.Fatal("unexpected prior transmission fence", err)
				}
			case "local-identity-changed":
				account["credentials"].(map[string]any)["chatgpt_user_id"] = "someone-else"
			case "local-plan-excluded":
				account["credentials"].(map[string]any)["plan_type"] = "free"
			case "inventory-owns-id":
				bindSub2RepairTestID(t, root, remote.URL)
			}

			cfg := sub2api.Config{BaseURL: remote.URL, APIKey: testSub2Key, GroupIDs: []int{7}}
			backend := sub2api.RepairBackendIdentity(cfg)
			if tc.name == "wrong-backend" {
				backend = "another-connection"
			}
			manager.SetAutomaticChildGuard(func(context.Context, jobs.AutomationRef) (func(), error) { return func() {}, nil })
			manager.SetAutoRepairPolicy(jobs.AutoRepairPolicy{Enabled: true, Backend: backend, ExcludedPlanTypes: []string{"free"}})
			var quality *AccountQualityController
			if tc.name == "confirmed" {
				quality, err = NewAccountQualityController(config.Config{OutputRoot: root}, manager)
				if err != nil {
					t.Fatal(err)
				}
				quality.SetReadOnlyTransportFactory(func(string) (protocol.Doer, func(), error) {
					return qualityDoer(func(_ context.Context, r transport.Request) (*transport.Response, error) {
						probes.Add(1)
						return qualitySyntheticResponse(r, true), nil
					}), func() {}, nil
				})
				quality.Service.Start(t.Context())
				t.Cleanup(func() { _ = quality.Service.Close(context.Background()) })
				enableQualityFixture(t, quality, nil)
			}
			manager.SetAuthorizationSyncCheck(func(ctx context.Context, id string, grant map[string]any) error {
				call := gates.Add(1)
				if quality != nil {
					return quality.WorkflowUploadCheck(ctx, id, grant)
				}
				if tc.name == "quality-denied" || tc.name == "quality-revoked-before-lock" && call > 1 {
					return &sub2api.AuthorizationGateError{Reason: "settings"}
				}
				return nil
			})
			authorize := func(_ context.Context, job *jobs.Job, _ func(jobs.JobEvent)) error {
				export := map[string]any{"type": "sub2api-data", "accounts": []any{account}}
				if err := protocol.WritePrivateJSON(filepath.Join(root, job.ID, "sub2api-import-oauth.json"), export); err != nil {
					return err
				}
				manager.UpdateResult(job.ID, true, "saved synthetic authorization")
				return nil
			}
			upload := func(ctx context.Context, job *jobs.Job, _ func(jobs.JobEvent)) error {
				snapshot := *job
				switch tc.name {
				case "stale-operation":
					snapshot.OAuthResultID = "previous-operation"
				case "wrong-id":
					snapshot.AutoRepairPendingAccountIDs = []int{42}
				case "missing-child":
					snapshot.Automation, snapshot.LastOperationType = jobs.AutomationRef{}, "relogin"
				}
				return UploadSavedAuthorizationAtOrigin(ctx, root, remote.URL, manager, &snapshot, nil)
			}
			manager.SetRunner(ReloginUploadRunner(manager, authorize, upload))
			ref := jobs.AutomationRef{CycleID: "cycle", ChildID: "repair", Target: jobs.UploadTargetSub2API, Purpose: jobs.AutomaticPurposeRepair401, PolicyRevision: 3, ConfigRevision: "connection"}
			_, err = manager.QueueAutomaticChild(t.Context(), jobs.AutomaticChildRequest{
				Ref: ref, JobID: initial.ID, Backend: backend, RemoteAccountIDs: []int{expected.ID}, RemotePlanTypes: []string{expected.PlanType},
				ExpectedOperationAt: initial.LastOperationAt, ExpectedOAuthResultID: initial.OAuthResultID,
				Values: map[string]any{"uploadAfterRelogin": true, "uploadTarget": jobs.UploadTargetSub2API,
					"sub2RepairID": expected.ID, "sub2RepairIdentity": expected.Identity, "sub2RepairRevision": expected.Revision,
					"sub2apiConfig": map[string]any{"baseUrl": cfg.BaseURL, "adminApiKey": cfg.APIKey, "groupIds": cfg.GroupIDs}},
			})
			if err != nil {
				t.Fatal(err)
			}
			manager.Start()
			deadline := time.Now().Add(3 * time.Second)
			var state jobs.AutomaticChildState
			for {
				state, err = manager.AutomaticChild(t.Context(), ref)
				if err != nil || time.Now().After(deadline) {
					t.Fatal("repair never produced a child receipt", err)
				}
				if state.ExecutionDone && state.PersistenceConfirmed {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			current, _ := manager.Get(initial.ID)
			if restoreScheduling && schedules.Load() != 1 {
				t.Fatalf("expected one scheduling update, got %d", schedules.Load())
			}
			done := tc.outcome == "succeeded"
			if restoreScheduling && ((current.AutoRepairLastSuccessAt != nil) != done ||
				done && len(current.AutoRepairPendingAccountIDs) != 0 ||
				!done && (len(current.AutoRepairPendingAccountIDs) != 1 || current.AutoRepairPendingAccountIDs[0] != expected.ID)) {
				t.Fatal("scheduling result did not preserve the original target or complete its repair")
			}
			if reads.Load() != tc.reads || writes.Load() != tc.writes || state.UploadStatus != tc.outcome ||
				state.ConfirmedTerminal() != done || state.NeedsReview == done || !state.AuthorizationSaved ||
				current.AutoRepairSyncPaused == done || current.ReloginUploadStatus != tc.outcome {
				t.Fatalf("wrong repair receipt: reads=%d writes=%d status=%s code=%s", reads.Load(), writes.Load(), state.UploadStatus, state.Code)
			}
			if strings.Contains(current.ReloginUploadError, "private-") || strings.Contains(current.ReloginUploadError, testSub2Key) {
				t.Fatal("repair exposed private diagnostics")
			}
			if (tc.name == "previous-unknown" || tc.name == "reused-grant") && gates.Load() != 0 {
				t.Fatal("an ineligible grant reached the quality probe")
			}
			if quality != nil && probes.Load() != 1 {
				t.Fatal("preflight and under-lock revalidation must share one fresh model result")
			}
			if tc.writes > 0 {
				var wantUpload, wantLogin error
				if tc.name != "rejected" {
					wantUpload = inventory.ErrGrantOwned
				}
				if tc.name == "unknown" {
					wantLogin = inventory.ErrGrantOwned
				}
				if !errors.Is(repo.CheckAutomaticUpload(t.Context(), account), wantUpload) ||
					!errors.Is(repo.CheckAutomaticLogin(t.Context(), account), wantLogin) {
					t.Fatal("transfer ledger disagrees with the remote receipt")
				}
			}
		})
	}
}
