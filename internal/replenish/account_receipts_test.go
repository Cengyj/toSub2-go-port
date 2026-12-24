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

func accountReceiptFixture(target string, c Connection, name string, at time.Time) (AccountDelivery, remote.Record) {
	row := record(name, 10000)
	d := AccountDelivery{SourceID: "source-" + name, AccountID: "account-" + name, JobID: "job-" + name,
		OperationID: advanceKey("account-child:" + name)[:32], ParentOperationID: advanceKey("account-parent:" + name)[:32], PolicyRevision: 1, ConfigRevision: c.Revision, Target: target, Instance: c.BaseURL,
		RemoteID: name, Marker: "tosub2-upload-v1-" + advanceKey("account-marker:"+name), Digest: advanceKey("payload:" + name),
		Email: row.Email, UserID: row.UserID, WorkspaceID: row.AccountID, Outcome: "saved", Code: "remote_accepted", UploadedAt: at}
	row.ProjectMarker = d.Marker
	return d, row
}

func TestAccountDeliveryPreservesOriginalOutcomeAndConfirmation(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	d, _ := accountReceiptFixture("cpa", x.c, "receipt", time.Now().UTC())
	d.Outcome, d.Code, d.UploadedAt = "dispatching", "upload_intent", time.Time{}
	if err := x.svc.saveAccountDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(x.svc.accountDeliveryPath(d.Target, d.OperationID))
	if err != nil {
		t.Fatal(err)
	}
	if err := x.svc.saveAccountDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	again, err := os.Stat(x.svc.accountDeliveryPath(d.Target, d.OperationID))
	if err != nil || !os.SameFile(stat, again) || !stat.ModTime().Equal(again.ModTime()) {
		t.Fatal("idempotent confirmation rewrote the existing receipt", err)
	}
	d.Outcome, d.Code, d.HTTPStatus = "unknown", "upload_result_unknown", 502
	if err := x.svc.saveAccountDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	for _, outcome := range []string{"not_sent", "rejected", "dispatching", "saved"} {
		changed := d
		changed.Outcome = outcome
		if outcome == "saved" {
			changed.UploadedAt = time.Now().UTC()
		}
		if err := x.svc.saveAccountDelivery(ctx, changed); !errors.Is(err, ErrStorage) {
			t.Fatalf("unknown receipt became %s: %v", outcome, err)
		}
	}
	d.ConfirmedAt, d.ConfirmedRemoteID = time.Now().UTC(), d.RemoteID
	if err := x.svc.saveAccountDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(x.svc.accountDeliveryPath(d.Target, d.OperationID))
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*AccountDelivery){
		func(d *AccountDelivery) { d.Marker = "tosub2-upload-v1-" + advanceKey("other") },
		func(d *AccountDelivery) { d.Digest = advanceKey("other-payload") },
		func(d *AccountDelivery) { d.JobID = "different-job" },
		func(d *AccountDelivery) { d.ParentOperationID = advanceKey("other-parent")[:32] },
		func(d *AccountDelivery) { d.ConfirmedAt = d.ConfirmedAt.Add(time.Second) },
		func(d *AccountDelivery) { d.ConfirmedAt, d.ConfirmedRemoteID = time.Time{}, "" },
	} {
		changed := d
		change(&changed)
		if err := x.svc.saveAccountDelivery(ctx, changed); !errors.Is(err, ErrStorage) {
			t.Fatal("receipt binding or proof changed", err)
		}
	}
	restarted, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restarted.Close(context.Background()) })
	got, err := restarted.readAccountDelivery(ctx, d.Target, d.OperationID)
	if err != nil || got.Outcome != "unknown" || got.Code != d.Code || got.HTTPStatus != 502 || !got.ConfirmedAt.Equal(d.ConfirmedAt) || accountDeliveryOutcome(got) != "saved" {
		t.Fatal("restart changed original delivery or lost readback", got, err)
	}
	after, err := os.ReadFile(x.svc.accountDeliveryPath(d.Target, d.OperationID))
	if err != nil || string(before) != string(after) || x.f.creates != 0 || x.f.deletes != 0 {
		t.Fatal("read-only recovery wrote a receipt or remote record", err)
	}
}

