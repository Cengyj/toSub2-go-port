package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/testsupport"
	"tosub2-go-port/internal/transport"
)

func TestAccountRefreshLostResponseCannotResendAfterRestart(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "source.json")
	original := refreshRotationFixture(t, path)
	calls := 0
	doer := refreshRecoveryDoer(func(context.Context, transport.Request) (*transport.Response, error) {
		calls++
		return nil, io.ErrUnexpectedEOF
	})
	err := refreshExistingExportWithInventory(t.Context(), doer, "https://auth.example.test", "client", path, path, "first@example.test", inventory.NewMetadata(root))
	if !isLocalRefreshFailure(err) || !strings.Contains(err.Error(), "REFRESH_RESULT_UNKNOWN") || calls != 1 {
		t.Fatal("lost grant response did not stop the workflow", calls, err)
	}
	err = refreshExistingExportWithInventory(t.Context(), doer, "https://auth.example.test", "client", path, path, "first@example.test", inventory.NewMetadata(root))
	if !errors.Is(err, inventory.ErrLegacyRefreshUsed) || !isLocalRefreshFailure(err) || calls != 1 {
		t.Fatal("restart reissued a possibly consumed token", calls, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatal("uncertain refresh changed the only original material", err)
	}
}

func TestAccountRefreshPreservesUnrotatedTokenAcrossExplicitOperations(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "source.json")
	refreshRotationFixture(t, path)
	calls := 0
	doer := refreshRecoveryDoer(func(context.Context, transport.Request) (*transport.Response, error) {
		calls++
		return &transport.Response{StatusCode: 200, Body: []byte(`{"access_token":"fixture-new-access"}`)}, nil
	})
	for range 2 {
		if err := refreshExistingExportWithInventory(t.Context(), doer, "https://auth.example.test", "client", path, path, "first@example.test", inventory.NewMetadata(root)); err != nil {
			t.Fatal("confirmed unrotated token prevented an explicit later refresh", err)
		}
	}
	if calls != 2 {
		t.Fatal("explicit operations did not each refresh once", calls)
	}
}

func TestAccountRefreshRecoversUnrotatedReceiptBeforeAllowingNextRequest(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "source.json"), filepath.Join(root, "target.json")
	refreshRotationFixture(t, source)
	repo := inventory.NewMetadata(root)
	document, err := readRefreshSource(source, "client", "first@example.test")
	if err != nil {
		t.Fatal(err)
	}
	finish, err := repo.StartLegacyRefresh(t.Context(), document.email, document.token, document.account, "interrupted-refresh")
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(inventory.LegacyRefreshUnknown); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	doer := refreshRecoveryDoer(func(context.Context, transport.Request) (*transport.Response, error) {
		calls++
		cancel()
		return &transport.Response{StatusCode: 200, Body: []byte(`{"access_token":"fixture-new-access"}`)}, nil
	})
	// Save a real accepted response, then reproduce termination before the
	// metadata marker receives its matching operation confirmation.
	if err := refreshExistingExportAt(ctx, doer, "https://auth.example.test", "client", source, target, document.email); !isLocalRefreshFailure(err) {
		t.Fatal(err)
	}
	data, err := os.ReadFile(refreshRecoveryPath(target))
	if err != nil {
		t.Fatal(err)
	}
	var receipt refreshGrantRecovery
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&receipt); err != nil {
		t.Fatal(err)
	}
	receipt.InventoryOperation = "interrupted-refresh"
	if err := protocol.WritePrivateJSON(refreshRecoveryPath(target), receipt); err != nil {
		t.Fatal(err)
	}
	repo = inventory.NewMetadata(root)
	if err := refreshExistingExportWithInventory(t.Context(), doer, "https://auth.example.test", "client", source, target, document.email, repo); err != nil || calls != 1 {
		t.Fatal("local accepted receipt reissued the grant", calls, err)
	}
	if err := repo.CheckLegacyRefresh(t.Context(), document.email, document.token, document.account); err != nil {
		t.Fatal("recovered unchanged token remained blocked", err)
	}
}

