package inventory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

func TestLocalRemovalExcludesClaimInAnotherProcess(t *testing.T) {
	r, _ := setup(t)
	i := importItem(t, r, 41)
	enableItem(t, r, i)
	i, _ = r.Get(t.Context(), i.ID)
	locked, resume := make(chan struct{}), make(chan struct{})
	write := r.writeFile
	first := true
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if first && path == r.itemPath(i.ID) {
			first = false
			close(locked)
			<-resume
		}
		return write(ctx, path, data)
	}
	done := make(chan []Change, 1)
	go func() {
		changes, _ := r.Remove(t.Context(), []Selection{{ID: i.ID, Revision: i.Revision}})
		done <- changes
	}()
	<-locked
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestClaimProcessHelper$", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), "TOSUB2_INVENTORY_TEST_ROOT="+filepath.Dir(filepath.Dir(r.root)), "TOSUB2_INVENTORY_TEST_SELECTION="+i.ID)
	cmd.Stdin = bytes.NewReader([]byte("1"))
	output, err := cmd.CombinedOutput()
	close(resume)
	changes := <-done
	if err != nil || !bytes.Contains(output, []byte("CHILD_BUSY")) || len(changes) != 1 || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatalf("cross-process claim not fenced: %s %v %#v", output, err, changes)
	}
}

func removeItem(t *testing.T, r *Repository, i Item) Change {
	t.Helper()
	changes, err := r.Remove(t.Context(), []Selection{{ID: i.ID, Revision: i.Revision}})
	if err != nil || len(changes) != 1 {
		t.Fatalf("remove: %v %#v", err, changes)
	}
	return changes[0]
}

func TestLocalRemovalReadbackConfirmsFinalDirectoryEntry(t *testing.T) {
	r, p := setup(t)
	i := importItem(t, r, 91)
	write := r.writeFile
	writes := 0
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if err := write(ctx, path, data); err != nil {
			return err
		}
		if path == r.itemPath(i.ID) {
			writes++
			if writes == 2 {
				return privatefile.ErrDurabilityUncertain
			}
		}
		return nil
	}
	if got := removeItem(t, r, i); got.Code != ErrUncertain.Error() {
		t.Fatal("final uncertain commit reported success", got.Code)
	}
	restarted := New(filepath.Dir(filepath.Dir(r.root)), p)
	syncDirectory := restarted.syncDirectory
	restarted.syncDirectory = func(string) error { return io.ErrClosedPipe }
	if _, err := restarted.Get(t.Context(), i.ID); !errors.Is(err, ErrUncertain) {
		t.Fatal("unconfirmed final entry was reported as deleted", err)
	}
	restarted.syncDirectory = syncDirectory
	current, err := restarted.Get(t.Context(), i.ID)
	if err != nil || current.RemovedAt.IsZero() {
		t.Fatal("local readback could not settle deletion", err)
	}
}

func TestLocalRemovalPurgesMaterialPreservesReceiptAndAllowsExplicitUnusedReimport(t *testing.T) {
	r, p := setup(t)
	i := importItem(t, r, 1)
	enableItem(t, r, i)
	i, _ = r.Get(t.Context(), i.ID)
	opens := p.openCalls.Load()
	change := removeItem(t, r, i)
	if change.Code != "LOCAL_REMOVED" || p.openCalls.Load() != opens {
		t.Fatal("local removal failed or decrypted token", change)
	}
	if _, err := os.Stat(r.materialPath(i.ID, 1)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("private material remains", err)
	}
	restarted := New(filepath.Dir(filepath.Dir(r.root)), p)
	tombstone, err := restarted.Get(t.Context(), i.ID)
	if err != nil || tombstone.RemovedAt.IsZero() || len(tombstone.History) <= len(i.History) {
		t.Fatal("missing durable tombstone", err)
	}
	page, err := restarted.List(t.Context(), Query{})
	if err != nil || page.Total != 0 || len(page.Counts) != 0 {
		t.Fatal("removed entry remained in inventory", page, err)
	}
	if _, err = restarted.Claim(t.Context(), "cpa", instance, 1, 1, "after-remove"); !errors.Is(err, ErrEmpty) {
		t.Fatal("removed grant claimed", err)
	}
	if _, err = restarted.Download(t.Context(), i.ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatal("removed grant exported", err)
	}
	if retry := removeItem(t, restarted, i); retry.Code != "LOCAL_REMOVED" {
		t.Fatal("response-lost removal was not idempotent", retry)
	}
	batch, err := restarted.Batch(t.Context(), "batch-1")
	if err != nil || batch.Results[0].Status != "saved" {
		t.Fatal("import receipt removed", err)
	}
	batch, err = restarted.Import(t.Context(), "explicit-reimport", []File{wrapped(account(1))})
	if err != nil || batch.Results[0].Status != "saved" {
		t.Fatal("unused grant could not be explicitly reimported", batch, err)
	}
	restored, err := restarted.Get(t.Context(), i.ID)
	if err != nil || restored.State != "available" || !restored.RemovedAt.IsZero() || !restored.RemovalRequestedAt.IsZero() || restored.EnabledAt.IsZero() {
		t.Fatal("reimport did not restore automatic eligibility", err, restored.State)
	}
	if claimed, err := restarted.Claim(t.Context(), "cpa", instance, 1, 1, "after-reimport"); err != nil || claimed.ID != i.ID {
		t.Fatal("reimport could not be claimed", err)
	}
}

