package inventory

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
)

func subscriptionObservation(item Item, plan string) SubscriptionObservation {
	expires := "2031-01-02T11:04:05+08:00"
	return SubscriptionObservation{PlanType: plan, Source: "chatgpt_accounts", ObservedAt: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC), AccountID: item.Workspace, ExpiresAt: &expires}
}

func importSubscriptionFixture(t *testing.T, r *Repository, operation string, a map[string]any) Item {
	t.Helper()
	batch, err := r.Import(t.Context(), operation, []File{wrapped(a)})
	if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
		t.Fatalf("subscription fixture import: %v %+v", err, batch.Results)
	}
	i, err := r.Get(t.Context(), batch.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func TestSubscriptionMetadataCommitPreservesGrantAndOperation(t *testing.T) {
	r, protector := setup(t)
	item := importItem(t, r, 6101)
	expires := time.Date(2035, 2, 3, 4, 5, 6, 0, time.UTC)
	item, err := r.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, &expires)
	if err != nil {
		t.Fatal(err)
	}
	beforeMaterial, err := os.ReadFile(r.materialPath(item.ID, item.Generation))
	if err != nil {
		t.Fatal(err)
	}
	lease := acquireQuery(t, r, item)
	authorizationRevision := lease.AuthorizationRevision()
	observed := subscriptionObservation(item, "pro")
	updated, err := lease.CommitSubscription(t.Context(), observed)
	if err != nil || updated.Plan != "pro" || updated.SubscriptionExpiresAt != "2031-01-02T03:04:05Z" || updated.SubscriptionPlanSource != "chatgpt_accounts" || updated.SubscriptionPlanStale || !updated.SubscriptionPlanCheckedAt.Equal(observed.ObservedAt) {
		t.Fatal("verified subscription was not persisted", updated, err)
	}
	unchanged := updated
	unchanged.Revision = item.Revision
	unchanged.Plan, unchanged.SubscriptionExpiresAt = item.Plan, item.SubscriptionExpiresAt
	unchanged.SubscriptionPlanCheckedAt, unchanged.SubscriptionPlanSource, unchanged.SubscriptionPlanStale = item.SubscriptionPlanCheckedAt, item.SubscriptionPlanSource, item.SubscriptionPlanStale
	if !reflect.DeepEqual(item, unchanged) || updated.Revision != item.Revision+1 || lease.Validate() != nil || lease.AuthorizationRevision() != authorizationRevision || lease.Item().Revision != updated.Revision {
		t.Fatal("metadata commit changed authorization, operation or lease identity")
	}
	if _, err := r.SetManualExpiry(t.Context(), item.ID, updated.Revision, item.Generation, nil); !errors.Is(err, ErrConflict) {
		t.Fatal("concurrent metadata change bypassed query ownership", err)
	}
	observed.PlanType, observed.ExpiresAt = "free", nil
	updated, err = lease.CommitSubscription(t.Context(), observed)
	if err != nil || updated.Plan != "free" || updated.SubscriptionExpiresAt != "" || updated.ManualExpiresAt != expires.Format(time.RFC3339) || updated.Revision != item.Revision+2 {
		t.Fatal("unknown subscription expiry reused a stale date or erased a manual date", err)
	}
	afterMaterial, _ := os.ReadFile(r.materialPath(item.ID, item.Generation))
	if !bytes.Equal(beforeMaterial, afterMaterial) {
		t.Fatal("subscription query rewrote protected authorization")
	}
	lease.Release()
	restarted := New(filepath.Dir(filepath.Dir(r.root)), protector)
	current, err := restarted.Get(t.Context(), item.ID)
	if err != nil || !reflect.DeepEqual(current, updated) {
		t.Fatal("metadata lost after restart", err)
	}
	rec, err := restarted.load(t.Context(), item.ID)
	if err != nil || rec.SubscriptionGeneration != item.Generation || rec.SubscriptionFingerprint != rec.Fingerprint {
		t.Fatal("observation is not bound to its generation and material", err)
	}
}

