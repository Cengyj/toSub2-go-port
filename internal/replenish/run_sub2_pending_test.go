package replenish

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// Run the normal admission, preflight, inventory and journaling paths. The
// first A rows are visible in the next complete redacted list. The last
// response (B) is lost. No request leaves this in-memory adapter.
type visibleRemote struct {
	sub2QuotaFixture
	service       *Service
	operation     string
	saves, reads  int
	captured      bool
	checkpoint    Run
	loadErr       error
	priorDeletion inventory.Item
}

func (f *visibleRemote) Create(ctx context.Context, d remote.Dispatch) (string, error) {
	if f.creates < f.saves {
		return f.sub2QuotaFixture.Create(ctx, d)
	}
	if err := remote.CheckBeforeSend(ctx); err != nil {
		return "", err
	}
	f.creates++
	return "", &remote.HTTPError{Status: 502, Cause: remote.ErrOutcomeUnknown}
}

func (f *visibleRemote) Observe(ctx context.Context) (remote.Observation, error) {
	f.reads++
	if f.creates == f.saves+1 && !f.captured {
		// checkUnknownUpload has committed the response, but the manager has
		// not replied to the readback and cannot yet affect the parent totals.
		f.captured = true
		f.checkpoint, f.loadErr = f.service.loadRun("sub2api", f.operation)
	}
	return f.sub2QuotaFixture.Observe(ctx)
}

func visibleCheckpoint(t *testing.T, action string, saves, older int) (*fixture, *visibleRemote, Run) {
	t.Helper()
	return visibleWithDeletion(t, action, saves, older, "")
}

// These are accepted historical inventory states, not the current Sub2API
// cleanup writer. That writer records account deletions in the run journal.
func seedPendingDeletion(t *testing.T, x *fixture, policy Policy, phase string) inventory.Item {
	t.Helper()
	ctx := t.Context()
	stock := x.addDistinctStock(t, "old-cleanup")
	instance, version := x.c.BaseURL, x.c.Version
	if phase == "other-instance" {
		instance, version = "https://another.invalid", Version("abc002")
	}
	i, err := x.repo.ClaimSelected(ctx, "sub2api", instance, version, policy.Revision, newID(), selections(stock)[0])
	if err != nil {
		t.Fatal(err)
	}
	move := func(update inventory.Update) {
		t.Helper()
		i, err = x.repo.Transition(ctx, i.ID, i.OperationID, update)
		if err != nil {
			t.Fatalf("creating independent %s event: %v", update.State, err)
		}
	}
	move(inventory.Update{State: "dispatching", Code: "upload_intent", Binding: i.OperationID, Digest: advanceKey(i.OperationID)})
	move(inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: "82"})
	move(inventory.Update{State: "deleting", Code: "delete_intent", CleanupOperationID: newID(), CleanupConfigVersion: version, CleanupPolicyVersion: policy.Revision})
	switch phase {
	case "deleting", "settled-later", "other-instance":
	case "delete-unknown":
		move(inventory.Update{State: "delete_unknown", Code: "delete_result_unknown"})
	case "settled-before":
		move(inventory.Update{State: "deleted", Code: "cleanup_accepted"})
	case "refused-before":
		move(inventory.Update{State: "accepted", Code: "delete_rejected"})
	default:
		t.Fatal("unknown prior cleanup phase", phase)
	}
	return i
}

