package inventory

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
)

func automaticFreshGrant(n int, suffix string) map[string]any {
	a := account(n)
	c := a["credentials"].(map[string]any)
	c["access_token"], c["refresh_token"] = "synthetic-new-access-"+suffix, "synthetic-new-refresh-"+suffix
	return a
}

func TestAutomaticUploadRejectsUsedTokensAndUnresolvedIdentity(t *testing.T) {
	for _, outcome := range []LegacyUploadOutcome{LegacyUploadSaved, LegacyUploadUnknown} {
		t.Run(map[LegacyUploadOutcome]string{LegacyUploadSaved: "saved", LegacyUploadUnknown: "unknown"}[outcome], func(t *testing.T) {
			r, protector := setup(t)
			finish, err := r.StartAutomaticUpload(t.Context(), account(1))
			if err != nil {
				t.Fatal(err)
			}
			if err := finish(outcome); err != nil {
				t.Fatal(err)
			}
			reopened := New(filepath.Dir(filepath.Dir(r.root)), protector)
			if err := reopened.CheckAutomaticUpload(t.Context(), account(1)); !errors.Is(err, ErrGrantOwned) {
				t.Fatal("same grant became automatically repeatable", err)
			}
			loginErr := reopened.CheckAutomaticLogin(t.Context(), account(1))
			freshErr := reopened.CheckAutomaticUpload(t.Context(), automaticFreshGrant(1, "fresh"))
			if outcome == LegacyUploadSaved {
				if loginErr != nil || freshErr != nil {
					t.Fatal("confirmed prior transfer blocked fresh authorization", loginErr, freshErr)
				}
			} else if !errors.Is(loginErr, ErrGrantOwned) || !errors.Is(freshErr, ErrGrantOwned) {
				t.Fatal("unresolved transfer allowed another login or grant", loginErr, freshErr)
			}
			// Explicit manual recovery retains its established behavior.
			manual, err := reopened.StartLegacyUpload(t.Context(), account(1))
			if err != nil {
				t.Fatal("automatic fence changed manual recovery", err)
			}
			if err := manual(LegacyUploadRejected); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAutomaticUploadFreshGrantRearmsIdentityAndRestoresOnRejection(t *testing.T) {
	for _, outcome := range []LegacyUploadOutcome{LegacyUploadUnknown, LegacyUploadRejected} {
		t.Run(map[LegacyUploadOutcome]string{LegacyUploadUnknown: "unknown", LegacyUploadRejected: "rejected"}[outcome], func(t *testing.T) {
			r, _ := setup(t)
			finish, err := r.StartAutomaticUpload(t.Context(), account(1))
			if err != nil || finish(LegacyUploadSaved) != nil {
				t.Fatal("first confirmed transfer failed", err)
			}
			fresh := automaticFreshGrant(1, "second")
			finish, err = r.StartAutomaticUpload(t.Context(), fresh)
			if err != nil || finish(outcome) != nil {
				t.Fatal("fresh transfer failed", err)
			}
			if err := r.CheckAutomaticUpload(t.Context(), account(1)); !errors.Is(err, ErrGrantOwned) {
				t.Fatal("old confirmed grant was released", err)
			}
			for _, next := range []map[string]any{fresh, automaticFreshGrant(1, "third")} {
				err := r.CheckAutomaticUpload(t.Context(), next)
				if outcome == LegacyUploadUnknown && !errors.Is(err, ErrGrantOwned) || outcome == LegacyUploadRejected && err != nil {
					t.Fatal("identity fence did not retain the exact outcome", err)
				}
			}
		})
	}
}

func TestManualUploadRearmsConfirmedIdentityForAutomaticUse(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	first := account(1)
	second := automaticFreshGrant(1, "second")
	third := automaticFreshGrant(1, "third")
	finish, err := r.StartAutomaticUpload(ctx, first)
	if err != nil || finish(LegacyUploadSaved) != nil {
		t.Fatal("could not confirm the first transfer", err)
	}

	manual := func(outcome LegacyUploadOutcome) {
		t.Helper()
		finish, err := r.StartLegacyUpload(ctx, second)
		if err != nil {
			t.Fatal("explicit manual retry was blocked", err)
		}
		if err := finish(outcome); err != nil {
			t.Fatal(err)
		}
	}
	check := func(pending bool) {
		t.Helper()
		reopened := New(filepath.Dir(filepath.Dir(r.root)), protector)
		if err := reopened.CheckAutomaticUpload(ctx, first); !errors.Is(err, ErrGrantOwned) {
			t.Fatal("the first token receipt was lost", err)
		}
		for _, err := range []error{reopened.CheckAutomaticLogin(ctx, first), reopened.CheckAutomaticUpload(ctx, third)} {
			if pending && !errors.Is(err, ErrGrantOwned) || !pending && err != nil {
				t.Fatalf("automatic use disagrees with pending manual transfer (%t): %v", pending, err)
			}
		}
	}

	manual(LegacyUploadRejected)
	check(false)
	if err := r.CheckAutomaticUpload(ctx, second); err != nil {
		t.Fatal("rejection retained a new token intent", err)
	}
	manual(LegacyUploadUnknown)
	check(true)
	manual(LegacyUploadRejected)
	check(true)
	manual(LegacyUploadSaved)
	check(false)
	if err := r.CheckAutomaticUpload(ctx, second); !errors.Is(err, ErrGrantOwned) {
		t.Fatal("a confirmed manual grant became repeatable", err)
	}
}

func TestAutomaticUploadUnknownBlocksLaterCredentialSource(t *testing.T) {
	r, protector := setup(t)
	finish, err := r.StartAutomaticUpload(t.Context(), account(1))
	if err != nil || finish(LegacyUploadUnknown) != nil {
		t.Fatal("unknown account transfer failed", err)
	}
	reopened := New(filepath.Dir(filepath.Dir(r.root)), protector)
	batch, err := reopened.Import(t.Context(), "after-unknown", []File{wrapped(automaticFreshGrant(1, "imported"), account(2))})
	if err != nil || len(batch.Results) != 2 || batch.Results[0].Code != "LEGACY_UPLOAD_INTENT" || batch.Results[1].Code != "SAVED_AVAILABLE" {
		t.Fatalf("cross-source ownership was lost: %v", err)
	}
	blocked, err := reopened.Get(t.Context(), batch.Results[0].ID)
	if err != nil || blocked.State != "upload_unknown" {
		t.Fatal("unknown identity was projected as usable", err)
	}
	claimed, err := reopened.Claim(t.Context(), "cpa", instance, 1, 1, "independent-source")
	if err != nil || claimed.ID != batch.Results[1].ID {
		t.Fatal("unknown source blocked an independent account or was reclaimed", err)
	}
}

func TestAutomaticUploadSharesLiveInventoryAndAliasOwnership(t *testing.T) {
	r, protector := setup(t)
	item := importItem(t, r, 1)
	reopened := New(filepath.Dir(filepath.Dir(r.root)), protector)
	finish, err := r.StartAutomaticUpload(t.Context(), account(1))
	if err != nil {
		t.Fatal(err)
	}
	if other, err := reopened.StartAutomaticUpload(t.Context(), account(1)); !errors.Is(err, ErrConflict) {
		if other != nil {
			_ = other(LegacyUploadUnknown)
		}
		t.Fatal("second repository acquired the same live grant", err)
	}
	if _, err := reopened.ClaimSelected(t.Context(), "cpa", instance, 1, 1, "overlap", Selection{ID: item.ID, Revision: item.Revision}); !errors.Is(err, ErrConflict) {
		t.Fatal("inventory claimed the live account source", err)
	}
	if err := finish(LegacyUploadRejected); err != nil {
		t.Fatal(err)
	}
	item = take(t, reopened, "inventory-first")
	if err := r.CheckAutomaticUpload(t.Context(), account(1)); !errors.Is(err, ErrConflict) {
		t.Fatal("account source stole inventory claim", err)
	}
	item = move(t, reopened, item, Update{State: "dispatching", Code: "upload_intent", Binding: "inventory-binding", Digest: hashParts("inventory-body")})
	item = move(t, reopened, item, Update{State: "upload_unknown", Code: "response_lost"})
	if err := r.CheckAutomaticLogin(t.Context(), automaticFreshGrant(1, "new-login")); !errors.Is(err, ErrGrantOwned) {
		t.Fatal("fresh login bypassed unknown credential ownership", err)
	}
}

func TestAutomaticUploadPreparationFailureReleasesOwnMarkers(t *testing.T) {
	r, _ := setup(t)
	finish, err := r.StartAutomaticUpload(t.Context(), account(1))
	if err != nil || finish(LegacyUploadSaved) != nil {
		t.Fatal("first confirmed transfer failed", err)
	}
	fresh := automaticFreshGrant(1, "failure")
	// The third protected write rearms the existing identity after two new
	// token intents. A failed preparation made no network attempt.
	write := r.writeFile
	writes, failAt := 0, 3
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		writes++
		if writes == failAt {
			return io.ErrClosedPipe
		}
		return write(ctx, path, data)
	}
	if finish, err := r.StartAutomaticUpload(t.Context(), fresh); err == nil {
		_ = finish(LegacyUploadUnknown)
		t.Fatal("injected identity write failure was ignored")
	}
	failAt = 0
	if err := r.CheckAutomaticUpload(t.Context(), fresh); err != nil {
		t.Fatal("unsent preparation left a false ownership marker", err)
	}
	if err := r.CheckAutomaticUpload(t.Context(), account(1)); !errors.Is(err, ErrGrantOwned) {
		t.Fatal("rollback removed old successful token receipts", err)
	}
	finish, err = r.StartAutomaticUpload(t.Context(), fresh)
	if err != nil {
		t.Fatal("failed preparation leaked an OS lease", err)
	}
	failAt = writes + 1
	if err := finish(LegacyUploadSaved); err == nil {
		t.Fatal("injected completion failure was ignored")
	}
	failAt = 0
	if err := r.CheckAutomaticUpload(t.Context(), automaticFreshGrant(1, "after-failure")); !errors.Is(err, ErrGrantOwned) {
		t.Fatal("uncertain completion released identity ownership", err)
	}
}

func TestAutomaticUploadRejectsIncompleteIdentityWithoutChangingManualAccessOnly(t *testing.T) {
	r, _ := setup(t)
	accessOnly := map[string]any{"credentials": map[string]any{"access_token": "synthetic-access-only"}}
	if err := r.CheckAutomaticUpload(t.Context(), accessOnly); !errors.Is(err, ErrInvalid) {
		t.Fatal("automatic transfer accepted an unbound identity", err)
	}
	finish, err := r.StartLegacyUpload(t.Context(), accessOnly)
	if err != nil || finish(LegacyUploadRejected) != nil {
		t.Fatal("manual access-only compatibility changed", err)
	}
}

func TestAutomaticUploadLoginAllowsOnlyConfirmedPriorRefresh(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		t.Run(map[bool]string{false: "unresolved", true: "confirmed"}[confirmed], func(t *testing.T) {
			r, _ := setup(t)
			a := account(1)
			fields := a["credentials"].(map[string]any)
			finish, err := r.StartLegacyRefresh(t.Context(), fields["email"].(string), fields["refresh_token"].(string), a, "prior-rotation")
			if err != nil {
				t.Fatal(err)
			}
			outcome := LegacyRefreshUnknown
			if confirmed {
				outcome = LegacyRefreshReusable
			}
			if err := finish(outcome); err != nil {
				t.Fatal(err)
			}
			err = r.CheckAutomaticLogin(t.Context(), a)
			if confirmed && err != nil || !confirmed && !errors.Is(err, ErrGrantOwned) {
				t.Fatal("new login confused confirmed and unresolved token rotation", err)
			}
			if err := r.CheckAutomaticUpload(t.Context(), a); !errors.Is(err, ErrGrantOwned) {
				t.Fatal("prior rotated token became unused automatic stock", err)
			}
		})
	}
}

// A confirmed in-place repair can leave only a member digest. Preserve
// unrelated repair and manual checks while vetoing another pool creation.
func TestReplenishmentHonorsLegacyIdentityInsideLease(t *testing.T) {
	for _, outcome := range []LegacyUploadOutcome{LegacyUploadSaved, LegacyUploadUnknown, LegacyUploadRejected} {
		t.Run(map[LegacyUploadOutcome]string{LegacyUploadSaved: "saved", LegacyUploadUnknown: "unknown", LegacyUploadRejected: "rejected"}[outcome], func(t *testing.T) {
			ctx := t.Context()
			r, protector := setup(t)
			other := New(filepath.Dir(filepath.Dir(r.root)), protector)
			fresh := automaticFreshGrant(1, "replenishment")
			if err := other.CheckReplenishmentUpload(ctx, fresh); err != nil {
				t.Fatal("unused identity was refused", err)
			}
			finish, err := r.StartAutomaticUpload(ctx, account(1))
			if err != nil {
				t.Fatal(err)
			}
			if done, err := other.StartReplenishmentUpload(ctx, fresh); done != nil || !errors.Is(err, ErrConflict) {
				t.Fatal("contending creation bypassed the current transfer", err)
			}
			if err := finish(outcome); err != nil {
				t.Fatal(err)
			}
			loginErr := other.CheckReplenishmentLogin(ctx, account(1))
			preflightErr := other.CheckReplenishmentUpload(ctx, fresh)
			done, err := other.StartReplenishmentUpload(ctx, fresh)
			if outcome == LegacyUploadRejected {
				if loginErr != nil || preflightErr != nil || err != nil || done == nil || done(LegacyUploadRejected) != nil {
					t.Fatal("definite refusal left a historical veto", loginErr, preflightErr, err)
				}
			} else if done != nil || !errors.Is(err, ErrGrantOwned) || !errors.Is(loginErr, ErrGrantOwned) || !errors.Is(preflightErr, ErrGrantOwned) {
				t.Fatal("replenishment ignored saved or pending identity", loginErr, preflightErr, err)
			}
			if err := other.CheckReplenishmentUpload(ctx, account(2)); err != nil {
				t.Fatal("independent identity was blocked", err)
			}
			if outcome == LegacyUploadSaved {
				if other.CheckAutomaticUpload(ctx, fresh) != nil || other.CheckLegacyUpload(ctx, fresh) != nil {
					t.Fatal("replenishment veto changed repair or manual transfer eligibility")
				}
			}
		})
	}
}
