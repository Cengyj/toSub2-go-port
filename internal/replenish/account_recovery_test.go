package replenish

import (
	"errors"
	"testing"
	"time"
)

func accountRecoveryRun(t *testing.T, x *fixture, d AccountDelivery) Run {
	t.Helper()
	r := Run{Schema: 1, Target: d.Target, Action: "execute", OperationID: d.ParentOperationID, At: time.Now().UTC().Add(-time.Minute),
		PolicyRevision: d.PolicyRevision, ConfigRevision: d.ConfigRevision, Code: "started", Planned: 1,
		PolicySnapshot: &RunPolicy{IntervalMinutes: x.p.IntervalMinutes},
		AccountAttempts: []AccountAttempt{{AccountPreparation: AccountPreparation{
			Candidate: AccountCandidate{SourceID: d.SourceID, AccountID: d.AccountID, JobID: d.JobID, Email: d.Email},
			ChildID:   d.OperationID, JobID: d.JobID, Settled: true, ExecutionDone: true, PersistenceConfirmed: true, AuthorizationSaved: true, Status: "succeeded"}, Delivery: d}}}
	if err := commit(t.Context(), x.svc.runPath(d.Target, r.OperationID), r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAccountRecoveryUsesNewerOriginalReceiptWithoutReplaying(t *testing.T) {
	for _, outcome := range []string{"saved", "confirmed_unknown"} {
		t.Run(outcome, func(t *testing.T) {
			x := setup(t)
			d, _ := accountReceiptFixture("cpa", x.c, "recover-account", time.Now().UTC())
			d.PolicyRevision = x.p.Revision
			parent := d
			parent.Outcome, parent.Code, parent.UploadedAt = "dispatching", "upload_intent", time.Time{}
			if outcome == "confirmed_unknown" {
				parent.Outcome, parent.Code = "unknown", "account_upload_unknown"
				d = parent
				d.ConfirmedAt, d.ConfirmedRemoteID = time.Now().UTC(), d.RemoteID
			}
			r := accountRecoveryRun(t, x, parent)
			if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			x.f.err = errors.New("recovery must not query upstream")
			got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
			if err != nil || got.Dispatched != 1 || got.Accepted != 1 || got.Pending != 0 || !got.Settled() {
				t.Fatal("newer receipt did not settle original counters", err, got.Code, got.Dispatched, got.Accepted, got.Pending)
			}
			if got.AccountAttempts[0].Delivery.Outcome != d.Outcome || !got.AccountAttempts[0].Delivery.ConfirmedAt.Equal(d.ConfirmedAt) {
				t.Fatal("recovery rewrote original outcome or discarded proof")
			}
			if x.f.creates != 0 || x.f.deletes != 0 {
				t.Fatal("receipt recovery replayed a mutation")
			}
			again, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
			if err != nil || again.Accepted != 1 || again.Dispatched != 1 {
				t.Fatal("same-ID receipt lookup recounted delivery", err)
			}
		})
	}
}

func TestAccountRecoveryNeverReadsAReplacementConnection(t *testing.T) {
	x := setup(t)
	d, _ := accountReceiptFixture("cpa", x.c, "old-target-account", time.Now().UTC())
	d.PolicyRevision = x.p.Revision
	d.Outcome, d.Code, d.UploadedAt = "unknown", "account_upload_unknown", time.Time{}
	r := accountRecoveryRun(t, x, d)
	if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	x.c.BaseURL, x.c.Revision = "https://replacement.invalid", "def001"
	x.f.err = errors.New("must not read new target")
	got, err := x.svc.Act(t.Context(), r.Target, r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
	if err != nil || got.AccountAttempts[0].ReadbackCode != "revision_changed" || got.AccountAttempts[0].Delivery.Outcome != "unknown" || got.Settled() {
		t.Fatal("old receipt was checked against a replacement target", err, got.Code)
	}
	if x.f.creates != 0 || x.f.deletes != 0 {
		t.Fatal("connection replacement replayed a mutation")
	}
}

func TestAccountSourceBlocklistIsSpecificToUnresolvedSubject(t *testing.T) {
	x := setup(t)
	d, _ := accountReceiptFixture("cpa", x.c, "blocked-account", time.Now().UTC())
	d.Outcome, d.Code, d.UploadedAt = "unknown", "account_upload_unknown", time.Time{}
	accountRecoveryRun(t, x, d)
	if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if blocked, err := x.svc.AccountSourceBlocked(t.Context(), d.SourceID, d.JobID); err != nil || !blocked {
		t.Fatal("unresolved account can relogin", err)
	}
	if blocked, err := x.svc.AccountSourceBlocked(t.Context(), "independent-source", "independent-job"); err != nil || blocked {
		t.Fatal("unknown account blocked independent account", err)
	}
	d.ConfirmedAt, d.ConfirmedRemoteID = time.Now().UTC(), d.RemoteID
	if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if blocked, err := x.svc.AccountSourceBlocked(t.Context(), d.SourceID, d.JobID); err != nil || blocked {
		t.Fatal("remote proof cannot progress to independent transfer-journal check", err)
	}
}
