package replenish

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

type cpaCycleDeleteFixture struct {
	*fixtureRemote
	before     func()
	after      func()
	reply      error
	deletedIDs []string
}

func (f *cpaCycleDeleteFixture) Delete(ctx context.Context, row remote.Record) error {
	if f.before != nil {
		f.before()
	}
	if err := remote.CheckBeforeSend(ctx); err != nil {
		return err
	}
	f.deletes++
	f.deletedIDs = append(f.deletedIDs, row.RemoteID)
	if f.after != nil {
		f.after()
	}
	return f.reply
}

func TestCPAAutomaticCleanupReceiptSurvivesInterruptedCycle(t *testing.T) {
	for _, response := range []string{"confirmed", "unknown", "refused"} {
		t.Run(response, func(t *testing.T) {
			x, item, _ := prepareCleanup(t)
			x.p.Enabled = false
			var err error
			x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
			if err != nil {
				t.Fatal(err)
			}
			x.f.rows[0].UpstreamStatus = 401
			op := newID()
			var intent Run
			var savedItem []byte
			itemPath := filepath.Join(x.svc.dataRoot, "credential-inventory", "v1", "items", item.ID+".json")
			adapter := &cpaCycleDeleteFixture{fixtureRemote: x.f, after: func() {
				if err := read(x.svc.runPath("cpa", op), &intent); err != nil {
					t.Fatal(err)
				}
				savedItem, err = os.ReadFile(itemPath)
				if err != nil {
					t.Fatal(err)
				}
			}}
			if response == "unknown" {
				adapter.reply = remote.ErrOutcomeUnknown
			} else if response == "refused" {
				adapter.reply = &remote.HTTPError{Status: 403, Cause: remote.ErrManagementForbidden}
			}
			x.c.Adapter = adapter
			run, err := x.svc.Act(t.Context(), "cpa", "auto-maintain", op, x.p.Revision, x.c.Revision)
			if err != nil || len(run.CleanupResults) != 1 || len(intent.CleanupResults) != 1 || intent.Action != "auto-maintain" ||
				intent.CleanupStage.Code != "started" || intent.CleanupResults[0].Outcome != "unknown" || x.f.deletes != 1 {
				t.Fatalf("missing durable CPA cleanup intent: %+v, %+v, %v", run, intent, err)
			}
			row := run.CleanupResults[0]
			want := map[string]string{"confirmed": "deleted", "unknown": "unknown", "refused": "rejected"}[response]
			if row.Outcome != want || row.InventoryID != item.ID || row.RemoteID != x.f.rows[0].RemoteID || row.Email != item.Email || row.UpstreamStatus != 401 ||
				run.CleanupStage.Dispatched != 1 || (run.CleanupStage.Pending == 1) != (response == "unknown") {
				t.Fatalf("inaccurate CPA cleanup identity/result: %+v", run)
			}
			if response != "refused" {
				// Keep only the send-intent parent journal and inventory projection.
				// The successful deletion's separate receipt is the only final proof.
				if err := commit(t.Context(), x.svc.runPath("cpa", op), intent); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(itemPath, savedItem, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := x.svc.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			x.svc, err = New(x.svc.dataRoot, inventory.NewMetadata(x.svc.dataRoot), x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				replayed, err := x.svc.Act(t.Context(), "cpa", "auto-maintain", op, x.p.Revision, x.c.Revision)
				if err != nil || len(replayed.CleanupResults) != 1 || replayed.CleanupResults[0].Outcome != want ||
					replayed.CleanupResults[0].Email != item.Email || x.f.deletes != 1 {
					t.Fatalf("CPA replay lost outcome or repeated DELETE: %+v, %v", replayed, err)
				}
			}
			// Reading the receipt must not apply it to the current material.
			if response != "refused" {
				stored, err := os.ReadFile(itemPath)
				if err != nil || !reflect.DeepEqual(savedItem, stored) {
					t.Fatal("read-only replay rewrote the item projection", err)
				}
			}
		})
	}
}

func TestCPAAutomaticCleanupJournalFailurePreventsDelete(t *testing.T) {
	x, _, _ := prepareCleanup(t)
	x.p.Enabled = false
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	op := newID()
	path := x.svc.runPath("cpa", op)
	x.c.Adapter = &cpaCycleDeleteFixture{fixtureRemote: x.f, before: func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}}
	run, err := x.svc.Act(t.Context(), "cpa", "auto-maintain", op, x.p.Revision, x.c.Revision)
	if !errors.Is(err, ErrStorage) || x.f.deletes != 0 || len(run.CleanupResults) != 1 || run.CleanupResults[0].Outcome != "not_sent" {
		t.Fatalf("failed parent intent permitted DELETE: %+v, %v", run, err)
	}
}

func TestCPAAutomaticCleanupPendingIsCountedOnce(t *testing.T) {
	x, _, _ := prepareCleanup(t)
	x.add(t, 1, true)
	x.c.Adapter = &cpaCycleDeleteFixture{fixtureRemote: x.f, reply: remote.ErrOutcomeUnknown}
	run, err := x.svc.Act(t.Context(), "cpa", "auto-maintain", newID(), x.p.Revision, x.c.Revision)
	if err != nil || run.CleanupStage.Pending != 1 || run.ReplenishStage.Pending != 1 || run.Pending != 1 || run.Code != "automatic_attention" || x.f.deletes != 1 || x.f.creates != 1 {
		t.Fatalf("one uncertain deletion was counted twice or allowed an unsafe replacement: %+v, %v", run, err)
	}
}

func TestCPACleanupExplainsEachAbnormalCredential(t *testing.T) {
	for _, action := range []string{"cleanup", "auto-cleanup", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			x := setup(t)
			x.p.Enabled, x.p.CleanupEnabled = false, true
			var err error
			x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
			if err != nil {
				t.Fatal(err)
			}
			items := x.add(t, 9, true)
			if run := x.manual(t, "cpa", newID(), selections(items...)); run.Accepted != len(items) {
				t.Fatal(run)
			}
			rows := x.f.rows
			for i, status := range []int{401, 402, 403, 429, 401, 401} {
				rows[i].UpstreamStatus, rows[i].State = status, remote.Rejected
				rows[i].CleanupStatus = "upstream_confirmed"
				rows[i].CleanupProof, rows[i].ProofAt = "fixture-runtime", rows[i].ObservedAt
			}
			rows[1].State, rows[3].State = remote.Failed, remote.Limited
			rows[4].State, rows[4].CleanupProof, rows[4].ProofAt = remote.Invalid, "terminal", time.Now()
			rows[5].State, rows[5].ObservedAt = remote.Stale, time.Now().UTC().Add(-time.Hour)
			rows[6].State, rows[6].Reason = remote.Limited, "remote_quota_blocked"
			rows[7].State, rows[7].Reason = remote.Stale, "forward_observation_stale"
			external := record("external", 0)
			external.UpstreamStatus, external.State = 429, remote.Limited
			x.f.rows = append(rows, external)

			wantCodes := []string{"cpa_cleanup_terminal_unconfirmed", "cpa_cleanup_payment_required", "cpa_cleanup_forbidden",
				"cpa_cleanup_rate_limited", "cleanup_planned", "cpa_cleanup_stale", "remote_quota_blocked", "cpa_cleanup_stale", "cpa_cleanup_unowned"}
			checkRows := func(run Run) {
				t.Helper()
				if len(run.CleanupResults) != len(wantCodes) {
					t.Fatalf("got %d per-account receipts, want %d", len(run.CleanupResults), len(wantCodes))
				}
				for n, row := range run.CleanupResults {
					outcome := "retained"
					if wantCodes[n] == "cleanup_planned" {
						outcome = "planned"
					} else if wantCodes[n] == "delete_confirmed" {
						outcome = "deleted"
					}
					probe := rows[min(n, 7)]
					id := items[min(n, 7)].ID
					if n == len(wantCodes)-1 {
						probe, id = external, ""
					}
					if row.Code != wantCodes[n] || row.Outcome != outcome || row.RemoteID != probe.RemoteID || row.Email != probe.Email ||
						row.InventoryID != id || row.UpstreamStatus != probe.UpstreamStatus || row.OperationID != run.OperationID {
						t.Fatalf("row %d: got %+v, want %s/%s for %s", n, row, outcome, wantCodes[n], probe.Email)
					}
				}
			}
			preview := x.act(t, "cleanup-preview")
			if preview.Planned != 1 || preview.CleanupDispatched != 0 || x.f.deletes != 0 {
				t.Fatal("incorrect preview", preview)
			}
			checkRows(preview)
			run := x.act(t, action)
			wantCodes[4] = "delete_confirmed"
			checkRows(run)
			if run.Cleaned != 1 || run.CleanupDispatched != 1 || x.f.deletes != 1 || x.f.creates != len(items) {
				t.Fatalf("incorrect cleanup delivery: %+v creates=%d deletes=%d", run, x.f.creates, x.f.deletes)
			}
			replayed, err := x.svc.Act(t.Context(), "cpa", action, run.OperationID, x.p.Revision, x.c.Revision)
			if err != nil || !reflect.DeepEqual(run.CleanupResults, replayed.CleanupResults) || x.f.deletes != 1 {
				t.Fatalf("cleanup replay changed the result or issued DELETE: %+v, %v", replayed, err)
			}
		})
	}
}

