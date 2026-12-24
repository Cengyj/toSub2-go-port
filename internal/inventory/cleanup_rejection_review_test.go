package inventory

import (
	"context"
	"path/filepath"
	"testing"
)

func TestReadCleanupAttemptRetainsRejectionAfterRestoringUpload(t *testing.T) {
	for _, state := range []string{"accepted", "quota_pending", "verified"} {
		for _, later := range []string{"unchanged", "another_cleanup", "removed", "resubmitted"} {
			t.Run(state+"/"+later, func(t *testing.T) {
				r, _ := setup(t)
				i := importItem(t, r, 1)
				i = take(t, r, "upload-before-rejected-cleanup")
				i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Digest: hashParts("body"), Binding: "cleanup-binding"})
				i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
				if state != "accepted" {
					i = move(t, r, i, Update{State: state, Code: state})
				}
				uploadedAt := i.UploadedAt
				uploadOperation := i.OperationID
				i = move(t, r, i, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "rejected-cleanup", CleanupConfigVersion: 7, CleanupPolicyVersion: 9})
				i = move(t, r, i, Update{State: state, Code: "delete_rejected"})
				if i.CleanupOperationID != "" || !i.UploadedAt.Equal(uploadedAt) {
					t.Fatal("cleanup rejection changed the upload ownership")
				}
				at := i.History[len(i.History)-1].At
				switch later {
				case "another_cleanup":
					i = move(t, r, i, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "next-cleanup", CleanupConfigVersion: 8, CleanupPolicyVersion: 10})
					i = move(t, r, i, Update{State: "deleted", Code: "cleanup_accepted"})
				case "removed":
					changes, err := r.Remove(t.Context(), []Selection{{ID: i.ID, Revision: i.Revision}})
					if err != nil || len(changes) != 1 || changes[0].Code != "LOCAL_REMOVED" {
						t.Fatal(changes, err)
					}
					var errGet error
					i, errGet = r.Get(t.Context(), i.ID)
					if errGet != nil {
						t.Fatal(errGet)
					}
				case "resubmitted":
					var errClaim error
					i, errClaim = r.ClaimSelected(t.Context(), "cpa", instance, 2, 3, "later-upload", Selection{ID: i.ID, Revision: i.Revision})
					if errClaim != nil {
						t.Fatal(errClaim)
					}
					i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Digest: hashParts("another-body"), Binding: "another-binding"})
					i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "43"})
				}
				reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
				reader.writeFile = func(context.Context, string, []byte) error {
					t.Fatal("read-only lookup wrote a file")
					return nil
				}
				result, err := reader.ReadCleanupAttempt(t.Context(), i.ID, "rejected-cleanup")
				if err != nil || result.State != state || result.Code != "delete_rejected" || !result.At.Equal(at) ||
					result.CleanupOperationID != "rejected-cleanup" || result.CleanupConfigVersion != 7 || result.CleanupPolicyVersion != 9 ||
					result.Target != "cpa" || result.Instance != instance || result.RemoteID != "42" || result.OperationID != uploadOperation || result.Generation != 1 {
					t.Fatalf("known cleanup rejection was lost: %#v, %v", result, err)
				}
				current, err := reader.Get(t.Context(), i.ID)
				if err != nil || current.Revision != i.Revision || current.State != i.State || current.CleanupOperationID != i.CleanupOperationID {
					t.Fatal("historical query changed the current item", current.State, err)
				}
				upload, err := reader.ReadUploadAttempt(t.Context(), i.ID, uploadOperation)
				if err != nil || upload.Result.State != state || upload.Result.Code == "delete_rejected" {
					t.Fatal("cleanup rejection replaced the upload result", upload.Result, err)
				}
				if unknown, err := reader.ReadCleanupAttempt(t.Context(), i.ID, "unrelated-cleanup"); err != nil || unknown.State != "" {
					t.Fatal("an unrelated cleanup borrowed the rejection", unknown, err)
				}
			})
		}
	}
}

func TestReadCleanupAttemptDoesNotBorrowUnrelatedRestoration(t *testing.T) {
	for _, change := range []struct {
		name   string
		mutate func(*Event)
	}{
		{"another_operation", func(e *Event) { e.OperationID = "another-upload" }},
		{"another_generation", func(e *Event) { e.Generation++ }},
		{"another_target", func(e *Event) { e.Target = "sub2api" }},
		{"another_instance", func(e *Event) { e.Instance = "https://another.example.invalid" }},
		{"another_remote_record", func(e *Event) { e.RemoteID = "43" }},
		{"another_binding", func(e *Event) { e.Binding = "another-binding" }},
		{"another_cleanup", func(e *Event) { e.CleanupOperationID = "another-cleanup" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			r, _ := setup(t)
			i := importItem(t, r, 1)
			i = take(t, r, "upload-before-cleanup")
			i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Digest: hashParts("body"), Binding: "cleanup-binding"})
			i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
			i = move(t, r, i, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "original-cleanup", CleanupConfigVersion: 7, CleanupPolicyVersion: 9})
			i = move(t, r, i, Update{State: "accepted", Code: "delete_rejected"})
			rec, err := r.load(t.Context(), i.ID)
			if err != nil {
				t.Fatal(err)
			}
			change.mutate(&rec.Item.History[len(rec.Item.History)-1])
			if err := r.writeRecord(t.Context(), r.itemPath(i.ID), rec); err != nil {
				t.Fatal(err)
			}
			reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
			result, err := reader.ReadCleanupAttempt(t.Context(), i.ID, "original-cleanup")
			if err != nil || result.State != "deleting" || result.Code != "delete_intent" {
				t.Fatal("an unrelated restoration concluded the original deletion", result, err)
			}
		})
	}
}
