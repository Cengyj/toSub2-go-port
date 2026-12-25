package inventory

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

func TestPendingReceiptRejectsAmbiguousEvidence(t *testing.T) {
	for _, cleanup := range []bool{false, true} {
		label := "upload"
		if cleanup {
			label = "cleanup"
		}
		t.Run(label, func(t *testing.T) {
			r, i, prior := unknownResponseFixture(t, cleanup)
			ctx := t.Context()
			root := filepath.Dir(filepath.Dir(r.root))
			update := Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"}
			if cleanup {
				update = Update{State: "deleted", Code: "cleanup_accepted"}
			}
			ack, err := r.publishReceipt(ctx, i, update)
			if err != nil {
				t.Fatal(err)
			}
			success := r.receiptPath(i, update.State)
			negative := r.receiptPath(i, prior)
			rejection := ack
			rejection.ConfirmedAt = time.Time{}
			rejection.Update = Update{State: prior, Code: "management_forbidden"}
			original, err := r.load(ctx, i.ID)
			if err != nil {
				t.Fatal(err)
			}
			put := func(path string, v any) {
				t.Helper()
				if err := r.writeRecord(ctx, path, v); err != nil {
					t.Fatal(err)
				}
			}
			// Each counterexample retains a valid item ID, operation, target,
			// generation, config, policy and digest on the receipt envelope.
			for _, kind := range []string{"contradictory_success", "contradictory_rejection", "obsolete_refusal", "competing_receipts", "rebound_update", "duplicate_intent", "mismatched_intent", "inconsistent_history", "duplicate_result_field", "folded_result_field"} {
				t.Run(kind, func(t *testing.T) {
					put(r.itemPath(i.ID), original)
					put(success, ack)
					if err := os.Remove(negative); err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
					switch kind {
					case "contradictory_success":
						wrong := ack
						wrong.Update.Code = "upload_result_unknown"
						if cleanup {
							wrong.Update.Code = "delete_rejected"
						}
						put(success, wrong)
					case "contradictory_rejection", "obsolete_refusal":
						if err := os.Remove(success); err != nil {
							t.Fatal(err)
						}
						wrong := rejection
						wrong.Update.Code = update.Code
						if kind == "obsolete_refusal" {
							wrong.Update.Code = "management_denied"
						}
						put(negative, wrong)
					case "competing_receipts":
						put(negative, rejection)
					case "rebound_update":
						wrong := ack
						wrong.Update.Binding = "different-binding"
						put(success, wrong)
					case "duplicate_intent", "mismatched_intent":
						wrong := original
						h := slices.Clone(original.Item.History)
						if kind == "duplicate_intent" {
							h = slices.Insert(h, len(h)-1, h[len(h)-2])
						} else {
							h[len(h)-2].Binding = "another-binding"
						}
						wrong.Item.History = h
						put(r.itemPath(i.ID), wrong)
					case "inconsistent_history":
						wrong := original
						h := slices.Clone(original.Item.History)
						h[len(h)-1].State, h[len(h)-1].Code = update.State, update.Code
						wrong.Item.History = h
						put(r.itemPath(i.ID), wrong)
					case "duplicate_result_field", "folded_result_field":
						duplicate := `"Code":"unknown","Code":`
						if kind == "folded_result_field" {
							duplicate = `"code":"unknown","Code":`
						}
						data := bytes.Replace(raw(ack), []byte(`"Code":`), []byte(duplicate), 1)
						if err := privatefile.Write(ctx, success, data); err != nil {
							t.Fatal(err)
						}
					}
					reader := NewMetadata(root)
					var readErr error
					if cleanup {
						_, readErr = reader.ReadCleanupAttempt(ctx, i.ID, i.CleanupOperationID)
					} else {
						_, readErr = reader.ReadUploadAttempt(ctx, i.ID, i.OperationID)
					}
					if readErr == nil {
						t.Error("read-only verification trusted ambiguous evidence")
					}
					if current, err := reader.RecoverReceipt(ctx, i.ID, i.OperationID); err == nil {
						t.Errorf("recovery promoted ambiguous evidence to %s", current.State)
					}
					got, err := reader.Get(ctx, i.ID)
					if err != nil || got.State != i.State || got.Revision != i.Revision || got.Binding != i.Binding {
						t.Error("pending item changed", err)
					}
				})
			}
		})
	}
}

