package main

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
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/testsupport"
	"tosub2-go-port/internal/transport"
)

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
	transition := func(state string, update inventory.Update) {
		update.State = state
		update.Code = "fixture"
		next, e := r.Transition(t.Context(), i.ID, i.OperationID, update)
		if e != nil {
			t.Fatal(e)
		}
		i = next
	}
	switch stage {
	case "refresh_unknown":
		transition("refreshing", inventory.Update{})
		transition(stage, inventory.Update{})
	default:
		transition("dispatching", inventory.Update{Binding: "binding", Digest: strings.Repeat("f", 64)})
		if stage == "accepted" {
			transition(stage, inventory.Update{RemoteID: "42"})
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