func TestAccountProjectScopeUsesTypedReceipts(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			x := setup(t)
			p := x.p
			p.SourceScope = SourceProject
			now := time.Now().UTC()
			var rows []remote.Record
			for _, outcome := range []string{"saved", "unknown", "dispatching", "not_sent", "rejected"} {
				d, row := accountReceiptFixture(target, x.c, outcome, now)
				d.Outcome = outcome
				if outcome != "saved" {
					d.UploadedAt = time.Time{}
				}
				if target == "sub2api" && outcome != "saved" {
					d.RemoteID = ""
				}
				if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
					t.Fatal(err)
				}
				rows = append(rows, row)
			}
			obs := observation(rows)
			obs.IdentitiesRedacted = target == "sub2api"
			scoped, err := x.svc.scopeObservation(t.Context(), target, p, x.c, obs, nil)
			if err != nil || !scoped.Complete || len(scoped.Records) != 5 {
				t.Fatal(scoped, err)
			}
			for n, row := range scoped.Records {
				if row.InScope != (n < 3) || !rows[n].InScope {
					t.Fatal("scope discarded duplicate evidence or trusted an unsent record", row)
				}
			}
			// A copied marker outside the selected group invalidates the selected
			// row; project membership is not permission to ignore collisions.
			copy := rows[0]
			copy.RemoteID, copy.InScope = "outside", false
			obs.Records = append(obs.Records, copy)
			if _, err := x.svc.scopeObservation(t.Context(), target, p, x.c, obs, nil); !errors.Is(err, ErrProjectIdentity) {
				t.Fatal("copied account marker remained trusted", err)
			}
		})
	}
}

func TestAccountAdvanceClockUsesOnlyConfirmedBoundReceipt(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			x := setup(t)
			now := time.Now().UTC()
			p := advanceTestPolicy()
			d, account := accountReceiptFixture(target, x.c, "account", now.Add(-110*time.Minute))
			if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			item, stock := advanceTestOwner(target, x.c, "stock", now.Add(-80*time.Minute), now)
			plan, got := advanceTestEvaluate(t, x.svc, target, p, x.c, []inventory.Item{item}, []remote.Record{account, stock}, now, target == "sub2api")
			if !got.AdvanceLow || got.Advance.UnknownTime != 0 || got.Advance.Eligible != 1 || len(plan.state.Batch.Members) != 2 || plan.source.RemoteID != account.RemoteID {
				t.Fatal("account and inventory did not share one clock cohort", got.Advance)
			}
			changed := account
			if target == "cpa" {
				changed.UserID = "other-grant"
			} else {
				changed.ProjectMarker = "tosub2-upload-v1-" + advanceKey("different-upload")
			}
			_, got = advanceTestEvaluate(t, x.svc, target, p, x.c, []inventory.Item{item}, []remote.Record{changed, stock}, now, target == "sub2api")
			if got.AdvanceLow || got.Advance.UnknownTime != 1 {
				t.Fatal("changed remote grant inherited prior account clock", got.Advance)
			}
			unknown, unknownRow := accountReceiptFixture(target, x.c, "unconfirmed", now.Add(-110*time.Minute))
			unknown.Outcome, unknown.Code, unknown.UploadedAt = "unknown", "upload_result_unknown", time.Time{}
			if err := x.svc.saveAccountDelivery(t.Context(), unknown); err != nil {
				t.Fatal(err)
			}
			_, got = advanceTestEvaluate(t, x.svc, target, p, x.c, []inventory.Item{item}, []remote.Record{unknownRow, stock}, now, target == "sub2api")
			if got.AdvanceLow || got.Advance.UnknownTime != 1 {
				t.Fatal("an observed marker invented an upload time", got.Advance)
			}
		})
	}
}