func TestPendingReceiptRejectsInvalidPublication(t *testing.T) {
	for _, cleanup := range []bool{false, true} {
		r, i, _ := unknownResponseFixture(t, cleanup)
		updates := []Update{{State: "accepted", Code: "upload_result_unknown", RemoteID: "42"}, {State: "accepted", Code: "remote_accepted"}}
		if cleanup {
			updates = []Update{{State: "deleted", Code: "delete_rejected"}, {State: "deleted", Code: "upload_result_unknown"}}
		}
		for _, u := range updates {
			if _, err := r.Transition(t.Context(), i.ID, i.OperationID, u); !errors.Is(err, ErrInvalid) {
				t.Errorf("published contradictory %s receipt: %v", u.State, err)
			}
			if _, err := os.Stat(r.receiptPath(i, u.State)); !errors.Is(err, os.ErrNotExist) {
				t.Error("invalid publication left a response file")
			}
		}
	}
}

func TestQuarantinedUploadRejectsAmbiguousHistory(t *testing.T) {
	r, p := setup(t)
	original := importItem(t, r, 33)
	claim := take(t, r, "legacy-confirmation")
	in := move(t, r, claim, Update{State: "dispatching", Code: "upload_intent", Binding: "bound", Digest: hashParts("proof"), RemoteID: "prepared.json"})
	move(t, r, in, Update{State: "quarantined", Code: "management_forbidden"})
	var base record
	if _, err := r.readRecord(t.Context(), r.itemPath(original.ID), &base); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		rel    int
		mutate func(*Event)
	}{
		{"target", -1, func(e *Event) { e.Target = "sub2api" }},
		{"generation", -1, func(e *Event) { e.Generation++ }},
		{"binding", -1, func(e *Event) { e.Binding = "another-operation" }},
		{"config", -1, func(e *Event) { e.ConfigVersion++ }},
		{"cleanup", -1, func(e *Event) { e.CleanupOperationID = "another-op" }},
		{"previous-nonmatching-remote", -2, func(e *Event) { e.RemoteID = "different.json" }},
		{"previous-cleanup", -2, func(e *Event) { e.CleanupOperationID = "another-op" }},
		{"claim-target", -3, func(e *Event) { e.Target = "sub2api" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := base
			changed.Item = copyItem(base.Item)
			tc.mutate(&changed.Item.History[len(changed.Item.History)+tc.rel])
			if err := r.writeRecord(t.Context(), r.itemPath(original.ID), changed); err != nil {
				t.Fatal(err)
			}
			q := New(filepath.Dir(filepath.Dir(r.root)), p)
			i, err := q.Get(t.Context(), original.ID)
			if err != nil || i.State != "quarantined" || i.CanPlan("cpa", true, q.clock()) {
				t.Errorf("ambiguous operation returned to the queue: %s %v", i.State, err)
			}
		})
	}
}

func TestPendingReceiptUploadClock(t *testing.T) {
	for _, tc := range []struct{ code, source string }{
		{"remote_accepted", "receipt"}, {"remote_binding_confirmed", "confirmation"},
	} {
		for _, stage := range []string{"before_projection", "quarantined"} {
			t.Run(tc.code+"/"+stage, func(t *testing.T) {
				r, _ := setup(t)
				stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
				r.clock = func() time.Time { return stamp }
				i := importItem(t, r, 10)
				claim := take(t, r, "first-op")
				in := move(t, r, claim, Update{State: "dispatching", Code: "upload_intent", Binding: "bound", Digest: hashParts("digest")})
				if stage == "quarantined" {
					move(t, r, in, Update{State: "quarantined", Code: "management_forbidden"})
				}
				stamp = stamp.Add(3 * time.Hour)
				ack, err := r.publishReceipt(t.Context(), in, Update{State: "accepted", Code: tc.code, RemoteID: "42"})
				if err != nil || !ack.ConfirmedAt.Equal(stamp) {
					t.Fatal("fixture", err)
				}
				op, err := r.ReadUploadAttempt(t.Context(), i.ID, claim.OperationID)
				if err != nil || op.Result.State != "accepted" {
					t.Fatal("missing operation", err)
				}
				if !op.Result.UploadedAt.Equal(stamp) || op.Result.UploadTimeSource != tc.source {
					t.Errorf("operation clock delta %s, source %q", op.Result.UploadedAt.Sub(stamp), op.Result.UploadTimeSource)
				}
				if stage == "before_projection" {
					return
				}
				item, err := r.Get(t.Context(), i.ID)
				if err != nil || item.State != "accepted" || !item.UploadedAt.Equal(stamp) || item.UploadTimeSource != tc.source {
					t.Fatal("confirmation", item.UploadTimeSource, err)
				}
				for use := range item.TargetUses("cpa", instance, false) {
					if use.OperationID == claim.OperationID {
						if !use.UploadedAt.Equal(stamp) || use.UploadTimeSource != tc.source {
							t.Errorf("advance clock delta %s, source %q", use.UploadedAt.Sub(stamp), use.UploadTimeSource)
						}
						return
					}
				}
				t.Fatal("missing projected use")
			})
		}
	}
}

