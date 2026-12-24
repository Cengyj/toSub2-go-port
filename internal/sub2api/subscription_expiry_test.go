package sub2api

import (
	"encoding/json"
	"errors"
	"testing"
	"tosub2-go-port/internal/protocol"
)

func TestUploadNormalizesSavedSubscriptionClaimWithoutMutatingSource(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		want  string
	}{
		{"provider-active-until", "2031-01-01T08:00:00+08:00", "2031-01-01T00:00:00Z"},
		{"provider-explicit-unknown", nil, ""},
		{"provider-invalid-date", "synthetic-invalid", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := oauthMetadataFixtureJWT(t, map[string]any{"auth": map[string]any{"chatgpt_account_id": "workspace", "chatgpt_plan_type": "plus", "chatgpt_subscription_active_until": tc.value}})
			source := uploadFixtureAccount("expiry@example.test", token)
			c := source["credentials"].(map[string]any)
			c["client_id"] = protocol.DefaultCodexClientID
			c["chatgpt_account_id"] = "workspace"
			c["plan_type"] = "plus"
			before, _ := json.Marshal(source)
			payload, err := BuildUploadPayload([]map[string]any{source}, UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			built := payload["accounts"].([]any)[0].(map[string]any)
			incoming := built["credentials"].(map[string]any)
			if got, reported := incoming["subscription_expires_at"]; !reported || got != tc.want {
				t.Fatalf("subscription expiry=%v reported=%v want=%q", got, reported, tc.want)
			}
			body, err := BuildScopedCodexImport(built, true)
			if err != nil {
				t.Fatal(err)
			}
			var projected map[string]any
			if err := json.Unmarshal([]byte(body["content"].(string)), &projected); err != nil {
				t.Fatal(err)
			}
			if _, forwarded := projected["subscription_expires_at"]; forwarded {
				t.Fatal("scoped import forwarded an unsupported credential field")
			}
			after, _ := json.Marshal(source)
			if string(before) != string(after) {
				t.Fatal("upload normalization rewrote the saved grant")
			}
		})
	}
}

func TestUploadDoesNotBorrowExpiryFromMismatchedSavedClaims(t *testing.T) {
	for i, change := range []func(map[string]any){
		func(c map[string]any) { c["chatgpt_account_id"] = "different-workspace" },
		func(c map[string]any) { c["plan_type"] = "free" },
	} {
		c := map[string]any{"chatgpt_account_id": "workspace", "plan_type": "plus", "access_token": oauthMetadataFixtureJWT(t, map[string]any{"auth": map[string]any{"chatgpt_account_id": "workspace", "chatgpt_plan_type": "plus", "chatgpt_subscription_active_until": "2031-01-01T00:00:00Z"}})}
		change(c)
		err := normalizeOAuthAuthorization(c, map[string]any{})
		if i == 0 && !errors.Is(err, protocol.ErrOAuthExportIdentity) {
			t.Fatal("a contradictory current workspace must reject the upload")
		}
		if i != 0 && err != nil {
			t.Fatal(err)
		}
		if stringValue(c["subscription_expires_at"]) != "" {
			t.Fatal("normalization borrowed another workspace or tier's expiry")
		}
	}
}
