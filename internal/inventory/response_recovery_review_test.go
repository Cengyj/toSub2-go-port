package inventory

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

func TestKnownRejectedUploadRecoversLegacyUnknown(t *testing.T) {
	for _, originalState := range []string{"available", "pending", "paused", "accepted"} {
		t.Run(originalState, func(t *testing.T) {
			r, _ := setup(t)
			item := importItem(t, r, 1)
			switch originalState {
			case "pending":
				item = writeLegacyPendingItem(t, r, item)
			case "paused":
				changes, err := r.Activate(t.Context(), []Selection{{ID: item.ID, Revision: item.Revision}}, false)
				if err != nil || len(changes) != 1 {
					t.Fatal(changes, err)
				}
				item, err = r.Get(t.Context(), item.ID)
				if err != nil {
					t.Fatal(err)
				}
			case "accepted":
				item = take(t, r, "earlier-saved-upload")
				item = move(t, r, item, Update{State: "dispatching", Code: "upload_intent", Digest: hashParts("earlier-body"), Binding: "earlier-binding"})
				item = move(t, r, item, Update{State: "accepted", Code: "remote_accepted", RemoteID: "earlier-account"})
			}
			origin := item
			item, err := r.ClaimSelected(t.Context(), "cpa", instance, 2, 3, "known-rejected-upload", Selection{ID: item.ID, Revision: item.Revision})
			if err != nil {
				t.Fatal(err)
			}
			item = move(t, r, item, Update{State: "dispatching", Code: "upload_intent", Digest: hashParts("refused-body"), Binding: "refused-binding"})
			item = move(t, r, item, Update{State: "upload_unknown", Code: "upload_result_unknown"})
			recovered, err := r.RecoverUploadRejection(t.Context(), item, "management_forbidden")
			if err != nil || recovered.State != origin.State || recovered.Generation != origin.Generation || recovered.Binding != origin.Binding || recovered.RemoteID != origin.RemoteID {
				t.Fatalf("known rejection stranded an unknown upload: state=%s code=%s err=%v", recovered.State, recovered.Code, err)
			}
			reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
			attempt, err := reader.ReadUploadAttempt(t.Context(), item.ID, item.OperationID)
			if err != nil || !attempt.Intent || attempt.Result.State != "upload_failed" || attempt.Result.Code != "management_forbidden" || attempt.Result.Generation != item.Generation {
				t.Fatal("original operation lost its conclusive refusal", attempt, err)
			}
			for ref := range recovered.TargetUses("cpa", instance, true) {
				if ref.OperationID == item.OperationID {
					t.Fatal("rejected material retained an uncertain send fence", ref)
				}
			}
		})
	}
}

func TestKnownRejectedCleanupRecoversLegacyUnknown(t *testing.T) {
	for _, originalState := range []string{"accepted", "quota_pending", "verified"} {
		for _, reason := range []string{"management_forbidden", "delete_unsent", "local_commit_pending"} {
			t.Run(originalState+"/"+reason, func(t *testing.T) {
				r, _ := setup(t)
				item := importItem(t, r, 1)
				item = take(t, r, "saved-before-rejected-cleanup")
				item = move(t, r, item, Update{State: "dispatching", Code: "upload_intent", Digest: hashParts("body"), Binding: "saved-binding"})
				item = move(t, r, item, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
				if originalState != "accepted" {
					item = move(t, r, item, Update{State: originalState, Code: originalState})
				}
				origin := item
				item = move(t, r, item, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "known-rejected-cleanup", CleanupConfigVersion: 7, CleanupPolicyVersion: 9})
				item = move(t, r, item, Update{State: "delete_unknown", Code: "delete_result_unknown"})
				outcome := "not_sent"
				if reason == "management_forbidden" {
					outcome = "rejected"
				}
				recovered, err := r.RecoverCleanupRejection(t.Context(), item, outcome, reason)
				if err != nil || recovered.State != originalState || recovered.Code != reason || recovered.CleanupOperationID != origin.CleanupOperationID || !recovered.UploadedAt.Equal(origin.UploadedAt) {
					t.Fatalf("known cleanup refusal stranded an unknown deletion: state=%s code=%s err=%v", recovered.State, recovered.Code, err)
				}
				reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
				event, err := reader.ReadCleanupAttempt(t.Context(), item.ID, item.CleanupOperationID)
				if err != nil || event.State != originalState || event.Code != reason || event.Generation != item.Generation || event.CleanupOperationID != item.CleanupOperationID || event.CleanupConfigVersion != 7 || event.CleanupPolicyVersion != 9 {
					t.Fatal("original cleanup lost its refusal", event, err)
				}
				upload, err := reader.ReadUploadAttempt(t.Context(), item.ID, item.OperationID)
				if err != nil || upload.Result.State != originalState || upload.Result.Code != origin.Code {
					t.Fatal("cleanup recovery changed original upload evidence", upload, err)
				}
			})
		}
	}
}