func TestReauthorizationUnknownRefreshStopsBeforeLoginAndRetry(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	var grants, loginRequests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
		case "/oauth/token":
			grants.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"server_error"}`)
		default:
			loginRequests.Add(1)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer target.Close()
	cfg := sessionAuditConfig(t.TempDir(), target.URL)
	cfg.CLI.NativeHTTP = true
	vault := credentials.NewMemoryStore()
	manager, _, logger := sessionAuditManager(t, cfg, vault)
	job, err := manager.Submit(jobs.Spec{ID: "uncertain-refresh", Email: "owner@example.test", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	job.Operation = "reauthorize"
	path := filepath.Join(cfg.OutputRoot, job.ID, "sub2api-import-oauth.json")
	if err := protocol.WritePrivateJSON(path, sourceGrant("first", "single-use-refresh")); err != nil {
		t.Fatal(err)
	}
	for attempt := range 2 {
		runner := makeJobRunnerWithCredentials(cfg, manager, logger, vault, false)
		err := runner(t.Context(), job, func(jobs.JobEvent) {})
		if !isLocalRefreshFailure(err) || grants.Load() != 1 || loginRequests.Load() != 0 {
			t.Fatal("unknown refresh retried or entered login", attempt, grants.Load(), loginRequests.Load(), err)
		}
	}
}

func sourceGrant(workspace, refresh string) map[string]any {
	return map[string]any{"type": "sub2api-data", "version": 1, "accounts": []any{map[string]any{"type": "oauth", "platform": "openai", "credentials": map[string]any{"email": "owner@example.test", "client_id": protocol.DefaultCodexClientID, "chatgpt_account_id": workspace, "chatgpt_user_id": "user-1", "access_token": "synthetic-access-" + workspace, "refresh_token": refresh, "id_token": "synthetic-id"}}}}
}
func inventoryFixture(t *testing.T, root string, stage string) (*inventory.Repository, inventory.Item) {
	t.Helper()
	p, e := credentials.NewMemoryStateProtector()
	if e != nil {
		t.Fatal(e)
	}
	r := inventory.New(root, p)
	b, _ := json.Marshal(sourceGrant("first", "private-refresh-source"))
	batch, e := r.Import(t.Context(), "import-before-refresh", []inventory.File{{Data: b}})
	if e != nil || batch.Status != "complete" {
		t.Fatal(e, batch)
	}
	i, e := r.Get(t.Context(), batch.Results[0].ID)
	if e != nil {
		t.Fatal(e)
	}
	if stage == "pending" {
		testsupport.LegacyPendingStock(t, root, i.ID)
		i, e = r.Get(t.Context(), i.ID)
		if e != nil || i.State != "pending" {
			t.Fatal("legacy pending fixture", e)
		}
		return r, i
	}
	if i.State != "available" {
		t.Fatal("new credential was not available", i.State)
	}
	if stage == "available" {
		return r, i
	}
	cs, e := r.Activate(t.Context(), []inventory.Selection{{ID: i.ID, Revision: i.Revision}}, true)
	if e != nil || cs[0].State != "available" {
		t.Fatal(e, cs)
	}
	i, e = r.Claim(t.Context(), "cpa", "https://cpa.example.invalid", 1, 1, "dispatch")
	if e != nil {
		t.Fatal(e)
	}
	transition := func(update inventory.Update) {
		next, e := r.Transition(t.Context(), i.ID, i.OperationID, update)
		if e != nil {
			t.Fatal(e)
		}
		i = next
	}
	switch stage {
	case "refresh_unknown":
		transition(inventory.Update{State: "refreshing", Code: "refresh_intent"})
		transition(inventory.Update{State: stage, Code: "refresh_result_unknown"})
	default:
		transition(inventory.Update{State: "dispatching", Code: "upload_intent", Binding: "binding", Digest: strings.Repeat("f", 64)})
		if stage == "accepted" {
			transition(inventory.Update{State: stage, Code: "remote_accepted", RemoteID: "42"})
		}
	}
	return r, i
}

func TestInventoryOwnedGrantBlocksAccountAndCLIRefresh(t *testing.T) {
	for _, tc := range []struct {
		label, stage, workspace, refresh string
		cli, allow                       bool
	}{
		{"console_after_upload", "accepted", "first", "private-refresh-source", false, false},
		{"cli_rotated_alias", "dispatching", "first", "private-another-generation", true, false},
		{"cli_refresh_unknown", "refresh_unknown", "first", "private-refresh-source", true, false},
		{"unrelated_workspace", "accepted", "second", "independent-grant", false, true},
		{"newly_imported", "available", "first", "private-refresh-source", false, false},
		{"pending_source", "pending", "first", "private-refresh-source", false, true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			clearCLISensitiveEnvironment(t)
			var calls, requests atomic.Int64
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path == "/" {
					w.WriteHeader(200)
					return
				}
				if r.URL.Path != "/oauth/token" {
					t.Error("unexpected request", r.URL.Path)
					w.WriteHeader(500)
					return
				}
				calls.Add(1)
				_, _ = w.Write([]byte(`{"access_token":"new-synthetic-access","refresh_token":"new-synthetic-refresh"}`))
			}))
			defer target.Close()
			cfg := sessionAuditConfig(t.TempDir(), target.URL)
			cfg.CLI.NativeHTTP = true
			r, item := inventoryFixture(t, cfg.OutputRoot, tc.stage)
			vault := credentials.NewMemoryStore()
			manager, _, logger := sessionAuditManager(t, cfg, vault)
			job, e := manager.Submit(jobs.Spec{ID: "test-refresh", Email: "owner@example.test", ImportOnly: true})
			if e != nil {
				t.Fatal(e)
			}
			job.Operation = "refresh"
			path := filepath.Join(cfg.OutputRoot, job.ID, "sub2api-import-oauth.json")
			if tc.cli {
				path = filepath.Join(t.TempDir(), "external.json")
				cfg.CLI.RefreshSub2API = path
			}
			if e := protocol.WritePrivateJSON(path, sourceGrant(tc.workspace, tc.refresh)); e != nil {
				t.Fatal(e)
			}
			runner := makeJobRunnerWithCredentials(cfg, manager, logger, vault, false)
			e = runner(t.Context(), job, func(jobs.JobEvent) {})
			if tc.allow {
				if e != nil || calls.Load() != 1 {
					t.Fatalf("independent refresh: %v calls=%d", e, calls.Load())
				}
				if tc.stage == "pending" {
					i, e := r.Get(t.Context(), item.ID)
					if e != nil || i.State != "quarantined" {
						t.Fatal(i, e)
					}
				}
			} else if !errors.Is(e, inventory.ErrGrantOwned) || requests.Load() != 0 || !isLocalRefreshFailure(e) {
				t.Fatalf("ownership result: %v calls=%d", e, calls.Load())
			}
		})
	}
}

func TestInventoryOwnedGrantStillAllowsPendingLocalRefreshCompletion(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "old-job", "sub2api-import-oauth.json")
	if err := protocol.WritePrivateJSON(file, sourceGrant("first", "private-refresh-source")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls int
	doer := refreshRecoveryDoer(func(context.Context, transport.Request) (*transport.Response, error) {
		calls++
		cancel()
		return &transport.Response{StatusCode: 200, Body: []byte(`{"access_token":"new-synthetic-access","refresh_token":"new-refresh"}`)}, nil
	})
	base := "https://oauth.example.invalid"
	err := refreshExistingExportAt(ctx, doer, base, protocol.DefaultCodexClientID, file, file, "owner@example.test")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("setup recovery: %v", err)
	}
	r, _ := inventoryFixture(t, root, "accepted")
	if err := refreshExistingExportWithInventory(t.Context(), doer, base, protocol.DefaultCodexClientID, file, file, "owner@example.test", r); err != nil || calls != 1 {
		t.Fatalf("local completion %v calls=%d", err, calls)
	}
}
