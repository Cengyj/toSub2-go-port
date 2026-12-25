package replenish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func advanceTestPolicy() Policy {
	p := DefaultPolicy()
	p.TargetCount, p.QuotaEnabled, p.CooldownMinutes = 2, false, 0
	p.AdvanceEnabled, p.LifetimeMinutes, p.LeadMinutes, p.AdvancePercent = true, 120, 20, 50
	return p
}

// The source records are public projections of confirmed synthetic uploads.
// Their clocks are explicit so lifecycle tests do not sleep or alter real data.
func advanceTestOwner(target string, c Connection, id string, uploaded, now time.Time) (inventory.Item, remote.Record) {
	op := advanceKey("upload:" + id)[:32]
	r := record(id, 10000)
	r.Binding, r.ObservedAt = op, now
	e := inventory.Event{At: uploaded, UploadedAt: uploaded, UploadTimeSource: "receipt", State: "accepted", Code: "remote_accepted",
		Target: target, Instance: c.BaseURL, OperationID: op, RemoteID: id, Binding: op, Generation: 1}
	i := inventory.Item{ID: advanceKey("inventory:" + id), Email: r.Email, UserID: r.UserID, Workspace: r.AccountID,
		Target: target, Instance: c.BaseURL, OperationID: op, RemoteID: id, Binding: op, Generation: 1,
		State: "accepted", UploadedAt: uploaded, UploadTimeSource: "receipt", History: []inventory.Event{e}}
	return i, r
}

func advanceTestRow(i inventory.Item, now time.Time) remote.Record {
	r := record(i.RemoteID, 10000)
	r.Binding, r.Email, r.UserID, r.AccountID = i.Binding, i.Email, i.UserID, i.Workspace
	r.ObservedAt = now
	return r
}

func advanceTestEvaluate(t *testing.T, s *Service, target string, p Policy, c Connection, items []inventory.Item, rows []remote.Record, now time.Time, redacted bool) (*advancePlan, Summary) {
	t.Helper()
	rows = append([]remote.Record(nil), rows...)
	for n := range rows {
		rows[n].ObservedAt = now
		if redacted && rows[n].Account == nil {
			on := true
			rows[n].Account = &remote.AccountSettings{Status: "active", Schedulable: &on}
		}
	}
	summary := Evaluate(p, remote.Observation{Complete: true, ObservedAt: now, IdentitiesRedacted: redacted, Records: rows}, now)
	plan, err := s.evaluateAdvance(t.Context(), target, p, c, &summary, sourceEvidence{items: items}, now)
	if err != nil {
		t.Fatal(err)
	}
	return plan, summary
}

func advanceTestReserve(t *testing.T, x *fixture, target string, p Policy, plan *advancePlan, item inventory.Item, remoteID, outcome string) (inventory.Item, Run) {
	t.Helper()
	ctx := t.Context()
	i, err := x.repo.ClaimSelected(ctx, target, x.c.BaseURL, x.c.Version, x.p.Revision, newID(), inventory.Selection{ID: item.ID, Revision: item.Revision})
	if err != nil {
		t.Fatal(err)
	}
	run := Run{Schema: 1, OperationID: newID(), Target: target, Action: "execute", Code: "started", ConfigRevision: x.c.Revision, PolicyRevision: x.p.Revision}
	if err := x.svc.reserveAdvance(ctx, target, x.c, p, plan, i, &run); err != nil {
		t.Fatal(err)
	}
	if outcome == "reserved" {
		return i, run
	}
	i, err = x.repo.Transition(ctx, i.ID, i.OperationID, inventory.Update{State: "dispatching", Code: "upload_intent", Binding: i.OperationID, Digest: advanceKey(i.OperationID)})
	if err != nil {
		t.Fatal(err)
	}
	u := inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: remoteID}
	switch outcome {
	case "unknown":
		u = inventory.Update{State: "upload_unknown", Code: "upload_result_unknown"}
	case "rejected":
		u = inventory.Update{State: "available", Code: "management_forbidden"}
	}
	i, err = x.repo.Transition(ctx, i.ID, i.OperationID, u)
	if err != nil {
		t.Fatal(err)
	}
	return i, run
}