// Each change keeps the old cleanup in the journal. Only the projection that
// owned the item at reconciliation contributes to the old run's pending count.
func changePendingDeletion(t *testing.T, x *fixture, old inventory.Item, change string) inventory.Item {
	t.Helper()
	ctx := t.Context()
	if old.State != "delete_unknown" || old.Target != "sub2api" || old.CleanupOperationID == "" {
		t.Fatal("missing independent unresolved deletion")
	}
	if change == "remove" {
		changes, err := x.repo.Remove(ctx, selections(old))
		if err != nil || len(changes) != 1 || changes[0].Code != "LOCAL_REMOVED" {
			t.Fatal("could not archive local material", changes, err)
		}
		i, err := x.repo.Get(ctx, old.ID)
		if err != nil || i.RemovedAt.IsZero() || i.RemovalRequestedAt.IsZero() || i.State != old.State ||
			i.OperationID != old.OperationID || i.CleanupOperationID != old.CleanupOperationID || len(i.History) != len(old.History)+2 ||
			i.History[len(old.History)].Code != "LOCAL_REMOVAL_PENDING" || i.History[len(old.History)+1].Code != "LOCAL_REMOVED" {
			t.Fatal("local archive did not keep remote cleanup evidence", err)
		}
		return i
	}
	target, instance, version, policy, remoteID := "cpa", x.c.BaseURL, x.c.Version, x.p.Revision, old.Email+".json"
	switch change {
	case "instance":
		target, instance, version, policy, remoteID = "sub2api", "https://another.invalid", Version("abc002"), old.PolicyVersion, "83"
	case "cpa", "refused-cpa":
	default:
		t.Fatal("unknown change", change)
	}
	i, err := x.repo.ClaimSelected(ctx, target, instance, version, policy, newID(), selections(old)[0])
	if err != nil {
		t.Fatal("could not claim unresolved cleanup for a new target", err)
	}
	intent := inventory.Update{State: "dispatching", Code: "upload_intent", Binding: i.OperationID, Digest: advanceKey(i.OperationID)}
	if target == "cpa" {
		intent.RemoteID = remoteID
	}
	i, err = x.repo.Transition(ctx, i.ID, i.OperationID, intent)
	if err != nil {
		t.Fatal("could not record new target's intent", err)
	}
	if change == "refused-cpa" {
		i, err = x.repo.Transition(ctx, i.ID, i.OperationID, inventory.Update{State: "available", Code: "management_forbidden"})
		if err != nil || i.State != old.State || i.Target != old.Target || i.Instance != old.Instance ||
			i.OperationID != old.OperationID || i.CleanupOperationID != old.CleanupOperationID || len(i.History) <= len(old.History) {
			t.Fatal("rejection failed to restore original cleanup", err)
		}
		return i
	}
	i, err = x.repo.Transition(ctx, i.ID, i.OperationID, inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: remoteID})
	if err != nil || i.State != "accepted" || i.OperationID == old.OperationID || i.CleanupOperationID != "" ||
		i.Target != target || i.Instance != instance || len(i.History) <= len(old.History) ||
		i.History[len(old.History)-1].CleanupOperationID != old.CleanupOperationID {
		t.Fatal("new owner did not retain historical cleanup evidence", err)
	}
	return i
}

