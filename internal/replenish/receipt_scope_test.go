package replenish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

type scopeReceiptFixture struct {
	sub2QuotaFixture
	reads int
	err   error
}

func (f *scopeReceiptFixture) AccountInScope(context.Context, string) (bool, error) {
	f.reads++
	return false, f.err
}

func TestSub2SavedReceiptsDoNotHoldNewDispatch(t *testing.T) {
	for _, change := range []string{"removed", "other target", "still in stock"} {
		t.Run(change, func(t *testing.T) {
			x := setup(t)
			ctx := t.Context()
			adapter := &scopeReceiptFixture{sub2QuotaFixture: sub2QuotaFixture{x.f}}
			x.c.Adapter = adapter
			p := DefaultPolicy()
			p.Enabled, p.TargetCount, p.CooldownMinutes, p.ConfigRevision = true, 1, 0, x.c.Revision
			var err error
			p, err = x.svc.Save(ctx, "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			items := x.add(t, 2, true)
			original := x.manual(t, "sub2api", newID(), selections(items[0]))
			if original.Accepted != 1 || x.f.creates != 1 {
				t.Fatal(original)
			}
			old, err := x.repo.Get(ctx, items[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(x.svc.path("sub2api", "auto-inspections")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("fixture already had presence evidence", err)
			}
			if change == "removed" {
				changes, err := x.repo.Remove(ctx, selections(old))
				if err != nil || changes[0].Code != "LOCAL_REMOVED" {
					t.Fatal(changes, err)
				}
			} else if change == "other target" {
				connection := x.c
				x.c.Adapter, x.c.BaseURL = &fixtureRemote{}, "https://other.invalid"
				if run := x.manual(t, "cpa", newID(), selections(old)); run.Accepted != 1 {
					t.Fatal(run)
				}
				x.c = connection
			}
			before, err := x.repo.Get(ctx, old.ID)
			if err != nil {
				t.Fatal(err)
			}
			x.f.rows = nil
			act := func(action string) Run {
				t.Helper()
				r, err := x.svc.Act(ctx, "sub2api", action, newID(), p.Revision, x.c.Revision)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			adapter.err = &remote.HTTPError{Status: 503, Cause: remote.ErrIncomplete}
			preview := act("preview")
			if preview.Code != "plan_ready" || preview.Planned != 1 || preview.Pending != 0 || len(preview.ReceiptChecks) != 0 ||
				adapter.reads != 0 || x.f.creates != 1 {
				t.Fatal("a saved receipt was consulted during preview", preview, adapter.reads)
			}
			run := act("auto-maintain")
			if run.ReplenishStage == nil || run.ReplenishStage.Code != "satisfied" || run.Accepted != 1 || run.Pending != 0 ||
				len(run.Claims) != 1 || run.Claims[0].ID != items[1].ID || len(run.ReceiptChecks) != 0 || adapter.reads != 0 || x.f.creates != 2 {
				t.Fatal("saved history held a new dispatch", run, adapter.reads)
			}
			after, err := x.repo.Get(ctx, old.ID)
			if err != nil || before.Revision != after.Revision || before.State != after.State || before.OperationID != after.OperationID || !before.RemovedAt.Equal(after.RemovedAt) {
				t.Fatal("read-only scope recovery mutated the material journal", err)
			}
			if change == "removed" {
				files, err := os.ReadDir(filepath.Join(x.svc.dataRoot, "credential-inventory", "v1", "materials", old.ID))
				if err != nil && !errors.Is(err, os.ErrNotExist) || len(files) != 0 {
					t.Fatal("material revived", err)
				}
			}
			receipt, err := x.svc.readRun("sub2api", original.OperationID)
			if err != nil || receipt.Accepted != 1 || receipt.Results[0].OperationID != old.OperationID {
				t.Fatal("old upload receipt changed", err)
			}
			reads := adapter.reads
			previous := x.svc
			if err := previous.Close(ctx); err != nil {
				t.Fatal(err)
			}
			x.svc, err = New(previous.dataRoot, x.repo, previous.deps)
			if err != nil {
				t.Fatal(err)
			}
			if next := act("automatic"); next.Pending != 0 || next.Dispatched != 0 || adapter.reads != reads || x.f.creates != 2 {
				t.Fatal("restart lost settled scope evidence", next)
			}
			if next := act("automatic"); next.Code != "satisfied" || next.Pending != 0 || len(next.ReceiptChecks) != 0 || adapter.reads != 0 || x.f.creates != 2 {
				t.Fatal("restart reread or replayed historical uploads", next, adapter.reads)
			}
		})
	}
}

func TestUnknownRemovedUploadNeverUsesSavedReceiptScopeRecovery(t *testing.T) {
	x := setup(t)
	adapter := &scopeReceiptFixture{sub2QuotaFixture: sub2QuotaFixture{x.f}}
	x.c.Adapter = adapter
	items := x.add(t, 2, true)
	x.f.uncertain = true
	run := x.manual(t, "sub2api", newID(), selections(items[0]))
	if run.Results[0].Outcome != "unknown" {
		t.Fatal(run)
	}
	old, err := x.repo.Get(t.Context(), items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if changes, err := x.repo.Remove(t.Context(), selections(old)); err != nil || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatal(changes, err)
	}
	x.f.rows, x.f.uncertain = nil, false
	p := DefaultPolicy()
	p.TargetCount, p.ConfigRevision = 1, x.c.Revision
	p, err = x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	next, err := x.svc.Act(t.Context(), "sub2api", "execute", newID(), p.Revision, x.c.Revision)
	if err != nil || next.Code != "satisfied" || next.Pending != 1 || adapter.reads != 0 || x.f.creates != 2 ||
		len(next.Claims) != 1 || next.Claims[0].ID != items[1].ID || len(next.ReceiptChecks) != 1 ||
		next.ReceiptChecks[0].OperationID != run.Results[0].OperationID || next.ReceiptChecks[0].Code != "upload_result_unknown" {
		t.Fatal("unknown upload altered the independent candidate dispatch", next, err)
	}
}

func TestCPACountGapRecordsSavedGrantWithQuotaBlocked(t *testing.T) {
	x := setup(t)
	x.p.TargetCount, x.p.QuotaEnabled, x.p.CleanupEnabled = 1, false, true
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	items := x.add(t, 2, true)
	x.f.unhealthy = true
	upload := x.manual(t, "cpa", newID(), selections(items[0]))
	if upload.Accepted != 1 || upload.Results[0].Outcome != "saved" {
		t.Fatal(upload)
	}
	x.f.rows[0].State = remote.Normal
	x.f.rows[0].Week.Status = "missing"
	x.act(t, "observe")
	item, err := x.repo.Get(t.Context(), items[0].ID)
	if err != nil || item.State != "quota_pending" {
		t.Fatal("saved file has not been independently observed", item.State, err)
	}
	assertReceipt := func(run Run, row remote.Record) {
		t.Helper()
		if len(run.ReceiptChecks) != 1 {
			t.Fatalf("%s has %d pending operations and %d per-account explanations", run.Action, run.Pending, len(run.ReceiptChecks))
		}
		check := run.ReceiptChecks[0]
		if check.Code != "cpa_saved_health_pending" || check.State != "pending" || check.OperationID != upload.Results[0].OperationID ||
			check.ID != item.ID || check.Email != item.Email || check.RemoteID != row.RemoteID || check.DeliveryOutcome != "saved" ||
			check.ObservationState != row.State || check.ObservationReason != row.Reason || !check.ObservedAt.Equal(row.ObservedAt) ||
			check.UpstreamStatus != row.UpstreamStatus || check.HTTPStatus != 0 || run.HTTPStatus != 0 {
			t.Fatal("lost original upload evidence", check)
		}
		encoded, err := json.Marshal(check)
		if err != nil || bytes.Contains(encoded, []byte("upstreamStatus")) != (row.UpstreamStatus != 0) || bytes.Contains(encoded, []byte("httpStatus")) {
			t.Fatal("HTTP status fields differ from observed evidence", string(encoded), err)
		}
		saved, err := x.svc.readRun("cpa", run.OperationID)
		if err != nil || !slices.Equal(saved.ReceiptChecks, run.ReceiptChecks) {
			t.Fatal("readback lost the evidence for this round", saved.ReceiptChecks, err)
		}
	}
	row := &x.f.rows[0]
	for _, evidence := range []struct {
		state, reason string
		upstream      int
	}{
		{remote.Rejected, "upstream_401", http.StatusUnauthorized},
		{remote.Limited, "remote_quota_blocked", 0},
	} {
		row.State, row.Reason, row.UpstreamStatus = evidence.state, evidence.reason, evidence.upstream
		preview := x.act(t, "preview")
		if preview.Code != "plan_ready" || preview.Pending != 1 || preview.LocalCandidates == nil || *preview.LocalCandidates != 1 ||
			preview.Planned != 1 || preview.Dispatched != 0 || preview.Accepted != 0 || len(preview.Claims) != 0 || x.f.creates != 1 || x.f.deletes != 0 ||
			preview.Observation == nil || !preview.Observation.CountLow || preview.Observation.Normal != 0 || preview.Observation.Abnormal != 1 {
			t.Fatal("wrong count or receipt for saved grant", evidence.reason, preview)
		}
		assertReceipt(preview, *row)
	}
	x.f.unhealthy = false
	run := x.act(t, "auto-maintain")
	if run.CleanupStage == nil || run.CleanupStage.Pending != 0 || run.ReplenishStage == nil ||
		run.ReplenishStage.Code != "satisfied" || run.ReplenishStage.Pending != 1 || run.Pending != 1 ||
		run.ReplenishStage.Dispatched != 1 || run.ReplenishStage.Accepted != 1 || len(run.Claims) != 1 ||
		run.Claims[0].ID != items[1].ID || x.f.creates != 2 || x.f.deletes != 0 {
		t.Fatal("quota-blocked evidence or an unrelated claim crossed stage boundaries", run)
	}
	assertReceipt(run, *row)
}

func TestCPAQuotaBlockedHistoryDoesNotBlockIndependentCandidate(t *testing.T) {
	type delivery struct {
		planned, accepted, created int
		candidate                  string
	}
	baseline := make(map[string]delivery)
	for _, state := range []string{"quota_pending", "verified"} {
		for _, action := range []string{"preview", "automatic", "auto-maintain"} {
			t.Run(state+"/"+action, func(t *testing.T) {
				x := setup(t)
				x.p.TargetCount, x.p.CountEnabled, x.p.QuotaEnabled = 1, true, true
				x.p.CleanupEnabled = action == "auto-maintain"
				x.p.ThresholdPercent, x.p.RoundLimit, x.p.CooldownMinutes = 10, 1, 0
				var err error
				x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
				if err != nil {
					t.Fatal(err)
				}
				items := x.add(t, 2, true)
				x.f.unhealthy = true
				first := x.manual(t, "cpa", newID(), selections(items[0]))
				if first.Accepted != 1 {
					t.Fatal("could not establish the saved historical account", first)
				}
				x.f.unhealthy = false
				saved, err := x.repo.Get(t.Context(), items[0].ID)
				if err != nil {
					t.Fatal(err)
				}
				saved, err = x.repo.Transition(t.Context(), saved.ID, saved.OperationID, inventory.Update{State: state, Code: "remote_verified"})
				if err != nil {
					t.Fatal(err)
				}
				x.f.rows[0].State, x.f.rows[0].Reason = remote.Limited, "remote_quota_blocked"
				before := x.f.creates
				run, err := x.svc.Act(t.Context(), "cpa", action, newID(), x.p.Revision, x.c.Revision)
				if err != nil {
					t.Fatal(err)
				}
				writes := x.f.creates - before
				wantWrites := 1
				if action == "preview" {
					wantWrites = 0
				}
				accepted := 0
				pending := 0
				if action != "preview" {
					accepted = 1
				}
				if state == "quota_pending" {
					pending = 1
				}
				checks := 0
				if state == "quota_pending" {
					checks = 1
				}
				if writes != wantWrites || run.Accepted != accepted || run.Pending != pending || run.Planned != 1 ||
					run.InitialObservation == nil || run.InitialObservation.Normal != 0 || run.InitialObservation.Percent != 0 || run.Trigger != "count_and_quota_low" ||
					action == "auto-maintain" && (run.ReplenishStage == nil || run.ReplenishStage.Accepted != 1) ||
					len(run.ReceiptChecks) != checks || checks == 1 && run.ReceiptChecks[0].OperationID != first.Results[0].OperationID {
					t.Fatalf("independent candidate depended on %s receipt for %s: writes=%d accepted=%d pending=%d planned=%d initial-normal=%d initial-quota=%g trigger=%s checks=%+v", state, action, writes, run.Accepted, run.Pending, run.Planned, run.InitialObservation.Normal, run.InitialObservation.Percent, run.Trigger, run.ReceiptChecks)
				}
				current := delivery{planned: run.Planned, accepted: run.Accepted, created: writes}
				if action != "preview" {
					current.candidate = run.Claims[0].ID
				}
				if state == "quota_pending" {
					baseline[action] = current
				} else if baseline[action] != current {
					t.Fatalf("changing only the historical health receipt changed %s dispatch: pending=%+v verified=%+v", action, baseline[action], current)
				}
			})
		}
	}
}

func TestCPAPendingReceiptChecksDistinguishMissingFileIdentityAndDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		uncertain  bool
	}{
		{"saved-unlisted", "cpa_saved_waiting_listing", false},
		{"saved-identity-changed", "cpa_saved_binding_unconfirmed", false},
		{"unknown-unlisted", "upload_result_unknown", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, action := range []string{"execute", "auto-maintain"} {
				x := setup(t)
				ctx := t.Context()
				items := x.add(t, 2, true)
				item, candidate := items[0], items[1]
				x.p.TargetCount, x.p.QuotaEnabled = 1, false
				var err error
				x.p, err = x.svc.Save(ctx, "cpa", x.p)
				if err != nil {
					t.Fatal(err)
				}
				x.f.uncertain = tc.uncertain
				// A confirmed POST with no successful follow-up observation has
				// no prior visibility evidence. Its upload receipt still exists.
				x.f.beforeCreate = func() { x.f.err = remote.ErrManagementForbidden }
				original := x.manual(t, "cpa", newID(), selections(item))
				delivery := original.Results[0].Outcome
				x.f.err = nil
				x.f.beforeCreate = nil
				x.f.uncertain = false
				if tc.name == "saved-identity-changed" {
					x.f.rows[0].UserID, x.f.rows[0].Email = "other-user", "other@example.invalid"
					x.f.rows[0].State, x.f.rows[0].Reason, x.f.rows[0].UpstreamStatus = remote.Rejected, "upstream_403", 403
				} else {
					x.f.rows = nil
				}
				run := x.act(t, action)
				stageCode := run.Code
				if action == "auto-maintain" && run.ReplenishStage != nil {
					stageCode = run.ReplenishStage.Code
				}
				if run.Pending != 1 || len(run.ReceiptChecks) != 1 || run.Accepted != 1 || x.f.creates != 2 || stageCode != "satisfied" ||
					len(run.Claims) != 1 || run.Claims[0].ID != candidate.ID {
					t.Fatal("unsettled operation blocked or changed the independent candidate", run)
				}
				r := run.ReceiptChecks[0]
				if r.Code != tc.want || r.DeliveryOutcome != delivery || r.OperationID != original.Results[0].OperationID || r.ID != item.ID ||
					r.UpstreamStatus != 0 || r.ObservationReason != "" || r.Email != item.Email {
					t.Fatal("wrong account or another grant's evidence", r)
				}
			}
		})
	}
}

func TestCPAReplenishmentKeepsOriginalDeletionReceipt(t *testing.T) {
	x, item, f := prepareCleanup(t)
	candidate := x.addDistinctStock(t, "cleanup-replacement")
	f.receipt = remote.ErrOutcomeUnknown
	deletion := x.act(t, "cleanup")
	if deletion.Pending != 1 || f.deletes != 1 {
		t.Fatal(deletion)
	}
	run := x.act(t, "auto-maintain")
	if run.Pending != 1 || run.ReplenishStage.Code != "satisfied" || run.ReplenishStage.Accepted != 1 || len(run.ReceiptChecks) != 1 ||
		len(run.Claims) != 1 || run.Claims[0].ID != candidate.ID || f.deletes != 1 || x.f.creates != 2 {
		t.Fatalf("deletion hold crossed phases or triggered a write: cleanup=%+v replenish=%+v pending=%d claims=%+v stock=%+v", run.CleanupStage, run.ReplenishStage, run.Pending, run.Claims, run.StockShortfall)
	}
	check := run.ReceiptChecks[0]
	if check.Code != "cpa_delete_verification_pending" || check.OperationID != deletion.OperationID || check.ID != item.ID || check.DeliveryOutcome != "unknown" {
		t.Fatal("pending deletion attributed to a different upload", check)
	}
	f.rows = nil
	f.present = true
	failed := x.act(t, "automatic")
	if failed.Code != "inventory_empty" || failed.Pending != 1 || len(failed.ReceiptChecks) != 1 ||
		failed.ReceiptChecks[0].HTTPStatus != 0 || failed.ReceiptChecks[0].UpstreamStatus != 0 || failed.ReceiptChecks[0].OperationID != deletion.OperationID ||
		failed.ReceiptChecks[0].Code != "cpa_delete_verification_pending" || f.deletes != 1 {
		t.Fatal("unknown deletion receipt blocked the independent count trigger", failed)
	}
	f.present = false
	f.absenceErr = &remote.HTTPError{Status: http.StatusForbidden, Cause: remote.ErrManagementForbidden}
	lookups := f.lookups
	forbidden := x.act(t, "automatic")
	if forbidden.Code != "inventory_empty" || forbidden.HTTPStatus != 0 || forbidden.Pending != 1 ||
		len(forbidden.ReceiptChecks) != 1 || f.lookups != lookups || f.deletes != 1 || x.f.creates != 2 {
		t.Fatal("unrelated delete history performed a lookup or repeated a write", forbidden, f.lookups)
	}
	check = forbidden.ReceiptChecks[0]
	if check.OperationID != deletion.OperationID || check.ID != item.ID || check.Code != "cpa_delete_verification_pending" ||
		check.HTTPStatus != 0 || check.UpstreamStatus != 0 || check.DeliveryOutcome != "unknown" {
		t.Fatal("projection changed original deletion evidence", check)
	}
}