func TestCPAUpstreamCleanupHonorsOwnershipLimitAndReplay(t *testing.T) {
	x := setup(t)
	x.p.Enabled, x.p.CleanupEnabled, x.p.CleanupLimit, x.p.CPACleanupMode = false, true, 2, CPACleanupUpstream
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	items := x.add(t, 6, true)
	if run := x.manual(t, "cpa", newID(), selections(items...)); run.Accepted != len(items) {
		t.Fatal(run)
	}
	adapter := &cpaCycleDeleteFixture{fixtureRemote: x.f}
	x.c.Adapter = adapter
	for n, status := range []int{401, 402, 403, 429, 401} {
		r := &x.f.rows[n]
		r.UpstreamStatus, r.CleanupStatus = status, "upstream_confirmed"
		r.CleanupProof, r.ProofAt = "fixture-runtime", r.ObservedAt
		r.State = []string{remote.Rejected, remote.Failed, remote.Rejected, remote.Limited, remote.Rejected}[n]
	}
	// Historical status-only proofs cannot establish the cause of a 429.
	x.f.rows[3].Reason = "upstream_429"
	x.f.rows[5].State, x.f.rows[5].UpstreamStatus = remote.Rejected, 403 // cached response with no direct proof
	// A copied marker outside the selected range invalidates both copies.
	copy := x.f.rows[4]
	copy.RemoteID, copy.InScope = "copied-file", false
	external := x.f.rows[3]
	external.RemoteID, external.Binding = "external", ""
	x.f.rows = append(x.f.rows, copy, external)
	ids := []string{x.f.rows[0].RemoteID, x.f.rows[1].RemoteID, x.f.rows[2].RemoteID}

	preview := x.act(t, "cleanup-preview")
	if preview.Code != "cleanup_limit" || preview.Planned != 2 || len(preview.CleanupResults) != 7 || adapter.deletes != 0 {
		t.Fatal("preview exceeded its limit or mutated the target", preview)
	}
	for n, wantCode := range []string{"cleanup_planned", "cleanup_planned", "cleanup_limit_deferred", "cpa_cleanup_rate_limited", "cpa_cleanup_ownership_unconfirmed", "cpa_cleanup_status_unconfirmed", "cpa_cleanup_unowned"} {
		if preview.CleanupResults[n].Code != wantCode {
			t.Fatalf("preview[%d] = %+v, want %s", n, preview.CleanupResults[n], wantCode)
		}
	}
	first := x.act(t, "cleanup")
	if first.Code != "cleanup_limit" || first.Cleaned != 2 || first.CleanupDispatched != 2 || first.Pending != 0 || !reflect.DeepEqual(adapter.deletedIDs, ids[:2]) {
		t.Fatal("first round did not share the cap across HTTP codes", first, adapter.deletedIDs)
	}
	x.f.rows = x.f.rows[2:]
	second := x.act(t, "auto-maintain")
	if second.CleanupStage.Cleaned != 1 || second.CleanupStage.Dispatched != 1 || second.ReplenishStage.Dispatched != 0 ||
		!reflect.DeepEqual(adapter.deletedIDs, ids) || x.f.creates != len(items) {
		t.Fatal("second round changed extra accounts", second, adapter.deletedIDs)
	}
	x.f.err = remote.ErrManagementUnauthorized
	for _, original := range []Run{first, second} {
		again, err := x.svc.Act(t.Context(), "cpa", original.Action, original.OperationID, x.p.Revision, x.c.Revision)
		if err != nil || !reflect.DeepEqual(again.CleanupResults, original.CleanupResults) || !reflect.DeepEqual(adapter.deletedIDs, ids) {
			t.Fatalf("same operation was re-executed: %+v, %v", again, err)
		}
	}
}

