package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
)

func TestScopedImportUsesTargetLeaseAndOnlyBlocksLiveOrUncertainBindings(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	reopened := New(filepath.Dir(filepath.Dir(r.root)), protector)
	release, err := r.LockSub2Target()
	if err != nil {
		t.Fatal(err)
	}
	if other, err := reopened.LockSub2Target(); !errors.Is(err, ErrConflict) {
		if other != nil {
			_ = other()
		}
		t.Fatalf("separate repository acquired occupied target: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	assertConflict := func(instance, workspace, user string, want bool) {
		t.Helper()
		got, err := reopened.HasScopedImportConflict(ctx, instance, workspace, user)
		if got != want || err != nil {
			t.Fatalf("import conflict for %q/%q = %v, want %v: %v", workspace, user, got, want, err)
		}
	}
	for _, rejected := range []bool{true, false} {
		n := 1
		if !rejected {
			n = 2
		}
		i := importItem(t, r, n)
		enableItem(t, r, i)
		i, err = r.Claim(ctx, "sub2api", instance, 1, 1, "scoped-test-upload")
		if err != nil {
			t.Fatal(err)
		}
		assertConflict(instance, i.Workspace, i.UserID, false)
		i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Binding: "bound", Digest: hashParts("body")})
		assertConflict(instance, i.Workspace, i.UserID, true)
		assertConflict(instance, i.Workspace, "", true)
		assertConflict(instance, i.Workspace, "another-member", false)
		assertConflict(instance, "another-workspace", i.UserID, false)
		assertConflict("https://other.example.invalid", i.Workspace, i.UserID, false)
		if rejected {
			move(t, r, i, Update{State: "quarantined", Code: "upload_rejected"})
			assertConflict(instance, i.Workspace, i.UserID, false)
			continue
		}
		i = move(t, r, i, Update{State: "upload_unknown", Code: "response_lost"})
		assertConflict(instance, i.Workspace, i.UserID, true)
		assertConflict(instance, i.Workspace, "another-member", false)
		i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
		assertConflict(instance, i.Workspace, i.UserID, true)
		i = move(t, r, i, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "cleanup", CleanupConfigVersion: 1, CleanupPolicyVersion: 1})
		move(t, r, i, Update{State: "deleted", Code: "absence_confirmed"})
		assertConflict(instance, i.Workspace, i.UserID, false)
	}
}

func TestImportChecksEarlierTransfersAndConsumedRefresh(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	a := account(1)
	if err := startUnknownLegacyUpload(ctx, r, a); err != nil {
		t.Fatal(err)
	}
	historical := account(2)
	access := historical["credentials"].(map[string]any)["access_token"]
	if err := startUnknownLegacyUpload(ctx, r, map[string]any{"credentials": map[string]any{"access_token": access}}); err != nil {
		t.Fatal(err)
	}
	rotated := account(1)
	c := rotated["credentials"].(map[string]any)
	c["access_token"], c["refresh_token"] = "rotated-access", "rotated-refresh"
	refreshed := account(3)
	c = refreshed["credentials"].(map[string]any)
	finish, err := r.StartLegacyRefresh(ctx, c["email"].(string), c["refresh_token"].(string), refreshed, "prior-refresh")
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(LegacyRefreshUnknown); err != nil {
		t.Fatal(err)
	}
	newer := account(3)
	newer["credentials"].(map[string]any)["refresh_token"] = "new-generation"
	if err := r.CheckLegacyUpload(ctx, account(4)); err != nil {
		t.Fatal(err)
	}
	otherProcess := New(filepath.Dir(filepath.Dir(r.root)), p)
	b, err := otherProcess.Import(ctx, "after-transfer", []File{wrapped(rotated, historical, refreshed, newer, account(4)), {Data: raw(native(1))}})
	if err != nil || b.Status != "partial" || len(b.Results) != 6 {
		t.Fatal(b, err)
	}
	for i, want := range []string{"LEGACY_UPLOAD_INTENT", "LEGACY_UPLOAD_INTENT", "LEGACY_REFRESH_INTENT", "SAVED_AVAILABLE", "SAVED_AVAILABLE", "IDENTITY_OR_GENERATION_CONFLICT"} {
		if b.Results[i].Code != want {
			t.Fatal(i, b.Results[i], want)
		}
	}
	page, err := otherProcess.List(ctx, Query{})
	if err != nil || page.Total != 4 || page.Counts["available"] != 2 || page.Counts["upload_unknown"] != 2 {
		t.Fatal(page.Counts, err)
	}
}

