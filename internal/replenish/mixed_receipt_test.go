package replenish

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
)

// Put a completed account delivery before a credential attempt. The account
// receipt and inventory journal intentionally have independent commit points.
func addPriorAccountReceipt(t *testing.T, x *fixture, r *Run) {
	t.Helper()
	d, _ := accountReceiptFixture(r.Target, x.c, "41", r.At)
	d.ParentOperationID, d.PolicyRevision = r.OperationID, r.PolicyRevision
	r.AccountAttempts = accountRecoveryRun(t, x, d).AccountAttempts
	if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	r.Planned++
	r.Dispatched++
	r.Accepted++
}

func TestMixedReceiptSettlesOriginalCredentialResponse(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			x, intent, r := responseIntent(t, target)
			addPriorAccountReceipt(t, x, &r)
			got, err := x.svc.finishRun(t.Context(), r, 0)
			if err != nil || !got.Settled() || got.Dispatched != 2 || got.Accepted != 2 || got.Pending != 1 || got.Code != "remote_accepted" {
				t.Fatal("earlier account hid the credential response", err, got.Code, got.Accepted, got.Pending)
			}
			item, err := x.repo.Get(t.Context(), intent.ID)
			if err != nil || item.State != "accepted" || item.RemoteID != r.Results[0].RemoteID || item.OperationID != intent.OperationID {
				t.Fatal("original credential reply was not settled", err)
			}
			again, err := x.svc.Act(t.Context(), target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
			if err != nil || !again.FinishedAt.Equal(got.FinishedAt) || len(again.Results) != 1 || again.Results[0] != got.Results[0] ||
				again.Accepted != 2 || x.f.creates+x.f.deletes+x.calls != 0 {
				t.Fatal("same-ID retry changed a settled receipt", err)
			}
		})
	}
}

func TestMixedReceiptKeepsUnfinishedAccountTransferOpen(t *testing.T) {
	x, _, r := responseIntent(t, "cpa")
	addPriorAccountReceipt(t, x, &r)
	r.AccountAttempts[0].TransferPending = true
	r.Results[0].State = "accepted"
	got, err := x.svc.finishRun(t.Context(), r, 0)
	if !errors.Is(err, ErrStorage) || !got.FinishedAt.IsZero() || got.Settled() {
		t.Fatal("unfinished transfer was closed by an unrelated credential", err)
	}
}

func TestMixedReceiptReadbackCountsBothSourcesOnce(t *testing.T) {
	for _, action := range []string{"execute", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			x, _, r := responseIntent(t, "cpa")
			remote := &interruptedReadCounter{fixtureRemote: x.f}
			x.c.Adapter = remote
			r.Code, r.Action, r.Dispatched, r.Accepted, r.Pending, r.Results = "started", action, 0, 0, 0, nil
			r.Planned = 2
			addPriorAccountReceipt(t, x, &r)
			if action == "auto-maintain" {
				r.CleanupStage, r.ReplenishStage = automaticStage(false), &RunStage{Code: "started"}
			}
			commitResponse(t, x, r)
			if err := x.svc.checkInterruptedDelivery(t.Context(), &r); err != nil {
				t.Fatal(err)
			}
			assert := func(got Run) {
				t.Helper()
				if got.Accepted != 2 || got.Dispatched != 2 || got.Pending != 0 || got.Remaining != 1 ||
					len(got.Results) != 1 || got.Results[0].Outcome != "unknown" || got.UploadReadback == nil ||
					got.UploadReadback.Code != "remote_binding_confirmed" || remote.reads != 1 || x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("readback lost a delivery or repeated work", got.Code, got.Dispatched, got.Accepted, got.Pending, got.Remaining, remote.reads)
				}
				if action == "auto-maintain" && (got.Code != "automatic_complete" || got.ReplenishStage.Code != "remote_binding_confirmed" ||
					got.ReplenishStage.Dispatched != 2 || got.ReplenishStage.Accepted != 2 || got.ReplenishStage.Remaining != 1) {
					t.Fatal("aggregate overwrote the original stage", got.Code, got.ReplenishStage)
				}
			}
			assert(r)
			checkpoint, err := x.svc.loadRun(r.Target, r.OperationID)
			if err != nil || !checkpoint.FinishedAt.IsZero() || checkpoint.Dispatched != 2 {
				t.Fatal("confirmation checkpoint lost a dispatch", err)
			}
			incomplete := checkpoint
			incomplete.Dispatched--
			commitResponse(t, x, incomplete)
			if got, err := x.svc.Act(t.Context(), r.Target, action, r.OperationID, r.PolicyRevision, r.ConfigRevision); !errors.Is(err, ErrStorage) || !got.FinishedAt.IsZero() || remote.reads != 1 {
				t.Fatal("undercounted mixed confirmation was accepted or repeated", err)
			}
			commitResponse(t, x, checkpoint)
			for range 2 {
				got, err := x.svc.Act(t.Context(), r.Target, action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
				if err != nil || got.FinishedAt.IsZero() {
					t.Fatal("cannot reopen the original checkpoint", err)
				}
				assert(got)
			}
		})
	}
}

