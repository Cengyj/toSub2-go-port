package inventory

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestUploadTimeRequiresLocalConfirmation(t *testing.T) {
	ctx := t.Context()
	r, _ := setup(t)
	i := importItem(t, r, 1)
	checkAbsent := func(stage string, item Item) {
		t.Helper()
		var projection map[string]json.RawMessage
		if err := json.Unmarshal(raw(item), &projection); err != nil || projection["uploadedAt"] != nil || projection["uploadTimeSource"] != nil {
			t.Fatalf("%s exposed upload time without confirmation", stage)
		}
	}
	checkAbsent("import", i)
	enableItem(t, r, i)
	i = take(t, r, "unknown-upload")
	i = move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Binding: "bound", Digest: hashParts("fixture-dispatch")})
	checkAbsent("intent", i)
	i = move(t, r, i, Update{State: "upload_unknown", Code: "upload_result_unknown"})
	checkAbsent("unknown outcome", i)
	confirmed := i.ImportedAt.Add(6 * time.Hour)
	r.clock = func() time.Time { return confirmed }
	i = move(t, r, i, Update{State: "accepted", Code: "remote_binding_confirmed", RemoteID: "42"})
	r.clock = func() time.Time { return confirmed.Add(time.Hour) }
	i = move(t, r, i, Update{State: "verified", Code: "remote_verified"})
	if i.UploadTimeSource != "confirmation" || !i.UploadedAt.Equal(confirmed) {
		t.Fatal("later verification replaced the first bound confirmation")
	}

	existing := importItem(t, r, 2)
	enableItem(t, r, existing)
	existing = take(t, r, "existing-account")
	existing = move(t, r, existing, Update{State: "existing", Code: "remote_exists", RemoteID: "53"})
	checkAbsent("already present from another source", existing)

	// The item projection must not borrow a missing timestamp from a
	// historical event. Its individual receipt still records the upload.
	old, err := r.load(ctx, i.ID)
	if err != nil {
		t.Fatal(err)
	}
	old.Item.UploadedAt, old.Item.UploadTimeSource, old.Item.LastClaimAt = time.Time{}, "", time.Time{}
	// A different operation's earlier event cannot supply this upload's time.
	wrong := old.Item.History[len(old.Item.History)-2]
	wrong.OperationID, wrong.At = "different-upload", confirmed.Add(-time.Hour)
	old.Item.History = append([]Event{wrong}, old.Item.History...)
	if err := r.writeRecord(ctx, r.itemPath(i.ID), old); err != nil {
		t.Fatal(err)
	}
	readonly := New(filepath.Dir(filepath.Dir(r.root)), nil)
	readonly.writeFile = func(context.Context, string, []byte) error {
		t.Fatal("reading historical timestamps attempted to write")
		return ErrUnavailable
	}
	page, err := readonly.List(ctx, Query{Search: i.ID})
	if err != nil || len(page.Items) != 1 || len(page.Items[0].History) != 0 || !page.Items[0].LastClaimAt.IsZero() {
		t.Fatalf("list backfilled a missing claim clock: %v", err)
	}
	checkAbsent("list", page.Items[0])
	detail, err := readonly.Get(ctx, i.ID)
	if err != nil || !detail.LastClaimAt.IsZero() {
		t.Fatalf("detail backfilled a missing claim clock: %v", err)
	}
	checkAbsent("detail", detail)
	receipt := detail.UploadAttempt(i.OperationID).Result
	if !receipt.UploadedAt.Equal(confirmed) || receipt.UploadTimeSource != "confirmation" {
		t.Fatal("the original upload lost its own confirmation clock")
	}
}
