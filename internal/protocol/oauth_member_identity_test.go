package protocol

import (
	"errors"
	"testing"
)

func TestOAuthExportIdentityRejectsConflictingChatGPTMembers(t *testing.T) {
	for _, scenario := range []string{"metadata", "access", "nested-access", "id", "typed"} {
		t.Run(scenario, func(t *testing.T) {
			creds := map[string]any{"chatgpt_user_id": "member-one", "access_token": "opaque-access"}
			extra := map[string]any{}
			switch scenario {
			case "metadata":
				extra["chatgpt_user_id"] = "member-two"
			case "access":
				creds["access_token"] = identityFixtureToken(t, map[string]any{"chatgpt_user_id": "member-two"})
			case "nested-access":
				creds["access_token"] = identityFixtureToken(t, map[string]any{"chatgpt_user_id": "member-one", "https://api.openai.com/auth": map[string]any{"chatgpt_user_id": "member-two"}})
			case "id":
				creds["id_token"] = identityFixtureToken(t, map[string]any{"auth": map[string]any{"chatgpt_user_id": "member-two"}})
			case "typed":
				extra["chatgpt_user_id"] = 42
			}
			if err := ValidateOAuthExportIdentity(creds, extra, ""); !errors.Is(err, ErrOAuthExportIdentity) {
				t.Fatal("conflicting explicit member evidence accepted", err)
			}
		})
	}
}

func TestOAuthExportMemberIdentityKeepsSeparateNamespacesAndWorkspaceHistory(t *testing.T) {
	creds := map[string]any{"chatgpt_user_id": "member-one", "user_id": "different-namespace", "chatgpt_account_id": "current"}
	creds["access_token"] = identityFixtureToken(t, map[string]any{"sub": "oidc-subject", "user_id": "oidc-user", "auth": map[string]any{"chatgpt_user_id": "member-one", "chatgpt_account_id": "current"}})
	creds["id_token"] = identityFixtureToken(t, map[string]any{"sub": "other-subject-namespace", "auth": map[string]any{"chatgpt_user_id": "member-one", "chatgpt_account_id": "previous"}})
	if err := ValidateOAuthExportIdentity(creds, nil, ""); err != nil {
		t.Fatal("separate subject namespaces or retained workspace rejected", err)
	}
	if err := ValidateOAuthExportIdentity(map[string]any{"access_token": "opaque-access"}, nil, ""); err != nil {
		t.Fatal("missing legacy member evidence rejected", err)
	}
}