func TestSubscriptionMetadataRejectsUnconfirmedAndCancelledObservations(t *testing.T) {
	for _, scenario := range []string{"unknown-plan", "untrusted-source", "wrong-workspace", "missing-observed-time", "invalid-expiry", "caller-cancelled", "lease-released"} {
		t.Run(scenario, func(t *testing.T) {
			r, _ := setup(t)
			item := importItem(t, r, 6102)
			lease := acquireQuery(t, r, item)
			before, _ := os.ReadFile(r.itemPath(item.ID))
			observation := subscriptionObservation(item, "plus")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch scenario {
			case "unknown-plan":
				observation.PlanType = "future-unrecognized"
			case "untrusted-source":
				observation.Source = "access_token"
			case "wrong-workspace":
				observation.AccountID = "different-workspace"
			case "missing-observed-time":
				observation.ObservedAt = time.Time{}
			case "invalid-expiry":
				invalid := "not-a-date"
				observation.ExpiresAt = &invalid
			case "caller-cancelled":
				cancel()
			case "lease-released":
				lease.Release()
			}
			if updated, err := lease.CommitSubscription(ctx, observation); err == nil || updated.ID != "" {
				t.Fatal("invalid observation was committed", scenario)
			}
			after, _ := os.ReadFile(r.itemPath(item.ID))
			if !bytes.Equal(before, after) {
				t.Fatal("rejected subscription changed metadata")
			}
		})
	}
}

func TestDisplayMetadataDistinguishesFailedAndUncertainPersistence(t *testing.T) {
	for _, action := range []string{"manual", "subscription"} {
		for _, outcome := range []string{"failed", "uncertain"} {
			t.Run(action+"/"+outcome, func(t *testing.T) {
				r, protector := setup(t)
				item := importItem(t, r, 6103)
				var lease *QueryLease
				if action == "subscription" {
					lease = acquireQuery(t, r, item)
				}
				write := r.writeFile
				r.writeFile = func(ctx context.Context, path string, data []byte) error {
					if path != r.itemPath(item.ID) {
						return write(ctx, path, data)
					}
					if outcome == "failed" {
						return io.ErrShortWrite
					}
					if err := write(ctx, path, data); err != nil {
						return err
					}
					return privatefile.ErrDurabilityUncertain
				}
				var updated Item
				var err error
				if lease != nil {
					updated, err = lease.CommitSubscription(t.Context(), subscriptionObservation(item, "pro"))
				} else {
					expires := time.Date(2032, 2, 3, 4, 5, 6, 0, time.UTC)
					updated, err = r.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, &expires)
				}
				wantErr := ErrUnavailable
				if outcome == "uncertain" {
					wantErr = ErrUncertain
				}
				if !errors.Is(err, wantErr) || updated.ID != "" {
					t.Fatal("ambiguous or failed persistence reported success", err)
				}
				if lease != nil {
					if outcome == "uncertain" && !errors.Is(lease.Validate(), ErrConflict) {
						t.Fatal("uncertain write advanced the old query checkpoint")
					}
					lease.Release()
				}
				restarted := New(filepath.Dir(filepath.Dir(r.root)), protector)
				current, err := restarted.Get(t.Context(), item.ID)
				if err != nil {
					t.Fatal(err)
				}
				if outcome == "failed" && !reflect.DeepEqual(current, item) {
					t.Fatal("definite failure changed persisted metadata")
				}
				if outcome == "uncertain" {
					if current.Revision != item.Revision+1 || action == "subscription" && current.Plan != "pro" || action == "manual" && current.ManualExpiresAt == "" {
						t.Fatal("readback lost uncertain committed metadata")
					}
					if _, err := restarted.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, nil); !errors.Is(err, ErrConflict) {
						t.Fatal("old revision could overwrite uncertain metadata", err)
					}
				}
			})
		}
	}
}

