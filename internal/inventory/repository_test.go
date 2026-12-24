package inventory

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/testsupport"
)

func TestMain(m *testing.M) {
	os.Exit(testsupport.Run(m))
}

func raw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
func fixtureJWT(fields map[string]any) string {
	return "synthetic." + base64.RawURLEncoding.EncodeToString(raw(fields)) + ".synthetic"
}
func account(n int) map[string]any {
	email := fmt.Sprintf("fixture-%04d@example.invalid", n)
	user := fmt.Sprintf("user-%d", n)
	auth := map[string]any{"chatgpt_account_id": "shared-workspace", "chatgpt_user_id": user, "chatgpt_plan_type": "plus"}
	cred := map[string]any{"email": email, "chatgpt_user_id": user, "chatgpt_account_id": "shared-workspace", "client_id": protocol.DefaultCodexClientID, "plan_type": "plus", "expires_at": "2099-01-01T00:00:00Z",
		"access_token": fixtureJWT(map[string]any{"email": email, "client_id": protocol.DefaultCodexClientID, "https://api.openai.com/auth": auth}),
		"id_token":     fixtureJWT(map[string]any{"email": email, "aud": protocol.DefaultCodexClientID, "https://api.openai.com/auth": auth}), "refresh_token": fmt.Sprintf("private-synthetic-refresh-%04d", n)}
	return map[string]any{"type": "oauth", "platform": "openai", "name": "fixture", "credentials": cred, "extra": map[string]any{"large": json.Number("90071992547409939"), "empty": []any{}, "flag": false, "openai_long_context_billing_enabled": false}, "concurrency": 0, "priority": 0, "rate_multiplier": 0, "auto_pause_on_expired": false}
}
func wrapped(xs ...map[string]any) File {
	return File{Name: "source.json", Data: raw(map[string]any{"type": "sub2api-data", "version": 1, "proxies": []any{}, "accounts": xs})}
}
func native(n int) map[string]any {
	c := account(n)["credentials"].(map[string]any)
	return map[string]any{"type": "codex", "account_id": c["chatgpt_account_id"], "email": c["email"], "access_token": c["access_token"], "refresh_token": c["refresh_token"], "id_token": c["id_token"], "weight": 0}
}

type mockNetwork struct{ calls atomic.Int64 }

func (p *mockNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	p.calls.Add(1)
	return nil, errors.New("fixture network forbidden")
}

// The deterministic synthetic key lets a fresh test subprocess authenticate
// the same temporary fixtures. Production writes private plaintext files.
type fixtureProtector struct {
	openCalls  atomic.Int64
	sealCalls  atomic.Int64
	failOpen   atomic.Bool
	failSealAt atomic.Int64
}

func fixtureAEAD() cipher.AEAD {
	b, _ := aes.NewCipher(bytes.Repeat([]byte{37}, 32))
	a, _ := cipher.NewGCM(b)
	return a
}
func (p *fixtureProtector) SealContext(ctx context.Context, id string, plain, aad []byte) ([]byte, error) {
	if p.sealCalls.Add(1) == p.failSealAt.Load() {
		return nil, credentials.ErrUnavailable
	}
	a := fixtureAEAD()
	n := make([]byte, a.NonceSize())
	if _, e := rand.Read(n); e != nil {
		return nil, e
	}
	return json.Marshal(a.Seal(n, n, plain, aad))
}
func (p *fixtureProtector) OpenContext(ctx context.Context, id string, ct, aad []byte) ([]byte, error) {
	p.openCalls.Add(1)
	if p.failOpen.Load() {
		return nil, errors.New("failed to authenticate fixture")
	}
	var data []byte
	if err := json.Unmarshal(ct, &data); err != nil {
		return nil, errors.New("bad fixture")
	}
	a := fixtureAEAD()
	n := a.NonceSize()
	if len(data) < n {
		return nil, errors.New("bad fixture")
	}
	return a.Open(nil, data[:n], data[n:], aad)
}
func setup(t *testing.T) (*Repository, *fixtureProtector) {
	t.Helper()
	p := new(fixtureProtector)
	r := New(t.TempDir(), p)
	if !r.Available() {
		t.Fatal("protector unavailable")
	}
	return r, p
}
func importItem(t *testing.T, r *Repository, n int) Item {
	t.Helper()
	b, e := r.Import(t.Context(), fmt.Sprintf("batch-%d", n), []File{wrapped(account(n))})
	if e != nil || len(b.Results) != 1 || b.Results[0].Status != "saved" {
		t.Fatalf("import: %v %#v", e, b)
	}
	i, e := r.Get(t.Context(), b.Results[0].ID)
	if e != nil {
		t.Fatal(e)
	}
	return i
}