func TestAdvanceStaggeredCohortAndNextGeneration(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	now := time.Now().UTC().Add(time.Minute)
	a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-110*time.Minute), now)
	b, br := advanceTestOwner("cpa", x.c, "b", now.Add(-80*time.Minute), now)
	items := []inventory.Item{a, b}
	plan, summary := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, []remote.Record{ar, br}, now, false)
	if !summary.AdvanceLow || summary.Advance.Eligible != 1 || summary.Advance.Remaining != 1 || len(plan.state.Batch.Members) != 2 {
		t.Fatalf("first upcoming account did not reserve the original cohort: %+v", summary.Advance)
	}
	if _, err := os.Stat(x.svc.advancePath("cpa", x.c)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview persisted a reservation", err)
	}
	stock := x.add(t, 2, true)
	c, first := advanceTestReserve(t, x, "cpa", p, plan, stock[0], "c", "saved")
	cr := advanceTestRow(c, now)
	items = append(items, c)
	// B enters the window in a later round. C cannot create a new cohort while
	// either original member remains usable, even after A's estimated deadline.
	later := now.Add(25 * time.Minute)
	_, summary = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, []remote.Record{ar, br, cr}, later, false)
	if summary.policyCount() != 3 || summary.AdvanceLow || summary.Advance.Used != 1 || summary.Advance.BatchID != first.AdvanceBatch.ID {
		t.Fatalf("staggered B reopened the batch: %+v", summary.Advance)
	}
	if nextAdvanceCycle(&first, summary) {
		t.Fatal("remaining work in the original batch was deferred as a new cycle")
	}
	_, summary = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, []remote.Record{br, cr}, later, false)
	if summary.policyCount() != 2 || summary.CountLow || summary.AdvanceLow || summary.Advance.Used != 1 {
		t.Fatalf("3 to 2 released the advance allowance: %+v", summary)
	}
	plan, summary = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, []remote.Record{cr}, later, false)
	if !summary.CountLow || summary.AdvanceLow || !plan.state.Processed[aKey(ar)] || !plan.state.Processed[aKey(br)] {
		t.Fatalf("ordinary deficit did not survive batch retirement: %+v", summary)
	}
	if !nextAdvanceCycle(&first, summary) || !summary.CountLow {
		t.Fatal("retiring an early batch must leave its ordinary count deficit actionable")
	}
	// An ordinary refill brings the live count back to two. The next cohort
	// consists of C and D, so either may trigger their shared advance allowance.
	d, dr := advanceTestOwner("cpa", x.c, "d", later, later)
	for n := range c.History {
		if c.History[n].State == "accepted" {
			c.History[n].UploadedAt = later.Add(-110 * time.Minute)
		}
	}
	c.UploadedAt = later.Add(-110 * time.Minute)
	items = []inventory.Item{a, b, c, d}
	plan, summary = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, []remote.Record{cr, dr}, later, false)
	if !summary.AdvanceLow || summary.Advance.Used != 0 || len(plan.state.Batch.Members) != 2 || plan.source.RemoteID != "c" {
		t.Fatalf("C/D could not start their next cohort: %+v", summary.Advance)
	}
	if !nextAdvanceCycle(&first, summary) || nextAdvanceCycle(&Run{}, summary) {
		t.Fatal("new C/D cohort must wait for a fresh run without blocking that next run")
	}
	_, second := advanceTestReserve(t, x, "cpa", p, plan, stock[1], "e", "saved")
	state, err := x.svc.readAdvance("cpa", x.c)
	if err != nil || second.AdvanceBatch.ID == first.AdvanceBatch.ID || !state.Processed[aKey(ar)] || !state.Processed[aKey(br)] {
		t.Fatal("retired account marks were not committed with the next cohort", err)
	}
	// A recovered old account keeps its processed mark; local material removal
	// and a new service instance must not make A a fresh early-upload trigger.
	state.Batch = nil
	if err := commit(t.Context(), x.svc.advancePath("cpa", x.c), state); err != nil {
		t.Fatal(err)
	}
	plan, _ = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, []inventory.Item{a, b, d}, []remote.Record{ar, br, dr}, later, false)
	for _, member := range plan.state.Batch.Members {
		if member.RemoteID == "a" || member.RemoteID == "b" {
			t.Fatal("a completed source account triggered again after recovery")
		}
	}
}