func unknownResponseFixture(t *testing.T, cleanup bool) (*Repository, Item, string) {
	t.Helper()
	r, _ := setup(t)
	item := importItem(t, r, 1)
	item = take(t, r, "original-upload-response")
	item = move(t, r, item, Update{State: "dispatching", Code: "upload_intent", Digest: hashParts("body"), Binding: "original-binding"})
	if !cleanup {
		return r, move(t, r, item, Update{State: "upload_unknown", Code: "upload_result_unknown"}), "available"
	}
	item = move(t, r, item, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
	item = move(t, r, item, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "original-cleanup-response", CleanupConfigVersion: 7, CleanupPolicyVersion: 9})
	return r, move(t, r, item, Update{State: "delete_unknown", Code: "delete_result_unknown"}), "accepted"
}

func recoverRejectedResponse(ctx context.Context, r *Repository, item Item, cleanup bool) (Item, error) {
	if cleanup {
		return r.RecoverCleanupRejection(ctx, item, "rejected", "management_forbidden")
	}
	return r.RecoverUploadRejection(ctx, item, "management_forbidden")
}

func TestKnownRejectedResponseRejectsIndeterminateOutcomes(t *testing.T) {
	for _, cleanup := range []bool{false, true} {
		t.Run(map[bool]string{false: "upload", true: "cleanup"}[cleanup], func(t *testing.T) {
			r, item, _ := unknownResponseFixture(t, cleanup)
			writes := 0
			r.writeFile = func(context.Context, string, []byte) error {
				writes++
				return io.ErrShortWrite
			}
			for _, reason := range []string{"upload_result_unknown", "delete_result_unknown", "delete_unknown", "local_commit_pending", "remote_accepted", "cleanup_accepted", "not_attempted", "unrecognized_error"} {
				_, err := r.RecoverUploadRejection(t.Context(), item, reason)
				if cleanup {
					_, err = r.RecoverCleanupRejection(t.Context(), item, "rejected", reason)
				}
				if !errors.Is(err, ErrInvalid) || writes != 0 {
					t.Fatal("an indeterminate reason published a rejection", reason, writes, err)
				}
			}
			if cleanup {
				for _, reason := range []string{"upload_result_unknown", "delete_result_unknown", "delete_unknown", "remote_accepted", "cleanup_accepted", "not_attempted"} {
					if _, err := r.RecoverCleanupRejection(t.Context(), item, "not_sent", reason); !errors.Is(err, ErrInvalid) || writes != 0 {
						t.Fatal("an indeterminate reason became an unsent deletion", reason, writes, err)
					}
				}
				for _, outcome := range []string{"unknown", "saved", "deleted", ""} {
					if _, err := r.RecoverCleanupRejection(t.Context(), item, outcome, "management_forbidden"); !errors.Is(err, ErrInvalid) || writes != 0 {
						t.Fatal("a different outcome became a rejection", outcome, writes, err)
					}
				}
			}
		})
	}
}