func TestCPAStandaloneCleanupRestoresReceiptAndPreservesPriorPending(t *testing.T) {
	for _, response := range []string{"confirmed", "unknown"} {
		t.Run(response, func(t *testing.T) {
			x := setup(t)
			items := x.add(t, 2, true)
			x.p.CleanupEnabled = true
			var err error
			x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
			if err != nil {
				t.Fatal(err)
			}
			x.f.unhealthy = true
			if upload := x.manual(t, "cpa", newID(), selections(items[0])); upload.Accepted != 1 || upload.Pending != 1 {
				t.Fatal("expected a saved upload awaiting health", upload)
			}
			x.f.rows[0].State, x.f.rows[0].CleanupProof, x.f.rows[0].ProofAt = remote.Invalid, "terminal", time.Now()
			x.f.uncertain = true
			if upload := x.manual(t, "cpa", newID(), selections(items[1])); upload.Pending != 1 {
				t.Fatal("missing unrelated pending upload", upload)
			}
			x.f.rows = x.f.rows[:1]
			op := newID()
			var intent Run
			adapter := &cpaCycleDeleteFixture{fixtureRemote: x.f, after: func() {
				if err := read(x.svc.runPath("cpa", op), &intent); err != nil {
					t.Fatal(err)
				}
			}}
			wantPending, wantOutcome := 1, "deleted"
			if response == "unknown" {
				adapter.reply = remote.ErrOutcomeUnknown
				wantPending, wantOutcome = 2, "unknown"
			}
			x.c.Adapter = adapter
			run, err := x.svc.Act(t.Context(), "cpa", "cleanup", op, x.p.Revision, x.c.Revision)
			if err != nil || run.Pending != wantPending || len(run.CleanupResults) != 1 || run.CleanupResults[0].Outcome != wantOutcome ||
				intent.Pending != 2 || len(intent.CleanupResults) != 1 || intent.CleanupResults[0].Outcome != "unknown" || adapter.deletes != 1 {
				t.Fatalf("wrong cleanup intent or delivery: %+v, %+v, %v", intent, run, err)
			}
			if err := commit(t.Context(), x.svc.runPath("cpa", op), intent); err != nil {
				t.Fatal(err)
			}
			if err := x.svc.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			x.svc, err = New(x.svc.dataRoot, inventory.NewMetadata(x.svc.dataRoot), x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			replay, err := x.svc.Act(t.Context(), "cpa", "cleanup", op, x.p.Revision, x.c.Revision)
			if err != nil || len(replay.CleanupResults) != 1 || replay.CleanupResults[0].Outcome != wantOutcome ||
				replay.Pending != wantPending || replay.CleanupDispatched != 1 || adapter.deletes != 1 {
				t.Fatalf("interrupted cleanup lost its original result or pending count: %+v, %v", replay, err)
			}
			if response == "unknown" {
				next := x.act(t, "cleanup")
				if len(next.CleanupResults) != 1 || next.CleanupResults[0].OperationID != op || next.CleanupResults[0].Code != "cleanup_verification_pending" ||
					next.CleanupDispatched != 0 || next.Pending != 2 || adapter.deletes != 1 {
					t.Fatalf("new cleanup repeated an unresolved DELETE: %+v", next)
				}
			}
		})
	}
}

func TestCPACleanupDistinguishesChangedCredentialFromManagementRefusal(t *testing.T) {
	x, item, f := prepareCleanup(t)
	x.f.rows[0].UpstreamStatus = 401
	refused := &remote.HTTPError{Status: 403, Cause: remote.ErrManagementForbidden}
	for _, step := range []struct {
		preflight, reply error
		outcome, reason  string
		sent, status     int
	}{
		{remote.ErrNotOwned, nil, "not_sent", "cleanup_account_changed", 0, 0},
		{refused, nil, "not_sent", "management_forbidden", 0, 403},
		{nil, refused, "rejected", "management_forbidden", 1, 403},
	} {
		f.preflight, f.receipt = step.preflight, step.reply
		run := x.act(t, "cleanup")
		if len(run.CleanupResults) != 1 || run.CleanupDispatched != step.sent || f.deletes != step.sent || run.Cleaned != 0 || run.Pending != 0 {
			t.Fatal("incorrect physical DELETE count", run)
		}
		row := run.CleanupResults[0]
		if row.Outcome != step.outcome || row.Code != step.reason || row.HTTPStatus != step.status || row.UpstreamStatus != 401 {
			t.Fatal("lost credential status or delivery phase", row)
		}
		if got, err := x.repo.Get(t.Context(), item.ID); err != nil || got.State != "verified" {
			t.Fatal("refusal modified the owned grant", got.State, err)
		}
	}
}

func TestCPACleanupRecoversRefusalAfterParentCrash(t *testing.T) {
	for _, action := range []string{"cleanup", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			x, item, _ := prepareCleanup(t)
			x.p.Enabled = false
			var err error
			x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
			if err != nil {
				t.Fatal(err)
			}
			op := newID()
			var intent Run
			path := filepath.Join(x.svc.dataRoot, "credential-inventory", "v1", "items", item.ID+".json")
			adapter := &cpaCycleDeleteFixture{fixtureRemote: x.f, reply: &remote.HTTPError{Status: 403, Cause: remote.ErrManagementForbidden}, after: func() {
				if err := read(x.svc.runPath("cpa", op), &intent); err != nil {
					t.Fatal(err)
				}
			}}
			x.c.Adapter = adapter
			run, err := x.svc.Act(t.Context(), "cpa", action, op, x.p.Revision, x.c.Revision)
			if err != nil || len(run.CleanupResults) != 1 || run.CleanupResults[0].Outcome != "rejected" || x.f.deletes != 1 {
				t.Fatal("missing original refusal", run, err)
			}
			if err := commit(t.Context(), x.svc.runPath("cpa", op), intent); err != nil {
				t.Fatal(err)
			}
			itemResult, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				replayed, err := x.svc.Act(t.Context(), "cpa", action, op, x.p.Revision, x.c.Revision)
				if err != nil || len(replayed.CleanupResults) != 1 || replayed.CleanupResults[0].Outcome != "rejected" ||
					replayed.CleanupResults[0].Code != "management_forbidden" || replayed.Pending != 0 || replayed.CleanupDispatched != 1 || x.f.deletes != 1 {
					t.Fatalf("interrupted cleanup lost a definite refusal: run=%+v deletes=%d error=%v", replayed, x.f.deletes, err)
				}
			}
			unchanged, err := os.ReadFile(path)
			if err != nil || !reflect.DeepEqual(unchanged, itemResult) {
				t.Fatal("read-only cleanup replay changed current inventory", err)
			}
		})
	}
}