func TestMixedReceiptPreservesCPAReadbackPrefix(t *testing.T) {
	x, _, r := responseIntent(t, "cpa")
	a := ClaimRef{ID: advanceKey("previous"), OperationID: newID(), Generation: 1}
	b := r.Claims[0]
	r.Claims = []ClaimRef{a, b}
	r.Results = []UploadResult{
		{ID: a.ID, OperationID: a.OperationID, State: "accepted", Outcome: "saved", Code: "remote_accepted", RemoteID: "prior@example.invalid.json"},
		{ID: b.ID, OperationID: b.OperationID, State: "upload_unknown", Outcome: "unknown", Code: "upload_result_unknown", HTTPStatus: 502},
	}
	r.Planned, r.Dispatched, r.Accepted, r.Code = 2, 2, 1, "started"
	r.UploadReadback = &UploadReadback{ClaimRef: b, Code: "interrupted_check_receipts"}
	addPriorAccountReceipt(t, x, &r)
	if !r.hasReadbackPrefix() {
		t.Fatal("mixed counters invalidated a matching checkpoint")
	}
	r.Dispatched--
	if r.hasReadbackPrefix() {
		t.Fatal("under-counted mixed prefix was trusted")
	}
}

func TestMixedReceiptAccountRecoveryPreservesOtherHolds(t *testing.T) {
	for _, priorCredential := range []bool{false, true} {
		t.Run(map[bool]string{false: "no credential", true: "observed credential"}[priorCredential], func(t *testing.T) {
			x, intent, r := responseIntent(t, "sub2api")
			r.Action, r.Code, r.Results = "auto-maintain", "started", nil
			r.CleanupStage, r.ReplenishStage = &RunStage{Code: "delete_unknown", Pending: 1}, &RunStage{Code: "started"}
			r.Pending = 1
			r.ReceiptChecks = []ReceiptCheck{{ID: "unrelated", OperationID: "old-operation", State: "pending", Code: "upload_result_unknown"}}
			if priorCredential {
				saved, err := x.repo.Transition(t.Context(), intent.ID, intent.OperationID, inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: "73"})
				if err != nil {
					t.Fatal(err)
				}
				r.savedThisRound = []inventory.Item{saved}
				r.checkpointRound()
			} else {
				r.Claims, r.Accepted, r.Dispatched, r.Planned = nil, 0, 0, 0
			}
			addPriorAccountReceipt(t, x, &r)
			// Publication of the saved account reply reached its own journal,
			// while the parent still has only its pre-send intent.
			d := &r.AccountAttempts[0].Delivery
			d.Outcome, d.Code, d.UploadedAt, d.RemoteID = "dispatching", "upload_intent", time.Time{}, ""
			r.Accepted--
			r.Dispatched--
			commitResponse(t, x, r)
			got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
			if err != nil || got.Dispatched != r.Planned || got.Accepted != r.Planned || got.Pending != 2 || got.ReplenishStage.Pending != 1 ||
				got.CleanupStage.Pending != 1 || got.Remaining != 0 || got.ReplenishStage.Remaining != 0 || got.Pending != maintenancePending(&got) {
				t.Fatal("account recovery changed independent holds", err, got.Code, got.Pending, got.ReplenishStage)
			}
		})
	}
}