// writeLegacyPendingItem recreates the pre-enrollment default on disk so that
// recovery and manual actions are also exercised against existing inventories.
func writeLegacyPendingItem(t *testing.T, r *Repository, item Item) Item {
	t.Helper()
	rec, err := r.load(t.Context(), item.ID)
	if err != nil || rec.Item.Code != "SAVED_AVAILABLE" {
		t.Fatalf("newly imported fixture expected: %s %v", rec.Item.Code, err)
	}
	rec.Item.State, rec.Item.Code = "pending", "SAVED_PENDING_ACTIVATION"
	rec.Item.EnabledAt, rec.Item.UseTargetSettings = time.Time{}, false
	last := &rec.Item.History[len(rec.Item.History)-1]
	last.State, last.Code = rec.Item.State, rec.Item.Code
	if err := r.writeRecord(t.Context(), r.itemPath(item.ID), rec); err != nil {
		t.Fatal(err)
	}
	item, err = r.Get(t.Context(), item.ID)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func enableItem(t *testing.T, r *Repository, i Item) {
	t.Helper()
	cs, e := r.Activate(t.Context(), []Selection{{ID: i.ID, Revision: i.Revision}}, true)
	if e != nil || len(cs) != 1 || cs[0].State != "available" {
		t.Fatalf("enable %v %v", cs, e)
	}
}

const instance = "https://target.example.invalid"

func take(t *testing.T, r *Repository, op string) Item {
	t.Helper()
	i, e := r.Claim(t.Context(), "cpa", instance, 1, 1, op)
	if e != nil {
		t.Fatal(e)
	}
	return i
}
func move(t *testing.T, r *Repository, i Item, u Update) Item {
	t.Helper()
	i, e := r.Transition(t.Context(), i.ID, i.OperationID, u)
	if e != nil {
		t.Fatalf("%s: %v", u.State, e)
	}
	return i
}
func TestImportRoundTripAndProjection(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	net := new(mockNetwork)
	previous := http.DefaultTransport
	http.DefaultTransport = net
	t.Cleanup(func() { http.DefaultTransport = previous })
	f := wrapped(account(1), account(2))
	b, e := r.Import(ctx, "import-1", []File{f, {Name: "other.json", Data: raw([]any{native(3), native(1), map[string]any{"type": "oauth", "platform": "anthropic"}})}})
	if e != nil || b.Status != "partial" || len(b.Results) != 5 {
		t.Fatalf("import %v %+v", e, b)
	}
	want := []string{"saved", "saved", "saved", "duplicate", "rejected"}
	for k, x := range b.Results {
		if x.Status != want[k] || x.Status == "saved" && x.Code != "SAVED_AVAILABLE" {
			t.Fatalf("item %d %v", k, x)
		}
	}
	if b.Results[0].ID == b.Results[1].ID || b.Results[0].ID != b.Results[3].ID {
		t.Fatal("workspace/format alias")
	}
	i, e := r.Get(ctx, b.Results[0].ID)
	if e != nil || i.State != "available" || i.EnabledAt.IsZero() || i.ExpiresAt.Year() != 2099 {
		t.Fatal(i, e)
	}
	m, e := r.Material(ctx, i.ID, 1)
	if e != nil {
		t.Fatal(e)
	}
	source, e := object(m.Source)
	if e != nil {
		t.Fatal(e)
	}
	extra := source["extra"].(map[string]any)
	if extra["large"] != json.Number("90071992547409939") || extra["flag"] != false || len(extra["empty"].([]any)) != 0 || source["priority"] != json.Number("0") {
		t.Fatal("source fields changed")
	}
	a, e := m.Account()
	if e != nil || a["concurrency"] != json.Number("0") || a["auto_pause_on_expired"] != false || a["extra"].(map[string]any)["openai_long_context_billing_enabled"] != false {
		t.Fatal("dispatch field conversion")
	}
	if _, ok := a["extra"].(map[string]any)["large"]; ok {
		t.Fatal("source-only extension forwarded")
	}
	original, e := m.Export()
	if e != nil || !bytes.Contains(original, []byte("90071992547409939")) || !bytes.Contains(original, []byte(`"proxies":[]`)) {
		t.Fatal("native export")
	}
	reads := p.openCalls.Load()
	page, e := r.List(ctx, Query{Search: "fixture-", Page: 2, PageSize: 2})
	if e != nil || len(page.Items) != 1 || page.Total != 3 || page.Counts["available"] != 3 {
		t.Fatal(page, e)
	}
	if p.openCalls.Load() != reads {
		t.Fatal("list decrypted material")
	}
	if claimed, err := r.Claim(ctx, "cpa", instance, 1, 1, "already-enabled-rule"); err != nil || claimed.State != "claimed" {
		t.Fatal("could not claim the imported credential", err)
	}
	receipt, e := r.Batch(ctx, b.ID)
	if e != nil || receipt.Results[0] != b.Results[0] {
		t.Fatal(receipt, e)
	}
	secret := account(1)["credentials"].(map[string]any)["refresh_token"].(string)
	if bytes.Contains(raw([]any{i, page, b}), []byte(secret)) {
		t.Fatal("public projection contained token")
	}
	if err := filepath.Walk(r.root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if bytes.Contains(data, []byte(secret)) {
			return errors.New("plaintext material on disk")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if net.calls.Load() != 0 {
		t.Fatal("import contacted a service")
	}
}
func TestDuplicateImportPreservesPausedChoiceAndOriginalReceipt(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	first := importItem(t, r, 17)
	paused, err := r.Activate(ctx, []Selection{{ID: first.ID, Revision: first.Revision}}, false)
	if err != nil || len(paused) != 1 || paused[0].State != "paused" {
		t.Fatal(paused, err)
	}

	restart := New(filepath.Dir(filepath.Dir(r.root)), protector)
	files := []File{wrapped(account(17))}
	duplicate, err := restart.Import(ctx, "duplicate-paused", files)
	if err != nil || len(duplicate.Results) != 1 || duplicate.Results[0].Status != "duplicate" || duplicate.Results[0].ID != first.ID {
		t.Fatal(duplicate, err)
	}
	replay, err := restart.Import(ctx, first.BatchID, files)
	if err != nil || len(replay.Results) != 1 || replay.Results[0].Code != "SAVED_AVAILABLE" {
		t.Fatal("original import receipt changed", replay, err)
	}
	item, err := restart.Get(ctx, first.ID)
	if err != nil || item.State != "paused" || item.Revision != paused[0].Revision {
		t.Fatal("reimport changed the user's pause", item.State, err)
	}
	if _, err := restart.Claim(ctx, "cpa", instance, 1, 1, "after-duplicate"); !errors.Is(err, ErrEmpty) {
		t.Fatal("paused material was claimable after a duplicate import", err)
	}
}

func TestInvalidFormatsAndItemBoundaries(t *testing.T) {
	r, _ := setup(t)
	bad := account(1)
	bad["credentials"].(map[string]any)["client_id"] = protocol.DefaultBPSClientID
	conflict := account(2)
	conflict["extra"].(map[string]any)["chatgpt_user_id"] = "someone-else"
	illegal := account(3)
	illegal["priority"] = "0"
	duplicate := strings.Replace(string(raw(account(4))), `"priority":0`, `"priority":0,"priority":1`, 1)
	deep := strings.Repeat("[", 65) + "0" + strings.Repeat("]", 65)
	b, e := r.Import(t.Context(), "invalid", []File{{Data: json.RawMessage("[" + duplicate + "," + string(raw(account(5))) + "]")}, wrapped(bad, conflict, illegal), {Data: json.RawMessage(`{"type":"sub2api-data","type":"sub2api-data","version":1,"accounts":[]}`)}, {Data: json.RawMessage(deep)}, {Data: json.RawMessage(`{} {}`)}})
	if e != nil || len(b.Results) != 8 {
		t.Fatal(e, b)
	}
	for k, v := range b.Results {
		if (k == 1) != (v.Status == "saved") {
			t.Fatalf("%d %v", k, v)
		}
	}
	if _, e := r.Import(t.Context(), "over", []File{{Data: raw(make([]int, MaxItems+1))}}); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	if _, e := r.Batch(t.Context(), "over"); !errors.Is(e, ErrNotFound) {
		t.Fatal("over-limit created batch")
	}
}
func TestSourceScopedOverrideAndReadback(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	a := account(1)
	a["proxy_id"] = json.Number("90071992547409939")
	a["group_ids"] = []int{123}
	b, e := r.Import(ctx, "batch", []File{wrapped(a)})
	if e != nil || b.Status != "complete" {
		t.Fatal(e, b)
	}
	i, err := r.Get(ctx, b.Results[0].ID)
	if err != nil || i.State != "available" || !i.ScopedReferences || !i.UseTargetSettings || !i.CanPlan("sub2api", false, r.clock()) {
		t.Fatal("imported references did not use saved target settings", i.State, err)
	}
	i = writeLegacyPendingItem(t, r, i)
	for k, s := range []Selection{{ID: i.ID, Revision: i.Revision}, {ID: i.ID, Revision: i.Revision, UseTargetSettings: true}, {ID: i.ID, Revision: i.Revision, UseTargetSettings: true}} {
		cs, e := r.Activate(ctx, []Selection{s}, true)
		if e != nil {
			t.Fatal(e)
		}
		if cs[0].Code != []string{"SOURCE_MAPPING_REQUIRED", "ENABLED_BY_USER", "REVISION_CONFLICT"}[k] {
			t.Fatal(cs)
		}
	}
	m, e := r.Material(ctx, i.ID, 1)
	if e != nil {
		t.Fatal(e)
	}
	x, _ := m.Account()
	if x["proxy_id"] != nil || x["group_ids"] != nil {
		t.Fatal("source IDs leaked")
	}
	p.failOpen.Store(true)
	if _, e = r.Material(ctx, i.ID, 1); !errors.Is(e, ErrDecrypt) {
		t.Fatal(e)
	}
	if _, e = New(filepath.Dir(filepath.Dir(r.root)), nil).Material(ctx, i.ID, 1); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	p.failOpen.Store(false)
	if e = os.Remove(r.materialPath(i.ID, 1)); e != nil {
		t.Fatal(e)
	}
	if _, e = r.Material(ctx, i.ID, 1); !errors.Is(e, ErrMaterialMissing) {
		t.Fatal(e)
	}
}
func TestImportReadbackFailurePartialAndReplay(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	p.failSealAt.Store(2)
	files := []File{wrapped(account(1), account(2))}
	b, e := r.Import(ctx, "partial", files)
	if e != nil || b.Status != "partial" || b.Results[1].Code != "STORAGE_UNAVAILABLE" || b.Results[1].Status != "save_pending" {
		t.Fatal(b, e)
	}
	first, e := r.Get(ctx, b.Results[1].ID)
	if e != nil {
		t.Fatal(e)
	}
	if _, e := r.ConfirmImport(ctx, first.ID, first.Revision); !errors.Is(e, ErrMaterialMissing) {
		t.Fatal(e)
	}
	if _, e := r.Import(ctx, "partial", []File{wrapped(account(8))}); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	b, e = r.Import(ctx, "partial", files)
	if e != nil || b.Status != "complete" {
		t.Fatal(b, e)
	}
	p.failOpen.Store(true)
	b, e = r.Import(ctx, "confirm", []File{wrapped(account(3))})
	if e != nil || b.Results[0].Code != "COMMIT_UNCERTAIN" {
		t.Fatal(b, e)
	}
	p.failOpen.Store(false)
	pending, e := r.Get(ctx, b.Results[0].ID)
	if e != nil {
		t.Fatal(e)
	}
	i, e := r.ConfirmImport(ctx, pending.ID, pending.Revision)
	if e != nil || i.State != "available" || i.Code != "SAVED_AVAILABLE" || i.EnabledAt.IsZero() {
		t.Fatal(e, i)
	}
	b, e = r.Batch(ctx, "confirm")
	if e != nil || b.Results[0].Status != "saved" {
		t.Fatal(e, b)
	}
}

func TestImportRecoveryCannotConfirmLaterReservation(t *testing.T) {
	r, protector := setup(t)
	files := []File{wrapped(account(3))}
	reserve := func(batchID string) Item {
		t.Helper()
		protector.failOpen.Store(true)
		batch, err := r.Import(t.Context(), batchID, files)
		protector.failOpen.Store(false)
		if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "save_pending" {
			t.Fatal("cannot stage unconfirmed import", batch.Status, err)
		}
		item, err := r.Get(t.Context(), batch.Results[0].ID)
		if err != nil || item.State != "save_pending" {
			t.Fatal("missing reservation", err)
		}
		return item
	}
	first := reserve("original-import")
	changes, err := r.Remove(t.Context(), []Selection{{ID: first.ID, Revision: first.Revision}})
	if err != nil || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatal(changes, err)
	}
	second := reserve("restored-import")
	if _, err := r.ConfirmImport(t.Context(), first.ID, first.Revision); !errors.Is(err, ErrConflict) {
		t.Fatal("stale recovery accepted a later import", err)
	}
	still, err := r.Get(t.Context(), second.ID)
	if err != nil || still.State != "save_pending" || still.Revision != second.Revision {
		t.Fatal("stale recovery modified the replacement reservation", err)
	}
	settled, err := r.ConfirmImport(t.Context(), second.ID, second.Revision)
	if err != nil || settled.State != "available" || settled.BatchID != "restored-import" {
		t.Fatal("current recovery could not settle the replacement", err)
	}
}
func TestJournalReceiptQuarantineAndCleanup(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 1)
	enableItem(t, r, i)
	i = take(t, r, "op")
	i = move(t, r, i, Update{State: "claimed", Code: "quality_probe_passed"})
	i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Digest: hashParts("body"), Binding: "bound"})
	if _, err := r.Transition(ctx, i.ID, "other-op", Update{State: "available", Code: "upload_unsent"}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	// The remote receipt is durable, then the local projection write fails.
	receivedAt := r.clock()
	r.clock = func() time.Time { return receivedAt }
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if path == r.itemPath(i.ID) {
			return io.ErrShortWrite
		}
		return write(ctx, path, data)
	}
	_, e := r.Transition(ctx, i.ID, "op", Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
	if e == nil {
		t.Fatal("failed local commit accepted")
	}
	restart := New(filepath.Dir(filepath.Dir(r.root)), p)
	restart.clock = func() time.Time { return receivedAt.Add(3 * time.Hour) }
	reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
	reader.writeFile = func(context.Context, string, []byte) error { t.Fatal("receipt lookup wrote a file"); return nil }
	observed, err := reader.ReadUploadAttempt(ctx, i.ID, i.OperationID)
	if err != nil || !observed.Intent || observed.Result.RemoteID != "42" || observed.Result.State != "accepted" {
		t.Fatal("lost saved receipt before projecting it", observed.Result, err)
	}
	if unchanged, err := reader.Get(ctx, i.ID); err != nil || unchanged.State != "dispatching" || unchanged.Revision != i.Revision {
		t.Fatal("receipt lookup changed the current item", unchanged.State, err)
	}
	i, e = restart.RecoverReceipt(ctx, i.ID, i.OperationID)
	if e != nil || i.State != "accepted" || i.RemoteID != "42" || !i.UploadedAt.Equal(receivedAt) || i.UploadTimeSource != "receipt" {
		t.Fatal(i, e)
	}
	i = move(t, restart, i, Update{State: "quota_pending", Code: "quota_pending"})
	i = move(t, restart, i, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "cleanup1", CleanupConfigVersion: 7, CleanupPolicyVersion: 9})
	i = move(t, restart, i, Update{State: "delete_unknown", Code: "response_lost"})
	i = move(t, restart, i, Update{State: "deleted", Code: "absence_confirmed"})
	if !i.UploadedAt.Equal(receivedAt) || i.UploadTimeSource != "receipt" {
		t.Fatal("cleanup changed the upload receipt time")
	}
	var deleted receipt
	last := i.History[len(i.History)-1]
	_, e = restart.readRecord(ctx, restart.receiptPath(i, "deleted"), &deleted)
	if e != nil || !matchesReceipt(i, deleted) || deleted.ConfigVersion != 1 || deleted.PolicyVersion != 1 ||
		deleted.CleanupConfigVersion != 7 || deleted.CleanupPolicyVersion != 9 || last.CleanupConfigVersion != 7 || last.CleanupPolicyVersion != 9 {
		t.Fatal("deletion receipt or history lost the independent cleanup revisions", e)
	}
	deleted.CleanupPolicyVersion++
	if matchesReceipt(i, deleted) {
		t.Fatal("accepted a cleanup receipt with another policy revision")
	}
	b, e := restart.Import(ctx, "again", []File{{Name: "renamed.json", Data: raw(native(1))}})
	if e != nil || b.Results[0].Status != "duplicate" {
		t.Fatal(e, b)
	}
	cs, _ := restart.Activate(ctx, []Selection{{ID: i.ID, Revision: i.Revision}}, true)
	if cs[0].Code != "STATE_CONFLICT" {
		t.Fatal(cs)
	}
	if _, e := restart.Claim(ctx, "sub2api", instance, 2, 2, "second"); !errors.Is(e, ErrEmpty) {
		t.Fatal(e)
	}
	if got, e := restart.Owned(ctx, i.Email, "cpa", instance, "42"); e != nil || !got {
		t.Fatal(got, e)
	}
}
func returnedGrant(tokens protocol.TokenSet) func(Item) (protocol.TokenSet, error) {
	return func(Item) (protocol.TokenSet, error) { return tokens, nil }
}

