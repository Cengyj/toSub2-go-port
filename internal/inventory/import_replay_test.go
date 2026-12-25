package inventory

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
)

// Exercise the same framing and item checks as a first-time import.
func parseFiles(files []File) ([]planned, error) {
	parts, err := splitImport(files)
	if err != nil {
		return nil, err
	}
	return parts.plan(nil), nil
}

func TestSameGrantRejectsContradictoryImportIdentity(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	doc := opaqueImportAccount()
	original := []File{{Data: raw(doc)}}
	b, err := r.Import(ctx, "original", original)
	if err != nil || b.Status != "complete" {
		t.Fatal("original import", err, b.Status)
	}
	old, err := r.Get(ctx, b.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"live", "removed"} {
		if phase == "removed" {
			if x := removeItem(t, r, old); x.Code != "LOCAL_REMOVED" {
				t.Fatal("removal", x.Code)
			}
			r = New(filepath.Dir(filepath.Dir(r.root)), p)
			old, err = r.Get(ctx, old.ID)
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, change := range []struct{ field, value string }{
			{"email", "different@example.invalid"},
			{"account_id", "different-workspace"},
			{"chatgpt_user_id", "different-person"},
		} {
			altered := opaqueImportAccount()
			altered[change.field] = change.value
			candidate, _ := parseEntry(raw(altered), nil)
			if candidate == nil {
				t.Fatal("expected a valid but conflicting fixture")
			}
			files := []File{{Data: raw(altered)}}
			id := phase + "-" + change.field
			for range 2 {
				got, err := r.Import(ctx, id, files)
				if err != nil || len(got.Results) != 1 || got.Results[0].Status != "conflict" || got.Results[0].Code != "IDENTITY_OR_GENERATION_CONFLICT" {
					t.Errorf("%s: contradictory identity did not conflict: %v %+v", id, err, got.Results)
				}
			}
			current, err := r.Get(ctx, old.ID)
			if err != nil || !reflect.DeepEqual(current, old) || p.sealCalls.Load() != 1 {
				t.Fatalf("%s: changed public record or private material", id)
			}
			if change.field != "chatgpt_user_id" {
				if _, err := os.Lstat(r.aliasPath(candidate.aliases[0])); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("published conflicting email alias")
				}
			}
		}
	}
	if _, err := r.Download(ctx, old.ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatal("contradictory material restored", err)
	}
	if restored, err := r.Import(ctx, "correct", original); err != nil || restored.Status != "complete" || restored.Results[0].ID != old.ID {
		t.Fatal("valid restoration blocked", err)
	}
}

func opaqueImportAccount() map[string]any {
	return map[string]any{
		"type": "codex", "client_id": protocol.DefaultCodexClientID,
		"email": "original@example.invalid", "account_id": "shared-workspace", "chatgpt_user_id": "person",
		"access_token": "synthetic-opaque-access", "refresh_token": "synthetic-opaque-refresh",
	}
}

func TestSameGrantMissingMemberKeepsExistingIdentity(t *testing.T) {
	for _, missing := range []string{"original", "incoming", "both"} {
		t.Run(missing, func(t *testing.T) {
			r, _ := setup(t)
			ctx := t.Context()
			first, second := opaqueImportAccount(), opaqueImportAccount()
			if missing != "incoming" {
				delete(first, "chatgpt_user_id")
			}
			if missing != "original" {
				delete(second, "chatgpt_user_id")
			}
			b, err := r.Import(ctx, "original", []File{{Data: raw(first)}})
			if err != nil || b.Status != "complete" {
				t.Fatal("first import", err)
			}
			old, err := r.Get(ctx, b.Results[0].ID)
			if err != nil || removeItem(t, r, old).Code != "LOCAL_REMOVED" {
				t.Fatal("remove", err)
			}
			changed := opaqueImportAccount()
			changed["access_token"], changed["refresh_token"] = "other-access", "other-refresh"
			if missing != "original" {
				delete(changed, "chatgpt_user_id")
			}
			b, err = r.Import(ctx, "changed", []File{{Data: raw(changed)}})
			if err != nil || len(b.Results) != 1 || b.Results[0].Status != "conflict" {
				t.Fatal("replacement without member evidence", err)
			}
			b, err = r.Import(ctx, "restore", []File{{Data: raw(second)}})
			if err != nil || b.Status != "complete" || b.Results[0].ID != old.ID {
				t.Fatal("matching email and identical grant", err)
			}
			got, err := r.Get(ctx, old.ID)
			if err != nil || got.UserID != old.UserID || got.Workspace != old.Workspace || got.Email != old.Email || got.Generation != old.Generation {
				t.Fatal("rebound original user", err)
			}
			if old.UserID == "" {
				if _, err := r.Claim(ctx, "cpa", instance, 1, 1, "unverified"); !errors.Is(err, ErrEmpty) {
					t.Fatal("granted an unverified identity", err)
				}
			}
		})
	}
}