func TestLegacyIntentStillFencesActivationAfterProjectionWriteFailure(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	item := importItem(t, r, 1)
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if path == r.itemPath(item.ID) {
			return io.ErrShortWrite
		}
		return write(ctx, path, data)
	}
	if err := startUnknownLegacyUpload(ctx, r, account(1)); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	otherProcess := New(filepath.Dir(filepath.Dir(r.root)), p)
	ch, err := otherProcess.Activate(ctx, []Selection{{ID: item.ID, Revision: item.Revision}}, true)
	if err != nil || len(ch) != 1 || ch[0].State != "upload_unknown" || ch[0].Code != "LEGACY_UPLOAD_INTENT" {
		t.Fatal(ch, err)
	}
	if _, err := otherProcess.Claim(ctx, "sub2api", instance, 1, 1, "later-claim"); !errors.Is(err, ErrEmpty) {
		t.Fatal(err)
	}
}

func TestBatchReceiptRequiresDurableItemAndBatchDirectories(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if err := write(ctx, path, data); err != nil {
			return err
		}
		var rec record
		if filepath.Dir(path) == filepath.Join(r.root, "items") && json.Unmarshal(data, &rec) == nil && rec.Item.State == "available" {
			return privatefile.ErrDurabilityUncertain
		}
		return nil
	}
	b, err := r.Import(ctx, "uncertain-item", []File{wrapped(account(1))})
	if err != nil || len(b.Results) != 1 || b.Results[0].Status != "save_pending" {
		t.Fatal(b, err)
	}
	syncDir := r.syncDirectory
	r.syncDirectory = func(path string) error {
		if path == filepath.Join(r.root, "items") {
			return io.ErrShortWrite
		}
		return syncDir(path)
	}
	b, err = r.Batch(ctx, "uncertain-item")
	if err != nil || b.Results[0].Code != "COMMIT_UNCERTAIN" || b.Status != "pending" {
		t.Fatal(b, err)
	}
	r.syncDirectory = func(string) error { return io.ErrShortWrite }
	if _, err := r.Batch(ctx, "uncertain-item"); !errors.Is(err, ErrUncertain) {
		t.Fatal(err)
	}
	r.syncDirectory = syncDir
	b, err = r.Batch(ctx, "uncertain-item")
	if err != nil || b.Results[0].Status != "saved" {
		t.Fatal(b, err)
	}
}

func TestRenamedReplayCompletesProtectedReadback(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	f := wrapped(account(15))
	p.failOpen.Store(true)
	b, err := r.Import(ctx, "same-bytes", []File{f})
	if err != nil || b.Results[0].Status != "save_pending" {
		t.Fatal(b, err)
	}
	original := f.Name
	f.Name = "renamed.json"
	p.failOpen.Store(false)
	b, err = r.Import(ctx, "same-bytes", []File{f})
	if err != nil || b.Results[0].Status != "saved" {
		t.Fatal(b, err)
	}
	m, err := r.Material(ctx, b.Results[0].ID, 1)
	if err != nil || m.Name != original {
		t.Fatal("lost immutable import source", err)
	}
}

