package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

func TestRejectedLegacyRefreshRestoresOriginalInactiveInventory(t *testing.T) {
	for _, state := range []string{"pending", "paused"} {
		for _, failure := range []string{"remote_rejected", "intent_write_failed", "intent_write_uncertain", "isolation_write_uncertain"} {
			t.Run(state+"/"+failure, func(t *testing.T) {
				r, protector := setup(t)
				i := importItem(t, r, 17)
				if state == "pending" {
					i = writeLegacyPendingItem(t, r, i)
				} else {
					changes, err := r.Activate(t.Context(), []Selection{{ID: i.ID, Revision: i.Revision}}, false)
					if err != nil || changes[0].State != "paused" {
						t.Fatal(changes, err)
					}
					i, err = r.Get(t.Context(), i.ID)
					if err != nil {
						t.Fatal(err)
					}
				}
				account := account(17)
				creds := account["credentials"].(map[string]any)
				token := creds["refresh_token"].(string)
				if failure != "remote_rejected" {
					write := r.writeFile
					r.writeFile = func(ctx context.Context, path string, data []byte) error {
						if path == r.legacyRefreshPath(hashParts("refresh", token)) && failure != "isolation_write_uncertain" {
							if failure == "intent_write_failed" {
								return io.ErrShortWrite
							}
							if err := write(ctx, path, data); err != nil {
								return err
							}
							return privatefile.ErrDurabilityUncertain
						}
						if failure == "isolation_write_uncertain" && path == r.itemPath(i.ID) {
							var saved record
							if err := json.Unmarshal(data, &saved); err != nil {
								return err
							}
							if saved.Item.Code == "LEGACY_REFRESH_INTENT" {
								if err := write(ctx, path, data); err != nil {
									return err
								}
								return privatefile.ErrDurabilityUncertain
							}
						}
						return write(ctx, path, data)
					}
				}
				calls := 0
				finish, err := r.StartLegacyRefresh(t.Context(), i.Email, token, account, "rejected-legacy-refresh")
				if failure != "remote_rejected" {
					if !(errors.Is(err, ErrUnavailable) || errors.Is(err, ErrUncertain)) || finish != nil {
						t.Fatal("failed intent admitted the refresh", err)
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					calls++ // This synthetic provider definitively refused the grant.
					if err := finish(LegacyRefreshRejected); err != nil {
						t.Fatal(err)
					}
				}
				restart := New(filepath.Dir(filepath.Dir(r.root)), protector)
				current, err := restart.Get(t.Context(), i.ID)
				if err != nil || current.State != state || !current.Actions.Activate || current.Generation != i.Generation {
					t.Fatalf("known rejection stranded inactive stock: state=%s code=%s requests=%d error=%v", current.State, current.Code, calls, err)
				}
				changes, err := restart.Activate(t.Context(), []Selection{{ID: current.ID, Revision: current.Revision}}, true)
				if err != nil || changes[0].State != "available" {
					t.Fatal("unconsumed grant could not be enabled again", changes, err)
				}
			})
		}
	}
}

func pausedLegacyRefreshFixture(t *testing.T) (*Repository, *fixtureProtector, Item, map[string]any, string) {
	t.Helper()
	r, protector := setup(t)
	i := importItem(t, r, 18)
	changes, err := r.Activate(t.Context(), []Selection{{ID: i.ID, Revision: i.Revision}}, false)
	if err != nil || changes[0].State != "paused" {
		t.Fatal(changes, err)
	}
	i, err = r.Get(t.Context(), i.ID)
	if err != nil {
		t.Fatal(err)
	}
	grant := account(18)
	token := grant["credentials"].(map[string]any)["refresh_token"].(string)
	return r, protector, i, grant, token
}

func TestRejectedLegacyRefreshKeepsFenceUntilInactiveRestoreIsDurable(t *testing.T) {
	for _, renamed := range []bool{false, true} {
		t.Run(map[bool]string{false: "write_failed", true: "rename_uncertain"}[renamed], func(t *testing.T) {
			r, protector, item, grant, token := pausedLegacyRefreshFixture(t)
			finish, err := r.StartLegacyRefresh(t.Context(), item.Email, token, grant, "rejected-refresh")
			if err != nil {
				t.Fatal(err)
			}
			write := r.writeFile
			r.writeFile = func(ctx context.Context, path string, data []byte) error {
				if path == r.itemPath(item.ID) {
					if !renamed {
						return io.ErrShortWrite
					}
					if err := write(ctx, path, data); err != nil {
						return err
					}
					return privatefile.ErrDurabilityUncertain
				}
				return write(ctx, path, data)
			}
			removals := 0
			remove := r.removeFile
			r.removeFile = func(ctx context.Context, path string) error {
				removals++
				return remove(ctx, path)
			}
			if err := finish(LegacyRefreshRejected); !errors.Is(err, ErrUncertain) || removals != 0 {
				t.Fatal("unsettled inventory restoration released the token fence", removals, err)
			}
			if err := finish(LegacyRefreshReusable); !errors.Is(err, ErrUncertain) || removals != 0 {
				t.Fatal("repeated completion changed the first result", removals, err)
			}
			restart := New(filepath.Dir(filepath.Dir(r.root)), protector)
			if err := restart.CheckLegacyRefresh(t.Context(), item.Email, token, grant); !errors.Is(err, ErrLegacyRefreshUsed) {
				t.Fatal("failed restoration permitted another refresh", err)
			}
			intent, err := restart.readLegacyIntent(t.Context(), r.legacyRefreshPath(hashParts("refresh", token)), hashParts("refresh", token))
			if err != nil || intent.Confirmed || intent.Operation != "rejected-refresh" {
				t.Fatal("failed restoration lost its unresolved operation", intent, err)
			}
		})
	}
}

func TestRejectedLegacyRefreshDoesNotUndoConcurrentRemoval(t *testing.T) {
	r, protector, item, grant, token := pausedLegacyRefreshFixture(t)
	finish, err := r.StartLegacyRefresh(t.Context(), item.Email, token, grant, "rejected-refresh")
	if err != nil {
		t.Fatal(err)
	}
	item, err = r.Get(t.Context(), item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if changes, err := r.Remove(t.Context(), []Selection{{ID: item.ID, Revision: item.Revision}}); err != nil || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatal(changes, err)
	}
	removed, err := r.Get(t.Context(), item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(LegacyRefreshRejected); err != nil {
		t.Fatal(err)
	}
	restart := New(filepath.Dir(filepath.Dir(r.root)), protector)
	current, err := restart.Get(t.Context(), item.ID)
	if err != nil || current.Revision != removed.Revision || !current.RemovedAt.Equal(removed.RemovedAt) || current.Code != "LOCAL_REMOVED" {
		t.Fatal("refresh rejection overwrote the subsequent removal", current, err)
	}
	if _, err := restart.Download(t.Context(), item.ID, true); !errors.Is(err, ErrNotFound) {
		t.Fatal("refresh rejection resurrected local material", err)
	}
}

func TestAcceptedOrUnknownLegacyRefreshKeepsInventoryIsolated(t *testing.T) {
	for _, outcome := range []LegacyRefreshOutcome{LegacyRefreshUnknown, LegacyRefreshReusable} {
		t.Run(map[LegacyRefreshOutcome]string{LegacyRefreshUnknown: "unknown", LegacyRefreshReusable: "accepted"}[outcome], func(t *testing.T) {
			r, protector, item, grant, token := pausedLegacyRefreshFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			finish, err := r.StartLegacyRefresh(ctx, item.Email, token, grant, "possibly-consumed-refresh")
			if err != nil {
				t.Fatal(err)
			}
			cancel()
			if err := finish(outcome); err != nil {
				t.Fatal(err)
			}
			if err := finish(LegacyRefreshRejected); err != nil {
				t.Fatal(err)
			}
			restart := New(filepath.Dir(filepath.Dir(r.root)), protector)
			current, err := restart.Get(t.Context(), item.ID)
			if err != nil || current.State != "quarantined" || current.Code != "LEGACY_REFRESH_INTENT" || current.Actions.Activate {
				t.Fatal("possibly consumed material returned to the inactive queue", current, err)
			}
			intent, err := restart.readLegacyIntent(t.Context(), r.legacyRefreshPath(hashParts("refresh", token)), hashParts("refresh", token))
			if err != nil || intent.Schema != 1 || intent.Confirmed != (outcome == LegacyRefreshReusable) {
				t.Fatal("original refresh outcome was overwritten", intent, err)
			}
		})
	}
}

func TestRejectedLegacyRefreshHoldsItemLeaseThroughFenceRemoval(t *testing.T) {
	r, protector, item, grant, token := pausedLegacyRefreshFixture(t)
	finish, err := r.StartLegacyRefresh(t.Context(), item.Email, token, grant, "rejected-refresh")
	if err != nil {
		t.Fatal(err)
	}
	other := New(filepath.Dir(filepath.Dir(r.root)), protector)
	remove := r.removeFile
	r.removeFile = func(ctx context.Context, path string) error {
		current, err := other.Get(ctx, item.ID)
		if err != nil {
			t.Fatal(err)
		}
		changes, err := other.Activate(ctx, []Selection{{ID: item.ID, Revision: current.Revision}}, true)
		if err != nil || changes[0].Code != ErrConflict.Error() {
			t.Fatal("concurrent activation saw a half-restored refresh", changes, err)
		}
		return remove(ctx, path)
	}
	if err := finish(LegacyRefreshRejected); err != nil {
		t.Fatal(err)
	}
	current, err := other.Get(t.Context(), item.ID)
	if err != nil || current.State != "paused" || !current.Actions.Activate {
		t.Fatal("concurrent activation interfered with restoration", current, err)
	}
}