func TestSettledImportReplayConfirmsOnlyBatchDirectory(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	files := []File{wrapped(account(1), account(1)), {Name: "bad.json", Data: []byte("[]")}, {Name: "array.json", Data: raw([]any{native(2), nil})}}
	const id = "settled"
	first, err := r.Import(ctx, id, files)
	if err != nil || first.Status != "partial" || len(first.Results) != 5 {
		t.Fatal("mixed import", err, first.Status)
	}
	r = New(filepath.Dir(filepath.Dir(r.root)), p)
	seals, opens := p.sealCalls.Load(), p.openCalls.Load()
	r.writeFile = func(context.Context, string, []byte) error {
		t.Fatal("rewrote a settled replay")
		return io.ErrShortWrite
	}
	files[0].Name = "renamed.json"
	var synced []string
	r.syncDirectory = func(path string) error {
		synced = append(synced, path)
		return privatefile.SyncDirectory(path)
	}
	replay, err := r.Import(ctx, id, files)
	if err != nil || !reflect.DeepEqual(first, replay) || !slices.Equal(synced, []string{filepath.Dir(r.batchPath(id))}) ||
		p.openCalls.Load() != opens || p.sealCalls.Load() != seals {
		t.Fatal("replay did not confirm the same receipt", err)
	}
	r.syncDirectory = func(string) error { return io.ErrClosedPipe }
	if _, err := r.Import(ctx, id, files); !errors.Is(err, ErrUncertain) {
		t.Fatal("directory failure reported success", err)
	}
	files[0], files[2] = files[2], files[0]
	if _, err := r.Import(ctx, id, files); !errors.Is(err, ErrConflict) {
		t.Fatal("reordered input", err)
	}
	files[0], files[2] = files[2], files[0]
	files[0].Name = "bad\nname.json"
	if _, err := r.Import(ctx, id, files); !errors.Is(err, ErrInvalid) {
		t.Fatal("replay with invalid filename", err)
	}
	for _, bad := range [][]File{
		nil, make([]File, MaxFiles+1), {{Data: []byte("[" + strings.Repeat("0,", MaxItems) + "0]")}},
		{{Data: make([]byte, MaxBatchBytes+1)}},
	} {
		if _, err := r.Import(ctx, id, bad); !errors.Is(err, ErrInvalid) {
			t.Fatal("replay changed request limit", err)
		}
	}
}

