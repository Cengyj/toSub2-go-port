package inventoryremote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/sub2api"
)

func TestSub2CleanupGuardBelongsToOneObservationCycle(t *testing.T) {
	row := cleanupErrorRow(401)
	row["updated_at"] = "2026-12-01T00:00:00Z"
	row["credentials"] = syntheticAccount(2)["credentials"]
	account, err := sub2api.InspectRepairAccount(row)
	if err != nil || !account.NeedsRelogin {
		t.Fatal("fixture has no verified 401", err)
	}
	var reads, sends atomic.Int32
	a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			sends.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if reads.Add(1) == 1 {
			subPage(t, w, r, []map[string]any{row})
		} else {
			subPage(t, w, r, []map[string]any{cleanupErrorRow(429)})
		}
	}, 1)
	failures := map[string]string{"2": account.Revision}
	ctx := WithSub2RepairFailures(t.Context(), failures)
	obs, err := a.Observe(ctx)
	if err != nil || len(obs.Records) != 1 || !Sub2CleanupAfterRepair(ctx, obs.Records[0]) {
		t.Fatal("matching rejection did not reach preflight", err)
	}
	selected := obs.Records[0]
	wire, err := json.Marshal(selected)
	if err != nil || bytes.Contains(wire, []byte(account.Revision)) {
		t.Fatal("private rejection evidence entered the observation")
	}
	var restored Record
	if json.Unmarshal(wire, &restored) != nil || Sub2CleanupAfterRepair(ctx, restored) {
		t.Fatal("historical observation authorized a deletion")
	}
	for _, other := range []map[string]string{nil, {"2": ""}, failures} {
		next := WithSub2RepairFailures(t.Context(), other)
		if Sub2CleanupAfterRepair(next, selected) || !errors.Is(a.Delete(next, selected), ErrUnsent) || reads.Load() != 1 {
			t.Fatal("an earlier cycle's evidence was reused")
		}
	}
	if err := a.Delete(ctx, selected); !errors.Is(err, ErrUnsent) || reads.Load() != 2 || sends.Load() != 0 {
		t.Fatal("changed diagnostic allowed delete at preflight", err, reads.Load(), sends.Load())
	}
}

func TestSub2AbsenceRequiresLiveCycleAndHeldProof(t *testing.T) {
	for _, tc := range []struct {
		name        string
		allow, send bool
	}{
		{"eligible", true, true}, {"canceled preflight", true, false},
		{"published while recording intent", true, false}, {"hold refused", true, false}, {"unreadable", true, false},
		{"not skipped", false, false}, {"child conflict", false, false}, {"no verify", false, false},
		{"no hold", false, false}, {"no initial proof", false, false}, {"initial veto", false, false}, {"no original", false, false}, {"skipped without proof", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := cleanupErrorRow(401)
			row["updated_at"] = "2026-12-01T00:00:00Z"
			row["credentials"] = syntheticAccount(2)["credentials"]
			a, err := sub2api.InspectRepairAccount(row)
			if err != nil {
				t.Fatal(err)
			}
			var held, published atomic.Bool
			var reads, sends, releases atomic.Int32
			adapter := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					reads.Add(1)
					subPage(t, w, r, []map[string]any{row})
					return
				}
				if !held.Load() || r.Method != http.MethodDelete || r.URL.Path != "/api/v1/admin/accounts/2" {
					t.Error("unexpected or unprotected delete")
				}
				sends.Add(1)
				sendJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 2, "status": "error"}})
			}, 1)
			guard := &Sub2AbsenceGuard{
				Revisions: map[string]string{"2": a.Revision},
				Initial:   map[string]Sub2AbsenceState{"2": Sub2LocalAbsent},
				Verify: func(_ context.Context, rows []inventory.Sub2CleanupIdentity) map[string]Sub2AbsenceState {
					if len(rows) != 1 || rows[0].Email != a.Email || rows[0].RemoteID != "2" {
						t.Fatal("invalid candidate")
					}
					return map[string]Sub2AbsenceState{"2": Sub2LocalAbsent}
				},
				Hold: func(_ context.Context, c inventory.Sub2CleanupIdentity) (func(), error) {
					if tc.name == "hold refused" || published.Load() {
						return nil, ErrSub2LocalChanged
					}
					if tc.name == "unreadable" {
						return nil, inventory.ErrUnavailable
					}
					if c.UserID != a.UserID || held.Swap(true) {
						t.Fatal("invalid lease")
					}
					return func() { held.Store(false); releases.Add(1) }, nil
				},
			}
			base := WithSub2RepairFailures(t.Context(), nil, 2)
			switch tc.name {
			case "no original":
				base = t.Context()
			case "not skipped":
				base = WithSub2RepairFailures(t.Context(), nil)
			case "child conflict":
				base = WithSub2RepairFailures(t.Context(), map[string]string{"2": a.Revision}, 2)
			case "no initial proof":
				guard.Initial = nil
			case "initial veto":
				guard.Initial["2"] = Sub2CredentialPresent
			case "no verify":
				guard.Verify = nil
			case "no hold":
				guard.Hold = nil
			case "skipped without proof":
				guard.Revisions["2"] = ""
			}
			ctx := WithSub2LocalAbsence(base, guard)
			obs, err := adapter.Observe(ctx)
			if err != nil || len(obs.Records) != 1 {
				t.Fatal("observe", err)
			}
			selected := obs.Records[0]
			if !tc.allow {
				// A manual listing with no parent has no automatic guard.
				if tc.name == "no original" {
					if selected.sub2Absent != nil || selected.sub2RepairEvidence != nil {
						t.Fatal("absence attached without parent")
					}
					return
				}
				if Sub2CleanupAfterRepair(ctx, selected) || !errors.Is(adapter.Delete(ctx, selected), ErrUnsent) || sends.Load() != 0 {
					t.Fatal("invalid guard authorized deletion")
				}
				return
			}
			if !Sub2CleanupAfterRepair(ctx, selected) || CheckSub2Absence(ctx, obs.Records)["2"] != Sub2LocalAbsent {
				t.Fatal("guard never reached preflight")
			}
			wire, err := json.Marshal(selected)
			var replay Record
			if err != nil || bytes.Contains(wire, []byte(a.Revision)) || bytes.Contains(wire, []byte(a.UserID)) ||
				json.Unmarshal(wire, &replay) != nil || Sub2CleanupAfterRepair(ctx, replay) {
				t.Fatal("history leaked private proof or authorized deletion")
			}
			next := WithSub2LocalAbsence(WithSub2RepairFailures(t.Context(), nil, 2), guard)
			for _, other := range []context.Context{base, next, t.Context()} {
				if Sub2CleanupAfterRepair(other, selected) || !errors.Is(adapter.Delete(other, selected), ErrUnsent) || reads.Load() != 1 {
					t.Fatal("one cycle's grant escaped its request")
				}
			}
			if tc.name == "canceled preflight" {
				ctx = WithBeforeSend(ctx, func() error { return context.Canceled })
			}
			if tc.name == "published while recording intent" {
				ctx = WithBeforeSend(ctx, func() error { published.Store(true); return nil })
			}
			err = adapter.Delete(ctx, selected)
			if (err == nil) != tc.send || !tc.send && !errors.Is(err, ErrUnsent) || tc.name == "unreadable" && errors.Is(err, ErrSub2LocalChanged) ||
				held.Load() || reads.Load() != 2 || (sends.Load() == 1) != tc.send || (releases.Load() == 1) != tc.send {
				t.Fatal("transport or release mismatch", err, reads.Load(), sends.Load(), releases.Load())
			}
		})
	}
}