func TestImportResumesItemsWithBusyLeases(t *testing.T) {
	for _, lease := range []string{"alias", "item", "legacy"} {
		t.Run(lease, func(t *testing.T) {
			r, protector := setup(t)
			ctx := t.Context()
			files := []File{wrapped(account(11), account(12))}
			plan, err := parseFiles(files)
			if err != nil || len(plan) != 2 || plan[1].candidate == nil {
				t.Fatalf("invalid fixture: %v", err)
			}
			c := plan[1].candidate
			key := "item/" + c.item.ID
			if lease == "alias" {
				key = "alias/" + c.aliases[0]
			}
			other := New(filepath.Dir(filepath.Dir(r.root)), protector)
			release, err := other.lock(key)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = release() })
			id := "retry-busy-" + lease
			b, err := r.Import(ctx, id, files)
			if err != nil || b.Status != "partial" || b.Results[0].Status != "saved" ||
				b.Results[1].Status != "save_pending" || b.Results[1].Code != "CONCURRENT_OPERATION" {
				t.Fatalf("a busy lease must leave a retryable receipt: %+v, %v", b, err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
			if lease == "legacy" {
				// Previous binaries recorded ordinary lease contention as a conflict.
				stored, err := r.readBatch(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				stored.Batch.Results[1].Status = "conflict"
				if err := r.writeRecord(ctx, r.batchPath(id), stored); err != nil {
					t.Fatal(err)
				}
			}
			readback, err := other.Batch(ctx, id)
			if err != nil || readback.Status != "partial" || readback.Results[1].Status != "save_pending" {
				t.Fatalf("batch lookup lost the retryable item: %+v, %v", readback, err)
			}
			b, err = other.Import(ctx, id, files)
			if err != nil || b.Status != "complete" || b.Results[0] != readback.Results[0] ||
				b.Results[1].Status != "saved" || b.Results[1].ID != c.item.ID || protector.sealCalls.Load() != 2 {
				t.Fatalf("retry did not resume only the unfinished item: %+v, %v", b, err)
			}
		})
	}
}

func TestImportConflictingTokenAliasesStayRejected(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	importItem(t, r, 21)
	importItem(t, r, 22)
	mixed := account(21)
	mixed["credentials"].(map[string]any)["refresh_token"] = account(22)["credentials"].(map[string]any)["refresh_token"]
	files := []File{wrapped(mixed)}
	id := "alias-collision"
	for attempt := 0; attempt < 2; attempt++ {
		b, err := r.Import(ctx, id, files)
		if err != nil || b.Status != "rejected" || b.Results[0].Status != "conflict" ||
			b.Results[0].Code != "IDENTITY_OR_GENERATION_CONFLICT" || protector.sealCalls.Load() != 2 {
			t.Fatalf("conflicting aliases reached protected storage: %+v, %v", b, err)
		}
	}
}

func TestImportRejectsConflictingNativeDeclarationsAndBatchOverflow(t *testing.T) {
	otherProvider := native(1)
	otherProvider["platform"] = "other"
	bpsFlag := native(2)
	bpsFlag["openai_excel_bps"] = true
	extraClient := native(3)
	extraClient["extra"] = map[string]any{"client_id": protocol.DefaultBPSClientID}
	badToken := native(4)
	badToken["refresh_token"] = "synthetic " + "\t"
	files := []File{{Data: raw([]any{otherProvider, bpsFlag, extraClient, badToken, native(5)})}}
	plan, err := parseFiles(files)
	if err != nil || len(plan) != 5 {
		t.Fatal(err)
	}
	for i, entry := range plan {
		if (entry.candidate != nil) != (i == len(plan)-1) {
			t.Fatal(i, entry.Code)
		}
	}
	files = []File{{Data: json.RawMessage("[" + strings.Repeat("0,", MaxItems-1) + "0]")}, {Data: json.RawMessage("invalid")}}
	if _, err := parseFiles(files); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func startUnknownLegacyUpload(ctx context.Context, repo *Repository, account map[string]any) error {
	finish, err := repo.StartLegacyUpload(ctx, account)
	if err != nil {
		return err
	}
	return finish(LegacyUploadUnknown)
}

func TestLegacyUploadRejectionReleasesOnlyThisAttempt(t *testing.T) {
	for _, origin := range []string{"pending", "paused", "available"} {
		t.Run(origin, func(t *testing.T) {
			r, protector := setup(t)
			ctx := t.Context()
			i := importItem(t, r, 1)
			if origin == "pending" {
				i = writeLegacyPendingItem(t, r, i)
			} else {
				rows, err := r.Activate(ctx, []Selection{{ID: i.ID, Revision: i.Revision}}, origin == "available")
				if err != nil || rows[0].State != origin {
					t.Fatal(rows, err)
				}
				i.Revision = rows[0].Revision
			}
			finish, err := r.StartLegacyUpload(ctx, account(1))
			if err != nil {
				t.Fatal(err)
			}
			other := New(filepath.Dir(filepath.Dir(r.root)), protector)
			if _, err := other.ClaimSelected(ctx, "sub2api", instance, 1, 0, "manual", Selection{ID: i.ID, Revision: i.Revision}); !errors.Is(err, ErrConflict) {
				t.Fatal("simultaneous claim", err)
			}
			if err := finish(LegacyUploadRejected); err != nil {
				t.Fatal(err)
			}
			got, err := other.Get(ctx, i.ID)
			if err != nil || got.State != origin {
				t.Fatal(got, err)
			}
			got, err = other.ClaimSelected(ctx, "cpa", instance, 1, 0, "previous-refusal", Selection{ID: i.ID, Revision: got.Revision})
			if err != nil {
				t.Fatal(err)
			}
			got = move(t, other, got, Update{State: "dispatching", Code: "upload_intent", Binding: "refused", Digest: hashParts("refused")})
			_ = move(t, other, got, Update{State: "available", Code: "management_forbidden"})
			finish, err = other.StartLegacyUpload(ctx, account(1))
			if err != nil {
				t.Fatal(err)
			}
			if err := finish(LegacyUploadSaved); err != nil {
				t.Fatal(err)
			}
			got, err = other.Get(ctx, i.ID)
			if err != nil || got.State != "accepted" || got.Code != "LEGACY_UPLOAD_SAVED" || got.UploadedAt.IsZero() || got.OperationID == "previous-refusal" || got.Target == "cpa" {
				t.Fatal(got, err)
			}
			finish, err = other.StartLegacyUpload(ctx, account(1))
			if err != nil {
				t.Fatal(err)
			}
			if err := finish(LegacyUploadRejected); err != nil {
				t.Fatal(err)
			}
			got, err = other.Get(ctx, i.ID)
			if err != nil || got.State != "accepted" || got.Code != "LEGACY_UPLOAD_SAVED" {
				t.Fatal(got, err)
			}
			if _, err = other.ClaimSelected(ctx, "cpa", instance, 2, 0, "new", Selection{ID: got.ID, Revision: got.Revision}); err != nil {
				t.Fatal("explicit retry after legacy transfer", err)
			}
		})
	}
}

func TestCrossTargetManualUploadPreservesPriorBindingChecks(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 9)
	for n, target := range []string{"sub2api", "cpa"} {
		op := []string{"earlier", "later"}[n]
		next, err := r.ClaimSelected(ctx, target, instance, 1, 0, op, Selection{ID: i.ID, Revision: i.Revision})
		if err != nil {
			t.Fatal(err)
		}
		i = move(t, r, next, Update{State: "dispatching", Code: "upload_intent", Binding: op, Digest: hashParts(op)})
		i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: op})
	}
	if owned, err := r.Owned(ctx, "renamed@example.test", "sub2api", instance, "earlier"); err != nil || !owned {
		t.Fatal("lost prior remote ID", owned, err)
	}
	for _, user := range []string{i.UserID, ""} {
		if bound, err := r.HasScopedImportConflict(ctx, instance, i.Workspace, user); err != nil || !bound {
			t.Fatal("lost prior binding", user, bound, err)
		}
	}
}

