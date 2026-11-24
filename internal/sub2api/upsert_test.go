package sub2api

import (
	"context"
	"encoding/json"
	"net/http"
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