func TestSettledImportRejectsMismatchedReceiptOrdinals(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	files := []File{wrapped(account(1), account(2)), {Data: []byte("{} {}")}}
	const id = "positions"
	if _, err := r.Import(ctx, id, files); err != nil {
		t.Fatal(err)
	}
	initial, err := r.readBatch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, alter := range []func(*Batch){
		func(b *Batch) { b.Results = b.Results[:2] },
		func(b *Batch) { b.Results[1].ItemIndex = 1 },
		func(b *Batch) { b.Results[2].FileIndex = 1 },
		func(b *Batch) { b.Results[0], b.Results[1] = b.Results[1], b.Results[0] },
		func(b *Batch) { b.Results[0].Code = "STORAGE_UNAVAILABLE" },
		func(b *Batch) { b.Results[1].Status = "unknown" },
		func(b *Batch) { b.Results[0].ID = "" },
		func(b *Batch) { b.Results[2].Status = "saved" },
		func(b *Batch) { b.Results[0].ItemIndex = 0 },
		func(b *Batch) { b.Results[0].FileIndex = 2 },
	} {
		changed := initial
		changed.Batch.Results = slices.Clone(initial.Batch.Results)
		alter(&changed.Batch)
		if err := r.writeRecord(ctx, r.batchPath(id), changed); err != nil {
			t.Fatal(err)
		}
		if len(changed.Batch.Results) == len(initial.Batch.Results) {
			if _, err := r.Batch(ctx, id); !errors.Is(err, ErrUnavailable) {
				t.Fatal("invalid result status or ordering readable without source", err)
			}
		}
		if _, err := r.Import(ctx, id, files); !errors.Is(err, ErrConflict) && !errors.Is(err, ErrUnavailable) {
			t.Fatal("mismatched receipt accepted", err)
		}
	}
}

func TestPendingImportReplayConfirmsAdmissionBeforeItems(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	const id = "admission"
	files := []File{wrapped(account(71))}
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if err := write(ctx, path, data); err != nil {
			return err
		}
		if path == r.batchPath(id) {
			return privatefile.ErrDurabilityUncertain
		}
		return nil
	}
	if _, err := r.Import(ctx, id, files); !errors.Is(err, ErrUncertain) {
		t.Fatal("uncertain admission reported settled", err)
	}
	r = New(filepath.Dir(filepath.Dir(r.root)), p)
	syncDir := r.syncDirectory
	r.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(r.batchPath(id)) {
			return io.ErrClosedPipe
		}
		return syncDir(dir)
	}
	if _, err := r.Import(ctx, id, files); !errors.Is(err, ErrUncertain) || p.sealCalls.Load() != 0 {
		t.Fatal("unconfirmed admission changed material", err)
	}
	if page, err := r.List(ctx, Query{}); err != nil || page.Total != 0 {
		t.Fatal("unconfirmed admission published an item", err)
	}
	r.syncDirectory = syncDir
	if b, err := r.Import(ctx, id, files); err != nil || b.Status != "complete" || p.sealCalls.Load() != 1 {
		t.Fatal("confirmed admission did not settle exactly once", err)
	}
}

