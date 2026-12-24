package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"testing"
)

func replacementFile(n int, suffix string) File {
	doc := native(n)
	doc["access_token"] = "synthetic-new-access-" + suffix
	doc["refresh_token"] = "synthetic-new-refresh-" + suffix
	return File{Name: "new-login.json", Data: raw(doc)}
}

func TestReimportNewLoginAfterLocalRemoval(t *testing.T) {
	for _, state := range []string{"available", "quota_pending", "needs_update", "paused"} {
		t.Run(state, func(t *testing.T) {
			r, p := setup(t)
			ctx := t.Context()
			old := importItem(t, r, 11)
			switch state {
			case "quota_pending":
				old = take(t, r, "old-upload")
				old = move(t, r, old, Update{State: "dispatching", Code: "upload_intent", Binding: "old-binding", Digest: hashParts("old")})
				old = move(t, r, old, Update{State: "accepted", Code: "remote_accepted", RemoteID: "old-file"})
				old = move(t, r, old, Update{State: "quota_pending", Code: "remote_quota_pending"})
			case "needs_update":
				old = take(t, r, "old-refresh")
				old = move(t, r, old, Update{State: "refreshing", Code: "refresh_intent"})
				old = move(t, r, old, Update{State: "needs_update", Code: "refresh_rejected"})
			case "paused":
				if _, err := r.Activate(ctx, []Selection{{ID: old.ID, Revision: old.Revision}}, false); err != nil {
					t.Fatal(err)
				}
				old, _ = r.Get(ctx, old.ID)
			}
			file := replacementFile(11, "first")
			if b, err := r.Import(ctx, "before-removal", []File{file}); err != nil || b.Results[0].Status != "conflict" {
				t.Fatal("overwrote a live entry", b, err)
			}
			removed := removeItem(t, r, old)
			if removed.Code != "LOCAL_REMOVED" {
				t.Fatal(removed)
			}
			r = New(filepath.Dir(filepath.Dir(r.root)), p)
			b, err := r.Import(ctx, "new-login", []File{file, file})
			if err != nil || b.Status != "complete" || b.Results[0].Status != "saved" || b.Results[1].Status != "duplicate" {
				t.Fatal("new login was not saved exactly once", b, err)
			}
			page, err := r.List(ctx, Query{})
			if err != nil || page.Total != 1 || page.Items[0].ID != old.ID {
				t.Fatal("unexpected inventory after reimport", page.Total, err)
			}
			current, err := r.Get(ctx, old.ID)
			if err != nil || current.Generation != old.Generation+1 || current.Revision <= removed.Revision ||
				current.BatchID != b.ID || current.Source != "cpa" || current.RemoteID != "" || current.Binding != "" ||
				current.OperationID != "" || !current.UploadedAt.IsZero() || !current.RemovalRequestedAt.IsZero() ||
				current.CanPlan("cpa", true, r.clock()) || !current.Actions.Download {
				t.Fatal("old projection leaked into replacement", current.State, current.Generation, err)
			}
			if state == "quota_pending" {
				if current.State != "local_only" || current.Actions.Activate || current.Actions.Upload ||
					current.UploadAttempt("old-upload").Result.RemoteID != "old-file" {
					t.Fatal("replacement lost the old delivery history or re-enabled automatic use")
				}
				if owned, err := r.Owned(ctx, old.Email, old.Target, old.Instance, "old-file"); err != nil || !owned {
					t.Fatal("replacement erased historical ownership", err)
				}
			}
			if state == "paused" && current.State != "paused" {
				t.Fatal("replacement discarded user's pause")
			}
			m, err := r.Material(ctx, current.ID, current.Generation)
			if err != nil || !compactEqual(m.Source, file.Data) {
				t.Fatal("replacement did not preserve the newly imported source", err)
			}
			if prior, err := r.Batch(ctx, old.BatchID); err != nil || prior.Results[0].Status != "saved" {
				t.Fatal("original receipt lost", err)
			}
			if stale := removeItem(t, r, old); stale.Code != "REVISION_CONFLICT" {
				t.Fatal("a delayed removal affected the new credential", stale)
			}
			if removeItem(t, r, current).Code != "LOCAL_REMOVED" {
				t.Fatal("could not remove replacement")
			}
			if replay, err := r.Import(ctx, "new-login", []File{file, file}); err != nil || replay.Status != "complete" {
				t.Fatal("lost settled batch", err)
			}
			if oldCopy, err := r.Import(ctx, "old-copy", []File{wrapped(account(11))}); err != nil || oldCopy.Results[0].Status != "conflict" {
				t.Fatal("previously removed generation was accepted over a newer one", err)
			}
			if page, err := r.List(ctx, Query{}); err != nil || page.Total != 0 {
				t.Fatal("replay resurrected deleted material", err)
			}
		})
	}
}