func aKey(row remote.Record) string { return advanceKey(row.RemoteID) }

func TestAdvanceReservationRecoveryUsesUploadReceipt(t *testing.T) {
	for _, outcome := range []string{"reserved", "rejected", "unknown", "saved"} {
		t.Run(outcome, func(t *testing.T) {
			x := setup(t)
			p := advanceTestPolicy()
			now := time.Now().UTC().Add(time.Minute)
			a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-110*time.Minute), now)
			b, br := advanceTestOwner("cpa", x.c, "b", now.Add(-110*time.Minute), now)
			items, rows := []inventory.Item{a, b}, []remote.Record{ar, br}
			plan, _ := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
			c, run := advanceTestReserve(t, x, "cpa", p, plan, x.add(t, 1, true)[0], "c", outcome)
			if outcome == "unknown" || outcome == "saved" {
				changes, err := x.repo.Remove(t.Context(), selections(c))
				if err != nil || changes[0].Code != "LOCAL_REMOVED" {
					t.Fatal("could not remove material while preserving upload proof", changes, err)
				}
			}
			before, err := os.ReadFile(x.svc.advancePath("cpa", x.c))
			if err != nil {
				t.Fatal(err)
			}
			restarted, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { restarted.Close(context.Background()) })
			_, got := advanceTestEvaluate(t, restarted, "cpa", p, x.c, items, rows, now, false)
			used := outcome == "unknown" || outcome == "saved"
			if got.AdvanceLow == used || (got.Advance.Used == 1) != used {
				t.Fatalf("reservation recovery: outcome=%s summary=%+v", outcome, got.Advance)
			}
			if outcome == "unknown" && got.Advance.Reason != "advance_verification_pending" {
				t.Fatal("unknown send became retryable", got.Advance.Reason)
			}
			restarted.advanceResults(t.Context(), &run)
			if len(run.AdvanceUploads) != 1 || run.AdvanceUploads[0].Outcome != map[string]string{"reserved": "not_sent", "rejected": "rejected", "unknown": "unknown", "saved": "saved"}[outcome] {
				t.Fatal("run explanation disagrees with the original upload receipt", run.AdvanceUploads)
			}
			after, err := os.ReadFile(x.svc.advancePath("cpa", x.c))
			if err != nil || !bytes.Equal(before, after) || x.f.creates != 0 || x.f.deletes != 0 {
				t.Fatal("read-only recovery mutated a reservation or remote account", err)
			}
		})
	}
}

