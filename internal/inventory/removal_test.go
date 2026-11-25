package inventory

import (
	"bytes"
	"context"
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
	if _, err = restarted.Export(t.Context(), i.ID, i.Generation); !errors.Is(err, ErrNotFound) {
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
	if err != nil || restored.State != "pending" || !restored.RemovedAt.IsZero() || !restored.RemovalRequestedAt.IsZero() || !restored.EnabledAt.IsZero() {
		t.Fatal("reimport resumed automatic eligibility", err, restored.State)
	}
	if _, err = restarted.Claim(t.Context(), "cpa", instance, 1, 1, "after-reimport"); !errors.Is(err, ErrEmpty) {
		t.Fatal("reimport silently activated", err)
	}
}

func TestLocalRemovalPreservesUsedOwnershipAndNeverRevivesGrant(t *testing.T) {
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
	for _, result := range batch.Results {
		if result.Status != "duplicate" || result.Code != "REMOVED_GRANT_RETAINED" {
			t.Fatal("used identity revived", result)
		}
	}
	if _, err = r.Transition(t.Context(), i.ID, i.OperationID, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "removed-cleanup", CleanupConfigVersion: 1, CleanupPolicyVersion: 1}); !errors.Is(err, ErrConflict) {
		t.Fatal("removed resource entered a new remote operation", err)
	}
}

func TestLocalRemovalRejectsUnresolvedOperationsAndStaleSelection(t *testing.T) {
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
			if change.Code != "REMOVAL_BUSY" && change.Code != "REMOVAL_RECOVERY_REQUIRED" {
				t.Fatal("unresolved operation removed", change)
			}
			if _, err = os.Stat(r.materialPath(i.ID, 1)); err != nil {
				t.Fatal("recovery material removed", err)
			}
		})
	}
	r, _ := setup(t)
	i := importItem(t, r, 1)
	enableItem(t, r, i)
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