func TestMixedReceiptAccountAdvancePublishesOriginalResponse(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 2, 2, 4)
	f.policy.AdvanceEnabled, f.policy.LifetimeMinutes, f.policy.LeadMinutes, f.policy.AdvancePercent = true, 120, 20, 50
	var err error
	f.policy, err = f.x.svc.Save(t.Context(), f.target, f.policy)
	if err != nil {
		t.Fatal(err)
	}
	for n, name := range []string{"1", "2"} {
		d, _ := accountReceiptFixture(f.target, f.x.c, name, time.Now().UTC().Add(-110*time.Minute))
		if err := f.x.svc.saveAccountDelivery(t.Context(), d); err != nil {
			t.Fatal(err)
		}
		f.upstream.rows[d.Email] = map[string]any{"id": n + 1, "notes": d.Marker, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}}
	}
	got := f.execute(t, newID())
	f.assertWrites(t, got, []string{"account-00@example.invalid"}, 1)
	stored, err := f.x.svc.loadRun(got.Target, got.OperationID)
	if err != nil || len(got.AccountAttempts) != 1 || len(got.AdvanceUploads) != 1 || len(stored.AdvanceUploads) != 1 {
		t.Fatal("missing account advance", err, got.Code)
	}
	d := got.AccountAttempts[0].Delivery
	if got.AdvanceUploads[0].UploadResult != accountDeliveryResult(d) || stored.AdvanceUploads[0] != got.AdvanceUploads[0] {
		t.Fatal("advance still reports its pre-send reservation", got.AdvanceUploads[0].Outcome, got.AdvanceUploads[0].Code)
	}
}

func TestMixedReceiptPreparationMustMatchBeforeDelivery(t *testing.T) {
	for _, scenario := range []string{"wrong child", "unconfirmed persistence", "no worker cleanup"} {
		t.Run(scenario, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 1, 1, 2, 3)
			hooks := f.x.svc.deps.AccountSource
			prepare := hooks.Prepare
			var checkpoint Run
			hooks.Prepare = func(ctx context.Context, request AccountSourceRequest, candidate AccountCandidate, id string) (AccountPreparation, error) {
				var err error
				checkpoint, err = f.x.svc.loadRun(request.Target, request.OperationID)
				if err != nil {
					t.Fatal(err)
				}
				p, err := prepare(ctx, request, candidate, id)
				switch scenario {
				case "wrong child":
					p.ChildID = newID()
				case "unconfirmed persistence":
					p.PersistenceConfirmed = false
				case "no worker cleanup":
					p.ExecutionDone = false
				}
				return p, err
			}
			got, err := f.x.svc.Act(t.Context(), f.target, "auto-maintain", newID(), f.policy.Revision, f.x.c.Revision)
			writes, _ := f.upstream.snapshot()
			if err != nil || got.Code != "waiting_account" || !got.FinishedAt.IsZero() || got.Settled() || len(writes) != 0 ||
				len(got.AccountAttempts) != 1 || len(got.Claims) != 0 || f.accounts.preparationCount() != 1 {
				t.Fatal("incomplete child allowed another operation", err, got.Code)
			}
			attempt := got.AccountAttempts[0]
			if checkpoint.Code != "waiting_account" || checkpoint.ReplenishStage == nil || checkpoint.ReplenishStage.Code != "waiting_account" ||
				checkpoint.AccountAttempts[0].ChildID != attempt.ChildID || got.ReplenishStage.Code != checkpoint.ReplenishStage.Code {
				t.Fatal("preparation began with a stale maintenance checkpoint", checkpoint.Code, checkpoint.ReplenishStage)
			}
			if scenario == "wrong child" && (!attempt.NeedsReview || attempt.Code != "account_preparation_mismatch") {
				t.Fatal("wrong receipt was not flagged for review")
			}
		})
	}
}

