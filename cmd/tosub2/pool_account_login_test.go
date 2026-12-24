package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
)

func queuePoolLoginFixture(t *testing.T, manager *jobs.Manager, id string) (*jobs.Job, jobs.AutomationRef) {
	t.Helper()
	job, err := manager.Submit(jobs.Spec{ID: id, Email: "owner@example.test", ImportOnly: true, Input: map[string]any{"password": "synthetic-pool-password"}})
	if err != nil {
		t.Fatal(err)
	}
	ref := jobs.AutomationRef{CycleID: "synthetic-pool-parent", ChildID: "synthetic-pool-child", Purpose: jobs.AutomaticPurposeReplenishAccount,
		Target: "cpa", ConfigRevision: "synthetic-management-config", PolicyRevision: 1}
	manager.SetAutomaticChildGuard(func(ctx context.Context, actual jobs.AutomationRef) (func(), error) {
		if actual != ref {
			return nil, jobs.ErrAutomaticChildChanged
		}
		return func() {}, ctx.Err()
	})
	state, err := manager.QueueAutomaticChild(t.Context(), jobs.AutomaticChildRequest{Ref: ref, JobID: job.ID, DeferUpload: true,
		ExpectedOperationAt: job.LastOperationAt, ExpectedOAuthResultID: job.OAuthResultID,
		Values: map[string]any{"uploadAfterRelogin": false}})
	if err != nil || !state.Admitted || state.ExecutionDone {
		t.Fatal("real account child was not queued", err)
	}
	current, _ := manager.Get(job.ID)
	return current, ref
}

func TestPoolAccountRunnerRechecksManualUnknownAfterQueueBeforeAnyNetwork(t *testing.T) {
	for _, durable := range []bool{false, true} {
		t.Run(map[bool]string{false: "ephemeral", true: "durable"}[durable], func(t *testing.T) {
			clearCLISensitiveEnvironment(t)
			var network atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				network.Add(1)
				w.WriteHeader(http.StatusBadRequest)
			}))
			defer remote.Close()
			cfg := sessionAuditConfig(t.TempDir(), remote.URL)
			cfg.CLI.NativeHTTP = true
			vault := credentials.NewMemoryStore()
			manager, _, logger := sessionAuditManager(t, cfg, vault)
			runner := makeJobRunnerWithCredentials(cfg, manager, logger, vault, durable)
			job, ref := queuePoolLoginFixture(t, manager, "queued-pool-login")
			path := filepath.Join(cfg.OutputRoot, job.ID, "sub2api-import-oauth.json")
			document := sourceGrant("first", "synthetic-pool-refresh")
			if err := protocol.WritePrivateJSON(path, document); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			repo := inventory.NewMetadata(cfg.OutputRoot)
			account := document["accounts"].([]any)[0].(map[string]any)
			if err := repo.CheckAutomaticLogin(t.Context(), account); err != nil {
				t.Fatal("pre-queue transfer fixture was not initially clear", err)
			}
			// The account was already queued when a mature manual transfer
			// acquired the real account lock and lost its remote response.
			unlock, err := acquireOperationAccountLock(cfg.ChatGPTBase, job.Email)
			if err != nil {
				t.Fatal(err)
			}
			finish, err := repo.StartLegacyUpload(t.Context(), account)
			if err != nil {
				_ = unlock()
				t.Fatal(err)
			}
			if err := finish(inventory.LegacyUploadUnknown); err != nil {
				_ = unlock()
				t.Fatal(err)
			}
			if err := unlock(); err != nil {
				t.Fatal(err)
			}
			manager.SetRunner(runner)
			manager.Start()
			deadline := time.Now().Add(5 * time.Second)
			var state jobs.AutomaticChildState
			for time.Now().Before(deadline) {
				state, err = manager.AutomaticChild(t.Context(), ref)
				if err != nil {
					t.Fatal(err)
				}
				if state.ExecutionDone && state.PersistenceConfirmed {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if !state.ExecutionDone || !state.PersistenceConfirmed || state.AuthorizationSaved || state.Status != "failed" || network.Load() != 0 {
				t.Fatalf("unresolved pre-existing grant entered production login: status=%s done=%v confirmed=%v network=%d", state.Status, state.ExecutionDone, state.PersistenceConfirmed, network.Load())
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(before) {
				t.Fatal("blocked worker replaced the original authorization", err)
			}
			if err := repo.CheckAutomaticLogin(t.Context(), account); !errors.Is(err, inventory.ErrGrantOwned) {
				t.Fatal("blocked worker released unresolved transfer evidence", err)
			}
			unlock, err = acquireOperationAccountLock(cfg.ChatGPTBase, job.Email)
			if err != nil {
				t.Fatal("failed preflight leaked the account lease", err)
			}
			_ = unlock()
		})
	}
}

func TestPoolAccountRunnerEphemeralStoreStillOwnsAccountLock(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	var network atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		network.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer remote.Close()
	cfg := sessionAuditConfig(t.TempDir(), remote.URL)
	cfg.CLI.NativeHTTP = true
	vault := credentials.NewMemoryStore()
	manager, _, logger := sessionAuditManager(t, cfg, vault)
	runner := makeJobRunnerWithCredentials(cfg, manager, logger, vault, false)
	job, _ := queuePoolLoginFixture(t, manager, "ephemeral-pool-lock")
	unlock, err := acquireOperationAccountLock(cfg.ChatGPTBase, job.Email)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := runner(t.Context(), job, func(jobs.JobEvent) {}); !errors.Is(err, accountlock.ErrBusy) || network.Load() != 0 {
		t.Fatal("ephemeral automatic child bypassed the existing account lease", err)
	}
}

func TestPoolAccountRunnerPreviousGrantVersionCompatibility(t *testing.T) {
	for _, version := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			cfg := sessionAuditConfig(t.TempDir(), "")
			vault := credentials.NewMemoryStore()
			manager, _, logger := sessionAuditManager(t, cfg, vault)
			job, _ := queuePoolLoginFixture(t, manager, "legacy-pool-grant")
			document := sourceGrant("legacy-workspace", "synthetic-legacy-refresh")
			document["version"] = version
			if err := protocol.WritePrivateJSON(filepath.Join(cfg.OutputRoot, job.ID, "sub2api-import-oauth.json"), document); err != nil {
				t.Fatal(err)
			}
			unlock, err := acquireOperationAccountLock(cfg.ChatGPTBase, job.Email)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			runner := jobOperationRunner{cfg: cfg, manager: manager, logger: logger, inventory: inventory.NewMetadata(cfg.OutputRoot), credStore: vault}
			err = runner.checkPoolAccountLogin(t.Context(), job, "relogin", jobs.AuthorizationMethodChatGPT)
			if version <= 1 && err != nil || version > 1 && err == nil {
				t.Fatal("runner disagreed with committed account grant version compatibility", err)
			}
		})
	}
}
