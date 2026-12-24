package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

func poolLoginRepairRow() map[string]any {
	return map[string]any{
		"id": 41, "group_ids": []int{7}, "type": "oauth", "platform": "openai",
		"status": "error", "error_message": "Token revoked (401): synthetic", "updated_at": "2026-12-01T00:00:00Z",
		"credentials": map[string]any{"email": "owner@example.test", "client_id": protocol.DefaultCodexClientID,
			"chatgpt_user_id": "user-1", "chatgpt_account_id": "first"},
	}
}

func queuePoolRepairLogin(t *testing.T, manager *jobs.Manager, job *jobs.Job, base string) jobs.AutomationRef {
	t.Helper()
	row, err := sub2api.InspectRepairAccount(poolLoginRepairRow())
	if err != nil || !row.NeedsRelogin {
		t.Fatal("invalid original 401 row", err)
	}
	ref := jobs.AutomationRef{CycleID: "parent", ChildID: "repair", Purpose: jobs.AutomaticPurposeRepair401,
		Target: jobs.UploadTargetSub2API, ConfigRevision: "connection", PolicyRevision: 1}
	backend := sub2api.RepairBackendIdentity(sub2api.Config{BaseURL: base, APIKey: testSub2Key})
	manager.SetAutoRepairPolicy(jobs.AutoRepairPolicy{Enabled: true, Backend: backend})
	manager.SetAutomaticChildGuard(func(ctx context.Context, actual jobs.AutomationRef) (func(), error) {
		if actual != ref {
			return nil, jobs.ErrAutomaticChildChanged
		}
		return func() {}, ctx.Err()
	})
	state, err := manager.QueueAutomaticChild(t.Context(), jobs.AutomaticChildRequest{
		Ref: ref, JobID: job.ID, Backend: backend, RemoteAccountIDs: []int{row.ID}, RemotePlanTypes: []string{row.PlanType},
		ExpectedOperationAt: job.LastOperationAt, ExpectedOAuthResultID: job.OAuthResultID,
		Values: map[string]any{"uploadAfterRelogin": true, "uploadTarget": jobs.UploadTargetSub2API,
			"sub2RepairID": row.ID, "sub2RepairIdentity": row.Identity, "sub2RepairRevision": row.Revision,
			"sub2apiConfig": map[string]any{"baseUrl": base, "adminApiKey": testSub2Key, "groupIds": row.GroupIDs}},
	})
	if err != nil || !state.Admitted || state.ExecutionDone {
		t.Fatal("repair was not queued", err)
	}
	return ref
}