func TestMixedReceiptFreshObservationClosesUnsentPreparation(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 1, 3)
	ready := suspendMixedAccounts(t, f)
	r, err := f.x.svc.Act(t.Context(), f.target, "auto-maintain", newID(), f.policy.Revision, f.x.c.Revision)
	if err != nil || r.Code != "waiting_account" {
		t.Fatal("expected a pending child", err, r.Code)
	}
	f.upstream.mu.Lock()
	f.upstream.rows["outside@example.invalid"] = map[string]any{"id": 1, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}}
	f.upstream.mu.Unlock()
	ready.Store(true)
	got, err := f.x.svc.Continue(t.Context(), f.target, r.OperationID)
	if err != nil || !got.Settled() || got.Code != "automatic_complete" || len(got.AccountAttempts) != 1 ||
		got.AccountAttempts[0].Delivery.Outcome != "not_sent" || got.AccountAttempts[0].Delivery.Code != got.ReplenishStage.Code {
		t.Fatal("satisfied target left a preparation open", err, got.Code, got.ReplenishStage)
	}
	f.assertWrites(t, got, []string{}, 0)
}

func TestMixedReceiptRecoveryChecksAccountOwner(t *testing.T) {
	for _, scenario := range []string{"candidate", "child job", "missing digest", "contradictory advance"} {
		t.Run(scenario, func(t *testing.T) {
			x := setup(t)
			d, _ := accountReceiptFixture("cpa", x.c, "owner", time.Now().UTC())
			d.PolicyRevision = x.p.Revision
			r := accountRecoveryRun(t, x, d)
			if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "candidate":
				r.AccountAttempts[0].Candidate.SourceID = "other-source"
			case "child job":
				r.AccountAttempts[0].JobID = "other-job"
			case "missing digest":
				r.AccountAttempts[0].Delivery.Digest = ""
			case "contradictory advance":
				row := AdvanceUpload{UploadResult: accountDeliveryResult(d), Source: "account", JobID: d.JobID, AccountID: d.AccountID, Email: d.Email}
				row.RemoteID = "other-destination"
				r.AdvanceUploads = []AdvanceUpload{row}
			}
			commitResponse(t, x, r)
			got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
			if !errors.Is(err, ErrStorage) || !got.FinishedAt.IsZero() || x.f.creates+x.f.deletes+x.calls != 0 {
				t.Fatal("mismatched receipt settled as this account", err, got.Code)
			}
		})
	}
}