func TestConfirmImportRejectsLegacyRestoreWithContradictoryOwner(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	doc := opaqueImportAccount()
	files := []File{{Data: raw(doc)}}
	original, err := r.Import(ctx, "original", files)
	if err != nil || original.Status != "complete" {
		t.Fatal("seed", err)
	}
	id := original.Results[0].ID
	old, err := r.Get(ctx, id)
	if err != nil || removeItem(t, r, old).Code != "LOCAL_REMOVED" {
		t.Fatal("remove", err)
	}
	p.failOpen.Store(true)
	b, err := r.Import(ctx, "restore", files)
	p.failOpen.Store(false)
	if err != nil || b.Status != "pending" {
		t.Fatal("stage", err, b.Status)
	}
	pending, err := r.Get(ctx, id)
	if err != nil || pending.Code != "LOCAL_RESTORE_PENDING" {
		t.Fatal("reservation", err)
	}
	// An older binary could seal this contradictory grant under the original
	// identity, then exit before publishing the completed public projection.
	doc["email"] = "different@example.invalid"
	c, _ := parseEntry(raw(doc), nil)
	if c == nil {
		t.Fatal("fixture")
	}
	c.material.ID, c.material.OperationID = id, b.ID
	if err := r.registry.WriteJSON(ctx, r.materialPath(id, pending.Generation), materialPurpose, id, b.ID, c.material); err != nil {
		t.Fatal("fixture", err)
	}
	reopened := New(filepath.Dir(filepath.Dir(r.root)), p)
	if _, err := reopened.ConfirmImport(ctx, id, pending.Revision); !errors.Is(err, ErrConflict) {
		t.Fatal("confirmed a restore with a contradictory owner", err)
	}
	if got, err := reopened.Get(ctx, id); err != nil || !reflect.DeepEqual(got, pending) {
		t.Fatal("confirmation changed pending record", err)
	}
	assertBlocked := func() {
		t.Helper()
		if m, email, err := reopened.DownloadMaterial(ctx, id); !errors.Is(err, ErrConflict) || email != "" || len(m.Current) != 0 || len(m.Source) != 0 {
			t.Fatal("contradictory grant downloadable", err)
		}
		if m, err := reopened.Material(ctx, id, pending.Generation); !errors.Is(err, ErrConflict) || len(m.Current) != 0 {
			t.Fatal("contradictory grant accessible", err)
		}
	}
	assertBlocked()
	// Older writers could also complete that reservation. Check an already
	// published projection, both before and after a failed automatic claim.
	rec, err := reopened.load(ctx, id)
	if err != nil {
		t.Fatal("load pending", err)
	}
	current, err := reopened.finishImport(ctx, rec)
	if err != nil {
		t.Fatal("old restore", err)
	}
	reopened = New(filepath.Dir(filepath.Dir(r.root)), p)
	assertBlocked()
	got, err := reopened.Activate(ctx, []Selection{{ID: id, Revision: current.Revision}}, true)
	if err != nil || len(got) != 1 || got[0].Code != ErrConflict.Error() {
		t.Fatal("activation accepted contradictory grant", err)
	}
	claimed, err := reopened.ClaimCandidate(ctx, "cpa", instance, 1, 1, "refresh-candidate", current, true)
	if !errors.Is(err, SelectionError("identity_conflict")) || claimed.State != "quarantined" || claimed.Code != "IDENTITY_CONFLICT" {
		t.Fatal("grant eligible for upload or refresh", claimed.State, err)
	}
	assertBlocked()
}

func TestImportFramingRetainsExactArrayBytes(t *testing.T) {
	values := []string{
		"null", "false", "0.00900e+3", `"\\\"\\u1234"`, `{"nested": [null,{},-0.0], "large":90071992547409930001}`,
		`{"first":"` + strings.Repeat("长", 10000) + `","last":1}`,
		`{"escaped":"\ud800","duplicate":1,"dupl\u0069cate":2}`,
	}
	array := "[ \n\t" + strings.Join(values, " \n,\r\t ") + "   \n]"
	wrapper := "{\n \"type\": \"sub2api-data\", \"accounts\" : \t" + array + " , \"version\": 1 }"
	for _, doc := range []string{array, wrapper} {
		files := []File{{Data: []byte(doc)}}
		parts, err := splitImport(files)
		if err != nil || len(parts) != len(values) {
			t.Fatalf("framing got %d entries: %v", len(parts), err)
		}
		for i, part := range parts {
			if string(part.entry) != values[i] || cap(part.entry) != len(part.entry) || part.fileIndex != 1 || part.itemIndex != i+1 {
				t.Fatalf("lost raw entry %d", i)
			}
		}
	}
	// A native file can also be a subslice of a larger upload buffer.
	native := values[4]
	storage := []byte(" \n" + native + " \nnext file")
	parts, err := splitImport([]File{{Data: storage[:len(native)+4]}})
	if err != nil || len(parts) != 1 || string(parts[0].entry) != native || cap(parts[0].entry) != len(native) {
		t.Fatal("native file was not isolated from the rest of its backing buffer", err)
	}
}