func TestLocalRemovalAndReimportPreserveRemoteEvidence(t *testing.T) {
	r, _ := setup(t)
	i := importItem(t, r, 2)
	enableItem(t, r, i)
	i = take(t, r, "used-upload")
	i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Binding: "removal-binding", Digest: hashParts("dispatch")})
	i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
	if change := removeItem(t, r, i); change.Code != "LOCAL_REMOVED" {
		t.Fatal(change)
	}
	tombstone, err := r.Get(t.Context(), i.ID)
	if err != nil || tombstone.Binding != i.Binding || tombstone.RemoteID != "42" || tombstone.OperationID != i.OperationID || tombstone.State != "accepted" {
		t.Fatal("ownership was erased", err)
	}
	if _, err = os.Stat(r.receiptPath(i, "accepted")); err != nil {
		t.Fatal("upload receipt removed", err)
	}
	if owned, err := r.Owned(t.Context(), i.Email, "cpa", instance, "42"); err != nil || !owned {
		t.Fatal("legacy sender lost ownership fence", owned, err)
	}
	batch, err := r.Import(t.Context(), "used-reimport", []File{wrapped(account(2)), {Data: raw(native(2))}})
	if err != nil || len(batch.Results) != 2 {
		t.Fatal(err)
	}
	if batch.Results[0].Status != "saved" || batch.Results[1].Status != "duplicate" {
		t.Fatal(batch.Results)
	}
	restored, err := r.Get(t.Context(), i.ID)
	if err != nil || restored.State != "accepted" || restored.Binding != i.Binding || restored.RemoteID != "42" || !restored.Actions.RepeatUpload || !restored.RemovedAt.IsZero() {
		t.Fatal("lost binding after restoring material", restored, err)
	}
	if _, err = r.Download(t.Context(), i.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Claim(t.Context(), "cpa", instance, 1, 1, "auto"); !errors.Is(err, ErrEmpty) {
		t.Fatal("reimport enabled automatic upload", err)
	}
}

func TestReimportKeepsRejectedRefreshOutOfReplenishment(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	item := importItem(t, r, 15)
	item = take(t, r, "expired-refresh")
	item = move(t, r, item, Update{State: "refreshing", Code: "refresh_intent"})
	item = move(t, r, item, Update{State: "needs_update", Code: "refresh_rejected"})
	if removed := removeItem(t, r, item); removed.Code != "LOCAL_REMOVED" {
		t.Fatal(removed)
	}
	r = New(filepath.Dir(filepath.Dir(r.root)), protector)
	batch, err := r.Import(ctx, "restore-rejected-refresh", []File{wrapped(account(15))})
	if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" || batch.Results[0].Code != "refresh_rejected" {
		t.Fatal(batch, err)
	}
	item, err = r.Get(ctx, item.ID)
	if err != nil || item.CanPlan("cpa", true, r.clock()) {
		t.Fatal("reimport made the same rejected refresh token eligible", item.Code, err)
	}
	if _, err = r.Claim(ctx, "cpa", instance, 1, 1, "next-refresh", true); !errors.Is(err, ErrEmpty) {
		t.Fatal("a rejected refresh token was reissued", err)
	}
}

