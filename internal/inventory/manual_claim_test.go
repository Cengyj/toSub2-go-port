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
	"time"
)

func TestRefusedWriteReceiptCanRestorePausedClaimAfterProjectionFailure(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 1)
	changes, err := r.Activate(ctx, []Selection{{ID: i.ID, Revision: i.Revision}}, false)
	if err != nil || changes[0].State != "paused" {
		t.Fatal(err, changes)
	}
	i, err = r.ClaimSelected(ctx, "sub2api", instance, 3, 0, "refused-op", Selection{ID: i.ID, Revision: changes[0].Revision})
	if err != nil {
		t.Fatal(err)
	}
	i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Binding: "bound-marker", Digest: hashParts("test-refusal")})
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, raw []byte) error {
		if path == r.itemPath(i.ID) {
			return io.ErrShortWrite
		}
		return write(ctx, path, raw)
	}
	if _, err := r.Transition(ctx, i.ID, i.OperationID, Update{State: "available", Code: "management_forbidden"}); err == nil {
		t.Fatal("item projection write succeeded despite injected failure")
	}
	restarted := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
	attempt, err := restarted.ReadUploadAttempt(ctx, i.ID, i.OperationID)
	if err != nil || attempt.Result.Code != "management_forbidden" || !attempt.Intent {
		t.Fatalf("read-only refusal receipt: %s, %v", attempt.Result.Code, err)
	}
	stored, err := restarted.Get(ctx, i.ID)
	if err != nil || stored.State != "dispatching" || stored.Revision != i.Revision {
		t.Fatal("read-only receipt lookup changed the item", stored.State, err)
	}
	restored, err := restarted.RecoverReceipt(ctx, i.ID, i.OperationID)
	if err != nil || restored.State != "paused" || restored.Code != "management_forbidden" || restored.Binding != "" {
		t.Fatal("offline recovery lost the original queue choice", restored.State, err)
	}
}

