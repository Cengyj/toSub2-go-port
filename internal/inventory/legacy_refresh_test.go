package inventory

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestLegacyRefreshIntentFencesRepeatedTokenAfterRestart(t *testing.T) {
	for _, consumed := range []bool{false, true} {
		t.Run(map[bool]string{false: "definite-rejection", true: "possibly-consumed"}[consumed], func(t *testing.T) {
			root := t.TempDir()
			repo := NewMetadata(root)
			a := account(11)
			creds := a["credentials"].(map[string]any)
			email, token := creds["email"].(string), creds["refresh_token"].(string)
			ctx, cancel := context.WithCancel(t.Context())
			finish, err := repo.StartLegacyRefresh(ctx, email, token, a, "first-refresh")
			if err != nil {
				t.Fatal(err)
			}
			cancel() // Receipt settlement must survive the requesting page.
			if err := finish(map[bool]LegacyRefreshOutcome{false: LegacyRefreshRejected, true: LegacyRefreshUnknown}[consumed]); err != nil {
				t.Fatal(err)
			}
			if err := finish(LegacyRefreshReusable); err != nil { // A repeated callback cannot change evidence.
				t.Fatal(err)
			}
			reopened := NewMetadata(root)
			err = reopened.CheckLegacyRefresh(t.Context(), email, token, a)
			if consumed != errors.Is(err, ErrLegacyRefreshUsed) || !consumed && err != nil {
				t.Fatal("preflight lost the previous token outcome", consumed, err)
			}
			next, err := reopened.StartLegacyRefresh(t.Context(), email, token, a, "second-refresh")
			if consumed {
				if !errors.Is(err, ErrLegacyRefreshUsed) {
					t.Fatal("previously submitted token admitted again", err)
				}
			} else {
				if err != nil {
					t.Fatal("definitely rejected attempt cannot retry", err)
				}
				if err := next(LegacyRefreshUnknown); err != nil {
					t.Fatal(err)
				}
			}
			creds["refresh_token"] = "independent-new-generation"
			if err := reopened.CheckLegacyRefresh(t.Context(), email, creds["refresh_token"].(string), a); err != nil {
				t.Fatal("old token blocked a new generation", err)
			}
		})
	}
}

func TestLegacyRefreshRejectedIntentCleanupFailureRemainsVisible(t *testing.T) {
	repo := NewMetadata(t.TempDir())
	a := account(12)
	creds := a["credentials"].(map[string]any)
	email, token := creds["email"].(string), creds["refresh_token"].(string)
	finish, err := repo.StartLegacyRefresh(t.Context(), email, token, a, "second-refresh")
	if err != nil {
		t.Fatal(err)
	}
	repo.removeFile = func(context.Context, string) error { return errors.New("synthetic removal failure") }
	if err := finish(LegacyRefreshRejected); !errors.Is(err, ErrUncertain) {
		t.Fatal("intent cleanup incorrectly confirmed", err)
	}
	reopened := NewMetadata(filepath.Dir(filepath.Dir(repo.root)))
	if err := reopened.CheckLegacyRefresh(t.Context(), email, token, a); !errors.Is(err, ErrLegacyRefreshUsed) {
		t.Fatal("unconfirmed cleanup allowed another grant request", err)
	}
}

func TestRefreshConfirmationRequiresOriginalIntent(t *testing.T) {
	repo := NewMetadata(t.TempDir())
	ctx := t.Context()
	grant := account(12)
	creds := grant["credentials"].(map[string]any)
	email, token := creds["email"].(string), creds["refresh_token"].(string)
	if err := repo.ConfirmReusableLegacyRefresh(ctx, token, "local-refresh"); !errors.Is(err, ErrUncertain) {
		t.Fatal("confirmed a missing refresh attempt", err)
	}
	key := hashParts("refresh", token)
	for _, op := range []string{"", "not a valid operation"} {
		intent := legacyUploadIntent{Schema: 1, Reference: key, At: repo.clock(), Confirmed: true, Operation: op}
		if err := repo.writeRecord(ctx, repo.legacyRefreshPath(key), intent); err != nil {
			t.Fatal(err)
		}
		if err := repo.ConfirmReusableLegacyRefresh(ctx, token, "local-refresh"); !errors.Is(err, ErrUnavailable) {
			t.Fatal("confirmed an unbound refresh marker", err)
		}
		if err := repo.CheckLegacyRefresh(ctx, email, token, grant); !errors.Is(err, ErrUnavailable) {
			t.Fatal("unbound refresh marker allowed another request", err)
		}
	}
}

func TestLegacyRefreshConfirmationCannotReleaseLaterAttempt(t *testing.T) {
	root := t.TempDir()
	repo := NewMetadata(root)
	a := account(13)
	creds := a["credentials"].(map[string]any)
	email, token := creds["email"].(string), creds["refresh_token"].(string)
	finish, err := repo.StartLegacyRefresh(t.Context(), email, token, a, "first-refresh")
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(LegacyRefreshUnknown); err != nil {
		t.Fatal(err)
	}
	repo = NewMetadata(root)
	for range 2 { // Interrupted local confirmation is idempotent.
		if err := repo.ConfirmReusableLegacyRefresh(t.Context(), token, "first-refresh"); err != nil {
			t.Fatal(err)
		}
	}
	finish, err = repo.StartLegacyRefresh(t.Context(), email, token, a, "second-refresh")
	if err != nil {
		t.Fatal("saved unrotated grant not reusable", err)
	}
	if err := finish(LegacyRefreshUnknown); err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfirmReusableLegacyRefresh(t.Context(), token, "first-refresh"); err != nil {
		t.Fatal(err)
	}
	if err := NewMetadata(root).CheckLegacyRefresh(t.Context(), email, token, a); !errors.Is(err, ErrLegacyRefreshUsed) {
		t.Fatal("older receipt released a later unknown request", err)
	}
}
