package replenish

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
)

// Leave a durable dispatch intent, but no per-item reply. All remote methods
// are in-memory fixtures and no dispatch method is invoked by this setup.
func responseIntent(t *testing.T, target string) (*fixture, inventory.Item, Run) {
	t.Helper()
	x := setup(t)
	stock := x.add(t, 1, true)[0]
	operation := newID()
	item, err := x.repo.ClaimSelected(t.Context(), target, x.c.BaseURL, x.c.Version, x.p.Revision, operation, selections(stock)[0])
	if err != nil {
		t.Fatal(err)
	}
	intent := inventory.Update{State: "dispatching", Code: "upload_intent", Binding: operation, Digest: advanceKey(operation)}
	remoteID := "73"
	if target == "cpa" {
		remoteID = "fixture@example.invalid.json"
		intent.RemoteID = remoteID
	}
	item, err = x.repo.Transition(t.Context(), item.ID, operation, intent)
	if err != nil {
		t.Fatal(err)
	}
	r := Run{Schema: 1, Target: target, OperationID: newID(), Action: "execute", At: time.Now().UTC(), ConfigRevision: x.c.Revision,
		PolicyRevision: item.PolicyVersion, Code: "local_commit_pending", Planned: 1, Dispatched: 1, Accepted: 1, Pending: 1,
		PolicySnapshot: &RunPolicy{IntervalMinutes: x.p.IntervalMinutes},
		Claims:         []ClaimRef{{ID: item.ID, OperationID: operation, Generation: item.Generation}},
		Results:        []UploadResult{{ID: item.ID, OperationID: operation, State: "unconfirmed", Code: "remote_accepted", Outcome: "saved", RemoteID: remoteID}}}
	return x, item, r
}

func commitResponse(t *testing.T, x *fixture, r Run) {
	t.Helper()
	if err := commit(t.Context(), x.svc.runPath(r.Target, r.OperationID), r); err != nil {
		t.Fatal(err)
	}
}

func checkPendingIntent(t *testing.T, x *fixture, intent inventory.Item) {
	t.Helper()
	current, err := x.repo.Get(t.Context(), intent.ID)
	if err != nil || current.Revision != intent.Revision || current.State != intent.State || x.f.creates+x.f.deletes+x.calls != 0 {
		t.Fatalf("changed intent or repeated target work: %s %v", current.State, err)
	}
	if _, err := x.repo.RecoverReceipt(t.Context(), intent.ID, intent.OperationID); !errors.Is(err, inventory.ErrNotFound) {
		t.Fatal("published a conflicting per-item receipt", err)
	}
}

func TestRecoveryRequiresConsistentUploadEvidence(t *testing.T) {
	x, item, base := responseIntent(t, "sub2api")
	for _, bad := range []struct {
		name string
		edit func(*Run)
	}{
		{"unknown reason", func(r *Run) { r.Results[0].Code = "upload_result_unknown" }},
		{"negative HTTP status", func(r *Run) { r.Results[0].HTTPStatus = 403 }},
		{"failed state", func(r *Run) { r.Results[0].State = "upload_failed" }},
		{"no remote ID", func(r *Run) { r.Results[0].RemoteID = "" }},
		{"noncanonical ID", func(r *Run) { r.Results[0].RemoteID = "0073" }},
		{"duplicate claim", func(r *Run) { r.Claims = append(r.Claims, r.Claims[0]) }},
		{"other account claimed same operation", func(r *Run) {
			c := r.Claims[0]
			c.ID = advanceKey("other")
			r.Claims = append([]ClaimRef{c}, r.Claims...)
		}},
		{"duplicate response", func(r *Run) { r.Results = append(r.Results, r.Results[0]) }},
		{"contradictory response", func(r *Run) {
			old := r.Results[0]
			old.Outcome, old.Code, old.RemoteID = "rejected", "management_forbidden", ""
			r.Results = append([]UploadResult{old}, r.Results...)
		}},
		{"disagreeing readback", func(r *Run) {
			r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[0], Code: "remote_binding_confirmed", RemoteID: "81", CheckedAt: time.Now().UTC()}
		}},
		{"disagreeing advance receipt", func(r *Run) {
			old := r.Results[0]
			old.RemoteID = "81"
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: old}}
		}},
		{"advance receipt denies save", func(r *Run) {
			old := r.Results[0]
			old.Code = "management_forbidden"
			r.AdvanceUploads = []AdvanceUpload{{UploadResult: old}}
		}},
		{"conflict is inconclusive", func(r *Run) {
			r.Results[0].Outcome, r.Results[0].Code, r.Results[0].RemoteID, r.Results[0].HTTPStatus = "rejected", "upload_rejected", "", 409
		}},
		{"refusal with accepted ID", func(r *Run) {
			r.Results[0].Outcome, r.Results[0].Code = "rejected", "management_forbidden"
		}},
	} {
		t.Run(bad.name, func(t *testing.T) {
			run := base
			run.Claims, run.Results = slices.Clone(base.Claims), slices.Clone(base.Results)
			bad.edit(&run)
			commitResponse(t, x, run)
			if _, err := x.svc.Recover(t.Context(), item); err == nil {
				t.Error("accepted inconsistent parent response")
			}
			checkPendingIntent(t, x, item)
		})
	}
}