func TestManualSelectionChecksRevisionAndScopedReferences(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	other := importItem(t, r, 1)
	enableItem(t, r, other)
	a := account(2)
	a["group_ids"] = []int{123}
	b, err := r.Import(ctx, "scoped", []File{wrapped(a)})
	if err != nil || b.Status != "complete" {
		t.Fatal(b, err)
	}
	i, err := r.Get(ctx, b.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	i = writeLegacyPendingItem(t, r, i)
	selection := Selection{ID: i.ID, Revision: i.Revision - 1}
	claim := func() (Item, error) { return r.ClaimSelected(ctx, "sub2api", instance, 21, 3, "send-one", selection) }
	reads := protector.openCalls.Load()
	got, err := claim()
	if !errors.Is(err, SelectionError("revision_conflict")) || got.ID != i.ID || got.Revision != i.Revision {
		t.Fatal("stale selection", got, err)
	}
	selection.Revision = i.Revision
	if _, err = claim(); !errors.Is(err, SelectionError("source_mapping_required")) || protector.openCalls.Load() != reads {
		t.Fatal("mapping check should precede material access", err)
	}
	selection.UseTargetSettings = true
	got, err = claim()
	if err != nil || got.ID != i.ID || got.Target != "sub2api" || got.OperationID != "send-one" ||
		got.State != "claimed" || got.ConfigVersion != 21 || got.PolicyVersion != 3 || protector.openCalls.Load() != reads+1 {
		t.Fatal("wrong selected grant or binding", got, err)
	}
	got = move(t, r, got, Update{State: "available", Code: "account_busy"})
	if got.State != "pending" || got.UseTargetSettings || !got.EnabledAt.IsZero() {
		t.Fatal("manual upload changed activation or future mapping", got)
	}
	selection.Revision, selection.UseTargetSettings = got.Revision, false
	if _, err = claim(); !errors.Is(err, SelectionError("source_mapping_required")) {
		t.Fatal("the previous operation's consent was reused", err)
	}
	if got = take(t, r, "first-auto"); got.ID != other.ID {
		t.Fatal("another grant was consumed instead of the selection")
	}
}

func TestManualClaimRestoresOriginalQueueAfterRestart(t *testing.T) {
	for _, tc := range []struct{ origin, release, reason, want string }{
		{"pending", "available", "claim_recovered", "pending"},
		{"paused", "available", "claim_recovered", "paused"},
		{"available", "available", "claim_recovered", "available"},
		{"pending", "paused", "quality_gate_blocked", "pending"},
		{"paused", "needs_update", "authorization_expired", "paused"},
		{"available", "needs_update", "authorization_expired", "needs_update"},
	} {
		t.Run(tc.origin+"-"+tc.release, func(t *testing.T) {
			r, p := setup(t)
			ctx := t.Context()
			item := importItem(t, r, 11)
			if tc.origin == "pending" {
				item = writeLegacyPendingItem(t, r, item)
			} else {
				c, err := r.Activate(ctx, []Selection{{ID: item.ID, Revision: item.Revision}}, tc.origin == "available")
				if err != nil || c[0].State != tc.origin {
					t.Fatal(c, err)
				}
				item.Revision = c[0].Revision
			}
			i, err := r.ClaimSelected(ctx, "cpa", instance, 1, 0, "manual", Selection{ID: item.ID, Revision: item.Revision})
			if err != nil {
				t.Fatal(err)
			}
			i = move(t, r, i, Update{State: "claimed", Code: "quality_probe_started"})
			restart := New(filepath.Dir(filepath.Dir(r.root)), p)
			rec, err := restart.load(ctx, i.ID)
			if err != nil || rec.Schema != 2 || rec.ManualClaimFrom != tc.origin {
				t.Fatal("manual claim is missing downgrade protection", rec.Schema, rec.ManualClaimFrom, err)
			}
			if _, err = restart.Transition(ctx, i.ID, i.OperationID, Update{State: "refreshing", Code: "refresh_intent"}); !errors.Is(err, ErrConflict) {
				t.Fatal("manual claim permitted a refresh", err)
			}
			i = move(t, restart, i, Update{State: tc.release, Code: tc.reason})
			if i.State != tc.want || i.Code != tc.reason {
				t.Fatal("unsent release after restart", i.State, i.Code)
			}
			rec, err = restart.load(ctx, i.ID)
			if err != nil || rec.Schema != 1 || rec.ManualClaimFrom != "" {
				t.Fatal("completed claim cannot be read by the prior release", rec.Schema, err)
			}
			_, err = restart.Claim(ctx, "sub2api", instance, 1, 1, "automatic", true)
			if (err == nil) != (tc.origin == "available") || err != nil && !errors.Is(err, ErrEmpty) {
				t.Fatal("unexpected automatic eligibility", err)
			}
		})
	}
}

func TestManualSelectionExpiredAndUnreadable(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	i := writeLegacyPendingItem(t, r, importItem(t, r, 21))
	sel := Selection{ID: i.ID, Revision: i.Revision}
	r.clock = func() time.Time { return i.ExpiresAt }
	if got, err := r.ClaimSelected(ctx, "cpa", instance, 1, 1, "expired", sel); !errors.Is(err, SelectionError("authorization_expired")) || got.State != "pending" {
		t.Fatal("expired pending grant was enrolled", got.State, err)
	}
	if _, err := r.Claim(ctx, "sub2api", instance, 1, 1, "auto-refresh", true); !errors.Is(err, ErrEmpty) {
		t.Fatal("an expired manual selection was eligible for auto refresh", err)
	}
	r.clock = time.Now
	p.failOpen.Store(true)
	if got, err := r.ClaimSelected(ctx, "cpa", instance, 1, 1, "broken", sel); !errors.Is(err, ErrDecrypt) || got.State != "quarantined" {
		t.Fatal("unreadable selection", got.State, err)
	}
}

func TestRejectedManualUploadRestoresChoiceAndCanRetryAfterRestart(t *testing.T) {
	for _, origin := range []string{"pending", "paused", "available"} {
		t.Run(origin, func(t *testing.T) {
			r, protector := setup(t)
			ctx := t.Context()
			i := importItem(t, r, 31)
			if origin == "pending" {
				i = writeLegacyPendingItem(t, r, i)
			} else {
				changes, err := r.Activate(ctx, []Selection{{ID: i.ID, Revision: i.Revision}}, origin == "available")
				if err != nil || changes[0].State != origin {
					t.Fatal(changes, err)
				}
				i.Revision = changes[0].Revision
			}
			material, err := r.Download(ctx, i.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			claim := func(repo *Repository, item Item, op string) Item {
				t.Helper()
				got, err := repo.ClaimSelected(ctx, "sub2api", instance, 1, 0, op, Selection{ID: item.ID, Revision: item.Revision})
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			i = claim(r, i, "failed")
			i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Binding: "first", Digest: hashParts("first"), RemoteID: "prepared-name"})
			r = New(filepath.Dir(filepath.Dir(r.root)), protector)
			i = move(t, r, i, Update{State: "available", Code: "management_unauthorized"})
			if i.State != origin || i.Code != "management_unauthorized" || i.RemoteID != "" || i.Binding != "" || i.Digest != "" {
				t.Fatalf("rejected upload changed prior choice or retained attempt binding: %+v", i)
			}
			download, err := r.Download(ctx, i.ID, false)
			if err != nil || !bytes.Equal(download, material) {
				t.Fatal("download after rejection", err)
			}
			i = claim(r, i, "corrected")
			i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Binding: "second", Digest: hashParts("second")})
			i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "43"})
			if i.Binding != "second" || i.RemoteID != "43" {
				t.Fatal(i)
			}
		})
	}
}