func TestImportReceiptAfterLostBatchCommitKeepsRemoteHistory(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	for n, outcome := range []LegacyUploadOutcome{LegacyUploadUnknown, LegacyUploadSaved} {
		finish, err := r.StartLegacyUpload(ctx, account(n))
		if err != nil {
			t.Fatal(err)
		}
		if err := finish(outcome); err != nil {
			t.Fatal(err)
		}
	}
	batchID := "lost-import-receipt"
	writes := 0
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if path == r.batchPath(batchID) {
			writes++
			if writes == 2 {
				return io.ErrClosedPipe
			}
		}
		return write(ctx, path, data)
	}
	files := []File{wrapped(account(0), account(1))}
	if _, err := r.Import(ctx, batchID, files); err == nil {
		t.Fatal("missing simulated failure")
	}
	other := New(filepath.Dir(filepath.Dir(r.root)), p)
	batch, err := other.Batch(ctx, batchID)
	if err != nil {
		t.Fatal(err)
	}
	for _, replay := range []bool{false, true} {
		if replay {
			batch, err = other.Import(ctx, batchID, files)
			if err != nil {
				t.Fatal(err)
			}
		}
		for n, want := range []string{"LEGACY_UPLOAD_INTENT", "LEGACY_UPLOAD_SAVED"} {
			if batch.Results[n].Status != "saved" || batch.Results[n].Code != want {
				t.Fatalf("replay %t row %d: %+v, want %s", replay, n, batch.Results[n], want)
			}
		}
	}
}

func TestReplayingInterruptedImportAfterUserRemovalKeepsMaterialRemoved(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	p.failSealAt.Store(1)
	files := []File{wrapped(account(8))}
	batch, err := r.Import(ctx, "interrupted-import", files)
	if err != nil || batch.Results[0].Status != "save_pending" {
		t.Fatal(batch, err)
	}
	i, err := r.Get(ctx, batch.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if c := removeItem(t, r, i); c.Code != "LOCAL_REMOVED" {
		t.Fatal(c)
	}
	r = New(filepath.Dir(filepath.Dir(r.root)), p)
	for _, replay := range []bool{false, true} {
		if replay {
			batch, err = r.Import(ctx, "interrupted-import", files)
		} else {
			batch, err = r.Batch(ctx, "interrupted-import")
		}
		if err != nil || batch.Results[0].Code != "LOCAL_REMOVED" || batch.Results[0].Status != "rejected" {
			t.Fatal(replay, batch, err)
		}
		if _, err := r.Download(ctx, i.ID, false); !errors.Is(err, ErrNotFound) {
			t.Fatal("old request revived removed material", err)
		}
	}
	if restored, err := r.Import(ctx, "explicit-later-batch", files); err != nil || restored.Results[0].Status != "saved" {
		t.Fatal(restored, err)
	}
	// Model an interrupted writer whose last durable batch receipt still
	// predates the deletion. Readback must use the original event interval.
	old, err := r.readBatch(ctx, "interrupted-import")
	if err != nil {
		t.Fatal(err)
	}
	old.Schema, old.Batch.Results[0].Status = 1, "save_pending"
	if err := r.writeRecord(ctx, r.batchPath(old.Batch.ID), old); err != nil {
		t.Fatal(err)
	}
	got, err := r.Batch(ctx, old.Batch.ID)
	if err != nil || got.Results[0].Code != "LOCAL_REMOVED" || got.Results[0].Status != "rejected" {
		t.Fatal("reimport changed the earlier final deletion to a pending deletion", got, err)
	}
}