func TestImportEnvelopeAmbiguityPreservesSiblingClassifications(t *testing.T) {
	for _, tc := range []struct{ raw, code string }{
		{`{"accounts":[],"accounts":[]}`, "AMBIGUOUS_WRAPPER"},
		{`{"accounts":[],"acc\u006funts":[]}`, "AMBIGUOUS_WRAPPER"},
		{`{"accounts":[],"Acc-ounts":[]}`, "AMBIGUOUS_WRAPPER"},
		{`{"Acc-ounts":[],"accounts":[]}`, "AMBIGUOUS_WRAPPER"},
		{`{"Ty-pe":"a","TY_PE":"b","accounts":[]}`, "AMBIGUOUS_WRAPPER"},
		{`{"accounts":[],"Extension":12,"extension":23,"version":1,"type":"sub2api-data"}`, "EMPTY_FILE"},
		{`{"accounts":[],"Extension":12,"Extension":23,"version":1,"type":"sub2api-data"}`, "AMBIGUOUS_WRAPPER"},
		{`{"accounts":[],"extra":12,"extra":23}`, "AMBIGUOUS_WRAPPER"},
		{`{"accounts":[],"Ty-pe":"a","type":"b"}`, "AMBIGUOUS_WRAPPER"},
		{`{"type":"codex","type":"codex"}`, "INVALID_ITEM"},
		{`{"type":"codex","TyPe":"codex"}`, "AMBIGUOUS_FIELDS"},
		{`{"accounts":[{"x":1}],"version":2,"type":"sub2api-data"}`, "UNSUPPORTED_WRAPPER"},
		{`{"accounts":null,"version":1,"type":"sub2api-data"}`, "UNSUPPORTED_WRAPPER"},
		{`{"accounts":[],"version":1,"type":"sub2api-data"}`, "EMPTY_FILE"},
		{`{"accounts":[],"version":1,"type":"sub2api-data"}true`, "INVALID_FILE"},
	} {
		got, err := parseFiles([]File{{Data: []byte(tc.raw)}, wrapped(account(5))})
		if err != nil || len(got) != 2 || got[0].Code != tc.code || got[1].candidate == nil || got[1].FileIndex != 2 {
			t.Fatalf("classification %s: %d entries, %v", tc.code, len(got), err)
		}
	}
}

func TestImportReceiptRejectsAmbiguousStatus(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	files := []File{wrapped(account(7))}
	p.failSealAt.Store(1)
	b, err := r.Import(ctx, "pending", files)
	if err != nil || b.Status != "pending" {
		t.Fatal("missing pending result", err)
	}
	path := r.batchPath(b.ID)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("receipt", err)
	}
	for _, extra := range []string{
		`"status":"saved"`,
		`"status":"saved","code":"SAVED_AVAILABLE"`,
		`"Status":"saved","Code":"SAVED_AVAILABLE"`,
		`"\u0053tatus":"saved","\u0043ode":"SAVED_AVAILABLE"`,
		`"\u017ftatus":"saved","Code":"SAVED_AVAILABLE"`,
	} {
		// Even when the last status and code would form a plausible pair,
		// an ambiguous receipt can never promote the original pending row.
		marker := []byte(`"code":"STORAGE_UNAVAILABLE"`)
		damaged := bytes.Replace(raw, marker, []byte(string(marker)+","+extra), 1)
		if bytes.Equal(raw, damaged) {
			t.Fatal("missing receipt marker")
		}
		if err := privatefile.Write(ctx, path, damaged); err != nil {
			t.Fatal("damaged fixture", err)
		}
		if _, err := r.Batch(ctx, b.ID); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("ambiguous receipt with %s readable: %v", extra, err)
		}
		if _, err := r.Import(ctx, b.ID, files); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("ambiguous receipt with %s replayed: %v", extra, err)
		}
	}
	if _, err := r.Download(ctx, b.Results[0].ID, false); !errors.Is(err, ErrMaterialMissing) {
		t.Fatal("missing authorization changed", err)
	}
}