func TestImportedSubscriptionExpirySeparatesTokenLifetime(t *testing.T) {
	const explicit = "2032-02-03T04:05:06Z"
	const token = "2033-03-04T05:06:07Z"
	for _, scenario := range []string{"token-lifetime-only", "explicit-credentials", "explicit-extra", "explicit-unknown", "explicit-invalid", "claim", "different-plan", "different-workspace", "cpa"} {
		t.Run(scenario, func(t *testing.T) {
			a := account(6104)
			creds := a["credentials"].(map[string]any)
			extra := a["extra"].(map[string]any)
			auth := map[string]any{"chatgpt_account_id": "shared-workspace", "chatgpt_user_id": creds["chatgpt_user_id"], "chatgpt_plan_type": "plus", "subscription_expires_at": token}
			creds["access_token"] = fixtureJWT(map[string]any{"email": creds["email"], "client_id": protocol.DefaultCodexClientID, "https://api.openai.com/auth": auth, "exp": time.Date(2034, 1, 1, 0, 0, 0, 0, time.UTC).Unix()})
			want := ""
			switch scenario {
			case "token-lifetime-only":
				delete(auth, "subscription_expires_at")
				creds["access_token"] = fixtureJWT(map[string]any{"https://api.openai.com/auth": auth, "exp": time.Date(2034, 1, 1, 0, 0, 0, 0, time.UTC).Unix()})
			case "explicit-credentials":
				creds["subscription_expires_at"], extra["subscription_expires_at"], want = explicit, token, explicit
			case "explicit-extra":
				extra["subscription_expires_at"], want = explicit, explicit
			case "explicit-unknown":
				creds["subscription_expires_at"] = nil
			case "explicit-invalid":
				creds["subscription_expires_at"] = "never"
			case "claim":
				want = token
			case "different-plan":
				creds["plan_type"] = "free"
			case "different-workspace":
				creds["chatgpt_account_id"] = "different-workspace"
			case "cpa":
				n := native(6104)
				n["subscription_expires_at"] = explicit
				candidate, code := parseEntry(raw(n), nil)
				if candidate == nil || candidate.item.SubscriptionExpiresAt != explicit {
					t.Fatal("CPA subscription metadata was not imported", code)
				}
				return
			}
			if got := importedSubscriptionExpiry(a); got != want {
				t.Fatalf("subscription date = %q; want %q", got, want)
			}
		})
	}
}

func TestSubscriptionObservationSurvivesSameGrantRestoreButNotReplacement(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "same-grant"
		if replace {
			name = "replacement"
		}
		t.Run(name, func(t *testing.T) {
			r, _ := setup(t)
			a := account(6105)
			item := importSubscriptionFixture(t, r, "metadata-import", a)
			manual := time.Date(2035, 1, 2, 3, 4, 5, 0, time.UTC)
			item, err := r.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, &manual)
			if err != nil {
				t.Fatal(err)
			}
			lease := acquireQuery(t, r, item)
			observed := subscriptionObservation(item, "pro")
			item, err = lease.CommitSubscription(t.Context(), observed)
			lease.Release()
			if err != nil || removeItem(t, r, item).Code != "LOCAL_REMOVED" {
				t.Fatal("could not remove observed fixture", err)
			}
			if replace {
				creds := a["credentials"].(map[string]any)
				creds["access_token"], creds["refresh_token"] = "new-synthetic-access", "new-synthetic-refresh"
				creds["subscription_expires_at"] = "2036-01-01T00:00:00Z"
			}
			restored := importSubscriptionFixture(t, r, "metadata-restore", a)
			if restored.ManualExpiresAt != manual.Format(time.RFC3339) || restored.Workspace != item.Workspace || restored.UserID != item.UserID {
				t.Fatal("restore lost local metadata or owner identity")
			}
			if replace {
				if restored.Generation != item.Generation+1 || restored.Plan != "plus" || restored.SubscriptionExpiresAt != "2036-01-01T00:00:00Z" || !restored.SubscriptionPlanCheckedAt.IsZero() || restored.SubscriptionPlanSource != "" || !restored.SubscriptionPlanStale {
					t.Fatal("new grant retained old observation provenance", restored)
				}
			} else if restored.Generation != item.Generation || restored.Plan != "pro" || restored.SubscriptionExpiresAt != item.SubscriptionExpiresAt || !restored.SubscriptionPlanCheckedAt.Equal(observed.ObservedAt) || restored.SubscriptionPlanStale {
				t.Fatal("same grant restore erased valid observed metadata", restored)
			}
		})
	}
}