func TestMixedReceiptAccountReadbackSurvivesInterruptedParent(t *testing.T) {
	x := setup(t)
	remote := &interruptedReadCounter{fixtureRemote: x.f}
	x.c.Adapter = remote
	d, _ := accountReceiptFixture("cpa", x.c, "checked-account", time.Now().UTC())
	d.PolicyRevision, d.UploadedAt, d.Outcome, d.Code = x.p.Revision, time.Time{}, "dispatching", "upload_intent"
	r := accountRecoveryRun(t, x, d)
	r.Action = "auto-maintain"
	r.CleanupStage, r.ReplenishStage = &RunStage{Code: "delete_unknown", Pending: 1}, &RunStage{Code: "started"}
	r.AdvanceUploads = []AdvanceUpload{{UploadResult: accountDeliveryResult(d), Source: "account", JobID: d.JobID, AccountID: d.AccountID, Email: d.Email}}
	commitResponse(t, x, r)
	d.Outcome, d.Code, d.ConfirmedAt, d.ConfirmedRemoteID = "unknown", "account_upload_unknown", time.Now().UTC(), d.RemoteID
	if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
		if err != nil || got.Code != "automatic_attention" || got.Pending != 1 || got.ReplenishStage.Pending != 0 ||
			got.ReplenishStage.Code != "remote_binding_confirmed" || got.Accepted != 1 || got.Dispatched != 1 || remote.reads != 0 {
			t.Fatal("confirmed readback changed stage or repeated a read", err, got.Code, got.ReplenishStage)
		}
		a := got.AccountAttempts[0]
		row := got.AdvanceUploads[0]
		if a.Delivery != d || a.ReadbackAt != d.ConfirmedAt || a.ReadbackCode != "remote_binding_confirmed" || a.ReadbackRemoteID != d.ConfirmedRemoteID ||
			row.UploadResult != accountDeliveryResult(d) || row.VerificationCode != a.ReadbackCode || row.Outcome != "unknown" {
			t.Fatal("readback did not preserve the original unknown response and separate proof")
		}
	}
}

func TestMixedReceiptRepeatedWaitCountsCleanupOnce(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 2, 0, 2, 2, 4)
	ready := suspendMixedAccounts(t, f)
	hooks := f.x.svc.deps.AccountSource
	inspect := hooks.Inspect
	hooks.Inspect = func(ctx context.Context, request AccountSourceRequest, p AccountPreparation) (AccountPreparation, error) {
		confirmed, err := inspect(ctx, request, p)
		ready.Store(false) // the next child must wait independently
		return confirmed, err
	}
	first, err := f.x.svc.Act(t.Context(), f.target, "auto-maintain", newID(), f.policy.Revision, f.x.c.Revision)
	if err != nil || first.Code != "waiting_account" || len(first.AccountAttempts) != 1 {
		t.Fatal("expected the first preparation", err)
	}
	// Preserve a prior unresolved cleanup alongside both account waits.
	first.CleanupStage = &RunStage{Code: "delete_unknown", Pending: 1}
	first.CleanupResults = []CleanupResult{{OperationID: first.OperationID, RemoteID: "73", Outcome: "unknown"}}
	first.Pending = 1
	commitResponse(t, f.x, first)
	ready.Store(true)
	second, err := f.x.svc.Continue(t.Context(), first.Target, first.OperationID)
	if err != nil || second.Code != "waiting_account" || !second.FinishedAt.IsZero() || len(second.AccountAttempts) != 2 ||
		second.ReplenishStage.Code != "waiting_account" || second.Pending != 1 || second.ReplenishStage.Pending != 0 ||
		second.Dispatched != 1 || second.Accepted != 1 || second.ReplenishStage.Accepted != 1 || second.Remaining != second.ReplenishStage.Remaining {
		t.Fatal("second wait changed the cleanup or the first account's counters", err, second.Code, second.Pending, second.ReplenishStage)
	}
	ready.Store(true)
	got, err := f.x.svc.Continue(t.Context(), first.Target, first.OperationID)
	if err != nil || got.Code != "automatic_attention" || got.Settled() || got.Pending != 1 || got.CleanupStage.Pending != 1 ||
		got.ReplenishStage.Pending != 0 || got.ReplenishStage.Accepted != 2 || got.ReplenishStage.Dispatched != 2 ||
		got.Remaining != 0 || got.ReplenishStage.Remaining != 0 || f.accounts.preparationCount() != 2 {
		t.Fatal("resuming two preparations lost or counted the same cleanup twice", err, got.Code, got.Pending, got.ReplenishStage)
	}
	f.assertWrites(t, got, []string{"account-00@example.invalid", "account-01@example.invalid"}, 2)
}

