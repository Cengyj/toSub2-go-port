package main

import (
	"context"
	"crypto/sha256"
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
	testPoolAccountRunnerRechecksTransfer(t, inventory.LegacyUploadUnknown)
}

func TestPoolAccountRunnerRechecksManualSaveAfterQueueBeforeAnyNetwork(t *testing.T) {
	testPoolAccountRunnerRechecksTransfer(t, inventory.LegacyUploadSaved)
}

func testPoolAccountRunnerRechecksTransfer(t *testing.T, outcome inventory.LegacyUploadOutcome) {
	t.Helper()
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
			if err := repo.CheckReplenishmentLogin(t.Context(), account); err != nil {
				t.Fatal("pre-queue transfer fixture was not initially clear", err)
			}
			// The child is queued but the manual transfer gets the account
			// lock first. The worker must recheck its result before login.
			unlock, err := acquireOperationAccountLock(cfg.ChatGPTBase, job.Email)
			if err != nil {
				t.Fatal(err)
			}
			finish, err := repo.StartLegacyUpload(t.Context(), account)
			if err != nil {
				_ = unlock()
				t.Fatal(err)
			}
			if err := finish(outcome); err != nil {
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
				t.Fatalf("previous transfer entered production login: status=%s done=%v confirmed=%v network=%d", state.Status, state.ExecutionDone, state.PersistenceConfirmed, network.Load())
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(before) {
				t.Fatal("blocked worker replaced the original authorization", err)
			}
			if err := repo.CheckReplenishmentLogin(t.Context(), account); !errors.Is(err, inventory.ErrGrantOwned) {
				t.Fatal("blocked worker released transfer evidence", err)
			}
			err = repo.CheckAutomaticLogin(t.Context(), account)
			if outcome == inventory.LegacyUploadUnknown && !errors.Is(err, inventory.ErrGrantOwned) || outcome == inventory.LegacyUploadSaved && err != nil {
				t.Fatal("repair eligibility changed", err)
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
	for _, version := range []int{-1, 0, 1, 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			cfg := sessionAuditConfig(t.TempDir(), "")
			vault := credentials.NewMemoryStore()
			manager, _, logger := sessionAuditManager(t, cfg, vault)
			job, ref := queuePoolLoginFixture(t, manager, "legacy-pool-grant")
			path := filepath.Join(cfg.OutputRoot, job.ID, "sub2api-import-oauth.json")
			if version >= 0 { // A new import has no prior export.
				document := sourceGrant("legacy-workspace", "synthetic-legacy-refresh")
				document["version"] = version
				if err := protocol.WritePrivateJSON(path, document); err != nil {
					t.Fatal(err)
				}
			}
			runner := jobOperationRunner{cfg: cfg, manager: manager, logger: logger, inventory: inventory.NewMetadata(cfg.OutputRoot), credStore: vault}
			manager.SetRunner(func(ctx context.Context, worker *jobs.Job, _ func(jobs.JobEvent)) error {
				unlock, err := acquireOperationAccountLock(cfg.ChatGPTBase, worker.Email)
				if err != nil {
					return err
				}
				defer unlock()
				if err := runner.checkPoolAccountLogin(ctx, worker, "relogin", jobs.AuthorizationMethodChatGPT); err != nil {
					return err
				}
				grant := cliTestGrant(worker.Email)
				grantPath := jobs.OAuthGrantPath(cfg.OutputRoot, worker)
				if err := protocol.WriteSavedOAuthGrant(grantPath, grant); err != nil {
					return err
				}
				result, err := protocol.FinalizeSavedOAuthGrant(ctx, grant, protocol.FlowOptions{Email: worker.Email, GrantPath: grantPath, OutputPath: path})
				if err != nil {
					return err
				}
				return manager.UpdateReplenishResult(worker, result.VerifiedExport(), "saved synthetic grant")
			})
			manager.Start()
			for until := time.Now().Add(5 * time.Second); ; {
				state, err := manager.AutomaticChild(t.Context(), ref)
				if err != nil || time.Now().After(until) {
					t.Fatal("account preflight did not finish", err)
				}
				if state.ConfirmedTerminal() {
					if state.AuthorizationSaved != (version <= 1) {
						t.Fatal("runner disagreed with committed account grant version compatibility")
					}
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			lease, err := manager.ReserveAccountQuery(t.Context(), job.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			data, err := os.ReadFile(path)
			if err != nil || lease.MatchesReplenishExport(sha256.Sum256(data)) != (version <= 1) {
				t.Fatal("account preflight did not bind the new export", err)
			}
		})
	}
}
