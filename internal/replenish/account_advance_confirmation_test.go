package replenish

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"
)

func TestAccountAdvanceConfirmationRejectsContradictoryParent(t *testing.T) {
	for _, scenario := range []string{"other destination", "missing destination", "no confirmation"} {
		t.Run(scenario, func(t *testing.T) {
			x := setup(t)
			remote := &legacyPendingReader{fixtureRemote: x.f}
			x.c.Adapter = remote
			d, _ := accountReceiptFixture("cpa", x.c, "advance-proof", time.Now().UTC())
			d.PolicyRevision, d.Outcome, d.Code, d.UploadedAt = x.p.Revision, "unknown", "account_upload_unknown", time.Time{}
			if scenario != "no confirmation" {
				d.ConfirmedAt, d.ConfirmedRemoteID = time.Now().UTC(), d.RemoteID
			}
			r := accountRecoveryRun(t, x, d)
			row := AdvanceUpload{UploadResult: accountDeliveryResult(d), Source: "account", JobID: d.JobID, AccountID: d.AccountID,
				Email: d.Email, VerificationCode: "remote_binding_confirmed"}
			switch scenario {
			case "other destination":
				row.RemoteID = "another-destination"
			case "missing destination":
				row.RemoteID = ""
			case "no confirmation":
				a := &r.AccountAttempts[0]
				a.ReadbackAt, a.ReadbackCode = time.Now().UTC(), "account_upload_unknown"
			}
			r.AdvanceUploads = []AdvanceUpload{row}
			commitResponse(t, x, r)
			if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			path := x.svc.runPath(r.Target, r.OperationID)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				got, err := x.svc.ResumeRun(t.Context(), r)
				if !errors.Is(err, ErrStorage) || !got.FinishedAt.IsZero() || got.Settled() {
					t.Fatal("conflicting advance confirmation closed an interrupted operation", got.Code, err)
				}
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatal("conflicting original checkpoint changed", err)
				}
				saved, err := x.svc.readAccountDelivery(t.Context(), d.Target, d.OperationID)
				if err != nil || saved != d || remote.reads+remote.lists+x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("recovery rewrote the delivery or contacted the target", err)
				}
			}
		})
	}
}

// The two journals can be one commit apart. A stale copy must not erase the
// proof already committed in its peer. Sub2API learns the ID on readback.
func TestAccountAdvanceConfirmationRetainsFirstDurableProof(t *testing.T) {
	for _, first := range []string{"parent", "independent delivery"} {
		t.Run(first, func(t *testing.T) {
			x := setup(t)
			remote := &legacyPendingReader{fixtureRemote: x.f}
			x.c.Adapter = remote
			d, _ := accountReceiptFixture("sub2api", x.c, "advance-confirmation", time.Now().UTC())
			d.PolicyRevision, d.Outcome, d.Code, d.UploadedAt, d.RemoteID = x.p.Revision, "unknown", "account_upload_unknown", time.Time{}, ""
			confirmed := d
			confirmed.ConfirmedAt, confirmed.ConfirmedRemoteID = time.Now().UTC(), "73"
			parent, independent := d, confirmed
			if first == "parent" {
				parent, independent = confirmed, d
			}
			r := accountRecoveryRun(t, x, parent)
			row := AdvanceUpload{UploadResult: accountDeliveryResult(parent), Source: "account", JobID: d.JobID, AccountID: d.AccountID, Email: d.Email}
			if first == "parent" {
				row.VerificationCode = "remote_binding_confirmed"
				a := &r.AccountAttempts[0]
				a.ReadbackAt, a.ReadbackCode, a.ReadbackRemoteID = confirmed.ConfirmedAt, row.VerificationCode, confirmed.ConfirmedRemoteID
			}
			r.AdvanceUploads = []AdvanceUpload{row}
			commitResponse(t, x, r)
			if err := x.svc.saveAccountDelivery(t.Context(), independent); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				got, err := x.svc.ResumeRun(t.Context(), r)
				if err != nil || !got.Settled() || got.Dispatched != 1 || got.Accepted != 1 || got.Pending != 0 ||
					got.AccountAttempts[0].Delivery != confirmed || got.AdvanceUploads[0].VerificationCode != "remote_binding_confirmed" ||
					got.AdvanceUploads[0].UploadResult != accountDeliveryResult(confirmed) || got.AdvanceUploads[0].Outcome != "unknown" {
					t.Fatal("recovery lost the original response or its later confirmation", got.Code, err)
				}
				saved, err := x.svc.readAccountDelivery(t.Context(), d.Target, d.OperationID)
				if err != nil || saved != confirmed || remote.reads+remote.lists+x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatal("confirmation did not survive a receipt-only retry", err)
				}
			}
		})
	}
}