func visibleWithDeletion(t *testing.T, action string, saves, older int, phase string) (*fixture, *visibleRemote, Run) {
	t.Helper()
	ctx := t.Context()
	x := setup(t)
	f := &visibleRemote{sub2QuotaFixture: sub2QuotaFixture{x.f}, service: x.svc, operation: newID(), saves: saves}
	x.c.Adapter = f
	policy := DefaultPolicy()
	policy.Enabled, policy.TargetCount, policy.CooldownMinutes, policy.ConfigRevision = true, saves+1, 0, x.c.Revision
	policy, err := x.svc.Save(ctx, "sub2api", policy)
	if err != nil {
		t.Fatal(err)
	}
	deletions := 0
	if phase != "" {
		switch phase {
		case "remove-before", "cpa-before", "instance-before", "refused-cpa-before":
			old := seedPendingDeletion(t, x, policy, "delete-unknown")
			f.priorDeletion = changePendingDeletion(t, x, old, strings.TrimSuffix(phase, "-before"))
		default:
			f.priorDeletion = seedPendingDeletion(t, x, policy, phase)
		}
		if phase == "deleting" || phase == "delete-unknown" || phase == "settled-later" || phase == "refused-cpa-before" {
			deletions = 1
		}
	}
	items := x.add(t, saves+1+older, true)
	held := make(map[string]string)
	for _, stock := range items[:older] {
		i, err := x.repo.ClaimSelected(ctx, "sub2api", x.c.BaseURL, x.c.Version, policy.Revision, newID(), selections(stock)[0])
		if err != nil {
			t.Fatal(err)
		}
		_, err = x.repo.Transition(ctx, i.ID, i.OperationID, inventory.Update{State: "dispatching", Code: "upload_intent", Binding: i.OperationID, Digest: advanceKey(i.OperationID)})
		if err != nil {
			t.Fatal(err)
		}
		_, err = x.repo.Transition(ctx, i.ID, i.OperationID, inventory.Update{State: "upload_unknown", Code: "upload_result_unknown"})
		if err != nil {
			t.Fatal(err)
		}
		held[i.ID] = i.OperationID
	}
	var scheduled *AutomaticTarget
	if action == "auto-maintain" {
		selected, err := x.svc.AutomaticTarget()
		if err != nil {
			t.Fatal(err)
		}
		scheduled = &selected
	}
	completed, err := x.svc.run(ctx, Run{Target: "sub2api", Action: action, OperationID: f.operation, PolicyRevision: policy.Revision, ConfigRevision: x.c.Revision}, scheduled)
	if err != nil || !f.captured || f.loadErr != nil || f.creates != saves+1 || len(f.rows) != saves {
		t.Fatalf("did not reach last readback: code=%s creates=%d captured=%v load=%v err=%v", completed.Code, f.creates, f.captured, f.loadErr, err)
	}
	r := f.checkpoint
	obs := r.Observation
	if r.Code != "started" || r.PolicySnapshot == nil || !r.FinishedAt.IsZero() || r.UploadReadback == nil || !r.UploadReadback.CheckedAt.IsZero() ||
		r.UploadReadback.Code != "interrupted_check_receipts" || r.Pending != older+deletions+1 || r.Accepted != saves || r.Dispatched != saves+1 ||
		r.Planned != saves+1 || len(r.Results) != saves+1 || len(r.Claims) != saves+1 || len(r.ReceiptChecks) != older ||
		obs == nil || !obs.Complete || !obs.CountComplete || !obs.IdentitiesRedacted || obs.CountBasis != "eligible_oauth_records" ||
		obs.EligibleRecords == nil || *obs.EligibleRecords != saves || len(obs.Records) != 0 {
		t.Fatalf("unexpected original checkpoint: code=%s planned=%d accepted=%d sent=%d pending=%d checks=%d", r.Code, r.Planned, r.Accepted, r.Dispatched, r.Pending, len(r.ReceiptChecks))
	}
	if prior := f.priorDeletion; prior.ID != "" {
		if len(prior.History) == 0 || prior.History[len(prior.History)-1].At.IsZero() || prior.History[len(prior.History)-1].At.After(r.At) {
			t.Fatal("the independent cleanup did not predate the run")
		}
		for _, claim := range r.Claims {
			if claim.ID == prior.ID || claim.OperationID == prior.OperationID || claim.OperationID == prior.CleanupOperationID {
				t.Fatal("prior cleanup became a dispatch of this run")
			}
		}
	}
	for _, check := range r.ReceiptChecks {
		if held[check.ID] != check.OperationID || check.OperationID == "" || check.State != "pending" || check.Code != "upload_result_unknown" || !check.ObservedAt.Equal(obs.At) {
			t.Fatal("prior unknown did not produce its own check")
		}
		delete(held, check.ID)
	}
	if len(held) != 0 {
		t.Fatal("missing prior receipt check")
	}
	for n, a := range r.Results[:saves] {
		if a.State != "accepted" || a.Code != "remote_accepted" || a.Outcome != "saved" || a.RemoteID != f.rows[n].RemoteID || a.OperationID != f.rows[n].Binding || a.OperationID != r.Claims[n].OperationID || a.ID != r.Claims[n].ID {
			t.Fatalf("A%d was not saved and visible in the fixture", n+1)
		}
	}
	b := r.Results[saves]
	if b.State != "upload_unknown" || b.Code != "upload_result_unknown" || b.Outcome != "unknown" || b.HTTPStatus != 502 ||
		b.ID != r.Claims[saves].ID || b.OperationID != r.Claims[saves].OperationID || r.UploadReadback.ClaimRef != r.Claims[saves] {
		t.Fatal("the last response was not a durable, unconfirmed 502")
	}
	return x, f, r
}

// Earlier saves are already visible before the final unanswered dispatch.
// Restart either before its readback or after the confirmation checkpoint.
func TestSub2VisibleSavesDoNotReopenAfterReadback(t *testing.T) {
	for _, tc := range []struct {
		name, action, phase string
		saves, older        int
	}{
		{"A1-confirmed", "auto-maintain", "confirmed", 1, 0},
		{"A1-unresolved", "auto-maintain", "missing", 1, 0},
		{"A1-confirmation-durable", "auto-maintain", "durable", 1, 0},
		{"A1-one-older", "auto-maintain", "confirmed", 1, 1},
		{"A2-one-older-confirmed", "auto-maintain", "confirmed", 2, 1},
		{"A2-one-older-unresolved", "auto-maintain", "missing", 2, 1},
		{"A2-one-older-confirmation-durable", "auto-maintain", "durable", 2, 1},
		{"A1-two-older", "auto-maintain", "confirmed", 1, 2},
		{"direct-A2-confirmed", "execute", "confirmed", 2, 0},
		{"direct-A2-one-older-unresolved", "execute", "missing", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x, f, r := visibleCheckpoint(t, tc.action, tc.saves, tc.older)
			verifyVisibleRecovery(t, x, f, r, tc.phase)
		})
	}
}

