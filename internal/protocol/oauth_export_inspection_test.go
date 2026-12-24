package protocol

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestInspectOAuthExportKeepsEvidencePrivateAndRequestLocal(t *testing.T) {
	access := identityFixtureToken(t, map[string]any{
		"client_id": DefaultCodexClientID, "email": "owner@example.test", "exp": 1900000000,
		"auth": map[string]any{"chatgpt_account_id": "current", "chatgpt_user_id": "member", "chatgpt_plan_type": "pro"},
	})
	id := identityFixtureToken(t, map[string]any{
		"aud": DefaultCodexClientID, "sub": "different-namespace",
		"auth": map[string]any{"chatgpt_account_id": "previous", "chatgpt_user_id": "member"},
	})
	creds := map[string]any{"access_token": access, "id_token": id}
	want := ExtractOAuthTokenMetadata(TokenSet{AccessToken: access, IDToken: id})
	for range 2 {
		got, err := InspectOAuthExport(creds, nil, "owner@example.test")
		if err != nil || got.Metadata != want || got.Access["client_id"] != DefaultCodexClientID || got.ID["sub"] != "different-namespace" {
			t.Fatal("lost original evidence or substituted the previous workspace", err)
		}
		if raw, err := json.Marshal(got); err != nil || string(raw) != "{}" {
			t.Fatal("private claims escaped via JSON", err)
		}
		got.Access["client_id"] = "another-request"
		delete(got.ID, "sub")
	}
	for _, bad := range []any{"malformed.!.token", "bad token", id, false} {
		creds["access_token"] = bad
		creds["chatgpt_account_id"] = "current"
		got, err := InspectOAuthExport(creds, nil, "")
		if !errors.Is(err, ErrOAuthExportIdentity) || !reflect.DeepEqual(got, OAuthExportClaims{}) {
			t.Fatal("retained claims for a rejected identity", err)
		}
	}
}