func TestRotateUsesOnlyLocalRecovery(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 1)
	enableItem(t, r, i)
	i = take(t, r, "refresh-op")
	newToken := "synthetic-rotated-access"
	_, e := r.Refresh(ctx, i.ID, i.OperationID, func(Item) (protocol.TokenSet, error) {
		write := r.writeFile
		r.writeFile = func(ctx context.Context, path string, data []byte) error {
			if path == r.itemPath(i.ID) {
				return io.ErrShortWrite
			}
			return write(ctx, path, data)
		}
		return protocol.TokenSet{AccessToken: newToken, RefreshToken: "new-private-refresh", ExpiresIn: 3600}, nil
	})
	if e == nil {
		t.Fatal("projection failure skipped")
	}
	restart := New(filepath.Dir(filepath.Dir(r.root)), p)
	i, e = restart.RecoverRotation(ctx, i.ID, i.OperationID)
	if e != nil || i.State != "claimed" || i.Generation != 2 {
		t.Fatal(i, e)
	}
	if _, err := restart.Refresh(ctx, i.ID, i.OperationID, func(Item) (protocol.TokenSet, error) {
		t.Fatal("a resumed claim invoked the one-use refresh a second time")
		return protocol.TokenSet{}, nil
	}); !errors.Is(err, ErrConflict) {
		t.Fatal("completed rotation did not fence its operation", err)
	}
	m, _ := restart.Material(ctx, i.ID, 2)
	x, _ := m.Account()
	if x["credentials"].(map[string]any)["access_token"] != newToken {
		t.Fatal("rotation lost")
	}
	source, err := restart.Download(ctx, i.ID, false)
	if err != nil || bytes.Contains(source, []byte(newToken)) || !bytes.Contains(source, []byte("fixture")) {
		t.Fatal("source export lost imported authorization", err)
	}
	current, err := restart.Download(ctx, i.ID, true)
	if err != nil || !bytes.Contains(current, []byte(newToken)) {
		t.Fatal("current export lost rotated authorization", err)
	}
	b, e := restart.Import(ctx, "old", []File{wrapped(account(1))})
	if e != nil || b.Results[0].Status != "conflict" {
		t.Fatal(b, e)
	}
	i = move(t, restart, i, Update{State: "dispatching", Code: "intent", Digest: hashParts("digest"), Binding: "marker"})
	i = move(t, restart, i, Update{State: "upload_unknown", Code: "timeout"})
	if _, e := restart.Refresh(ctx, i.ID, i.OperationID, returnedGrant(protocol.TokenSet{AccessToken: newToken})); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
}
func TestConcurrentClaimAndFreshProcess(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 1)
	enableItem(t, r, i)
	root := filepath.Dir(filepath.Dir(r.root))
	args := []string{"-test.run=^TestClaimProcessHelper$", "-test.timeout=30s"}
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(os.Environ(), "TOSUB2_INVENTORY_TEST_ROOT="+root)
	stdin, e := cmd.StdinPipe()
	if e != nil {
		t.Fatal(e)
	}
	var child bytes.Buffer
	cmd.Stdout = &child
	cmd.Stderr = &child
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	var consumers sync.WaitGroup
	var wins atomic.Int64
	start := make(chan struct{})
	for _, target := range []string{"sub2api", "cpa"} {
		consumers.Go(func() {
			<-start
			_, e := r.Claim(ctx, target, instance, 1, 1, target)
			if e == nil {
				wins.Add(1)
			} else if !errors.Is(e, ErrEmpty) && !errors.Is(e, ErrConflict) {
				t.Error(e)
			}
		})
	}
	close(start)
	_, _ = stdin.Write([]byte("1"))
	_ = stdin.Close()
	consumers.Wait()
	if e := cmd.Wait(); e != nil {
		t.Fatal(e, child.String())
	}
	if strings.Contains(child.String(), "CHILD_CLAIMED") {
		wins.Add(1)
	}
	if wins.Load() != 1 {
		t.Fatalf("claim winners %d", wins.Load())
	}
	j, e := r.Get(ctx, i.ID)
	if e != nil || j.State != "claimed" {
		t.Fatal(e, j)
	}
}
func TestClaimProcessHelper(t *testing.T) {
	root := os.Getenv("TOSUB2_INVENTORY_TEST_ROOT")
	if root == "" {
		t.Skip("subprocess entry")
	}
	if _, e := io.ReadFull(os.Stdin, make([]byte, 1)); e != nil {
		t.Fatal(e)
	}
	r := New(root, new(fixtureProtector))
	if id := os.Getenv("TOSUB2_INVENTORY_TEST_SELECTION"); id != "" {
		i, err := r.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.ClaimSelected(t.Context(), "sub2api", instance, 1, 1, "child", Selection{ID: id, Revision: i.Revision})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("unexpected result while another process holds the item: %v", err)
		}
		fmt.Println("CHILD_BUSY")
		return
	}
	_, e := r.Claim(t.Context(), "sub2api", instance, 1, 1, "child")
	if e == nil {
		fmt.Println("CHILD_CLAIMED")
	} else if !errors.Is(e, ErrConflict) && !errors.Is(e, ErrEmpty) {
		t.Fatal(e)
	}
}
func TestClaimStorageFailureBoundaries(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprint(after), func(t *testing.T) {
			r, _ := setup(t)
			i := importItem(t, r, 1)
			enableItem(t, r, i)
			write := r.writeFile
			r.writeFile = func(ctx context.Context, path string, data []byte) error {
				if after {
					if e := write(ctx, path, data); e != nil {
						return e
					}
					return privatefile.ErrDurabilityUncertain
				}
				return io.ErrShortWrite
			}
			j, e := r.Claim(t.Context(), "cpa", instance, 1, 1, "claim")
			if e == nil || j.ID != "" {
				t.Fatal("unconfirmed claim escaped")
			}
			j, e = r.Get(t.Context(), i.ID)
			if e != nil || (j.State == "claimed") != after {
				t.Fatal(j, e)
			}
		})
	}
}
func TestExpirationAndUnsentClaim(t *testing.T) {
	r, _ := setup(t)
	a := account(1)
	a["credentials"].(map[string]any)["expires_at"] = "2000-01-01T00:00:00Z"
	b, e := r.Import(t.Context(), "expired", []File{wrapped(a)})
	if e != nil {
		t.Fatal(e)
	}
	i, _ := r.Get(t.Context(), b.Results[0].ID)
	enableItem(t, r, i)
	if _, e = r.Claim(t.Context(), "cpa", instance, 1, 1, "no-refresh"); !errors.Is(e, ErrEmpty) {
		t.Fatal(e)
	}
	i, _ = r.Get(t.Context(), i.ID)
	if i.State != "needs_update" {
		t.Fatal(i)
	}
	i, e = r.Claim(t.Context(), "sub2api", instance, 1, 1, "refresh", true)
	if e != nil || i.State != "claimed" {
		t.Fatal(i, e)
	}
	i = move(t, r, i, Update{State: "available", Code: "revision_changed"})
	i, e = r.Claim(t.Context(), "cpa", instance, 2, 3, "different", true)
	if e != nil || i.ConfigVersion != 2 || i.PolicyVersion != 3 {
		t.Fatal(i, e)
	}
}