func TestPoolRepairLoginRechecksQueuedGrantBeforeAuthentication(t *testing.T) {
	for _, tc := range []struct {
		name    string
		durable bool
		wantErr error
	}{
		{"manual-unknown", false, inventory.ErrGrantOwned},
		{"manual-unknown-durable", true, inventory.ErrGrantOwned},
		{"local-workspace", false, application.ErrInsightGrantIdentity},
		{"missing-export", false, application.ErrInsightGrantUnavailable},
		{"remote-revision", false, jobs.ErrAutomaticChildChanged},
		{"remote-recovered", true, jobs.ErrAutomaticChildChanged},
		{"remote-user", false, jobs.ErrAutomaticChildChanged},
		{"unchanged", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearCLISensitiveEnvironment(t)
			var authCalls, reads atomic.Int32
			auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				authCalls.Add(1)
				w.WriteHeader(http.StatusForbidden)
			}))
			defer auth.Close()
			cfg := sessionAuditConfig(t.TempDir(), auth.URL)
			cfg.CLI.NativeHTTP = true
			vault := credentials.NewMemoryStore()
			manager, _, logger := sessionAuditManager(t, cfg, vault)
			runner := makeJobRunnerWithCredentials(cfg, manager, logger, vault, tc.durable)
			job, err := manager.Submit(jobs.Spec{ID: "queued-repair", Email: "owner@example.test", ImportOnly: true,
				Input: map[string]any{"password": "synthetic-pool-password"}})
			if err != nil {
				t.Fatal(err)
			}
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if reads.Add(1) != 1 || r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts/41" {
					t.Error("repair attempted another target or mutation")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				unlock, err := acquireOperationAccountLock(cfg.ChatGPTBase, job.Email)
				if unlock != nil {
					_ = unlock()
				}
				if !errors.Is(err, accountlock.ErrBusy) {
					t.Error("repair revalidated the remote row outside the account lease")
				}
				row := poolLoginRepairRow()
				switch tc.name {
				case "remote-revision":
					row["updated_at"] = "2026-12-02T00:00:00Z"
				case "remote-recovered":
					row["status"], row["error_message"] = "active", ""
				case "remote-user":
					row["credentials"].(map[string]any)["chatgpt_user_id"] = "user-2"
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": row})
			}))
			defer remote.Close()

			path := filepath.Join(cfg.OutputRoot, job.ID, "sub2api-import-oauth.json")
			document := sourceGrant("first", "synthetic-first-refresh")
			if err := protocol.WritePrivateJSON(path, document); err != nil {
				t.Fatal(err)
			}
			// Exercise the missing-file path even when the saved flag is absent.
			if tc.name != "missing-export" {
				manager.UpdateResult(job.ID, true, "synthetic saved authorization")
			}
			original := document["accounts"].([]any)[0].(map[string]any)
			repo := inventory.NewMetadata(cfg.OutputRoot)
			finish, err := repo.StartAutomaticUpload(t.Context(), original)
			if err != nil || finish(inventory.LegacyUploadSaved) != nil || repo.CheckAutomaticLogin(t.Context(), original) != nil {
				t.Fatal("the confirmed original grant should permit a fresh login", err)
			}
			ref := queuePoolRepairLogin(t, manager, job, remote.URL)
			switch tc.wantErr {
			case inventory.ErrGrantOwned:
				// A second grant shares only the identity with the on-disk
				// original. Its manual upload lost the response while queued.
				next := sourceGrant("first", "synthetic-second-refresh")["accounts"].([]any)[0].(map[string]any)
				next["credentials"].(map[string]any)["access_token"] = "synthetic-second-access"
				unlock, err := acquireOperationAccountLock(cfg.ChatGPTBase, job.Email)
				if err != nil {
					t.Fatal(err)
				}
				finish, err := repo.StartLegacyUpload(t.Context(), next)
				if err == nil {
					err = finish(inventory.LegacyUploadUnknown)
				}
				if releaseErr := unlock(); err != nil || releaseErr != nil {
					t.Fatal("failed to save the second grant's pending transfer", err, releaseErr)
				}
			case application.ErrInsightGrantIdentity:
				if err := protocol.WritePrivateJSON(path, sourceGrant("other", "synthetic-replacement")); err != nil {
					t.Fatal(err)
				}
			case application.ErrInsightGrantUnavailable:
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case nil:
				// Stop at the login boundary so even a valid repair has no
				// reason to create an authentication session in this test.
				current, ok := manager.Get(job.ID)
				if !ok {
					t.Fatal("queued repair disappeared")
				}
				unlock, err := acquireOperationAccountLock(cfg.ChatGPTBase, job.Email)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				run := jobOperationRunner{cfg: cfg, manager: manager, inventory: repo}
				if err := run.checkPoolAccountLogin(t.Context(), current, "relogin", jobs.AuthorizationMethodChatGPT); err != nil ||
					reads.Load() != 1 || authCalls.Load() != 0 {
					t.Fatal("unchanged account was not eligible after one read", err, reads.Load(), authCalls.Load())
				}
				return
			}
			before, readErr := os.ReadFile(path)
			missing := tc.wantErr == application.ErrInsightGrantUnavailable
			if missing && !errors.Is(readErr, os.ErrNotExist) || !missing && readErr != nil {
				t.Fatal(readErr)
			}
			result := make(chan error, 1)
			manager.SetRunner(func(ctx context.Context, current *jobs.Job, emit func(jobs.JobEvent)) error {
				err := runner(ctx, current, emit)
				result <- err
				return err
			})
			manager.Start()
			deadline := time.Now().Add(5 * time.Second)
			for {
				state, err := manager.AutomaticChild(t.Context(), ref)
				if err != nil || time.Now().After(deadline) {
					t.Fatal("worker failed to return a durable result", err)
				}
				if state.ExecutionDone && state.PersistenceConfirmed {
					if state.Status != "failed" || state.AuthorizationSaved || state.UploadStatus != "skipped" {
						t.Fatal("blocked repair reported a completed login or upload", state.Status, state.UploadStatus)
					}
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			select {
			case err := <-result:
				if !errors.Is(err, tc.wantErr) {
					t.Fatal("unexpected preflight rejection", err)
				}
			default:
				t.Fatal("repair did not reach the production worker")
			}
			var wantReads int32
			if tc.wantErr == jobs.ErrAutomaticChildChanged {
				wantReads = 1
			}
			if authCalls.Load() != 0 || reads.Load() != wantReads {
				t.Fatal("unexpected network use", authCalls.Load(), reads.Load())
			}
			after, err := os.ReadFile(path)
			if missing && !errors.Is(err, os.ErrNotExist) || !missing && (err != nil || !bytes.Equal(after, before)) {
				t.Fatal("worker changed the previous authorization", err)
			}
			if tc.wantErr == inventory.ErrGrantOwned && !errors.Is(repo.CheckAutomaticLogin(t.Context(), original), inventory.ErrGrantOwned) {
				t.Fatal("worker released unresolved transfer evidence")
			}
			unlock, err := acquireOperationAccountLock(cfg.ChatGPTBase, job.Email)
			if err != nil {
				t.Fatal("worker leaked its account lease", err)
			}
			if err := unlock(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