func TestRecoveryRequiresUniqueParentRegardlessOfPrimaryID(t *testing.T) {
	x, item, run := responseIntent(t, "sub2api")
	commitResponse(t, x, run)
	if _, total, err := x.svc.Runs(item.Target, "", 1, 1); err != nil || total != 1 {
		t.Fatal("could not warm the original run directory", total, err)
	}
	refusal := run
	refusal.OperationID = newID()
	refusal.Results = slices.Clone(run.Results)
	refusal.Results[0].Outcome, refusal.Results[0].Code, refusal.Results[0].RemoteID = "rejected", "management_forbidden", ""
	refusal.At = run.At.Add(time.Second)
	commitResponse(t, x, refusal)
	if _, err := x.svc.Recover(t.Context(), item); err == nil {
		t.Fatal("chose the newest of two original responses")
	}
	checkPendingIntent(t, x, item)
	if err := os.Remove(x.svc.runPath(run.Target, refusal.OperationID)); err != nil {
		t.Fatal(err)
	}
	shadow := Run{Schema: 1, Target: item.Target, OperationID: item.OperationID, Action: "preview", Code: "plan_ready", At: run.At, FinishedAt: run.At}
	commitResponse(t, x, shadow)
	refusal.Target = "cpa"
	commitResponse(t, x, refusal) // the other target cannot supply or invalidate this receipt
	rows, total, err := x.svc.Runs(item.Target, item.OperationID, 1, 1)
	if err != nil || total != 1 || len(rows) != 1 || rows[0].Action != "preview" {
		t.Fatal("public lookup no longer prefers the primary operation", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := x.svc.recoverRunResponse(ctx, item); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled recovery", err)
	}
	got, err := x.svc.Recover(t.Context(), item)
	if err != nil || got.State != "accepted" || got.RemoteID != "73" {
		t.Fatal("an unrelated primary ID hid the unique parent", got.State, err)
	}
}

func TestRecoveryRequiresCPAUploadDestinationAndPreservesLegacyHealth(t *testing.T) {
	x, item, run := responseIntent(t, "cpa")
	run.Action = "manual-upload"
	row := &run.Results[0]
	// Only the Sub2API importer promises that a 429 preceded a write.
	row.Code, row.Outcome, row.RemoteID, row.HTTPStatus = "upload_rate_limited", "rejected", "", 429
	commitResponse(t, x, run)
	if _, err := x.svc.Recover(t.Context(), item); err == nil {
		t.Fatal("CPA HTTP 429 released the upload intent")
	}
	checkPendingIntent(t, x, item)
	row.Outcome, row.HTTPStatus = "saved", 0
	row.State, row.Code, row.RemoteID = "verified", "remote_verified", "other@example.invalid.json"
	commitResponse(t, x, run)
	if _, err := x.svc.Recover(t.Context(), item); err == nil {
		t.Fatal("the original request did not write to this filename")
	}
	checkPendingIntent(t, x, item)
	row.RemoteID = item.RemoteID
	commitResponse(t, x, run)
	got, err := x.svc.Recover(t.Context(), item)
	if err != nil || got.State != "accepted" || got.Code != "remote_binding_confirmed" || got.RemoteID != item.RemoteID {
		t.Fatal("legacy verification should establish acceptance only", got.State, got.Code, err)
	}
}

func TestSchedulerCannotSettleConflictingParent(t *testing.T) {
	for _, otherParent := range []bool{false, true} {
		x, item, run := responseIntent(t, "sub2api")
		run.Scheduled, run.Action = true, "auto-maintain"
		run.PolicySnapshot = &RunPolicy{IntervalMinutes: 5}
		run.CleanupStage, run.ReplenishStage = automaticStage(false), stageResult(&run, run.Code, false)
		if otherParent {
			other := run
			other.OperationID = newID()
			commitResponse(t, x, other)
		} else {
			run.Results[0].Code = "upload_result_unknown"
		}
		commitResponse(t, x, run)
		if err := commit(t.Context(), x.svc.path(run.Target, "scheduled-operation"), inspectionReference{run.OperationID, 5}); err != nil {
			t.Fatal(err)
		}
		if _, err := x.svc.previousInspection(t.Context(), item.Target); err == nil {
			t.Error("closed an inspection with conflicting parent evidence")
		}
		checkPendingIntent(t, x, item)
		stored, err := x.svc.loadRun(item.Target, run.OperationID)
		if err != nil || !stored.NextInspectionAt.IsZero() || !stored.FinishedAt.IsZero() {
			t.Fatal("inconsistent receipt moved the inspection clock", err)
		}
	}
}

func TestRecoveryRequiresConsistentCPACleanupEvidence(t *testing.T) {
	x, item, run := responseIntent(t, "cpa")
	ctx := t.Context()
	item, err := x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: item.RemoteID})
	if err != nil {
		t.Fatal(err)
	}
	op := newID()
	item, err = x.repo.Transition(ctx, item.ID, item.OperationID, inventory.Update{State: "deleting", Code: "delete_intent",
		CleanupOperationID: op, CleanupConfigVersion: x.c.Version, CleanupPolicyVersion: x.p.Revision})
	if err != nil {
		t.Fatal(err)
	}
	row := CleanupResult{InventoryID: item.ID, OperationID: op, RemoteID: item.RemoteID, ObservedAt: run.At, Code: "delete_confirmed", Outcome: "deleted"}
	run = Run{Schema: 1, Target: item.Target, Action: "cleanup", OperationID: op, At: run.At,
		PolicyRevision: x.p.Revision, ConfigRevision: x.c.Revision, Code: "local_commit_pending"}
	for _, code := range []string{"delete_unknown", "management_forbidden", "not_attempted"} {
		wrong := row
		wrong.Code = code
		run.CleanupResults = []CleanupResult{wrong}
		commitResponse(t, x, run)
		if _, err := x.svc.Recover(ctx, item); err == nil {
			t.Fatal("accepted contradictory deletion code", code)
		}
		checkPendingIntent(t, x, item)
	}
	other := row
	other.Outcome, other.Code, other.HTTPStatus = "rejected", "delete_rejected", 429
	run.CleanupResults = []CleanupResult{other}
	commitResponse(t, x, run)
	if _, err := x.svc.Recover(ctx, item); err == nil {
		t.Fatal("CPA HTTP 429 released the deletion intent")
	}
	checkPendingIntent(t, x, item)
	other.Code, other.HTTPStatus = "management_forbidden", 403
	run.CleanupResults = []CleanupResult{row, other}
	commitResponse(t, x, run)
	if _, err := x.svc.Recover(ctx, item); err == nil {
		t.Fatal("accepted duplicate deletion")
	}
	checkPendingIntent(t, x, item)
	// A real batch shares the cleanup operation across different accounts.
	other.InventoryID, other.RemoteID = advanceKey("other"), "another@example.invalid.json"
	run.CleanupResults = []CleanupResult{other, row}
	commitResponse(t, x, run)
	got, err := x.svc.Recover(ctx, item)
	if err != nil || got.State != "deleted" || got.Code != "cleanup_accepted" {
		t.Fatal("unrelated batch row hid the matching deletion", got.State, err)
	}
}