func TestUnsentClaimYieldsToNextEnabledIdentity(t *testing.T) {
	for _, state := range []string{"available", "needs_update"} {
		t.Run(state, func(t *testing.T) {
			r, p := setup(t)
			now := time.Now().UTC()
			r.clock = func() time.Time { return now }
			first := importItem(t, r, 1)
			enableItem(t, r, first)
			now = now.Add(time.Second)
			second := importItem(t, r, 2)
			enableItem(t, r, second)
			now = now.Add(time.Second)
			i := take(t, r, "first-attempt")
			if i.ID != first.ID || !i.LastClaimAt.Equal(now) {
				t.Fatal("first claim timestamp", i.ID, i.LastClaimAt)
			}
			i = move(t, r, i, Update{State: state, Code: "request_unsent"})
			// Simulate an older schema-1 file lacking the dedicated timestamp.
			rec, err := r.load(t.Context(), i.ID)
			if err != nil {
				t.Fatal(err)
			}
			rec.Item.LastClaimAt = time.Time{}
			if err := r.writeRecord(t.Context(), r.itemPath(i.ID), rec); err != nil {
				t.Fatal(err)
			}
			restart := New(filepath.Dir(filepath.Dir(r.root)), p)
			next, err := restart.Claim(t.Context(), "sub2api", instance, 1, 1, "next-attempt", true)
			if err != nil || next.ID != second.ID {
				t.Fatal("retrying identity blocked the untried identity", next.ID, err)
			}
		})
	}
}