// A, B and each unrelated hold have distinct inventory and operation IDs.
// Preserve the pending count from the real reconciliation across restart.
func TestSub2InterruptedIndependentDeletion(t *testing.T) {
	for _, tc := range []struct {
		name, action, deletion, readback string
		saves, older                     int
	}{
		{"B-deleting-confirmed", "auto-maintain", "deleting", "confirmed", 0, 0},
		{"B-deleting-unresolved", "auto-maintain", "deleting", "missing", 0, 0},
		{"B-deleting-confirmation-durable", "auto-maintain", "deleting", "durable", 0, 0},
		{"B-delete-unknown", "auto-maintain", "delete-unknown", "confirmed", 0, 0},
		{"B-deleting-old-upload", "auto-maintain", "deleting", "confirmed", 0, 1},
		{"A-B-deleting-old-upload", "auto-maintain", "deleting", "confirmed", 1, 1},
		{"A-B-deleting-old-upload-unresolved", "auto-maintain", "deleting", "missing", 1, 1},
		{"A-B-deleting-old-upload-durable", "auto-maintain", "deleting", "durable", 1, 1},
		{"A2-B-deleting-old-upload", "auto-maintain", "deleting", "confirmed", 2, 1},
		{"A-B-delete-finished-after-observation", "auto-maintain", "settled-later", "confirmed", 1, 1},
		{"direct-B-deleting", "execute", "deleting", "confirmed", 0, 0},
		{"direct-A-B-deleting-old-upload", "execute", "deleting", "missing", 1, 1},
		{"B-no-deletion", "auto-maintain", "", "confirmed", 0, 0},
		{"A-B-no-deletion", "auto-maintain", "", "confirmed", 1, 0},
		{"A-B-deleted-before-run", "auto-maintain", "settled-before", "confirmed", 1, 0},
		{"A-B-delete-refused-before-run", "auto-maintain", "refused-before", "confirmed", 1, 0},
		{"A-B-other-instance", "auto-maintain", "other-instance", "confirmed", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x, f, r := visibleWithDeletion(t, tc.action, tc.saves, tc.older, tc.deletion)
			if tc.deletion == "settled-later" {
				i := f.priorDeletion
				updated, err := x.repo.Transition(t.Context(), i.ID, i.OperationID, inventory.Update{State: "deleted", Code: "cleanup_accepted"})
				if err != nil || len(updated.History) == 0 || !updated.History[len(updated.History)-1].At.After(r.Observation.At) {
					t.Fatal("could not finish the independent deletion after the captured observation", err)
				}
				f.priorDeletion = updated
			}
			verifyVisibleRecovery(t, x, f, r, tc.readback)
		})
	}
}

func TestSub2DeletionOwnershipAtReconciliation(t *testing.T) {
	for _, tc := range []struct {
		change, readback string
		saves, older     int
	}{
		{"remove", "confirmed", 0, 0},
		{"cpa", "confirmed", 0, 0},
		{"instance", "confirmed", 0, 0},
		{"remove", "durable", 1, 1},
		{"cpa", "missing", 1, 1},
		{"instance", "durable", 1, 1},
		{"refused-cpa", "confirmed", 1, 0},
	} {
		for _, when := range []string{"before", "after"} {
			t.Run(tc.change+"-"+when+"-"+tc.readback, func(t *testing.T) {
				phase := "delete-unknown"
				if when == "before" {
					phase = tc.change + "-before"
				}
				x, f, r := visibleWithDeletion(t, "auto-maintain", tc.saves, tc.older, phase)
				if when == "after" {
					old := f.priorDeletion
					f.priorDeletion = changePendingDeletion(t, x, old, tc.change)
					if !f.priorDeletion.History[len(old.History)].At.After(r.Observation.At) {
						t.Fatal("new owner must postdate the captured observation")
					}
				}
				verifyVisibleRecovery(t, x, f, r, tc.readback)
			})
		}
	}
}