func TestAdvancePartialAllowanceContinuesOnlyRemainingSources(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	p.TargetCount = 4 // shared allowance is two, regardless of how many rounds run
	now := time.Now().UTC().Add(time.Minute)
	var items []inventory.Item
	var rows []remote.Record
	for _, id := range []string{"a", "b", "c", "d"} {
		i, row := advanceTestOwner("cpa", x.c, id, now.Add(-110*time.Minute), now)
		items, rows = append(items, i), append(rows, row)
	}
	stock := x.add(t, 2, true)
	plan, summary := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
	if summary.Advance.Remaining != 2 {
		t.Fatal("initial shared allowance was not two", summary.Advance)
	}
	e, first := advanceTestReserve(t, x, "cpa", p, plan, stock[0], "e", "unknown")
	_, summary = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
	if summary.AdvanceLow || summary.Advance.Used != 1 || summary.Advance.Reason != "advance_verification_pending" {
		t.Fatal("unknown first upload allowed a second send", summary.Advance)
	}
	var err error
	e, err = x.repo.Transition(t.Context(), e.ID, e.OperationID, inventory.Update{State: "accepted", Code: "remote_binding_confirmed", RemoteID: "e"})
	if err != nil {
		t.Fatal(err)
	}
	items, rows = append(items, e), append(rows, advanceTestRow(e, now))
	plan, summary = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
	if !summary.AdvanceLow || summary.Advance.Remaining != 1 || summary.Advance.Used != 1 || plan.source.RemoteID == first.AdvanceUploads[0].SourceRemoteID {
		t.Fatal("confirmed first upload did not leave exactly one distinct source", summary.Advance)
	}
	f, second := advanceTestReserve(t, x, "cpa", p, plan, stock[1], "f", "saved")
	items, rows = append(items, f), append(rows, advanceTestRow(f, now))
	_, summary = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
	if summary.AdvanceLow || summary.Advance.Used != 2 || first.AdvanceBatch.ID != second.AdvanceBatch.ID {
		t.Fatal("separate rounds did not share one batch limit", summary.Advance)
	}
	// Losing reserve E does not refund an already consumed batch allowance.
	rows = append(rows[:4], rows[5])
	_, summary = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
	if summary.policyCount() != 5 || summary.AdvanceLow || summary.Advance.Used != 2 {
		t.Fatal("reserve disappearance refunded the old batch", summary.Advance)
	}
}

func TestAdvanceLimitsClocksAndPredictionDoNotChangeLiveCount(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	now := time.Now().UTC()
	a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-100*time.Minute), now)
	b, br := advanceTestOwner("cpa", x.c, "b", now.Add(-130*time.Minute), now)
	_, summary := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, []inventory.Item{a, b}, []remote.Record{ar, br}, now, false)
	if !summary.AdvanceLow || summary.Advance.Eligible != 2 || summary.Advance.Remaining != 1 || summary.policyCount() != 2 || summary.CountLow {
		t.Fatalf("exact lead boundary or estimated expiry changed actual count: %+v", summary)
	}
	p.TargetCount = 1
	_, summary = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, []inventory.Item{a}, []remote.Record{ar}, now, false)
	if summary.AdvanceLow || summary.Advance.Limit != 0 || summary.Advance.Reason != "advance_limit_zero" {
		t.Fatal("rounded-zero allowance dispatched one anyway", summary.Advance)
	}
	p.AdvancePercent = 100
	_, summary = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, nil, []remote.Record{ar}, now, false)
	if summary.AdvanceLow || summary.Advance.UnknownTime != 1 || summary.Advance.Reason != "advance_time_unknown" {
		t.Fatal("remote discovery substituted for the missing upload clock", summary.Advance)
	}
	future, futureRow := advanceTestOwner("cpa", x.c, "future", now.Add(time.Minute), now)
	_, summary = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, []inventory.Item{future}, []remote.Record{futureRow}, now, false)
	if summary.AdvanceLow || summary.Advance.UnknownTime != 1 {
		t.Fatal("future success timestamp started an expiry clock", summary.Advance)
	}
}