func TestReturnedRefreshCanRecoverBeforeOrAfterReceiptPublication(t *testing.T) {
	for _, stage := range []string{"memory", "receipt"} {
		t.Run(stage, func(t *testing.T) {
			r, p := setup(t)
			ctx := t.Context()
			i := importItem(t, r, 12)
			enableItem(t, r, i)
			i = take(t, r, "rotate")
			// Fail the refresh-receipt seal, or the next generation's seal after
			// its recoverable response was successfully written and read back.
			n := p.sealCalls.Load() + 1
			if stage == "receipt" {
				n++
			}
			p.failSealAt.Store(n)
			partial, e := r.Refresh(ctx, i.ID, i.OperationID, returnedGrant(protocol.TokenSet{AccessToken: "new-synthetic-access", RefreshToken: "new-synthetic-refresh", ExpiresIn: 2000}))
			if e == nil || partial.State != "refresh_save_pending" {
				t.Fatal(e, partial)
			}
			restart := New(filepath.Dir(filepath.Dir(r.root)), p)
			if _, e := restart.Claim(ctx, "sub2api", instance, 1, 1, "another", true); !errors.Is(e, ErrEmpty) {
				t.Fatal("pending refresh reusable", e)
			}
			if stage == "memory" {
				if _, e := restart.RecoverRotation(ctx, i.ID, "rotate"); !errors.Is(e, ErrMaterialMissing) {
					t.Fatal("invented receipt after process loss", e)
				}
				restart = r
			}
			next, e := restart.RecoverRotation(ctx, i.ID, "rotate")
			if e != nil || next.Generation != 2 || next.State != "claimed" {
				t.Fatal(next, e)
			}
		})
	}
}