func verifyVisibleRecovery(t *testing.T, x *fixture, f *visibleRemote, r Run, phase string) {
	t.Helper()
	ctx := t.Context()
	saves, originalPending := r.Accepted, r.Pending
	var before time.Time
	clockPath := x.svc.path(r.Target, "dispatch-time")
	if err := read(clockPath, &before); saves > 0 && (err != nil || before.IsZero()) || saves == 0 && !errors.Is(err, os.ErrNotExist) {
		t.Fatal("initial cooldown inconsistent with the original saves", err)
	}
	r.Code = "interrupted_check_receipts"
	r.Remaining = 0
	if r.Scheduled {
		r.ReplenishStage = stageResult(&r, r.Code, false)
	}
	wantReads, wantSaved, wantPending := 1, saves, originalPending
	wantCheck, wantCode := "upload_result_unknown", "upload_result_unknown"
	if phase != "missing" {
		wantSaved++
		wantPending--
		wantCheck, wantCode = "remote_binding_confirmed", "remote_binding_confirmed"
		if r.Scheduled {
			wantCode = "automatic_complete"
			if wantPending != 0 {
				wantCode = "automatic_attention"
			}
		}
		if phase == "durable" {
			// The old stage still has the pre-confirmation counters.
			r.Accepted++
			r.Pending--
			r.UploadReadback.Code, r.UploadReadback.RemoteID, r.UploadReadback.CheckedAt = wantCheck, "73", time.Now().UTC()
			wantReads = 0
		} else {
			row := record("73", 10000)
			row.Binding = r.UploadReadback.OperationID
			f.rows = append(f.rows, row)
		}
	}
	commitResponse(t, x, r)
	if err := x.svc.Close(ctx); err != nil {
		t.Fatal(err)
	}
	peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close(ctx)
	reads, creates, quality := f.reads, f.creates, x.calls
	var finished, checked time.Time
	for attempt := range 2 {
		var got Run
		if attempt == 0 && r.Scheduled {
			got, err = peer.previousInspection(ctx, r.Target)
		} else {
			got, err = peer.Act(ctx, r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
		}
		if err != nil || got.Code != wantCode || got.FinishedAt.IsZero() || got.Accepted != wantSaved ||
			got.Pending != wantPending || got.Dispatched != saves+1 || got.Remaining != 0 {
			t.Fatalf("attempt %d: code=%s want=%s pending=%d want=%d accepted=%d sent=%d err=%v", attempt, got.Code, wantCode, got.Pending, wantPending, got.Accepted, got.Dispatched, err)
		}
		if r.Scheduled {
			s := got.ReplenishStage
			if s == nil || s.Code != wantCheck || s.Pending != wantPending || s.Accepted != wantSaved || s.Remaining != 0 || s.Dispatched != got.Dispatched ||
				got.CleanupStage == nil || *got.CleanupStage != *r.CleanupStage || maintenancePending(&got) != wantPending {
				t.Fatal("stale or duplicated stage count", s)
			}
		}
		check := got.UploadReadback
		if check == nil || check.Code != wantCheck || check.ClaimRef != r.UploadReadback.ClaimRef || check.CheckedAt.IsZero() ||
			phase == "durable" && *check != *r.UploadReadback || phase != "missing" && check.RemoteID != "73" || phase == "missing" && check.RemoteID != "" ||
			!slices.Equal(got.Results, r.Results) || !slices.Equal(got.Claims, r.Claims) || !slices.Equal(got.ReceiptChecks, r.ReceiptChecks) ||
			f.reads-reads != wantReads || f.creates != creates || x.calls != quality || f.deletes != 0 {
			t.Fatal("replayed work or changed original delivery evidence", f.reads-reads, f.creates-creates, x.calls-quality)
		}
		if attempt > 0 && (!got.FinishedAt.Equal(finished) || !check.CheckedAt.Equal(checked)) {
			t.Fatal("reopened a completed operation")
		}
		finished, checked = got.FinishedAt, check.CheckedAt
		wantClock := before
		if phase != "missing" {
			wantClock = checked
		}
		var clock time.Time
		if err := read(clockPath, &clock); wantClock.IsZero() && !errors.Is(err, os.ErrNotExist) || !wantClock.IsZero() && (err != nil || !clock.Equal(wantClock)) {
			t.Fatal("cooldown disagrees with the settled delivery", err)
		}
		if prior := f.priorDeletion; prior.ID != "" {
			current, err := x.repo.Get(ctx, prior.ID)
			if err != nil || current.Revision != prior.Revision || current.State != prior.State || current.OperationID != prior.OperationID || current.CleanupOperationID != prior.CleanupOperationID || !slices.Equal(current.History, prior.History) {
				t.Fatal("recovery altered the unrelated deletion", err)
			}
		}
	}
}

func TestSub2DeletionEvidence(t *testing.T) {
	now := time.Now().UTC()
	event := func(at time.Time, state string) inventory.Event {
		return inventory.Event{Target: "sub2api", Instance: "example", At: at, State: state}
	}
	intent := event(now.Add(-time.Hour), "deleting")
	unknown := event(now.Add(-time.Minute), "delete_unknown")
	removal := event(now, "delete_unknown")
	removal.Code = "LOCAL_REMOVAL_PENDING"
	claim := event(now, "claimed")
	claim.Code, claim.Target = "CLAIMED", "cpa"
	for _, tc := range []struct {
		name            string
		events          []inventory.Event
		held, uncertain bool
	}{
		{"after", []inventory.Event{intent, event(now.Add(time.Second), "deleted")}, true, false},
		{"settled", []inventory.Event{intent, event(now.Add(-time.Second), "deleted")}, false, false},
		{"at-boundary", []inventory.Event{intent, event(now, "deleted")}, false, true},
		{"removal-at-boundary", []inventory.Event{intent, unknown, removal}, false, true},
		{"new-owner-at-boundary", []inventory.Event{intent, unknown, claim}, false, true},
		{"reordered", []inventory.Event{intent, event(now.Add(-2*time.Hour), "deleted")}, false, true},
		{"unknown-time", []inventory.Event{event(time.Time{}, "delete_unknown")}, false, true},
		{"other-state", []inventory.Event{event(time.Time{}, "available")}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held, uncertain := deletionAtReconciliation(&inventory.Item{History: tc.events}, "example", now, now)
			if uncertain != tc.uncertain || !uncertain && held != tc.held {
				t.Fatalf("held=%t uncertain=%t", held, uncertain)
			}
		})
	}
}