func TestAdvanceIdentityDeduplication(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	p.AdvancePercent = 100
	now := time.Now().UTC()
	a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-110*time.Minute), now)
	b, br := advanceTestOwner("cpa", x.c, "b", now.Add(-110*time.Minute), now)
	c, cr := advanceTestOwner("cpa", x.c, "c", now, now)
	// Multiple local receipt projections for one remote resource are one
	// candidate, including an explicitly repeated upload in the item's history.
	copyA := a
	copyA.ID = advanceKey("another-local-projection")
	plan, got := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, []inventory.Item{a, copyA, c}, []remote.Record{ar, cr}, now, false)
	if got.Advance.Eligible != 1 || len(plan.state.Batch.Members) != 2 {
		t.Fatal("same remote resource was included twice", got.Advance)
	}
	// CPA counts distinct quota identities. Two files with the same underlying
	// identity cannot authorize two reserves for that identity.
	br.QuotaID = ar.QuotaID
	_, got = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, []inventory.Item{a, b, c}, []remote.Record{ar, br, cr}, now, false)
	if got.policyCount() != 2 || got.Advance.Eligible != 1 || got.Advance.Remaining != 1 {
		t.Fatalf("duplicate CPA identity multiplied advance demand: %+v", got.Advance)
	}
	// The restricted Sub2API count is explicitly per OAuth record, so its two
	// distinct records remain two candidates even when a quota owner is shared.
	a, ar = advanceTestOwner("sub2api", x.c, "1", now.Add(-110*time.Minute), now)
	b, br = advanceTestOwner("sub2api", x.c, "2", now.Add(-110*time.Minute), now)
	br.QuotaID = ar.QuotaID
	_, got = advanceTestEvaluate(t, x.svc, "sub2api", p, x.c, []inventory.Item{a, b}, []remote.Record{ar, br}, now, true)
	if got.Advance.Eligible != 2 || got.Advance.Remaining != 2 {
		t.Fatal("restricted account records were incorrectly merged", got.Advance)
	}
}

func TestAdvanceConfigAndScopeChangesKeepOriginalBatch(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	now := time.Now().UTC().Add(time.Minute)
	a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-110*time.Minute), now)
	b, br := advanceTestOwner("cpa", x.c, "b", now.Add(-110*time.Minute), now)
	items := []inventory.Item{a, b}
	plan, _ := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, []remote.Record{ar, br}, now, false)
	c, run := advanceTestReserve(t, x, "cpa", p, plan, x.add(t, 1, true)[0], "c", "saved")
	cr := advanceTestRow(c, now)
	items = append(items, c)
	ar.InScope, br.InScope = false, false
	p.SourceScope = SourceProject
	_, got := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, []remote.Record{ar, br, cr}, now, false)
	if got.Advance.BatchID != run.AdvanceBatch.ID || got.Advance.Used != 1 || got.AdvanceLow {
		t.Fatal("moving groups released the original advance batch", got.Advance)
	}
	changed := x.c
	changed.Revision = "new-management-key"
	_, got = advanceTestEvaluate(t, x.svc, "cpa", p, changed, items, []remote.Record{cr}, now, false)
	if got.Advance.BatchID != run.AdvanceBatch.ID || got.Advance.Used != 1 {
		t.Fatal("a changed key hiding the old members reset the allowance", got.Advance)
	}
	changed.BaseURL = "https://other-target.invalid"
	state, err := x.svc.readAdvance("cpa", changed)
	if err != nil || state.Batch != nil || len(state.Processed) != 0 || state.Processed == nil {
		t.Fatal("new target instance inherited an old batch or missing state was not initialized", err)
	}
	p.AdvanceEnabled = false
	_, got = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, []remote.Record{cr}, now, false)
	if got.Advance != nil || got.AdvanceLow {
		t.Fatal("disabled advance condition was still evaluated")
	}
	p.AdvanceEnabled = true
	p.AdvancePercent = 0
	_, got = advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, []remote.Record{ar, br, cr}, now, false)
	if got.Advance.Used != 1 || got.AdvanceLow || got.Advance.Reason != "advance_limit_zero" {
		t.Fatal("decreasing allowance erased its prior use", got.Advance)
	}
}