func TestReturnedGrantSurvivesUnreadableNextGeneration(t *testing.T) {
	r, p := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 12)
	i = take(t, r, "rotate")
	nextPath := r.materialPath(i.ID, 2)
	calls := 0
	_, err := r.Refresh(ctx, i.ID, i.OperationID, func(Item) (protocol.TokenSet, error) {
		calls++
		// A pre-existing, unreadable destination must be kept intact.
		if err := privatefile.Write(ctx, nextPath, []byte("damaged material")); err != nil {
			t.Fatal(err)
		}
		return protocol.TokenSet{AccessToken: "accepted-new-access", RefreshToken: "accepted-new-refresh"}, nil
	})
	if err == nil {
		t.Fatal("unreadable material was overwritten")
	}
	restart := New(filepath.Dir(filepath.Dir(r.root)), p)
	if data, err := os.ReadFile(nextPath); err != nil || string(data) != "damaged material" {
		t.Fatal("damaged material was not preserved")
	}
	if err := os.Rename(nextPath, filepath.Join(t.TempDir(), "damaged.json")); err != nil {
		t.Fatal(err)
	}
	next, err := restart.RecoverRotation(ctx, i.ID, i.OperationID)
	if err != nil || next.Generation != 2 || calls != 1 {
		t.Fatal("local repair after restart lost the accepted grant", next.State, err)
	}
	source, err := restart.Download(ctx, i.ID, true)
	if err != nil || !bytes.Contains(source, []byte("accepted-new-refresh")) {
		t.Fatal("recovered grant unavailable", err)
	}
}