func TestLocalRemovalDistinguishesLiveTasksFromSettledUnknownAndStaleSelection(t *testing.T) {
	for _, state := range []string{"claimed", "save_pending", "refreshing", "refresh_unknown", "refresh_save_pending", "dispatching", "upload_unknown", "deleting", "delete_unknown"} {
		t.Run(state, func(t *testing.T) {
			r, _ := setup(t)
			i := importItem(t, r, 1)
			rec, _ := r.load(t.Context(), i.ID)
			i, err := r.save(t.Context(), rec, state, "synthetic_pending")
			if err != nil {
				t.Fatal(err)
			}
			change := removeItem(t, r, i)
			switch state {
			case "claimed", "refreshing", "dispatching", "deleting":
				if change.Code != "REMOVAL_BUSY" {
					t.Fatal("live task removed", change)
				}
				if _, err = os.Stat(r.materialPath(i.ID, 1)); err != nil {
					t.Fatal("live material removed", err)
				}
			default:
				if change.Code != "LOCAL_REMOVED" {
					t.Fatal("inactive local material could not be removed", change)
				}
				if _, err = os.Stat(r.materialPath(i.ID, 1)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("removed material still present", err)
				}
			}
		})
	}
	r, _ := setup(t)
	i := importItem(t, r, 1)
	changed, err := r.Activate(t.Context(), []Selection{{ID: i.ID, Revision: i.Revision}}, false)
	if err != nil || changed[0].State != "paused" {
		t.Fatal(changed, err)
	}
	if got := removeItem(t, r, i); got.Code != "REVISION_CONFLICT" {
		t.Fatal("stale selection removed", got)
	}
	current, _ := r.Get(t.Context(), i.ID)
	unlock, _ := r.lock("item/" + i.ID)
	if got := removeItem(t, r, current); got.Code != ErrConflict.Error() {
		t.Fatal("concurrent claimant was ignored", got)
	}
	_ = unlock()
}

func TestLocalRemovalResumesDurabilityFailuresWithoutRevivingMaterial(t *testing.T) {
	for _, stage := range []string{"intent_write", "material_remove", "final_write"} {
		t.Run(stage, func(t *testing.T) {
			r, p := setup(t)
			i := importItem(t, r, 1)
			enableItem(t, r, i)
			i, _ = r.Get(t.Context(), i.ID)
			writes := 0
			write, remove := r.writeFile, r.removeFile
			r.writeFile = func(ctx context.Context, path string, raw []byte) error {
				if path == r.itemPath(i.ID) {
					writes++
					if stage == "intent_write" && writes == 1 || stage == "final_write" && writes == 2 {
						return io.ErrShortWrite
					}
				}
				return write(ctx, path, raw)
			}
			r.removeFile = func(ctx context.Context, path string) error {
				if stage == "material_remove" {
					if err := remove(ctx, path); err != nil {
						return err
					}
					return privatefile.ErrDurabilityUncertain
				}
				return remove(ctx, path)
			}
			if change := removeItem(t, r, i); change.Code == "LOCAL_REMOVED" {
				t.Fatal("uncertain removal reported success", change)
			}
			restarted := New(filepath.Dir(filepath.Dir(r.root)), p)
			current, err := restarted.Get(t.Context(), i.ID)
			if err != nil {
				t.Fatal(err)
			}
			if stage == "intent_write" {
				if _, err = os.Stat(r.materialPath(i.ID, 1)); err != nil || !current.RemovalRequestedAt.IsZero() {
					t.Fatal("write-before-failure altered material", err)
				}
			} else {
				if _, err = restarted.Claim(t.Context(), "cpa", instance, 1, 1, "after-crash"); !errors.Is(err, ErrEmpty) {
					t.Fatal("pending removal claimed after restart", err)
				}
			}
			if change := removeItem(t, restarted, current); change.Code != "LOCAL_REMOVED" {
				t.Fatal("local removal did not recover", change)
			}
		})
	}
}