type canceledCleanupAfterIntent struct {
	*fixtureRemote
	afterIntent func()
}

func (f canceledCleanupAfterIntent) Delete(ctx context.Context, _ remote.Record) error {
	if err := remote.CheckBeforeSend(ctx); err != nil {
		return err
	}
	f.afterIntent()
	return errors.Join(remote.ErrUnsent, context.Canceled)
}

func TestCPACleanupRecoversUnsentAfterParentCrash(t *testing.T) {
	x, _, _ := prepareCleanup(t)
	op := newID()
	var intent Run
	x.c.Adapter = canceledCleanupAfterIntent{fixtureRemote: x.f, afterIntent: func() {
		if err := read(x.svc.runPath("cpa", op), &intent); err != nil {
			t.Fatal(err)
		}
	}}
	run, err := x.svc.Act(t.Context(), "cpa", "cleanup", op, x.p.Revision, x.c.Revision)
	if err != nil || len(run.CleanupResults) != 1 || run.CleanupResults[0].Outcome != "not_sent" || run.CleanupDispatched != 0 {
		t.Fatal("missing unsent cleanup result", run, err)
	}
	if err := commit(t.Context(), x.svc.runPath("cpa", op), intent); err != nil {
		t.Fatal(err)
	}
	recovered, err := x.svc.Act(t.Context(), "cpa", "cleanup", op, x.p.Revision, x.c.Revision)
	if err != nil || len(recovered.CleanupResults) != 1 || recovered.CleanupResults[0].Outcome != "not_sent" || recovered.CleanupResults[0].Code != "paused" ||
		recovered.Pending != 0 || recovered.CleanupDispatched != 0 || x.f.deletes != 0 {
		t.Fatal("unsent intent became an unknown or rejected deletion", recovered, err)
	}
}