func TestKnownRejectedResponseRequiresOriginalSelectionAndIntent(t *testing.T) {
	for _, cleanup := range []bool{false, true} {
		t.Run(map[bool]string{false: "upload", true: "cleanup"}[cleanup], func(t *testing.T) {
			r, original, _ := unknownResponseFixture(t, cleanup)
			write := r.writeFile
			writes := 0
			r.writeFile = func(ctx context.Context, path string, data []byte) error {
				writes++
				return write(ctx, path, data)
			}
			for _, mismatch := range []struct {
				name string
				edit func(*Item)
			}{
				{"revision", func(i *Item) { i.Revision++ }},
				{"generation", func(i *Item) { i.Generation++ }},
				{"operation", func(i *Item) { i.OperationID = "other-upload" }},
				{"target", func(i *Item) { i.Target = "sub2api" }},
				{"instance", func(i *Item) { i.Instance = "https://another.example.invalid" }},
				{"config", func(i *Item) { i.ConfigVersion++ }},
				{"policy", func(i *Item) { i.PolicyVersion++ }},
				{"binding", func(i *Item) { i.Binding = "other-binding" }},
				{"digest", func(i *Item) { i.Digest = hashParts("another-body") }},
				{"remote", func(i *Item) { i.RemoteID = "other-record" }},
				{"cleanup_operation", func(i *Item) { i.CleanupOperationID = "other-cleanup" }},
				{"cleanup_config", func(i *Item) { i.CleanupConfigVersion++ }},
				{"cleanup_policy", func(i *Item) { i.CleanupPolicyVersion++ }},
				{"state", func(i *Item) { i.State = "quarantined" }},
			} {
				wrong := original
				mismatch.edit(&wrong)
				if _, err := recoverRejectedResponse(t.Context(), r, wrong, cleanup); !errors.Is(err, ErrConflict) || writes != 0 {
					t.Fatal("mismatched selection published a response", mismatch.name, writes, err)
				}
			}
			saved, err := r.load(t.Context(), original.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, mismatch := range []struct {
				name string
				edit func(*Event)
			}{
				{"generation", func(e *Event) { e.Generation++ }},
				{"operation", func(e *Event) { e.OperationID = "other-upload" }},
				{"target", func(e *Event) { e.Target = "sub2api" }},
				{"instance", func(e *Event) { e.Instance = "https://another.example.invalid" }},
				{"binding", func(e *Event) { e.Binding = "other-binding" }},
				{"digest", func(e *Event) { e.Digest = hashParts("another-body") }},
				{"missing_intent", func(e *Event) { e.State, e.Code = "claimed", "CLAIMED" }},
			} {
				wrong := saved
				wrong.Item.History = slices.Clone(saved.Item.History)
				mismatch.edit(&wrong.Item.History[len(wrong.Item.History)-2])
				if err := r.writeRecord(t.Context(), r.itemPath(original.ID), wrong); err != nil {
					t.Fatal(err)
				}
				writes = 0
				if _, err := recoverRejectedResponse(t.Context(), r, original, cleanup); !errors.Is(err, ErrConflict) || writes != 0 {
					t.Fatal("mismatched intent published a response", mismatch.name, writes, err)
				}
			}
		})
	}
}

func TestKnownRejectedResponsePreservesFirstDurableOutcome(t *testing.T) {
	for _, cleanup := range []bool{false, true} {
		t.Run(map[bool]string{false: "upload", true: "cleanup"}[cleanup], func(t *testing.T) {
			r, item, _ := unknownResponseFixture(t, cleanup)
			update := Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"}
			if cleanup {
				update = Update{State: "deleted", Code: "cleanup_accepted"}
			}
			if _, err := r.publishReceipt(t.Context(), item, update); err != nil {
				t.Fatal(err)
			}
			if _, err := recoverRejectedResponse(t.Context(), r, item, cleanup); !errors.Is(err, ErrConflict) {
				t.Fatal("a rejection replaced the saved success", err)
			}
			current, err := r.Get(t.Context(), item.ID)
			if err != nil || current.Revision != item.Revision {
				t.Fatal("conflicting response changed the item", current, err)
			}
			current, err = r.RecoverReceipt(t.Context(), item.ID, item.OperationID)
			if err != nil || current.State != update.State {
				t.Fatal("original success could not be recovered", current, err)
			}
		})
	}
}

func TestKnownRejectedResponseCannotUndoRemovalOrLaterClaim(t *testing.T) {
	for _, cleanup := range []bool{false, true} {
		for _, later := range []string{"removed", "claimed"} {
			t.Run(map[bool]string{false: "upload", true: "cleanup"}[cleanup]+"/"+later, func(t *testing.T) {
				r, item, _ := unknownResponseFixture(t, cleanup)
				if later == "removed" {
					changes, err := r.Remove(t.Context(), []Selection{{ID: item.ID, Revision: item.Revision}})
					if err != nil || len(changes) != 1 || changes[0].Code != "LOCAL_REMOVED" {
						t.Fatal(changes, err)
					}
				} else if _, err := r.ClaimSelected(t.Context(), "cpa", instance, 2, 3, "later-manual-upload", Selection{ID: item.ID, Revision: item.Revision}); err != nil {
					t.Fatal(err)
				}
				before, err := r.Get(t.Context(), item.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := recoverRejectedResponse(t.Context(), r, item, cleanup); !errors.Is(err, ErrConflict) {
					t.Fatal("old response applied to subsequent local state", err)
				}
				after, err := r.Get(t.Context(), item.ID)
				if err != nil || after.Revision != before.Revision || after.OperationID != before.OperationID || !after.RemovedAt.Equal(before.RemovedAt) {
					t.Fatal("old response changed subsequent local state", before, after, err)
				}
			})
		}
	}
}

func TestKnownRejectedResponseCompetingConfirmationHasOneOutcome(t *testing.T) {
	for _, cleanup := range []bool{false, true} {
		t.Run(map[bool]string{false: "upload", true: "cleanup"}[cleanup], func(t *testing.T) {
			r, item, rejectionState := unknownResponseFixture(t, cleanup)
			peer := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
			update := Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"}
			if cleanup {
				update = Update{State: "deleted", Code: "cleanup_accepted"}
			}
			var wg sync.WaitGroup
			start := make(chan struct{})
			results := make(chan error, 2)
			for _, reject := range []bool{false, true} {
				wg.Go(func() {
					<-start
					var err error
					if reject {
						_, err = recoverRejectedResponse(t.Context(), peer, item, cleanup)
					} else {
						_, err = r.Transition(t.Context(), item.ID, item.OperationID, update)
					}
					results <- err
				})
			}
			close(start)
			wg.Wait()
			close(results)
			completed := 0
			for err := range results {
				if err == nil {
					completed++
				} else if !errors.Is(err, ErrConflict) {
					t.Fatal(err)
				}
			}
			if completed != 1 {
				t.Fatal("competing results did not have exactly one winner", completed)
			}
			success, successErr := r.readOutcome(t.Context(), item.ID, item.event(item.ImportedAt, item.State, item.Code), update.State)
			rejected, rejectErr := r.readOutcome(t.Context(), item.ID, item.event(item.ImportedAt, item.State, item.Code), rejectionState)
			if (successErr == nil) == (rejectErr == nil) || successErr != nil && !errors.Is(successErr, ErrNotFound) || rejectErr != nil && !errors.Is(rejectErr, ErrNotFound) {
				t.Fatal("competing responses left contradictory durable receipts", success, rejected, successErr, rejectErr)
			}
			current, err := peer.Get(t.Context(), item.ID)
			want := update.State
			if rejectErr == nil {
				want = rejectionState
			}
			if err != nil || current.State != want {
				t.Fatal("projection disagreed with the first response", current, err)
			}
		})
	}
}

func TestKnownRejectedResponseSurvivesCommitFailuresAndRestart(t *testing.T) {
	for _, cleanup := range []bool{false, true} {
		for _, failure := range []string{"receipt_failed", "receipt_uncertain", "projection_failed", "projection_uncertain"} {
			t.Run(map[bool]string{false: "upload", true: "cleanup"}[cleanup]+"/"+failure, func(t *testing.T) {
				r, item, restoredState := unknownResponseFixture(t, cleanup)
				write := r.writeFile
				r.writeFile = func(ctx context.Context, path string, data []byte) error {
					selected := r.receiptPath(item, restoredState)
					if failure == "projection_failed" || failure == "projection_uncertain" {
						selected = r.itemPath(item.ID)
					}
					if path == selected {
						if failure == "receipt_failed" || failure == "projection_failed" {
							return io.ErrShortWrite
						}
						if err := write(ctx, path, data); err != nil {
							return err
						}
						return privatefile.ErrDurabilityUncertain
					}
					return write(ctx, path, data)
				}
				if _, err := recoverRejectedResponse(t.Context(), r, item, cleanup); err == nil {
					t.Fatal("failed local commit reported success")
				}
				reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
				current, err := reader.Get(t.Context(), item.ID)
				if err != nil {
					t.Fatal(err)
				}
				if failure == "receipt_failed" {
					if current.State != item.State || current.Revision != item.Revision {
						t.Fatal("failed receipt released the unknown operation", current)
					}
					current, err = recoverRejectedResponse(t.Context(), reader, current, cleanup)
				} else {
					if failure == "projection_failed" {
						update := Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"}
						if cleanup {
							update = Update{State: "deleted", Code: "cleanup_accepted"}
						}
						if _, err := reader.Transition(t.Context(), item.ID, item.OperationID, update); !errors.Is(err, ErrConflict) {
							t.Fatal("later success replaced a durable refusal", err)
						}
					}
					if cleanup {
						event, readErr := reader.ReadCleanupAttempt(t.Context(), item.ID, item.CleanupOperationID)
						if readErr != nil || event.State != restoredState || event.Code != "management_forbidden" {
							t.Fatal("durable cleanup refusal was hidden", event, readErr)
						}
					} else {
						attempt, readErr := reader.ReadUploadAttempt(t.Context(), item.ID, item.OperationID)
						if readErr != nil || attempt.Result.State != "upload_failed" || attempt.Result.Code != "management_forbidden" {
							t.Fatal("durable upload refusal was hidden", attempt, readErr)
						}
					}
					if current.State == item.State {
						current, err = reader.RecoverReceipt(t.Context(), item.ID, item.OperationID)
					}
				}
				if err != nil || current.State != restoredState || current.Code != "management_forbidden" {
					t.Fatal("restart could not settle the original response", current, err)
				}
				for range 2 {
					if _, err := recoverRejectedResponse(t.Context(), reader, item, cleanup); !errors.Is(err, ErrConflict) {
						t.Fatal("stale selection repeated a completed recovery", err)
					}
				}
				replayed, err := reader.Get(t.Context(), item.ID)
				if err != nil || replayed.Revision != current.Revision {
					t.Fatal("replayed recovery changed the completed projection", replayed, err)
				}
			})
		}
	}
}
