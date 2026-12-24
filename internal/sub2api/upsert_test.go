package sub2api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func uploadFixtureAccount(email, access string) map[string]any {
	return map[string]any{
		"name": "oauth---" + email, "platform": "openai", "type": "oauth",
		"credentials": map[string]any{"email": email, "access_token": access, "refresh_token": "fixture-new-refresh", "id_token": "fixture-new-id", "chatgpt_account_id": "fixture-new-workspace"},
		"extra":       map[string]any{"codex_fingerprint_mode": "full", "plan_type": "pro"},
	}
}

func uploadFixturePayload(accounts ...map[string]any) map[string]any {
	return map[string]any{"accounts": accounts}
}

func writeUploadFixture(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Error(err)
	}
}

func TestUploadLockWaitCanBeCanceled(t *testing.T) {
	unlock, err := lockBackendUpload(context.Background(), "fixture-backend")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := lockBackendUpload(ctx, "fixture-backend"); err != context.DeadlineExceeded {
		t.Fatal("waiting upload did not obey cancellation", err)
	}
}

func TestScopedUploadDeduplicatesGrantAndKeepsDistinctMembers(t *testing.T) {
	makeRow := func(user, workspace, access string) map[string]any {
		row := uploadFixtureAccount("one@example.test", access)
		creds := row["credentials"].(map[string]any)
		creds["chatgpt_user_id"], creds["chatgpt_account_id"] = user, workspace
		return row
	}
	first := makeRow("member-a", "shared-workspace", "one")
	second := makeRow("member-b", "shared-workspace", "two")
	third := makeRow("member-a", "other-workspace", "three")
	rows, skipped, err := decodeOAuthUpload(uploadFixturePayload(first, second, first, third))
	if err != nil || skipped != 1 || len(rows) != 3 {
		t.Fatalf("distinct members and grants: got=%d skipped=%d err=%v", len(rows), skipped, err)
	}
	if _, _, err := decodeOAuthUpload(uploadFixturePayload(first, makeRow("member-a", "shared-workspace", "newer"))); err != errScopedConflictingGrants {
		t.Fatal("accepted two generations for the same authorization", err)
	}
}

func TestScopedUpdateReceiptRequiresTransferAndRecovery(t *testing.T) {
	for _, scenario := range []string{"updated", "created", "finish-failed", "recovery-failed"} {
		t.Run(scenario, func(t *testing.T) {
			var posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /" + scopedImportPath:
					posts.Add(1)
					if scenario == "created" {
						writeUploadFixture(t, w, scopedResult("created", 41, ""))
					} else {
						writeUploadFixture(t, w, scopedResult("updated", 41, ""))
					}
				case "GET /api/v1/admin/accounts/41":
					if scenario == "recovery-failed" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					writeUploadFixture(t, w, map[string]any{"code": 0, "data": map[string]any{
						"id": 41, "platform": "openai", "type": "oauth", "status": "active",
					}})
				default:
					t.Error("unexpected request")
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			updates := 0
			cfg := Config{BaseURL: server.URL, APIKey: testScopedKey, OnAccountUpdated: func(email string, id int64) {
				updates++
				if email != "one@example.test" || id != 41 {
					t.Error("receipt did not use the normalized grant email and confirmed ID")
				}
			}}
			if scenario == "finish-failed" {
				cfg.StartGrantTransfer = func(context.Context, map[string]any) (func(error) error, error) {
					return func(error) error { return errors.New("synthetic receipt failure") }, nil
				}
			}
			row := uploadFixtureAccount("ONE@example.test", "synthetic-access")
			row["name"] = "wrong@example.test"
			_, err := New(cfg).Upload(t.Context(), uploadFixturePayload(row, row))
			wantUpdates := 0
			if scenario == "updated" {
				wantUpdates = 1
			}
			if (err != nil) != (scenario == "finish-failed" || scenario == "recovery-failed") || posts.Load() != 1 || updates != wantUpdates {
				t.Fatal("wrong deduplication or receipt outcome", posts.Load(), updates, err)
			}
		})
	}
}
