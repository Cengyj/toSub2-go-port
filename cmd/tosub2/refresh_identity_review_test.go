package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/transport"
)

func TestRefreshRejectsConflictingSourceTokenIdentityBeforeSend(t *testing.T) {
	for _, tc := range []struct{ name, field, claims string }{
		{"access_email", "access_token", `{"email":"other@example.test"}`},
		{"nested_email", "access_token", `{"email":"first@example.test","https://api.openai.com/profile":{"email":"other@example.test"}}`},
		{"access_client", "access_token", `{"client_id":"different-client"}`},
		{"id_audience", "id_token", `{"email":"first@example.test","aud":"different-client"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.json")
			raw, err := decodeRefreshDocument(refreshRotationFixture(t, path))
			if err != nil {
				t.Fatal(err)
			}
			creds := raw["accounts"].([]any)[0].(map[string]any)["credentials"].(map[string]any)
			creds[tc.field] = metadataFixtureToken(tc.claims)
			if err := protocol.WritePrivateJSON(path, raw); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			doer := refreshRecoveryDoer(func(context.Context, transport.Request) (*transport.Response, error) {
				calls++
				return &transport.Response{StatusCode: 200, Body: []byte(`{"access_token":"new-access","refresh_token":"new-refresh"}`)}, nil
			})
			err = refreshExistingExportAt(t.Context(), doer, "https://auth.example.test", "fallback", path, path, "first@example.test")
			after, readErr := os.ReadFile(path)
			if !isLocalRefreshFailure(err) || calls != 0 || readErr != nil || !bytes.Equal(before, after) {
				t.Fatalf("conflicting source reached refresh or changed: requests=%d error=%v read=%v", calls, err, readErr)
			}
		})
	}
}

func TestRefreshRetainsAcceptedConflictingIdentityWithoutReplaying(t *testing.T) {
	for _, tc := range []struct{ name, field, claims string }{
		{"access_client", "access_token", `{"email":"first@example.test","azp":"different-client"}`},
		{"id_audience", "id_token", `{"email":"first@example.test","aud":"different-client"}`},
		{"nested_email", "access_token", `{"email":"first@example.test","https://api.openai.com/profile":{"email":"other@example.test"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.json")
			before := refreshRotationFixture(t, path)
			tokens := map[string]any{"access_token": "new-access", "refresh_token": "accepted-new-refresh", tc.field: metadataFixtureToken(tc.claims)}
			response, err := json.Marshal(tokens)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			doer := refreshRecoveryDoer(func(context.Context, transport.Request) (*transport.Response, error) {
				calls++
				return &transport.Response{StatusCode: 200, Body: response}, nil
			})
			for range 2 {
				err = refreshExistingExportAt(t.Context(), doer, "https://auth.example.test", "fallback", path, path, "first@example.test")
				if !isLocalRefreshFailure(err) || !strings.Contains(err.Error(), "REFRESH_RECOVERY_INVALID") || calls != 1 {
					t.Fatalf("conflicting accepted identity was committed or replayed: requests=%d error=%v", calls, err)
				}
			}
			after, readErr := os.ReadFile(path)
			if readErr != nil || !bytes.Equal(before, after) {
				t.Fatal("conflicting grant replaced original credentials", readErr)
			}
			receipt, readErr := os.ReadFile(refreshRecoveryPath(path))
			if readErr != nil || !bytes.Contains(receipt, []byte("accepted-new-refresh")) {
				t.Fatal("accepted rotating grant was not retained for recovery", readErr)
			}
		})
	}
}

func TestRefreshIdentityCheckAllowsWorkspaceChangeWithRetainedIDToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.json")
	raw, err := decodeRefreshDocument(refreshRotationFixture(t, path))
	if err != nil {
		t.Fatal(err)
	}
	account := raw["accounts"].([]any)[0].(map[string]any)
	creds := account["credentials"].(map[string]any)
	creds["chatgpt_account_id"] = "old-workspace"
	oldID := metadataFixtureToken(`{"email":"first@example.test","aud":["` + protocol.DefaultCodexClientID + `","resource"],"azp":"` + protocol.DefaultCodexClientID + `","auth":{"chatgpt_account_id":"old-workspace"}}`)
	creds["id_token"] = oldID
	if err := protocol.WritePrivateJSON(path, raw); err != nil {
		t.Fatal(err)
	}
	newAccess := metadataFixtureToken(`{"email":"first@example.test","client_id":"` + protocol.DefaultCodexClientID + `","aud":"resource","auth":{"chatgpt_account_id":"new-workspace"}}`)
	response, _ := json.Marshal(protocol.TokenSet{AccessToken: newAccess, RefreshToken: "new-refresh"})
	calls := 0
	doer := refreshRecoveryDoer(func(context.Context, transport.Request) (*transport.Response, error) {
		calls++
		return &transport.Response{StatusCode: 200, Body: response}, nil
	})
	if err := refreshExistingExportAt(t.Context(), doer, "https://auth.example.test", "fallback", path, path, "first@example.test"); err != nil || calls != 1 {
		t.Fatal("valid workspace change was blocked", calls, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	result, err := decodeRefreshDocument(data)
	if err != nil {
		t.Fatal(err)
	}
	saved := result["accounts"].([]any)[0].(map[string]any)["credentials"].(map[string]any)
	if saved["chatgpt_account_id"] != "new-workspace" || saved["id_token"] != oldID || saved["refresh_token"] != "new-refresh" {
		t.Fatal("valid rotation lost the new grant or retained ID token")
	}
}

func TestProductionPendingRefreshCannotBecomeLoginAfterClientConflict(t *testing.T) {
	for _, operation := range []string{"regenerate", "reauthorize"} {
		for _, invalid := range []bool{false, true} {
			name := operation
			if invalid {
				name += "-invalid-recovery"
			}
			t.Run(name, func(t *testing.T) {
				clearCLISensitiveEnvironment(t)
				cfg := config.Default()
				cfg.OutputRoot = t.TempDir()
				cfg.AuthBase, cfg.ChatGPTBase = "http://127.0.0.1:1", "http://127.0.0.1:1"
				cfg.TLSProfile = "unavailable-profile"
				path := filepath.Join(cfg.OutputRoot, "client-change", "sub2api-import-oauth.json")
				original := refreshRotationFixture(t, path)
				cfg.CodexClientID = "fixture-client"
				raw, err := decodeRefreshDocument(original)
				if err != nil {
					t.Fatal(err)
				}
				raw["accounts"].([]any)[0].(map[string]any)["extra"].(map[string]any)["client_id"] = cfg.CodexClientID
				if err := protocol.WritePrivateJSON(path, raw); err != nil {
					t.Fatal(err)
				}
				original, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				doer := refreshRecoveryDoer(func(context.Context, transport.Request) (*transport.Response, error) {
					cancel()
					return &transport.Response{StatusCode: 200, Body: []byte(`{"access_token":"fixture-new-access","refresh_token":"fixture-rotated-refresh"}`)}, nil
				})
				if err := refreshExistingExportAt(ctx, doer, cfg.AuthBase, cfg.CodexClientID, path, path, "first@example.test"); !errors.Is(err, context.Canceled) {
					t.Fatal("cannot stage accepted refresh", err)
				}
				if invalid {
					if err := os.WriteFile(refreshRecoveryPath(path), []byte("{"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				st, err := store.New(cfg.OutputRoot)
				if err != nil {
					t.Fatal(err)
				}
				manager := jobs.NewManager(t.Context(), 1, st, nil)
				t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
				job, err := manager.Submit(jobs.Spec{ID: "client-change", Email: "first@example.test", Operation: operation})
				if err != nil {
					t.Fatal(err)
				}
				cfg.CodexClientID = protocol.DefaultCodexClientID
				vault := &offlineUnavailableVault{}
				runner := makeJobRunnerWithCredentials(cfg, manager, slog.New(slog.NewTextHandler(io.Discard, nil)), vault, true)
				err = runner(t.Context(), job, func(jobs.JobEvent) {})
				if !isLocalRefreshFailure(err) || vault.calls.Load() != 0 {
					t.Fatal("pending refresh was bypassed by a fresh login", vault.calls.Load(), err)
				}
				after, readErr := os.ReadFile(path)
				if readErr != nil || !bytes.Equal(original, after) {
					t.Fatal("invalid recovery changed the existing grant", readErr)
				}
				if !strings.Contains(err.Error(), "REFRESH_RECOVERY_INVALID") {
					t.Fatal("unexpected recovery error", err)
				}
				if _, err := os.Stat(refreshRecoveryPath(path)); err != nil {
					t.Fatal("unconfirmed rotation was discarded", err)
				}
			})
		}
	}
}