func TestManualRetryUsesNewBindingAndRetainsPriorEvidenceOnFailure(t *testing.T) {
	for _, origin := range []string{"accepted", "upload_unknown", "verified", "quota_pending"} {
		t.Run(origin, func(t *testing.T) {
			r, protector := setup(t)
			ctx := t.Context()
			i := importItem(t, r, 32)
			first, err := r.ClaimSelected(ctx, "cpa", instance, 1, 0, "first", Selection{ID: i.ID, Revision: i.Revision})
			if err != nil {
				t.Fatal(err)
			}
			first = move(t, r, first, Update{State: "dispatching", Code: "upload_intent", Binding: "first", Digest: hashParts("first")})
			if origin == "upload_unknown" {
				first = move(t, r, first, Update{State: origin, Code: "upload_result_unknown"})
			} else {
				first = move(t, r, first, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
				if origin != "accepted" {
					first = move(t, r, first, Update{State: origin, Code: "observation"})
				}
			}
			r = New(filepath.Dir(filepath.Dir(r.root)), protector)
			if _, err := r.Claim(ctx, "sub2api", instance, 2, 0, "auto"); !errors.Is(err, ErrEmpty) {
				t.Fatal("automatic repeat", err)
			}
			next, err := r.ClaimSelected(ctx, "sub2api", instance, 2, 0, "new", Selection{ID: i.ID, Revision: first.Revision})
			if err != nil || next.Target != "sub2api" || next.Binding != "" || next.Digest != "" || next.RemoteID != "" || !next.UploadedAt.IsZero() {
				t.Fatal(next, err)
			}
			next = move(t, r, next, Update{State: "dispatching", Code: "upload_intent", Binding: "second", Digest: hashParts("other")})
			next = move(t, r, next, Update{State: "available", Code: "management_unauthorized"})
			if next.State != origin || next.Binding != first.Binding || next.Target != first.Target || next.OperationID != first.OperationID || next.RemoteID != first.RemoteID || !next.UploadedAt.Equal(first.UploadedAt) {
				t.Fatal("lost previous remote binding", next)
			}
			var failed bool
			for _, e := range next.History {
				if e.OperationID == "new" && e.Code == "management_unauthorized" {
					failed = true
				}
			}
			if !failed {
				t.Fatal("lost failed attempt")
			}
		})
	}
}

func TestManualSelectionCompetesWithAutomaticClaimInAnotherProcess(t *testing.T) {
	r, _ := setup(t)
	i := importItem(t, r, 41)
	enableItem(t, r, i)
	ctx := t.Context()
	locked, resume := make(chan struct{}), make(chan struct{})
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if path == r.itemPath(i.ID) {
			close(locked)
			<-resume
		}
		return write(ctx, path, data)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.Claim(ctx, "cpa", instance, 1, 1, "automatic")
		done <- err
	}()
	select {
	case <-locked: // The automatic claim still holds the OS lease before publication.
	case err := <-done:
		t.Fatal("automatic claim failed before the item commit", err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestClaimProcessHelper$", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), "TOSUB2_INVENTORY_TEST_ROOT="+filepath.Dir(filepath.Dir(r.root)), "TOSUB2_INVENTORY_TEST_SELECTION="+i.ID)
	cmd.Stdin = bytes.NewReader([]byte("1"))
	output, err := cmd.CombinedOutput()
	close(resume)
	parentErr := <-done
	if err != nil || parentErr != nil || !bytes.Contains(output, []byte("CHILD_BUSY")) {
		t.Fatalf("cross-process manual claim: %s %v, automatic claim: %v", output, err, parentErr)
	}
}

func TestLegacyDeniedUploadRecoversOnlyItsMatchingOperation(t *testing.T) {
	for _, tc := range []struct{ name, origin, code, extra, want string }{
		{"denied", "pending", "management_denied", "", "pending"},
		{"locked", "available", "management_locked", "", "available"},
		{"paused", "paused", "management_denied", "", "paused"},
		{"unknown", "available", "management_denied", "upload_unknown", "quarantined"},
		{"other_reason", "available", "identity_conflict", "", "quarantined"},
		{"missing_claim", "available", "management_denied", "missing_claim", "quarantined"},
		{"receipt", "pending", "management_denied", "receipt", "accepted"},
		{"mismatched_receipt", "available", "management_denied", "other_receipt", "quarantined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, p := setup(t)
			ctx := t.Context()
			i := importItem(t, r, 31)
			if tc.origin == "pending" {
				i = writeLegacyPendingItem(t, r, i)
			} else {
				ch, err := r.Activate(ctx, []Selection{{ID: i.ID, Revision: i.Revision}}, tc.origin == "available")
				if err != nil || ch[0].State != tc.origin {
					t.Fatal(ch, err)
				}
				i.Revision = ch[0].Revision
			}
			i, err := r.ClaimSelected(ctx, "sub2api", instance, 1, 0, "old-attempt", Selection{ID: i.ID, Revision: i.Revision})
			if err != nil {
				t.Fatal(err)
			}
			i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Binding: "old", Digest: hashParts("old")})
			if tc.extra == "receipt" || tc.extra == "other_receipt" {
				ev := receipt{Schema: 1, ID: i.ID, Operation: i.OperationID, Target: i.Target, Instance: i.Instance, MaterialVersion: i.Generation, ConfigVersion: i.ConfigVersion, PolicyVersion: i.PolicyVersion, Binding: i.Binding, Digest: i.Digest, ConfirmedAt: i.ImportedAt, Update: Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"}}
				if tc.extra == "other_receipt" {
					ev.Operation = "other"
				}
				if err := r.writeRecord(ctx, r.receiptPath(i, "accepted"), ev); err != nil {
					t.Fatal(err)
				}
			}
			if tc.extra == "upload_unknown" {
				i = move(t, r, i, Update{State: "upload_unknown", Code: "response_lost"})
			}
			i = move(t, r, i, Update{State: "quarantined", Code: tc.code})
			if tc.extra == "missing_claim" {
				var rec record
				_, err := r.readRecord(ctx, r.itemPath(i.ID), &rec)
				if err != nil {
					t.Fatal(err)
				}
				rec.Item.History = rec.Item.History[len(rec.Item.History)-2:]
				if err := r.writeRecord(ctx, r.itemPath(i.ID), rec); err != nil {
					t.Fatal(err)
				}
			}
			restart := New(filepath.Dir(filepath.Dir(r.root)), p)
			page, err := restart.List(ctx, Query{})
			if err != nil || len(page.Items) != 1 || page.Items[0].State != tc.want {
				t.Fatal("list after upgrade", page, err)
			}
			item, err := restart.Get(ctx, i.ID)
			if err != nil || item.State != tc.want || item.Revision != page.Items[0].Revision {
				t.Fatal("detail", item, err)
			}
			restart = New(filepath.Dir(filepath.Dir(r.root)), p)
			item2, err := restart.Get(ctx, i.ID)
			if err != nil || item2.State != item.State || item2.Revision != item.Revision || len(item2.History) != len(item.History) {
				t.Fatal("repeated recovery", item2, err)
			}
			switch tc.want {
			case "quarantined":
				if item.Revision != i.Revision {
					t.Fatal("uncertain history was reclassified")
				}
			case "accepted":
				if item.RemoteID != "42" || item.UploadedAt.IsZero() {
					t.Fatal("lost saved receipt")
				}
			default:
				if item.Binding != "" || item.Digest != "" {
					t.Fatal("obsolete upload intent remains")
				}
				if restored := item.UploadAttempt(i.OperationID); restored.Result.State != tc.want || !restored.Intent {
					t.Fatal("interrupted run did not see the recovered legacy refusal", restored)
				}
				if _, err = restart.ClaimSelected(ctx, "cpa", instance, 2, 0, "corrected", Selection{ID: i.ID, Revision: item.Revision}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
