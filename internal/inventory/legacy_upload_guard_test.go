package inventory

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestLegacyUploadNullableSubscriptionPreservesIdentity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		null    bool
		outcome LegacyUploadOutcome
		code    string
	}{
		{"absent", false, LegacyUploadUnknown, "LEGACY_UPLOAD_INTENT"},
		{"null", true, LegacyUploadUnknown, "LEGACY_UPLOAD_INTENT"},
		{"null saved", true, LegacyUploadSaved, "LEGACY_UPLOAD_SAVED"},
		{"null rejected", true, LegacyUploadRejected, "SAVED_AVAILABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, protector := setup(t)
			ctx := t.Context()
			row := account(1)
			credentials := row["credentials"].(map[string]any)
			if tc.null {
				credentials["subscription_expires_at"] = nil
			}
			finish, err := r.StartLegacyUpload(ctx, row)
			if err != nil || finish(tc.outcome) != nil {
				t.Fatal("manual transfer failed", err)
			}
			if value, exists := credentials["subscription_expires_at"]; exists != tc.null || value != nil {
				t.Fatal("ownership check mutated the manual upload payload")
			}
			reopened := New(filepath.Dir(filepath.Dir(r.root)), protector)
			next := automaticFreshGrant(1, "replacement")
			if err := reopened.CheckAutomaticLogin(ctx, next); tc.outcome == LegacyUploadUnknown && !errors.Is(err, ErrGrantOwned) || tc.outcome != LegacyUploadUnknown && err != nil {
				t.Error("automatic account login ignored prior transfer outcome", err)
			}
			batch, err := reopened.Import(ctx, "after-manual", []File{wrapped(next, account(2))})
			if err != nil || len(batch.Results) != 2 || batch.Results[0].Code != tc.code || batch.Results[1].Code != "SAVED_AVAILABLE" {
				t.Fatal("manual transfer did not protect the same member across credential generations", err)
			}
			if tc.outcome != LegacyUploadRejected {
				got, err := reopened.Claim(ctx, "cpa", instance, 1, 1, "independent")
				if err != nil || got.ID != batch.Results[1].ID {
					t.Fatal("prior transfer blocked another member or allowed a repeat", err)
				}
			}
		})
	}
}

func TestLegacyUploadWeakCPAHonorsPendingInventory(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	original := automaticFreshGrant(1, "original")
	batch, err := r.Import(ctx, "before-manual", []File{wrapped(original)})
	if err != nil || len(batch.Results) != 1 || batch.Results[0].Code != "SAVED_AVAILABLE" {
		t.Fatal("could not seed the known inventory member", err)
	}
	// An older CPA-compatible account can omit member evidence. Its exact
	// tokens still identify the existing inventory record under the item lock.
	weak := automaticFreshGrant(1, "original")
	credentials := weak["credentials"].(map[string]any)
	delete(credentials, "chatgpt_user_id")
	delete(credentials, "id_token")
	if candidate, _ := legacyUploadCandidate(weak); candidate == nil || candidate.item.UserID != "" {
		t.Fatal("fixture must have a valid grant without independent member evidence")
	}
	manual := func(outcome LegacyUploadOutcome) {
		t.Helper()
		finish, err := r.StartLegacyUpload(ctx, weak)
		if err != nil || finish(outcome) != nil {
			t.Fatal("explicit manual recovery was blocked", err)
		}
	}
	manual(LegacyUploadUnknown)
	reopened := New(filepath.Dir(filepath.Dir(r.root)), protector)
	item, err := reopened.Get(ctx, batch.Results[0].ID)
	if err != nil || item.State != "upload_unknown" || item.Code != "LEGACY_UPLOAD_INTENT" {
		t.Fatal("exact aliases did not protect the imported item", err)
	}
	next := automaticFreshGrant(1, "later")
	for _, err := range []error{reopened.CheckAutomaticLogin(ctx, next), reopened.CheckAutomaticUpload(ctx, next)} {
		if !errors.Is(err, ErrGrantOwned) {
			t.Error("a new grant bypassed the unresolved inventory record", err)
		}
	}
	finish, err := reopened.StartAutomaticUpload(ctx, next)
	if finish != nil {
		_ = finish(LegacyUploadRejected)
		t.Error("new transfer intent was admitted on a pending item")
	}
	if !errors.Is(err, ErrGrantOwned) || reopened.CheckAutomaticUpload(ctx, account(2)) != nil {
		t.Error("pending ownership was not isolated to its member", err)
	}
	manual(LegacyUploadSaved)
	if err := reopened.CheckAutomaticUpload(ctx, next); err != nil || !errors.Is(reopened.CheckAutomaticUpload(ctx, original), ErrGrantOwned) {
		t.Fatal("manual confirmation did not permit exactly the independent new grant", err)
	}
	for _, err := range []error{reopened.CheckReplenishmentLogin(ctx, next), reopened.CheckReplenishmentUpload(ctx, next)} {
		if !errors.Is(err, ErrGrantOwned) {
			t.Error("replenishment overlooked a saved inventory member after rotation", err)
		}
	}
}

func TestReplenishmentLoginHonorsTokenOnlyUpload(t *testing.T) {
	ctx := t.Context()
	r, protector := setup(t)
	original := automaticFreshGrant(1, "original")
	credentials := original["credentials"].(map[string]any)
	weak := map[string]any{"credentials": map[string]any{"access_token": credentials["access_token"]}}
	finish, err := r.StartLegacyUpload(ctx, weak)
	if err != nil || finish(LegacyUploadSaved) != nil {
		t.Fatal("failed to save legacy upload", err)
	}
	reopened := New(filepath.Dir(filepath.Dir(r.root)), protector)
	if err := reopened.CheckReplenishmentLogin(ctx, original); !errors.Is(err, ErrGrantOwned) {
		t.Error("the committed grant matched the legacy transfer before login", err)
	}
	if err := reopened.CheckAutomaticLogin(ctx, original); err != nil {
		t.Error("confirmed transfer blocked an in-place repair", err)
	}
	if err := reopened.CheckReplenishmentLogin(ctx, account(2)); err != nil {
		t.Error("unrelated token blocked", err)
	}
}
