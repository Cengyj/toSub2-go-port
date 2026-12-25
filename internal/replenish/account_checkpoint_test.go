package replenish

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func TestAccountRecoveryBeforeAdmissionPreservesOnlyRealAttempts(t *testing.T) {
	for _, scenario := range []string{"before first", "before second", "uncertain reply"} {
		t.Run(scenario, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 2, 0, 1, 2, 3)
			hooks := f.x.svc.deps.AccountSource
			candidates, prepare := hooks.Candidates, hooks.Prepare
			hooks.Candidates = func(ctx context.Context, req AccountSourceRequest) ([]AccountCandidate, error) {
				rows, err := candidates(ctx, req)
				if scenario == "before first" {
					f.x.c.Revision = "changed"
				}
				return rows, err
			}
			f.accounts.failed[f.accounts.candidates[0].SourceID] = true
			hooks.Prepare = func(ctx context.Context, req AccountSourceRequest, c AccountCandidate, id string) (AccountPreparation, error) {
				p, err := prepare(ctx, req, c, id)
				if scenario == "uncertain reply" {
					return p, ErrStorage
				}
				f.x.c.Revision = "changed"
				return p, err
			}
			r := f.execute(t, "before-account-admission")
			got, err := f.x.svc.loadRun(r.Target, r.OperationID)
			if err != nil || len(got.AccountAttempts) != f.accounts.preparationCount() || got.Dispatched != 0 {
				t.Fatal("receipt did not reflect the original admissions", got.Code, err)
			}
			if scenario == "uncertain reply" {
				if got.Code != "waiting_account" || !got.FinishedAt.IsZero() || len(got.AccountAttempts) != 1 || !got.AccountAttempts[0].NeedsReview {
					t.Fatal("attempt with an uncertain reply was retired", got.Code)
				}
				return
			}
			if indexed, err := f.x.svc.HasAccountWait(got.Target, got.OperationID); err != nil || indexed {
				t.Fatal("withdrawn attempt retained an index", err)
			}
			if got.Code != "revision_changed" || !got.Settled() || scenario == "before first" && len(got.AccountAttempts) != 0 ||
				scenario == "before second" && (len(got.AccountAttempts) != 1 || got.AccountAttempts[0].Delivery.Code != "account_login_failed") {
				t.Fatal("revision change left a provisional attempt or erased an earlier result", got.Code)
			}
		})
	}
}