func TestCPAUpstreamCleanupOrdinary429DoesNotConsumeLimit(t *testing.T) {
	for _, action := range []string{"cleanup-preview", "cleanup", "auto-cleanup", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			x := setup(t)
			x.p.Enabled, x.p.CleanupEnabled, x.p.CleanupLimit, x.p.CPACleanupMode = false, true, 1, CPACleanupUpstream
			var err error
			x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
			if err != nil {
				t.Fatal(err)
			}
			items := x.add(t, 2, true)
			if run := x.manual(t, "cpa", newID(), selections(items...)); run.Accepted != len(items) {
				t.Fatal(run)
			}
			adapter := &cpaCycleDeleteFixture{fixtureRemote: x.f}
			x.c.Adapter = adapter
			first, next := &x.f.rows[0], &x.f.rows[1]
			first.State, first.Reason, first.UpstreamStatus = remote.Limited, "upstream_429", 429
			next.State, next.Reason, next.UpstreamStatus = remote.Rejected, "upstream_403", 403
			for _, row := range []*remote.Record{first, next} {
				row.CleanupStatus, row.CleanupProof, row.ProofAt = "upstream_confirmed", "fixture-runtime", row.ObservedAt
			}
			run := x.act(t, action)
			if len(run.CleanupResults) != 2 || run.CleanupResults[0].Outcome != "retained" || run.CleanupResults[0].Code != "cpa_cleanup_rate_limited" {
				t.Fatal("ordinary 429 consumed a slot", run.CleanupResults)
			}
			if action == "cleanup-preview" {
				if run.Planned != 1 || run.CleanupResults[1].Outcome != "planned" || adapter.deletes != 0 {
					t.Fatal("preview hid the eligible account or mutated the target", run.CleanupResults)
				}
			} else if run.CleanupResults[1].Outcome != "deleted" || !reflect.DeepEqual(adapter.deletedIDs, []string{next.RemoteID}) {
				t.Fatal("cleanup failed to preserve the throttled account and reach the next eligible one", run.CleanupResults)
			}
		})
	}
}
