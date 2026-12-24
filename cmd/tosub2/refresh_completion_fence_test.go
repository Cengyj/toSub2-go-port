package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/transport"
)

func TestUnrotatedRefreshCannotBypassPendingCompletionAtAnotherDestination(t *testing.T) {
	for _, returnedToken := range []string{"", "fixture-old-refresh"} {
		name := "omitted-token"
		if returnedToken != "" {
			name = "same-token"
		}
		for _, failure := range []string{"cancellation", "identity-conflict"} {
			t.Run(name+"/"+failure, func(t *testing.T) {
				root := t.TempDir()
				source := filepath.Join(root, "source.json")
				target := filepath.Join(root, "first-output.json")
				other := filepath.Join(root, "second-output.json")
				before := refreshRotationFixture(t, source)
				access := "fixture-new-access"
				if failure == "identity-conflict" {
					access = metadataFixtureToken(`{"email":"other@example.test","client_id":"fixture-client"}`)
				}
				body, err := json.Marshal(map[string]string{"access_token": access, "refresh_token": returnedToken})
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				calls := 0
				doer := refreshRecoveryDoer(func(context.Context, transport.Request) (*transport.Response, error) {
					calls++
					if failure == "cancellation" {
						cancel()
					}
					return &transport.Response{StatusCode: 200, Body: body}, nil
				})
				refresh := func(ctx context.Context, output string) error {
					// Reopen metadata on every call, as another process would.
					return refreshExistingExportWithInventory(ctx, doer, "https://auth.example.test", "fallback", source, output, "first@example.test", inventory.NewMetadata(root))
				}
				if err := refresh(ctx, target); !isLocalRefreshFailure(err) || calls != 1 {
					t.Fatalf("accepted grant did not remain pending: requests=%d error=%v", calls, err)
				}
				if _, err := os.Stat(refreshRecoveryPath(target)); err != nil {
					t.Fatal("accepted grant recovery missing", err)
				}
				if err := refresh(t.Context(), other); !errors.Is(err, inventory.ErrLegacyRefreshUsed) || calls != 1 {
					t.Fatalf("another destination bypassed pending completion: requests=%d error=%v", calls, err)
				}
				after, err := os.ReadFile(source)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatal("pending completion changed the source", err)
				}
				if _, err := os.Stat(other); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("blocked destination was written", err)
				}
				if failure == "identity-conflict" {
					if err := refresh(t.Context(), target); !isLocalRefreshFailure(err) || calls != 1 {
						t.Fatal("conflicting accepted grant was resent", calls, err)
					}
					return
				}
				if err := refresh(t.Context(), target); err != nil || calls != 1 {
					t.Fatal("local completion did not restore the accepted grant", calls, err)
				}
				if err := refresh(t.Context(), other); err != nil || calls != 2 {
					t.Fatal("completed unchanged token could not be explicitly reused", calls, err)
				}
			})
		}
	}
}
