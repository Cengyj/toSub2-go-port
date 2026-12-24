package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

func TestCLIAuthorizationRequiresSupportedIdentity(t *testing.T) {
	for _, method := range []string{"", "chatgpt", "invalid"} {
		_, err := config.Parse([]string{"--email=owner@example.test", "--authorization-method=" + method})
		if (err == nil) != (method != "invalid") {
			t.Errorf("unexpected CLI validation for %q: %v", method, err)
		}
	}
}

func TestCLISavedGrantRequiresConfiguredClient(t *testing.T) {
	path := filepath.Join(t.TempDir(), "grant.json")
	grant := cliTestGrant("owner@example.test")
	grant.ClientID = "configured-client"
	if err := protocol.WriteSavedOAuthGrant(path, grant); err != nil {
		t.Fatal(err)
	}
	c := config.CLIConfig{CompleteOAuthGrant: path}
	if _, err := cliAccountEmail(c, protocol.DefaultCodexClientID); err == nil {
		t.Fatal("foreign grant accepted with the default OAuth client")
	}
	if got, err := cliAccountEmail(c, grant.ClientID); err != nil || got != grant.Email {
		t.Fatal("configured client was not accepted", err)
	}
	grant.AuthorizationMethod = "retired-method"
	if err := protocol.WritePrivateJSON(path, grant); err != nil {
		t.Fatal(err)
	}
	if _, err := cliAccountEmail(c, grant.ClientID); err == nil {
		t.Fatal("explicit unsupported method was accepted for local completion")
	}
}

func TestRefreshRejectsUnsupportedClientBeforeSending(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		credentialClient, extraClient any
	}{
		{"credentials", "foreign-client", nil},
		{"extra", nil, "foreign-client"},
		{"conflict", protocol.DefaultCodexClientID, "foreign-client"},
		{"wrong-type", true, nil},
		{"whitespace", nil, " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "import.json")
			credentials := map[string]any{"email": "owner@example.test", "refresh_token": "fixture-refresh"}
			extra := map[string]any{}
			if tc.credentialClient != nil {
				credentials["client_id"] = tc.credentialClient
			}
			if tc.extraClient != nil {
				extra["client_id"] = tc.extraClient
			}
			doc := map[string]any{"type": "sub2api-data", "version": 1, "accounts": []any{map[string]any{"credentials": credentials, "extra": extra}}}
			if err := protocol.WritePrivateJSON(path, doc); err != nil {
				t.Fatal(err)
			}
			if _, err := cliAccountEmail(config.CLIConfig{RefreshSub2API: path}, protocol.DefaultCodexClientID); err == nil {
				t.Fatal("CLI preflight accepted an unsupported client")
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			doer := refreshRecoveryDoer(func(context.Context, transport.Request) (*transport.Response, error) {
				calls++
				return &transport.Response{StatusCode: 200, Body: []byte(`{"access_token":"unexpected"}`)}, nil
			})
			err = refreshExistingFile(t.Context(), doer, "https://auth.example.test", protocol.DefaultCodexClientID, path, "owner@example.test")
			after, readErr := os.ReadFile(path)
			if !isLocalRefreshFailure(err) || calls != 0 || readErr != nil || !bytes.Equal(before, after) {
				t.Fatalf("unsupported client reached refresh or changed the source: requests=%d error=%v", calls, err)
			}
		})
	}
}