func TestRefreshProjectionRenameFailureKeepsCommittedGenerationAfterRestart(t *testing.T) {
	r, protector := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 13)
	source, err := r.Download(ctx, i.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	i = take(t, r, "rotation-rename")
	write := r.writeFile
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if err := write(ctx, path, data); err != nil {
			return err
		}
		var saved record
		if path == r.itemPath(i.ID) && json.Unmarshal(data, &saved) == nil && saved.Item.Generation == 2 {
			// The replacement is visible, but the writer cannot confirm its
			// directory entry. Recovery must inspect that published generation.
			return privatefile.ErrDurabilityUncertain
		}
		return nil
	}
	calls := 0
	request := func(Item) (protocol.TokenSet, error) {
		calls++
		return protocol.TokenSet{AccessToken: "renamed-new-access", RefreshToken: "renamed-new-refresh", ExpiresIn: 3600}, nil
	}
	if _, err := r.Refresh(ctx, i.ID, i.OperationID, request); !errors.Is(err, ErrUncertain) {
		t.Fatal("directory sync failure was reported as a completed refresh", err)
	}
	restarted := New(filepath.Dir(filepath.Dir(r.root)), protector)
	current, err := restarted.Get(ctx, i.ID)
	if err != nil || current.Generation != 2 || current.State != "claimed" || current.Code != "ROTATION_CONFIRMED" {
		t.Fatal("a failed response replaced the committed new generation", current.State, current.Generation, err)
	}
	if _, err := restarted.Refresh(ctx, i.ID, i.OperationID, request); !errors.Is(err, ErrConflict) || calls != 1 {
		t.Fatal("the original operation consumed another refresh token", calls, err)
	}
	current = move(t, restarted, current, Update{State: "available", Code: "claim_recovered"})
	if current.Generation != 2 || current.State != "available" {
		t.Fatal("recovery did not release the committed generation", current.State, current.Generation)
	}
	before, err := restarted.Download(ctx, i.ID, false)
	if err != nil || !bytes.Equal(before, source) {
		t.Fatal("refresh recovery changed the original source", err)
	}
	after, err := restarted.Download(ctx, i.ID, true)
	if err != nil || !bytes.Contains(after, []byte("renamed-new-refresh")) {
		t.Fatal("refresh recovery lost the current grant", err)
	}
}