func TestAdvanceKeyRotationLearnsVisibilityWithoutPreviewCheckpoint(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	p.CPACleanupMode = CPACleanupTerminal
	p.Revision, p.ConfigRevision = x.p.Revision, x.c.Revision
	var err error
	p, err = x.svc.Save(t.Context(), "cpa", p)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-110*time.Minute), now)
	b, br := advanceTestOwner("cpa", x.c, "b", now.Add(-110*time.Minute), now)
	plan, _ := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, []inventory.Item{a, b}, []remote.Record{ar, br}, now, false)
	c, original := advanceTestReserve(t, x, "cpa", p, plan, x.add(t, 1, true)[0], "c", "saved")
	cr := advanceTestRow(c, time.Now().UTC())
	x.c.Revision, x.c.Version = "fedabc", Version("fedabc")
	read := func(action string) *AdvanceSummary {
		t.Helper()
		run, err := x.svc.Act(t.Context(), "cpa", action, newID(), p.Revision, x.c.Revision)
		if err != nil || run.Observation == nil || run.Observation.Advance == nil {
			t.Fatal("advance observation failed", run.Code, err)
		}
		return run.Observation.Advance
	}
	x.f.rows = []remote.Record{cr}
	if got := read("observe"); got.Used != 1 || got.BatchID != original.AdvanceBatch.ID {
		t.Fatal("new management visibility immediately released hidden sources", got)
	}
	before, err := os.ReadFile(x.svc.advancePath("cpa", x.c))
	if err != nil {
		t.Fatal(err)
	}
	x.f.rows = []remote.Record{ar, br, cr}
	read("preview")
	after, err := os.ReadFile(x.svc.advancePath("cpa", x.c))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("preview persisted a new cohort visibility decision", err)
	}
	x.f.rows = []remote.Record{cr}
	if got := read("observe"); got.Used != 1 {
		t.Fatal("nonpersistent preview released the old cohort", got)
	}
	// The complete list positively sees A/B through the new key even when
	// an unrelated account's health prevents a complete count decision.
	unknown := record("unrelated", 10000)
	unknown.State = remote.Unknown
	x.f.rows = []remote.Record{ar, br, cr, unknown}
	if got := read("observe"); got.Reason != "advance_count_incomplete" {
		t.Fatal("unknown health allowed an advance decision", got)
	}
	unknown.State = remote.Normal
	x.f.rows = []remote.Record{cr, unknown}
	if got := read("observe"); got.Used != 0 {
		t.Fatal("confirmed new-key visibility did not permit later cohort retirement", got)
	}
	state, err := x.svc.readAdvance("cpa", x.c)
	if err != nil || !state.Processed[advanceKey("a")] || !state.Processed[advanceKey("b")] {
		t.Fatal("read-only remote observation failed to checkpoint retired source marks", err)
	}
}

func TestAdvanceUnreadableStatePreservesFileAndOrdinaryDemand(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	now := time.Now().UTC()
	path := x.svc.advancePath("cpa", x.c)
	invalid := advanceState{Schema: 1, Target: "cpa", Instance: x.c.BaseURL}
	if err := commit(t.Context(), path, invalid); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	summary := Evaluate(p, remote.Observation{Complete: true, ObservedAt: now}, now)
	_, err = x.svc.evaluateAdvance(t.Context(), "cpa", p, x.c, &summary, sourceEvidence{}, now)
	if !errors.Is(err, errAdvanceState) || summary.AdvanceLow || !summary.CountLow || summary.Reason != "count_low" {
		t.Fatal("bad advance metadata changed the independent count condition", err, summary)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("unreadable state was replaced", err)
	}
}

