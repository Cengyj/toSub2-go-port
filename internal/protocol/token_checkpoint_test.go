package protocol

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testIssuedGrant() SavedOAuthGrant {
	claims, _ := json.Marshal(map[string]any{"email": "issued@example.test", "sid": "account-fixture"})
	return SavedOAuthGrant{Version: 1, Email: "issued@example.test", AuthorizationMethod: "chatgpt", ClientID: DefaultCodexClientID, RedirectURI: DefaultCodexRedirectURI, ChatGPTBase: "https://chatgpt.com", AuthBase: "https://auth.openai.com", Tokens: TokenSet{AccessToken: "issued-access", RefreshToken: "issued-refresh", IDToken: "header." + base64.RawURLEncoding.EncodeToString(claims) + ".signature"}}
}

func TestIssuedGrantExportReceiptMatchesOnlyVerifiedWrite(t *testing.T) {
	dir := t.TempDir()
	path, out := filepath.Join(dir, "grant.json"), filepath.Join(dir, "export.json")
	grant := testIssuedGrant()
	if err := WriteSavedOAuthGrant(path, grant); err != nil {
		t.Fatal(err)
	}
	var original []byte
	result, err := FinalizeSavedOAuthGrant(t.Context(), grant, FlowOptions{Email: grant.Email, GrantPath: path, OutputPath: out, CommitExport: func() error {
		data, err := os.ReadFile(out)
		if err != nil {
			return err
		}
		original = data
		return os.WriteFile(out, append([]byte("\n"), data...), 0600)
	}})
	if err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(out)
	if err != nil || len(original) == 0 || bytes.Equal(original, current) {
		t.Fatal("fixture did not change the already verified file", err)
	}
	digest := sha256.Sum256(original)
	receipt := result.VerifiedExport()
	if !receipt.Matches(path, out, digest) || receipt.Matches(path, out, sha256.Sum256(current)) ||
		receipt.Matches(path+"-other", out, digest) || receipt.Matches(path, out+"-other", digest) {
		t.Fatal("receipt did not identify the original operation, destination and exact bytes")
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var projection FlowResult
	if err := json.Unmarshal(encoded, &projection); err != nil || projection.VerifiedExport() != nil || bytes.Contains(encoded, []byte(dir)) {
		t.Fatal("writer evidence escaped the private result", err)
	}
	withoutOutput, err := FinalizeSavedOAuthGrant(t.Context(), grant, FlowOptions{Email: grant.Email})
	if err != nil || withoutOutput.VerifiedExport() != nil {
		t.Fatal("in-memory export acquired a writer receipt", err)
	}
}

func TestIssuedGrantFinalizationIsLocalAndContainsNoLoginProgress(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "oauth-grant.json")
	grant := testIssuedGrant()
	if err := WriteSavedOAuthGrant(path, grant); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	for _, key := range []string{"cookies", "callback", "codeVerifier", "state", "web", "session"} {
		if strings.Contains(string(data), `"`+key+`"`) {
			t.Fatal("persisted authentication progress", key)
		}
	}
	saved, err := ReadSavedOAuthGrant(path)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "oauth.json")
	result, err := FinalizeSavedOAuthGrant(context.Background(), saved, FlowOptions{Email: grant.Email, GrantPath: path, OutputPath: out})
	if err != nil || len(result.Export.Accounts) != 1 {
		t.Fatal("local finalization failed", err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("issued receipt not retired", err)
	}
	if result.Export.Accounts[0].Credentials.RefreshToken != grant.Tokens.RefreshToken {
		t.Fatal("issued grant changed")
	}
}
func TestIssuedGrantRejectsOldProgressAndAccountMismatch(t *testing.T) {
	grant := testIssuedGrant()
	if _, err := FinalizeSavedOAuthGrant(t.Context(), Checkpoint{Stage: "callback_ready"}, FlowOptions{Email: grant.Email}); err == nil {
		t.Fatal("old login progress accepted")
	}
	if _, err := FinalizeSavedOAuthGrant(t.Context(), grant, FlowOptions{Email: "another@example.test"}); err == nil {
		t.Fatal("account mismatch accepted")
	}
	if _, err := FinalizeSavedOAuthGrant(t.Context(), grant, FlowOptions{Email: grant.Email, AuthorizationMethod: "unsupported"}); err == nil {
		t.Fatal("client mismatch accepted")
	}
	path := filepath.Join(t.TempDir(), "grant.json")
	data, _ := json.Marshal(grant)
	var raw map[string]any
	json.Unmarshal(data, &raw)
	raw["cookies"] = []any{}
	if err := WritePrivateJSON(path, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSavedOAuthGrant(path); err == nil {
		t.Fatal("session-bearing grant accepted")
	}
}