func TestSub2DeletionSnapshotWindow(t *testing.T) {
	start := time.Now().UTC()
	end := start.Add(time.Minute)
	held := inventory.Event{At: start.Add(-time.Second), Target: "sub2api", Instance: "example", State: "delete_unknown"}
	for _, tc := range []struct {
		name            string
		at              time.Time
		want, uncertain bool
	}{
		{"before", start.Add(-time.Millisecond), false, false},
		{"admission", start, false, true},
		{"during", start.Add(time.Second), false, true},
		{"claim", end, false, true},
		{"later", end.Add(time.Nanosecond), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			removed := held
			removed.At, removed.Code = tc.at, "LOCAL_REMOVAL_PENDING"
			item := inventory.Item{History: []inventory.Event{held, removed}}
			got, uncertain := deletionAtReconciliation(&item, "example", start, end)
			if uncertain != tc.uncertain || !uncertain && got != tc.want {
				t.Fatalf("held=%v uncertain=%v", got, uncertain)
			}
		})
	}
}

func TestSub2RejectsRecountedPendingWithoutRewritingReceipts(t *testing.T) {
	for _, delta := range []int{-1, 1} {
		x, f, r := visibleWithDeletion(t, "auto-maintain", 1, 1, "delete-unknown")
		r.Code = "interrupted_check_receipts"
		r.Pending += delta
		r.ReplenishStage = stageResult(&r, r.Code, false)
		commitResponse(t, x, r)
		path := x.svc.runPath(r.Target, r.OperationID)
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		reads, creates, quality := f.reads, f.creates, x.calls
		for attempt := range 2 {
			if attempt == 0 {
				_, err = x.svc.previousInspection(t.Context(), r.Target)
			} else {
				_, err = x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
			}
			after, readErr := os.ReadFile(path)
			if !errors.Is(err, ErrStorage) || readErr != nil || !slices.Equal(before, after) ||
				reads != f.reads || creates != f.creates || quality != x.calls || f.deletes != 0 {
				t.Fatal("recounted or replayed an inconsistent journal", delta, err, readErr)
			}
		}
	}
}