func TestPendingReceiptCannotRestoreCompetingCleanup(t *testing.T) {
	for _, code := range []string{"delete_unknown", "cleanup_accepted", "delete_rejected"} {
		t.Run(code, func(t *testing.T) {
			r, _ := setup(t)
			importItem(t, r, 1)
			i := take(t, r, "saved-before-cleanup")
			i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Digest: hashParts("body"), Binding: "bound"})
			i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
			i = move(t, r, i, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "cleanup", CleanupConfigVersion: 7, CleanupPolicyVersion: 9})
			if code == "delete_rejected" {
				if _, err := r.publishReceipt(t.Context(), i, Update{State: "deleted", Code: "cleanup_accepted"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.Transition(t.Context(), i.ID, i.OperationID, Update{State: "accepted", Code: code}); err == nil {
				t.Error("conflict released the deletion")
			}
			if got, err := r.Get(t.Context(), i.ID); err != nil || got.State != i.State || got.Revision != i.Revision {
				t.Error("changed pending deletion", got.State, err)
			}
		})
	}
}

func TestPendingReceiptRejectsMissingResponseTime(t *testing.T) {
	r, i, _ := unknownResponseFixture(t, false)
	ctx := t.Context()
	ack, err := r.publishReceipt(ctx, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	ack.ConfirmedAt = time.Time{}
	if err := r.writeRecord(ctx, r.receiptPath(i, "accepted"), ack); err != nil {
		t.Fatal(err)
	}
	reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
	for range 2 {
		if _, err := reader.ReadUploadAttempt(ctx, i.ID, i.OperationID); !errors.Is(err, ErrConflict) {
			t.Fatal("read accepted an untimed receipt", err)
		}
		if _, err := reader.RecoverReceipt(ctx, i.ID, i.OperationID); !errors.Is(err, ErrConflict) {
			t.Fatal("invented a confirmation time", err)
		}
		current, err := reader.Get(ctx, i.ID)
		if err != nil || current.State != i.State || current.Revision != i.Revision || !current.UploadedAt.IsZero() {
			t.Fatal("invalid receipt moved the upload", err)
		}
	}
}

func TestPendingReceiptUnknownAfterLocalRemoval(t *testing.T) {
	for _, cleanup := range []bool{false, true} {
		r, i, _ := unknownResponseFixture(t, cleanup)
		u := Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"}
		if cleanup {
			u = Update{State: "deleted", Code: "absence_confirmed"}
		}
		if _, err := r.publishReceipt(t.Context(), i, u); err != nil {
			t.Fatal(err)
		}
		if change := removeItem(t, r, i); change.Code != "LOCAL_REMOVED" {
			t.Fatal(change.Code)
		}
		reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
		var result Event
		var err error
		if cleanup {
			result, err = reader.ReadCleanupAttempt(t.Context(), i.ID, i.CleanupOperationID)
		} else {
			var attempt UploadAttempt
			attempt, err = reader.ReadUploadAttempt(t.Context(), i.ID, i.OperationID)
			result = attempt.Result
		}
		if err != nil || result.State != u.State || result.Code != u.Code {
			t.Fatal("lost original operation", result.State, err)
		}
		if _, err := reader.RecoverReceipt(t.Context(), i.ID, i.OperationID); !errors.Is(err, ErrConflict) {
			t.Fatal("restored a removed item", err)
		}
	}
}

// A parent may still be pending when the item's projection has already
// committed. Its readback must not convert a contradictory journal into proof.
func TestSettledReceiptRejectsContradictoryHistory(t *testing.T) {
	for _, kind := range []string{"upload", "deleted", "restored"} {
		t.Run(kind, func(t *testing.T) {
			r, i, _ := unknownResponseFixture(t, kind != "upload")
			ctx := t.Context()
			wrongCode := "upload_result_unknown"
			switch kind {
			case "upload":
				move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
			case "deleted":
				move(t, r, i, Update{State: "deleted", Code: "cleanup_accepted"})
				wrongCode = "delete_rejected"
			case "restored":
				if _, err := r.RecoverCleanupRejection(ctx, i, "rejected", "management_forbidden"); err != nil {
					t.Fatal(err)
				}
				wrongCode = "delete_confirmed"
			}
			rec, err := r.load(ctx, i.ID)
			if err != nil {
				t.Fatal(err)
			}
			rec.Item.Code = wrongCode
			rec.Item.History[len(rec.Item.History)-1].Code = wrongCode
			if err := r.writeRecord(ctx, r.itemPath(i.ID), rec); err != nil {
				t.Fatal(err)
			}
			reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
			if kind == "upload" {
				_, err = reader.ReadUploadAttempt(ctx, i.ID, i.OperationID)
			} else {
				_, err = reader.ReadCleanupAttempt(ctx, i.ID, i.CleanupOperationID)
			}
			if err == nil {
				t.Error("contradiction reported to an interrupted parent")
			}
		})
	}
}