func TestAccountAdvanceReservationsSurviveRestartWithoutInventoryClaims(t *testing.T) {
	for _, outcome := range []string{"reserved", "dispatching", "unknown", "confirmed", "saved", "rejected"} {
		t.Run(outcome, func(t *testing.T) {
			x := setup(t)
			now := time.Now().UTC()
			p := advanceTestPolicy()
			a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-110*time.Minute), now)
			b, br := advanceTestOwner("cpa", x.c, "b", now.Add(-110*time.Minute), now)
			items, rows := []inventory.Item{a, b}, []remote.Record{ar, br}
			plan, _ := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
			d, _ := accountReceiptFixture("cpa", x.c, "replacement", now)
			d.Outcome, d.Code, d.UploadedAt = "not_sent", "not_attempted", time.Time{}
			run := Run{Schema: 1, OperationID: newID(), Target: "cpa", Action: "execute", Code: "started", ConfigRevision: x.c.Revision, PolicyRevision: x.p.Revision}
			d.ParentOperationID, d.PolicyRevision = run.OperationID, run.PolicyRevision
			wrong := d
			wrong.ParentOperationID = newID()
			if err := x.svc.reserveAccountAdvance(t.Context(), "cpa", x.c, p, plan, wrong, &run); !errors.Is(err, errAdvanceState) {
				t.Fatal("advance reservation accepted another parent", err)
			}
			if err := x.svc.reserveAccountAdvance(t.Context(), "cpa", x.c, p, plan, d, &run); err != nil {
				t.Fatal(err)
			}
			if len(run.Claims) != 0 || len(run.AdvanceUploads) != 1 || run.AdvanceUploads[0].Source != "account" || len(plan.state.Batch.Attempts) != 1 || plan.state.Batch.Attempts[0].ID != "" {
				t.Fatal("account source fabricated an inventory claim")
			}
			if outcome != "reserved" {
				d.Outcome, d.Code = "dispatching", "upload_intent"
				if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
					t.Fatal(err)
				}
				if outcome != "dispatching" {
					d.Outcome, d.Code = outcome, "upload_"+outcome
					if outcome == "saved" {
						d.UploadedAt = now
					}
					if outcome == "confirmed" {
						d.Outcome, d.Code = "unknown", "upload_result_unknown"
						d.ConfirmedAt, d.ConfirmedRemoteID = now, d.RemoteID
					}
					if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
						t.Fatal(err)
					}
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
			consumed := outcome != "reserved" && outcome != "rejected"
			if (got.Advance.Used == 1) != consumed || got.AdvanceLow == consumed {
				t.Fatal("restart released or duplicated a shared reservation", outcome, got.Advance)
			}
			if (outcome == "unknown" || outcome == "dispatching") && got.Advance.Reason != "advance_verification_pending" {
				t.Fatal("unknown upload no longer fenced advance", got.Advance)
			}
			// A complete empty listing retires a confirmed cohort but cannot
			// establish that an unanswered replacement was never delivered.
			_, empty := advanceTestEvaluate(t, restarted, "cpa", p, x.c, nil, nil, now, false)
			if (empty.Advance.Used == 1) != (outcome == "unknown" || outcome == "dispatching") {
				t.Fatal("empty listing lost the original reservation", outcome, empty.Advance)
			}
			restarted.advanceResults(t.Context(), &run)
			if outcome == "confirmed" && (run.AdvanceUploads[0].Outcome != "unknown" || run.AdvanceUploads[0].VerificationCode != "remote_binding_confirmed") {
				t.Fatal("readback replaced original unknown outcome", run.AdvanceUploads)
			}
			after, err := os.ReadFile(x.svc.advancePath("cpa", x.c))
			if err != nil || string(before) != string(after) || x.f.creates != 0 || x.f.deletes != 0 {
				t.Fatal("read-only recovery sent remote work or changed cohort", err)
			}
		})
	}
}

func TestSourcePreferencePreservesLegacyOrder(t *testing.T) {
	p := DefaultPolicy()
	if p.SourcePreference != CredentialsFirst || NormalizeSourcePreference("") != CredentialsFirst {
		t.Fatal("legacy order changed")
	}
	for _, order := range []string{"", CredentialsFirst, AccountsFirst} {
		p.SourcePreference = order
		if !p.valid("sub2api") {
			t.Fatal("valid preference rejected", order)
		}
	}
	p.SourcePreference = "all_accounts"
	if p.valid("sub2api") || NormalizeSourcePreference(p.SourcePreference) != p.SourcePreference {
		t.Fatal("invalid preference silently became an enabled source")
	}
}