// The scheduler's first read can race a peer which suspends its own cycle
// before this tick acquires the target lease. Check the actual locked journal.
func TestMixedReceiptSchedulerKeepsNewlySuspendedAccount(t *testing.T) {
	for _, mode := range []string{"scheduled", "lost reference"} {
		t.Run(mode, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 1, 2)
			ready := suspendMixedAccounts(t, f)
			s := f.x.svc
			r, err := s.Act(t.Context(), f.target, "auto-maintain", newID(), f.policy.Revision, f.x.c.Revision)
			if err != nil || r.Code != "waiting_account" || len(r.AccountAttempts) != 1 {
				t.Fatal("expected a waiting inspection", err)
			}
			r.Scheduled = true
			if mode == "scheduled" {
				if err := commit(t.Context(), s.path(f.target, "scheduled-operation"), inspectionReference{r.OperationID, r.PolicySnapshot.IntervalMinutes}); err != nil {
					t.Fatal(err)
				}
			}
			commitResponse(t, f.x, r)
			file := s.runPath(r.Target, r.OperationID)
			before, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			_, reads := f.upstream.snapshot()
			release, err := s.lock(r.Target, "run")
			if err != nil {
				t.Fatal(err)
			}
			prior, err := s.previousInspection(t.Context(), r.Target)
			release()
			if !errors.Is(err, ErrBusy) || prior.Code != "waiting_account" || prior.OperationID != r.OperationID ||
				!prior.FinishedAt.IsZero() || prior.AccountAttempts[0].Delivery.Outcome != "" {
				t.Fatal("the due check treated a waiting child as an interrupted delivery", err, prior.Code)
			}
			after, err := os.Stat(file)
			writes, now := f.upstream.snapshot()
			if err != nil || !os.SameFile(before, after) || now != reads || len(writes) != 0 || f.accounts.preparationCount() != 1 {
				t.Fatal("the due check changed the original checkpoint or repeated work", err)
			}
			ref, err := s.inspectionReference(r.Target)
			if err != nil || ref.OperationID != r.OperationID || ref.IntervalMinutes != r.PolicySnapshot.IntervalMinutes {
				t.Fatal("lost the schedule reference", err)
			}
			ready.Store(true)
			got, err := s.Continue(t.Context(), r.Target, r.OperationID)
			if err != nil || !got.Settled() || f.accounts.preparationCount() != 1 {
				t.Fatal("original child could no longer complete", err, got.Code)
			}
			f.assertWrites(t, got, []string{"account-00@example.invalid"}, 1)
		})
	}
}

func TestMixedReceiptRestoreKeepsAdvanceHealthAtCheckpoint(t *testing.T) {
	x, item, r := responseIntent(t, "cpa")
	if _, err := x.repo.Transition(t.Context(), item.ID, item.OperationID, inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: item.RemoteID}); err != nil {
		t.Fatal(err)
	}
	prior := r.Results[0]
	prior.State = "accepted"
	r.AdvanceUploads = []AdvanceUpload{{UploadResult: prior, SourceRemoteID: "prior-advance-source"}}
	r.Code, r.Results = "started", nil
	addPriorAccountReceipt(t, x, &r)
	if _, err := x.repo.Transition(t.Context(), item.ID, item.OperationID, inventory.Update{State: "verified", Code: "remote_verified", RemoteID: item.RemoteID}); err != nil {
		t.Fatal(err)
	}
	if err := x.svc.restoreClaimResults(t.Context(), &r); err != nil {
		t.Fatal(err)
	}
	if prior != r.AdvanceUploads[0].UploadResult || len(r.Results) != 1 || r.Results[0] != prior {
		t.Fatal("late health replaced the bound result during local completion", prior.State, r.AdvanceUploads[0].State)
	}
	current, err := x.repo.Get(t.Context(), item.ID)
	if err != nil || current.State != "verified" {
		t.Fatal("historical projection changed current health", err)
	}
}