func TestAccountRecoveryAdvanceReservationReadsOriginalDelivery(t *testing.T) {
	for _, outcome := range []string{"reserved", "dispatching", "unknown", "saved", "confirmed", "foreign", "digest", "workspace", "email", "marker"} {
		t.Run(outcome, func(t *testing.T) {
			x := setup(t)
			remote := &interruptedReadCounter{fixtureRemote: x.f}
			x.c.Adapter = remote
			d, _ := accountReceiptFixture("cpa", x.c, "advance-interrupted", time.Now().UTC())
			d.PolicyRevision, d.Outcome, d.Code, d.UploadedAt = x.p.Revision, "not_sent", "not_attempted", time.Time{}
			r := accountRecoveryRun(t, x, d)
			r.Action, r.Planned, r.Pending = "auto-maintain", 2, 1
			r.PolicySnapshot = &RunPolicy{IntervalMinutes: x.p.IntervalMinutes}
			// This independent fence does not represent a send by this run.
			r.CleanupStage, r.ReplenishStage = &RunStage{Code: "cleanup_verification_pending", Pending: 1}, &RunStage{Code: "started"}
			r.CleanupResults = []CleanupResult{{OperationID: "previous-cleanup", RemoteID: "previous.json", Outcome: "not_sent", Code: "cleanup_verification_pending"}}
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: accountDeliveryResult(d), Source: "account", JobID: d.JobID, AccountID: d.AccountID, Email: d.Email}}
			commitResponse(t, x, r)
			sent, accepted, unresolved := 1, 0, 0
			mismatch := false
			if outcome != "reserved" {
				d.Outcome, d.Code = "dispatching", "upload_intent"
			}
			switch outcome {
			case "reserved":
				sent = 0
			case "dispatching", "unknown":
				d.Outcome, unresolved = outcome, 1
			case "saved":
				d.Outcome, d.Code, d.UploadedAt, accepted = "saved", "remote_accepted", time.Now().UTC(), 1
			case "confirmed":
				d.Outcome, d.Code, d.ConfirmedAt, d.ConfirmedRemoteID, accepted = "unknown", "account_upload_unknown", time.Now().UTC(), d.RemoteID, 1
			case "foreign":
				d.ParentOperationID, mismatch = "other-parent", true
			case "digest":
				d.Digest, mismatch = advanceKey("another-payload"), true
			case "workspace":
				d.WorkspaceID, mismatch = "another-workspace", true
			case "email":
				d.Email, mismatch = "another@example.invalid", true
			case "marker":
				d.Marker, mismatch = "tosub2-upload-v1-"+advanceKey("foreign-marker"), true
			}
			if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			view, viewErr := x.svc.RunReceipt(t.Context(), r.Target, r.OperationID)
			if mismatch {
				if !errors.Is(viewErr, ErrStorage) {
					t.Fatal("receipt view accepted mismatched delivery evidence", viewErr)
				}
			} else if viewErr != nil || view.Dispatched != sent || view.Accepted != accepted || view.Pending != 2+unresolved ||
				view.AccountAttempts[0].Delivery != d || view.ReplenishStage.Pending != 1+unresolved || !view.FinishedAt.IsZero() {
				t.Fatal("read-only projection differs from the original evidence", view.Code, view.Pending, viewErr)
			}
			for range 2 {
				got, err := x.svc.ResumeRun(t.Context(), r)
				stored, readErr := x.svc.readAccountDelivery(t.Context(), r.Target, d.OperationID)
				if readErr != nil || stored != d || remote.reads+x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("recovery changed the independent receipt or repeated remote work", readErr)
				}
				if mismatch {
					if !errors.Is(err, ErrStorage) || !got.FinishedAt.IsZero() {
						t.Fatal("inconsistent receipt was attached to an advance", err)
					}
					continue
				}
				if err != nil || got.FinishedAt.IsZero() || got.Settled() != (unresolved == 0) || got.AccountAttempts[0].Delivery != d ||
					got.AdvanceUploads[0].UploadResult != accountDeliveryResult(d) || got.Dispatched != sent || got.Accepted != accepted ||
					got.Remaining != r.Planned-sent || got.Pending != 2+unresolved || got.ReplenishStage.Pending != 1+unresolved ||
					got.ReplenishStage.Dispatched != sent || got.ReplenishStage.Accepted != accepted || got.ReplenishStage.Remaining != got.Remaining {
					t.Fatal("inconsistent recovered counters or delivery", got.Code, got.Pending, got.ReplenishStage, err)
				}
			}
		})
	}
}

func TestAccountRecoveryInterruptedBeforeAnyDispatch(t *testing.T) {
	x := setup(t)
	d, _ := accountReceiptFixture("cpa", x.c, "not-started", time.Now().UTC())
	r := accountRecoveryRun(t, x, d)
	p := &r.AccountAttempts[0].Delivery
	p.Outcome, p.Code, p.UploadedAt, p.Digest, p.RemoteID = "", "", time.Time{}, "", ""
	p.Email, p.UserID, p.WorkspaceID = "", "", ""
	commitResponse(t, x, r)
	got, err := x.svc.ResumeRun(t.Context(), r)
	if err != nil || !got.Settled() || got.Dispatched != 0 || got.Accepted != 0 || got.Pending != 0 || got.Remaining != 1 ||
		got.AccountAttempts[0].Delivery.Outcome != "not_sent" || got.AccountAttempts[0].Delivery.Code != "interrupted_before_upload" ||
		x.f.creates+x.f.deletes+x.calls != 0 {
		t.Fatal("absence of an independent intent was misclassified", got.Code, err)
	}
}