func TestImportRequiresCurrentBatchWithoutInvalidatingSavedItems(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	files := []File{wrapped(account(31), account(31))}
	const id = "batch-current"
	b, err := r.Import(ctx, id, files)
	if err != nil || b.Status != "complete" {
		t.Fatal("seed", err)
	}
	before, err := r.Get(ctx, b.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	completed, err := r.readBatch(ctx, id)
	if err != nil || completed.Schema != 2 || completed.RestoreRevision != nil {
		t.Fatal("settled batch format", err)
	}
	for _, kind := range []string{"schema", "saved", "duplicate", "concurrent"} {
		invalid := completed
		invalid.Batch.Results = slices.Clone(completed.Batch.Results)
		switch kind {
		case "schema":
			invalid.Schema = 1
		case "saved":
			invalid.Batch.Results[0].Code = "SAVED_PENDING_ACTIVATION"
		case "duplicate":
			invalid.Batch.Results[1].Code = "REMOVED_GRANT_RETAINED"
		case "concurrent":
			invalid.Batch.Results[0].Status, invalid.Batch.Results[0].Code = "conflict", "CONCURRENT_OPERATION"
		}
		if err := r.writeRecord(ctx, r.batchPath(id), invalid); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Batch(ctx, id); !errors.Is(err, ErrUnavailable) {
			t.Fatal("obsolete batch accepted", kind, err)
		}
		if _, err := r.Import(ctx, id, files); !errors.Is(err, ErrUnavailable) {
			t.Fatal("obsolete batch replayed", kind, err)
		}
		reopened := New(filepath.Dir(filepath.Dir(r.root)), protector)
		got, err := reopened.Get(ctx, before.ID)
		if err != nil || !reflect.DeepEqual(before, got) {
			t.Fatal("obsolete batch changed an existing item", kind, err)
		}
		if _, err := reopened.Download(ctx, before.ID, true); err != nil {
			t.Fatal("existing item became unavailable", kind, err)
		}
	}
	if err := r.writeRecord(ctx, r.batchPath(id), completed); err != nil {
		t.Fatal(err)
	}
	if got, err := r.Import(ctx, id, files); err != nil || !reflect.DeepEqual(got, b) {
		t.Fatal("current batch could not be replayed", err)
	}
}

func TestImportFieldsCheckEveryAliasAndReference(t *testing.T) {
	for _, tc := range []struct {
		doc               string
		scoped, ambiguous bool
	}{
		{`{"accountid":1,"account_id":2}`, false, true},
		{`{"Account-ID":1,"account_id":2}`, false, true},
		{`{"group":true,"extra":[{"pRoxy-Url":1,"proxy_url":1}]}`, false, true},
		{`{"extension":{"Group-Key":0,"groupkey":false}}`, true, false},
		{`{"vendor-field":1,"Vendor_Field":2,"proxy":null,"groups":[],"group_ref":" "}`, false, false},
		{`{"extra":[{"gr_oup-Id":0}]}`, true, false},
		{`{"extra":{"ProxyRef":false}}`, true, false},
		{`{"extra":[{"proxyKeys":[]},{"proxies":[{}]}]}`, true, false},
		{`{"extra":[{"Client-ID":1},{"clientid":2}]}`, false, false},
	} {
		doc, err := object([]byte(tc.doc))
		if err != nil {
			t.Fatal(err)
		}
		scoped, ambiguous := inspectImportFields(doc)
		if scoped != tc.scoped || ambiguous != tc.ambiguous {
			t.Fatalf("%s: scoped=%t ambiguous=%t", tc.doc, scoped, ambiguous)
		}
	}
}

func TestCurrentMaterialChecksTokenFingerprint(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	item := importItem(t, r, 71)
	rec, err := r.load(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Fingerprint = hashParts("another-generation")
	if err := r.writeRecord(ctx, r.itemPath(item.ID), rec); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Material(ctx, item.ID, item.Generation); !errors.Is(err, ErrConflict) {
		t.Fatal("conflicting grant read", err)
	}
	if _, err := r.Download(ctx, item.ID, true); !errors.Is(err, ErrConflict) {
		t.Fatal("conflicting grant download", err)
	}
}