func TestAdvanceBatchWithoutAttemptReferencesIsUnreadable(t *testing.T) {
	for _, missing := range []bool{true, false} {
		name := "empty attempts"
		if missing {
			name = "missing attempts"
		}
		t.Run(name, func(t *testing.T) {
			x := setup(t)
			p := advanceTestPolicy()
			now := time.Now().UTC().Add(time.Minute)
			a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-110*time.Minute), now)
			b, br := advanceTestOwner("cpa", x.c, "b", now.Add(-110*time.Minute), now)
			items, rows := []inventory.Item{a, b}, []remote.Record{ar, br}
			plan, _ := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
			advanceTestReserve(t, x, "cpa", p, plan, x.add(t, 1, true)[0], "c", "saved")
			path := x.svc.advancePath("cpa", x.c)
			var damaged map[string]json.RawMessage
			if err := read(path, &damaged); err != nil {
				t.Fatal(err)
			}
			var batch map[string]json.RawMessage
			if err := json.Unmarshal(damaged["batch"], &batch); err != nil {
				t.Fatal(err)
			}
			if missing {
				delete(batch, "attempts")
			} else {
				batch["attempts"] = json.RawMessage("[]")
			}
			var err error
			damaged["batch"], err = json.Marshal(batch)
			if err != nil {
				t.Fatal(err)
			}
			if err := commit(t.Context(), path, damaged); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			summary := Evaluate(p, remote.Observation{Complete: true, ObservedAt: now, Records: rows}, now)
			plan, err = x.svc.evaluateAdvance(t.Context(), "cpa", p, x.c, &summary, sourceEvidence{items: items}, now)
			if !errors.Is(err, errAdvanceState) || plan != nil || summary.AdvanceLow {
				t.Fatal("missing operation references silently reset a used allowance", summary.Advance, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) || x.f.creates != 0 || x.f.deletes != 0 {
				t.Fatal("invalid batch was replaced or dispatched", err)
			}
		})
	}
}

func TestAdvanceKnownDeliverySurvivesReceiptCommitFailure(t *testing.T) {
	for _, outcome := range []string{"saved", "rejected", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			x := setup(t)
			p := advanceTestPolicy()
			now := time.Now().UTC().Add(time.Minute)
			a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-110*time.Minute), now)
			b, br := advanceTestOwner("cpa", x.c, "b", now.Add(-110*time.Minute), now)
			plan, _ := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, []inventory.Item{a, b}, []remote.Record{ar, br}, now, false)
			item, run := advanceTestReserve(t, x, "cpa", p, plan, x.add(t, 1, true)[0], "c", "reserved")
			// The send intent is durable, but the independent response receipt
			// could not be written. This run still holds the actual HTTP outcome.
			if _, err := x.repo.Transition(t.Context(), item.ID, item.OperationID, inventory.Update{State: "dispatching", Code: "upload_intent", Binding: item.OperationID, Digest: advanceKey(item.OperationID)}); err != nil {
				t.Fatal(err)
			}
			row := &run.AdvanceUploads[0]
			row.Outcome = outcome
			row.Code = map[string]string{"saved": "remote_accepted", "rejected": "management_forbidden", "unknown": "upload_result_unknown"}[outcome]
			if outcome == "saved" {
				row.RemoteID, row.HTTPStatus = "c", 200
			} else if outcome == "rejected" {
				row.HTTPStatus = 403
			}
			x.svc.advanceResults(t.Context(), &run)
			if row.Outcome != outcome || outcome != "unknown" && row.Code != "local_commit_pending" {
				t.Fatalf("local projection rewrote the known remote response: %+v", *row)
			}
			if outcome == "saved" && row.RemoteID != "c" || outcome == "rejected" && row.HTTPStatus != 403 {
				t.Fatal("local failure discarded the received account or refusal status", *row)
			}
			// Automatic maintenance also rebuilds the ordinary per-item results.
			// They must agree with the same operation's known advance response.
			run.Claims = []ClaimRef{{ID: item.ID, OperationID: item.OperationID, Generation: item.Generation}}
			recovered := x.svc.interrupted(run)
			if len(recovered.Results) != 1 || recovered.Results[0].Outcome != outcome {
				t.Fatal("ordinary and advance result projections disagree", recovered.Results, recovered.AdvanceUploads)
			}
			if outcome != "unknown" && (recovered.Results[0].Code != "local_commit_pending" || recovered.Dispatched != 1) {
				t.Fatal("known delivery became an unconfirmed send in ordinary run totals", recovered)
			}
			if outcome == "saved" && recovered.Accepted != 1 || outcome != "saved" && recovered.Accepted != 0 {
				t.Fatal("ordinary totals lost the original saved or refused outcome", recovered)
			}
		})
	}
}