func TestAccountRecoveryInterruptedAdvanceKeepsSlot(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			x := setup(t)
			now, policy := time.Now().UTC(), advanceTestPolicy()
			a, rowA := advanceTestOwner(target, x.c, "1", now.Add(-110*time.Minute), now)
			b, rowB := advanceTestOwner(target, x.c, "2", now.Add(-110*time.Minute), now)
			evaluate := func() (*advancePlan, Summary) {
				return advanceTestEvaluate(t, x.svc, target, policy, x.c, []inventory.Item{a, b}, []remote.Record{rowA, rowB}, now, target == "sub2api")
			}
			plan, _ := evaluate()
			d, _ := accountReceiptFixture(target, x.c, "3", now)
			d.PolicyRevision, d.Outcome, d.Code, d.UploadedAt = x.p.Revision, "not_sent", "not_attempted", time.Time{}
			r := accountRecoveryRun(t, x, d)
			if err := x.svc.reserveAccountAdvance(t.Context(), target, x.c, policy, plan, d, &r); err != nil {
				t.Fatal(err)
			}
			if _, before := evaluate(); before.Advance.Used != 0 {
				t.Fatal("reservation without a send consumed capacity")
			}
			d.Outcome, d.Code = "dispatching", "upload_intent"
			if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			for phase := range 3 {
				if phase == 1 {
					got, err := x.svc.RunReceipt(t.Context(), target, r.OperationID)
					if err != nil || got.Dispatched != 1 || got.Pending != 1 || got.AccountAttempts[0].Delivery != d || !got.FinishedAt.IsZero() {
						t.Fatal("interrupted receipt view lost the independent intent", got.Code, got.Dispatched, got.Pending, err)
					}
					parent, err := x.svc.loadRun(target, r.OperationID)
					if err != nil || parent.Code != "started" || parent.AccountAttempts[0].Delivery.Outcome != "not_sent" {
						t.Fatal("reading a receipt modified the original parent", err)
					}
				}
				if phase == 2 {
					got, err := x.svc.ResumeRun(t.Context(), r)
					if err != nil || got.Dispatched != 1 || got.Pending != 1 || got.Settled() {
						t.Fatal("recovery lost an outstanding advance", got.Code, err)
					}
				}
				if _, state := evaluate(); state.Advance.Used != 1 || state.Advance.Reason != "advance_verification_pending" || state.AdvanceLow {
					t.Fatal("unconfirmed send released an advance slot", phase, state.Advance.Used, state.Advance.Reason)
				}
			}
		})
	}
}

func TestAccountRecoveryReceiptViewPreservesParentAndCooldown(t *testing.T) {
	x := setup(t)
	now := time.Now().UTC()
	d, _ := accountReceiptFixture("cpa", x.c, "independent-receipt", now)
	d.PolicyRevision = x.p.Revision
	r := accountRecoveryRun(t, x, d)
	p := &r.AccountAttempts[0].Delivery
	p.Outcome, p.Code, p.UploadedAt, p.Digest, p.RemoteID = "", "", time.Time{}, "", ""
	p.Email, p.UserID, p.WorkspaceID = "", "", ""
	r.Pending, r.Planned = 2, 0
	commitResponse(t, x, r)
	if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	unlock, err := x.svc.lock(r.Target, "operation/"+r.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	active, err := x.svc.RunReceipt(t.Context(), r.Target, r.OperationID)
	_ = unlock()
	if err != nil || active.Code != "started" || active.Accepted != 0 || active.AccountAttempts[0].Delivery.Outcome != "" {
		t.Fatal("receipt view raced the active sender", active.Code, active.Accepted, err)
	}
	path := x.svc.runPath(r.Target, r.OperationID)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := x.svc.RunReceipt(t.Context(), r.Target, r.OperationID)
		if err != nil || got.Code != "interrupted_check_receipts" || got.Settled() || got.Planned != 1 || got.Dispatched != 1 ||
			got.Accepted != 1 || got.Pending != 2 || got.Remaining != 0 || got.AccountAttempts[0].Delivery != d {
			t.Fatal("interrupted receipt view lost a save or independent holds", got.Code, got.Pending, got.Dispatched, err)
		}
		after, err := os.Stat(path)
		if err != nil || !os.SameFile(before, after) {
			t.Fatal("receipt view rewrote the parent", err)
		}
		if _, err := os.Stat(x.svc.path(r.Target, "dispatch-time")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("receipt view published a cooldown", err)
		}
	}
}