func TestInterruptedReimportKeepsRestoredMaterialVisibleForRemoval(t *testing.T) {
	for _, state := range []string{"available", "pending", "paused", "accepted"} {
		t.Run(state, func(t *testing.T) {
			r, p := setup(t)
			ctx := t.Context()
			i := importItem(t, r, 16)
			switch state {
			case "pending":
				i = writeLegacyPendingItem(t, r, i)
			case "paused":
				changes, err := r.Activate(ctx, []Selection{{ID: i.ID, Revision: i.Revision}}, false)
				if err != nil || changes[0].State != "paused" {
					t.Fatal(changes, err)
				}
				i.Revision = changes[0].Revision
			case "accepted":
				i, _ = r.ClaimSelected(ctx, "sub2api", instance, 1, 0, "submitted", Selection{ID: i.ID, Revision: i.Revision})
				i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Binding: "first", Digest: hashParts("first")})
				i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
			}
			if c := removeItem(t, r, i); c.Code != "LOCAL_REMOVED" {
				t.Fatal(c)
			}
			write := r.writeFile
			r.writeFile = func(ctx context.Context, path string, data []byte) error {
				if path == r.itemPath(i.ID) {
					var rec record
					if json.Unmarshal(data, &rec) == nil && rec.Item.State == state {
						return io.ErrShortWrite
					}
				}
				return write(ctx, path, data)
			}
			b, err := r.Import(ctx, "restore", []File{wrapped(account(16))})
			if err != nil || b.Results[0].Status != "save_pending" {
				t.Fatal(b, err)
			}
			restart := New(filepath.Dir(filepath.Dir(r.root)), p)
			page, err := restart.List(ctx, Query{})
			if err != nil || len(page.Items) != 1 || page.Items[0].State != "save_pending" {
				t.Fatal("unpublished restored material is hidden from deletion", page, err)
			}
			if c := removeItem(t, restart, page.Items[0]); c.Code != "LOCAL_REMOVED" {
				t.Fatal(c)
			}
			if _, err = os.Stat(r.materialPath(i.ID, 1)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("restored private material remains after deletion", err)
			}
			b, err = restart.Import(ctx, "restore-again", []File{wrapped(account(16))})
			if err != nil || b.Results[0].Status != "saved" {
				t.Fatal(b, err)
			}
			restored, err := restart.Get(ctx, i.ID)
			if err != nil || restored.State != state || restored.RemoteID != i.RemoteID {
				t.Fatal("interrupted reimport lost original remote state", restored, err)
			}
		})
	}
}

func TestRestorePreservesUnpublishedImportReceiptAcrossBatches(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	file := wrapped(account(64))
	item := importItem(t, r, 64)
	// The per-item commits reached disk before the batch published its
	// final receipt. Only the initial reservation survived the interruption.
	old, err := r.readBatch(ctx, item.BatchID)
	if err != nil {
		t.Fatal(err)
	}
	old.Batch.Results[0].Status, old.Batch.Results[0].Code = "save_pending", "SAVE_UNCONFIRMED"
	if err := r.writeRecord(ctx, r.batchPath(item.BatchID), old); err != nil {
		t.Fatal(err)
	}
	// A schema-1 reservation created before batch ordinals were kept in
	// history must remain identifiable across an interrupted upgrade.
	record, err := r.load(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	for n := range record.Item.History {
		e := &record.Item.History[n]
		e.BatchID, e.FileIndex, e.ItemIndex = "", 0, 0
	}
	if err := r.writeRecord(ctx, r.itemPath(item.ID), record); err != nil {
		t.Fatal(err)
	}
	if change := removeItem(t, r, item); change.Code != "LOCAL_REMOVED" {
		t.Fatal(change)
	}
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, raw []byte) error {
		if err := write(ctx, path, raw); err != nil {
			return err
		}
		if path == r.itemPath(item.ID) {
			// Directory flush lost after replacing the item with the new
			// reservation. Its historical ordinal and new owner moved together.
			return privatefile.ErrDurabilityUncertain
		}
		return nil
	}
	files := []File{file}
	b, err := r.Import(ctx, "new-material-copy", files)
	if err != nil || b.Results[0].Status != "save_pending" {
		t.Fatal(b, err)
	}
	reopened := New(filepath.Dir(filepath.Dir(r.root)), protector)
	for range 2 {
		b, err = reopened.Import(ctx, "new-material-copy", files)
		if err != nil || b.Results[0].Status != "saved" {
			t.Fatal(b, err)
		}
	}
	reads := protector.openCalls.Load()
	receipt, err := reopened.Batch(ctx, item.BatchID)
	if err != nil || receipt.Results[0].Status != "saved" || receipt.Results[0].Code != "SAVED_AVAILABLE" {
		t.Fatal("original settlement was overwritten by reimport", receipt, err)
	}
	if replay, err := reopened.Import(ctx, item.BatchID, []File{file}); err != nil || replay.Results[0] != receipt.Results[0] {
		t.Fatal(replay, err)
	}
	if reads != protector.openCalls.Load() {
		t.Fatal("receipt recovery opened material")
	}
}

