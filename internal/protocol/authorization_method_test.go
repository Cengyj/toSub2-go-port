package protocol

import (
	"context"
	"errors"
	"testing"

	"tosub2-go-port/internal/transport"
)

func TestUnsupportedAuthorizationRejectedBeforeAnyDispatch(t *testing.T) {
	doer := insightFixtureDoer(func(context.Context, transport.Request) (*transport.Response, error) {
		t.Error("unsupported authorization issued a request")
		return nil, errors.New("unexpected request")
	})
	flow := NewFlow(NewClient(doer, nil, ""), FlowOptions{Email: "owner@example.test", AuthorizationMethod: "unsupported"})
	if _, err := flow.Run(t.Context()); err == nil {
		t.Fatal("login accepted unsupported authorization")
	}
	if _, err := flow.LoginWeb(t.Context()); err == nil {
		t.Fatal("web login accepted unsupported authorization")
	}
	if _, err := flow.RunOAuth(t.Context()); err == nil {
		t.Fatal("authorization accepted unsupported method")
	}
	creds := insightTestCredentials()
	creds.AuthorizationMethod = "unsupported"
	client := &InsightsClient{Transport: doer}
	if _, err := client.Models(t.Context(), creds); err == nil {
		t.Fatal("model discovery accepted unsupported authorization")
	}
	for _, query := range []func(context.Context, InsightCredentials, InsightsOptions) InsightResult{client.Query, client.QuerySubscription} {
		got := query(t.Context(), creds, InsightsOptions{})
		if len(got.AttemptedComponents) != 0 || len(got.Errors) != 1 || got.Errors[0].Code != "invalid_credentials" {
			t.Fatal("query accepted unsupported authorization")
		}
	}
}

func TestCodexOAuthClientRequiresConsistentClientEvidence(t *testing.T) {
	type fields = map[string]any
	for _, tc := range []struct {
		name                           string
		credentials, extra, access, id fields
		present, compatible            bool
	}{
		{"omitted", nil, nil, nil, nil, false, true},
		{"matching client", fields{"client_id": DefaultCodexClientID}, nil, nil, nil, true, true},
		{"access audience is a resource", nil, nil, fields{"aud": "https://resource.invalid"}, nil, false, true},
		{"access party", nil, nil, fields{"azp": DefaultCodexClientID}, nil, true, true},
		{"access client mismatch", fields{"client_id": DefaultCodexClientID}, nil, fields{"azp": "foreign"}, nil, false, false},
		{"id single", nil, nil, nil, fields{"aud": DefaultCodexClientID}, true, true},
		{"id multiple", nil, nil, nil, fields{"azp": DefaultCodexClientID, "aud": []any{DefaultCodexClientID, "other"}}, true, true},
		{"id missing party", nil, nil, nil, fields{"aud": []any{DefaultCodexClientID, "other"}}, false, false},
		{"id wrong audience", nil, nil, nil, fields{"aud": "other"}, false, false},
		{"id empty audience", nil, nil, nil, fields{"aud": []any{}}, false, false},
		{"invalid client", fields{"client_id": 42}, nil, nil, nil, false, false},
		{"custom client", nil, fields{"client_id": "configured-client"}, nil, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			present, compatible := CodexOAuthClient(tc.credentials, tc.extra, tc.access, tc.id)
			if present != tc.present || compatible != tc.compatible {
				t.Fatalf("got present=%v compatible=%v", present, compatible)
			}
		})
	}
}

func TestIssuedGrantAndExportRejectForeignClientClaims(t *testing.T) {
	for _, access := range []bool{false, true} {
		grant := testIssuedGrant()
		if access {
			grant.Tokens.AccessToken = identityFixtureToken(t, map[string]any{"azp": "foreign-client"})
		} else {
			grant.Tokens.IDToken = identityFixtureToken(t, map[string]any{"aud": "foreign-client", "email": grant.Email})
		}
		if _, err := BuildSub2APIOAuthExport(grant.Tokens, grant.ClientID, grant.Email, "", 1, 1, 1); err == nil {
			t.Error("foreign client became a Codex export")
		}
		if err := grant.validate(FlowOptions{Email: grant.Email, ChatGPTBase: grant.ChatGPTBase, AuthBase: grant.AuthBase}); err == nil {
			t.Error("foreign client accepted as local grant")
		}
		grant.ClientID = "foreign-client"
		exported, err := BuildSub2APIOAuthExport(grant.Tokens, grant.ClientID, grant.Email, "", 1, 1, 1)
		if err != nil || exported.Accounts[0].Credentials.ClientID != grant.ClientID {
			t.Fatal("explicitly configured matching client unavailable")
		}

	}
}

func TestAuthorizationCodeExchangeAlwaysRequiresAllTokenTypes(t *testing.T) {
	for _, client := range []string{DefaultCodexClientID, "configured-client"} {
		for _, response := range []string{`{"access_token":"synthetic"}`, `{"access_token":"synthetic","refresh_token":"synthetic"}`, `{"access_token":"synthetic","id_token":"synthetic"}`} {
			calls := 0
			transportClient := insightFixtureDoer(func(_ context.Context, r transport.Request) (*transport.Response, error) {
				calls++
				if r.URL != "https://auth.example.test/oauth/token" {
					t.Fatal("unexpected token endpoint")
				}
				return insightResponse(200, response), nil
			})
			if _, err := ExchangeOAuthCode(t.Context(), transportClient, "https://auth.example.test", client, "code", "verifier", DefaultCodexRedirectURI); err == nil || calls != 1 {
				t.Fatal("incomplete exchange accepted or retried")
			}
		}
	}
}

func TestOAuthOptionalExpiryCannotDiscardIssuedGrant(t *testing.T) {
	for _, tc := range []struct {
		expiry any
		want   int
	}{
		{3600, 3600}, {"3600", 3600}, {-1, 0}, {"invalid", 0}, {nil, 0}, {map[string]any{"invalid": true}, 0},
	} {
		calls := 0
		client := insightFixtureDoer(func(_ context.Context, r transport.Request) (*transport.Response, error) {
			calls++
			return insightResponse(200, string(insightJSON(map[string]any{"access_token": "synthetic", "refresh_token": "renewable", "id_token": "identity", "expires_in": tc.expiry}))), nil
		})
		grant, err := ExchangeOAuthCode(t.Context(), client, "https://auth.example.test", DefaultCodexClientID, "code", "verifier", DefaultCodexRedirectURI)
		if err != nil || calls != 1 || grant.ExpiresIn != tc.want || grant.AccessToken != "synthetic" || grant.RefreshToken != "renewable" || grant.IDToken != "identity" {
			t.Fatal("optional expiry changed the grant or repeated a single-use exchange")
		}
	}
}