func TestNewLoginCannotReplayAcrossAnotherRemoval(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	old := importItem(t, r, 14)
	removeItem(t, r, old)
	release, err := r.lock("item/" + old.ID)
	if err != nil {
		t.Fatal(err)
	}
	first := []File{replacementFile(14, "original-request")}
	b, err := r.Import(ctx, "waiting", first)
	release()
	if err != nil || b.Results[0].Code != "CONCURRENT_OPERATION" {
		t.Fatal("could not stage waiting batch", b, err)
	}
	other, err := r.Import(ctx, "other-request", []File{replacementFile(14, "other")})
	if err != nil || other.Results[0].Status != "saved" {
		t.Fatal("other request did not commit", other, err)
	}
	current, err := r.Get(ctx, old.ID)
	if err != nil || removeItem(t, r, current).Code != "LOCAL_REMOVED" {
		t.Fatal("could not remove second generation", err)
	}
	r = New(filepath.Dir(filepath.Dir(r.root)), p)
	b, err = r.Import(ctx, "waiting", first)
	if err != nil || b.Results[0].Code != "LOCAL_REMOVED" {
		t.Fatal("old batch replaced a later deletion", b, err)
	}
}

func TestRemovingInterruptedReplacementDoesNotInheritOldRemoteState(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	importItem(t, r, 15)
	old := take(t, r, "previous-use")
	old = move(t, r, old, Update{State: "dispatching", Code: "upload_intent", Binding: "prior", Digest: hashParts("prior")})
	old = move(t, r, old, Update{State: "upload_unknown", Code: "response_lost"})
	removeItem(t, r, old)
	p.failSealAt.Store(p.sealCalls.Load() + 1)
	files := []File{replacementFile(15, "interrupted")}
	b, err := r.Import(ctx, "failed-seal", files)
	if err != nil || b.Results[0].Status != "save_pending" {
		t.Fatal("missing interrupted replacement", b, err)
	}
	pending, err := r.Get(ctx, old.ID)
	if err != nil || removeItem(t, r, pending).Code != "LOCAL_REMOVED" {
		t.Fatal("could not discard interrupted replacement", err)
	}
	r = New(filepath.Dir(filepath.Dir(r.root)), p)
	b, err = r.Import(ctx, "explicit-retry", files)
	if err != nil || b.Results[0].Status != "saved" {
		t.Fatal("new batch could not restore the replacement", b, err)
	}
	current, err := r.Get(ctx, old.ID)
	if err != nil || current.State != "local_only" || current.OperationID != "" ||
		current.UploadAttempt("previous-use").Result.State != "upload_unknown" {
		t.Fatal("replacement lost or inherited an unresolved delivery", current.State, err)
	}
}

func TestNewLoginRequiresMatchingIdentityAndUnusedMaterial(t *testing.T) {
	r, _ := setup(t)
	old := importItem(t, r, 12)
	removeItem(t, r, old)
	for _, key := range []string{"access_token", "refresh_token", "email", "chatgpt_user_id"} {
		doc := native(12)
		doc["client_id"] = old.ClientID
		doc["access_token"], doc["refresh_token"] = "new-access", "new-refresh"
		switch key {
		case "email":
			delete(doc, "id_token")
			doc["chatgpt_user_id"], doc["email"] = old.UserID, "another@example.invalid"
		case "chatgpt_user_id":
			delete(doc, "id_token")
			doc[key] = "another-user"
		default:
			doc[key] = native(12)[key]
		}
		b, err := r.Import(t.Context(), "mismatch-"+key, []File{{Data: raw(doc)}})
		if err != nil || b.Results[0].Status != "conflict" {
			t.Fatal("unexpected replacement", key, b, err)
		}
	}
}

func TestNewLoginRecoveryAfterInterruptedCommit(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	old := importItem(t, r, 13)
	removeItem(t, r, old)
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		var rec record
		if path == r.itemPath(old.ID) && json.Unmarshal(data, &rec) == nil && rec.Item.State != "save_pending" {
			return io.ErrShortWrite
		}
		return write(ctx, path, data)
	}
	file := replacementFile(13, "recovery")
	b, err := r.Import(ctx, "interrupted", []File{file})
	if err != nil || b.Results[0].Status != "save_pending" {
		t.Fatal("interruption was not recoverable", b, err)
	}
	r = New(filepath.Dir(filepath.Dir(r.root)), p)
	i, err := r.Get(ctx, old.ID)
	if err != nil || i.State != "save_pending" || i.Generation != 2 {
		t.Fatal("missing replacement reservation", err)
	}
	if _, err := r.ConfirmImport(ctx, i.ID, old.Revision); !errors.Is(err, ErrConflict) {
		t.Fatal("stale revision confirmed a different grant", err)
	}
	if _, err := r.ConfirmImport(ctx, i.ID, i.Revision); err != nil {
		t.Fatal(err)
	}
	if recovered, err := r.Batch(ctx, b.ID); err != nil || recovered.Results[0].Status != "saved" {
		t.Fatal("lost replacement receipt", recovered, err)
	}
}