func TestMissingClaimHistoryCannotBeRecreatedFromPreviousFiles(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 1)
	enableItem(t, r, i)
	i = take(t, r, "intent")
	i = move(t, r, i, Update{State: "dispatching", Code: "intent", Digest: hashParts("body"), Binding: "marker"})
	if e := os.Remove(r.itemPath(i.ID)); e != nil {
		t.Fatal(e)
	}
	if e := os.Remove(r.materialPath(i.ID, 1)); e != nil {
		t.Fatal(e)
	}
	b, e := r.Import(ctx, "damaged-copy", []File{wrapped(account(1))})
	if e != nil || b.Results[0].Status != "conflict" {
		t.Fatal(e, b)
	}
	if _, e = r.Get(ctx, i.ID); !errors.Is(e, ErrNotFound) {
		t.Fatal("missing operation history overwritten")
	}
}

func TestOIDCSubjectIsSeparateFromChatGPTUser(t *testing.T) {
	a := account(51)
	c := a["credentials"].(map[string]any)
	id := fixtureJWT(map[string]any{"email": c["email"], "aud": protocol.DefaultCodexClientID, "sub": "separate-OIDC-subject", "auth": map[string]any{"chatgpt_account_id": c["chatgpt_account_id"]}})
	c["id_token"] = id
	c["access_token"] = "opaque-access-token"
	p, code := parseEntry(raw(a), nil)
	if p == nil || p.item.UserID != "user-51" {
		t.Fatal(code)
	}
	delete(c, "chatgpt_user_id")
	p, code = parseEntry(raw(a), nil)
	if p == nil || p.item.UserID != "" {
		t.Fatal("unknown user should remain unknown", code)
	}
}