type interruptedReadCounter struct {
	*fixtureRemote
	reads int
}

func (f *interruptedReadCounter) ConfirmUpload(context.Context, string, string, string) (bool, error) {
	f.reads++
	return true, nil
}

func TestInterruptedRecoveryRequiresOriginalClaim(t *testing.T) {
	x, item, base := responseIntent(t, "cpa")
	adapter := &interruptedReadCounter{fixtureRemote: x.f}
	x.c.Adapter = adapter
	base.Code, base.Accepted = "interrupted_check_receipts", 0
	base.Results[0].State, base.Results[0].Outcome, base.Results[0].Code, base.Results[0].RemoteID = "upload_unknown", "unknown", "upload_result_unknown", ""
	for _, name := range []string{"missing outcome", "missing code", "duplicate claim", "duplicate result", "succeeded despite unknown", "other owner", "checked against another file", "unfinished read with a remote ID", "advance already saved", "two reservations"} {
		t.Run(name, func(t *testing.T) {
			r := base
			r.Claims, r.Results = slices.Clone(base.Claims), slices.Clone(base.Results)
			journal := &r
			switch name {
			case "missing outcome", "missing code":
				raw := r
				raw.Results = slices.Clone(r.Results)
				if name == "missing outcome" {
					raw.Results[0].Outcome = ""
				} else {
					raw.Results[0].Code = ""
				}
				journal = &raw
			case "duplicate claim":
				r.Claims = append(r.Claims, r.Claims[0])
			case "duplicate result":
				r.Results = append(r.Results, r.Results[0])
			case "succeeded despite unknown":
				r.Results[0].State = "accepted"
			case "other owner":
				other := r
				other.OperationID = newID()
				commitResponse(t, x, other)
				defer os.Remove(x.svc.runPath(other.Target, other.OperationID))
			case "advance already saved", "two reservations":
				raw := r
				raw.Code, raw.Results = "started", nil
				advance := AdvanceUpload{UploadResult: UploadResult{ID: item.ID, OperationID: item.OperationID, Outcome: "saved", Code: "remote_accepted", RemoteID: item.RemoteID}}
				raw.AdvanceUploads = []AdvanceUpload{advance}
				if name == "two reservations" {
					advance.State, advance.Code, advance.Outcome, advance.RemoteID = "claimed", "not_attempted", "not_sent", ""
					raw.AdvanceUploads = []AdvanceUpload{advance, advance}
				}
				journal = &raw
			default:
				r.UploadReadback = &UploadReadback{ClaimRef: r.Claims[0], Code: "remote_binding_confirmed", RemoteID: "other@example.invalid.json"}
				if name == "checked against another file" {
					r.UploadReadback.CheckedAt = time.Now().UTC()
				}
			}
			commitResponse(t, x, *journal)
			path := x.svc.runPath(r.Target, r.OperationID)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			reads := adapter.reads
			if err := x.svc.checkInterruptedDelivery(t.Context(), &r); !errors.Is(err, ErrStorage) {
				t.Error("conflicting claim treated as a valid unknown send", err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !slices.Equal(before, after) || adapter.reads != reads {
				t.Fatal("ambiguous readback changed the receipt or contacted the target", err)
			}
			checkPendingIntent(t, x, item)
		})
	}
	// A lone pre-send reservation is a legitimate crash checkpoint. The
	// per-item intent authorizes exactly one read after restarting.
	raw := base
	raw.Code, raw.Results = "started", nil
	raw.AdvanceUploads = []AdvanceUpload{{UploadResult: UploadResult{ID: item.ID, OperationID: item.OperationID,
		State: "claimed", Code: "not_attempted", Outcome: "not_sent"}}}
	commitResponse(t, x, raw)
	r := x.svc.interrupted(raw)
	if err := x.svc.checkInterruptedDelivery(t.Context(), &r); err != nil || adapter.reads != 1 || r.Accepted != 1 {
		t.Fatal("a legitimate reservation was not verified once", err, adapter.reads, r.Accepted)
	}
	if err := x.svc.checkInterruptedDelivery(t.Context(), &r); err != nil || adapter.reads != 1 {
		t.Fatal("a completed readback reopened the target", err, adapter.reads)
	}
}