func TestRemovedDuplicateCannotBeRestoredByUnpublishedBatch(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	files := []File{wrapped(account(65), account(65))}
	const batchID = "lost-duplicate-batch"
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if path == r.batchPath(batchID) {
			var b batchRecord
			if err := json.Unmarshal(data, &b); err != nil {
				return err
			}
			if b.Batch.Status == "complete" {
				return io.ErrShortWrite
			}
		}
		return write(ctx, path, data)
	}
	if _, err := r.Import(ctx, batchID, files); err == nil {
		t.Fatal("final batch write was not interrupted")
	}
	page, err := r.List(ctx, Query{})
	if err != nil || page.Total != 1 || removeItem(t, r, page.Items[0]).Code != "LOCAL_REMOVED" {
		t.Fatal("unable to delete imported item", err)
	}
	reopened := New(filepath.Dir(filepath.Dir(r.root)), protector)
	lookup, err := reopened.Batch(ctx, batchID)
	if err != nil || lookup.Results[0].Status != "saved" || lookup.Results[1].Code != "LOCAL_REMOVED" {
		t.Fatal("original receipt did not distinguish the unfinished duplicate", lookup, err)
	}
	batch, err := reopened.Import(ctx, batchID, files)
	if err != nil || batch.Results[0].Status != "saved" || batch.Results[1].Code != "LOCAL_REMOVED" {
		t.Fatal("original batch replay ignored the subsequent removal", batch, err)
	}
	if _, err := reopened.Download(ctx, page.Items[0].ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatal("old duplicate restored deleted material", err)
	}
	if newBatch, err := reopened.Import(ctx, "explicit-new-import", files); err != nil || newBatch.Results[0].Status != "saved" || newBatch.Results[1].Status != "duplicate" {
		t.Fatal(newBatch, err)
	}
}

func TestAdmittedRestoreChecksOriginalTombstoneRevisionAfterRestart(t *testing.T) {
	for _, changed := range []bool{false, true} {
		name := "same-removal"
		if changed {
			name = "later-removal"
		}
		t.Run(name, func(t *testing.T) {
			r, p := setup(t)
			ctx := t.Context()
			i := importItem(t, r, 65)
			if c := removeItem(t, r, i); c.Code != "LOCAL_REMOVED" {
				t.Fatal(c)
			}
			// Interrupt the restore after its batch has been admitted but
			// before the item can publish the new material reservation.
			write := r.writeFile
			r.writeFile = func(ctx context.Context, path string, data []byte) error {
				if path == r.itemPath(i.ID) {
					return io.ErrClosedPipe
				}
				return write(ctx, path, data)
			}
			files := []File{wrapped(account(65))}
			b, err := r.Import(ctx, "admitted-restore", files)
			if err != nil || b.Results[0].Status != "save_pending" {
				t.Fatal(b, err)
			}
			r = New(filepath.Dir(filepath.Dir(r.root)), p)
			if changed {
				b, err = r.Import(ctx, "other-restore", files)
				if err != nil || b.Results[0].Status != "saved" {
					t.Fatal(b, err)
				}
				i, err = r.Get(ctx, i.ID)
				if err != nil || removeItem(t, r, i).Code != "LOCAL_REMOVED" {
					t.Fatal("second deletion", err)
				}
			}
			for range 2 {
				b, err = r.Import(ctx, "admitted-restore", files)
				if err != nil || changed && b.Results[0].Code != "LOCAL_REMOVED" || !changed && b.Results[0].Status != "saved" {
					t.Fatal(b, err)
				}
			}
			_, err = r.Download(ctx, i.ID, true)
			if changed && !errors.Is(err, ErrNotFound) || !changed && err != nil {
				t.Fatal("restore did not respect the recorded tombstone", err)
			}
		})
	}
}
