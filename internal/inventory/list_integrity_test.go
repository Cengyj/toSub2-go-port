package inventory

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

// A legacy refusal is an interpretation of two files. A receipt can be
// committed independently without the item's revision or file version changing.
func TestLegacyDeniedUploadRechecksReceiptOnWarmReads(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	i := importItem(t, r, 61)
	claim := take(t, r, "legacy")
	intent := move(t, r, claim, Update{State: "dispatching", Code: "upload_intent", Binding: "local", Digest: hashParts("legacy")})
	refused := move(t, r, intent, Update{State: "quarantined", Code: "management_denied"})
	before, err := os.ReadFile(r.itemPath(i.ID))
	if err != nil {
		t.Fatal(err)
	}
	check := func(state string) Item {
		t.Helper()
		page, err := r.List(ctx, Query{})
		if err != nil || len(page.Items) != 1 || page.Items[0].State != state || page.Counts[state] != 1 {
			t.Fatalf("list expected %s, counts %v, error %v", state, page.Counts, err)
		}
		item, err := r.Get(ctx, i.ID)
		if err != nil || item.State != state || item.Revision != refused.Revision || item.OperationID != claim.OperationID {
			t.Fatalf("detail expected %s, got %s, error %v", state, item.State, err)
		}
		return item
	}
	candidate := check("available")
	ack, err := r.publishReceipt(ctx, intent, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	if item := check("accepted"); item.RemoteID != "42" || item.UploadedAt != ack.ConfirmedAt {
		t.Fatal("lost independent acceptance")
	}
	if _, err := r.ClaimCandidate(ctx, "cpa", instance, 1, 1, "second", candidate, false); !errors.Is(err, ErrEmpty) {
		t.Fatal("new acceptance did not fence a stale candidate", err)
	}
	// This is a valid revision for a deliberate repeat upload or a local
	// removal, but the user never reviewed the independent acceptance.
	stale := Selection{ID: candidate.ID, Revision: candidate.Revision, ExpectedState: candidate.State}
	if _, err := r.ClaimSelected(ctx, "cpa", instance, 1, 1, "manual", stale); !errors.Is(err, SelectionError("state_conflict")) {
		t.Fatal("unreviewed repeat upload was allowed", err)
	}
	if changes, err := r.Remove(ctx, []Selection{stale}); err != nil || changes[0].Code != "STATE_CONFLICT" {
		t.Fatal("unreviewed local removal was allowed", err)
	}
	if _, err := r.Download(ctx, stale.ID, false); err != nil {
		t.Fatal("authorization lost on conflict", err)
	}
	syncDir := r.syncDirectory
	r.syncDirectory = func(string) error { return privatefile.ErrDurabilityUncertain }
	check("quarantined")
	r.syncDirectory = syncDir
	check("accepted")
	path := r.receiptPath(intent, "accepted")
	if err := privatefile.Write(ctx, path, []byte("{")); err != nil {
		t.Fatal(err)
	}
	check("quarantined")
	invalid := ack
	invalid.Update.Code = "malformed code"
	if err := r.writeRecord(ctx, path, invalid); err != nil {
		t.Fatal(err)
	}
	check("quarantined")
	if err := r.writeRecord(ctx, path, ack); err != nil {
		t.Fatal(err)
	}
	check("accepted")
	after, err := os.ReadFile(r.itemPath(i.ID))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("read-only upgrade rewrote the item", err)
	}
}

func TestPublicInventoryListInvalidationAndFallback(t *testing.T) {
	r := publicListFixture(t, 80)
	ctx := t.Context()
	id := fmt.Sprintf("%064x", 3) // deliberately outside page 1
	path := r.itemPath(id)
	dir := filepath.Dir(path)
	read := func(want int) {
		t.Helper()
		page, err := r.List(ctx, Query{})
		if want < 0 {
			if !errors.Is(err, ErrUnavailable) || page.Items != nil {
				t.Fatal("bad entry hidden", err)
			}
		} else if err != nil || page.Total != want {
			t.Fatalf("want %d rows, got %d: %v", want, page.Total, err)
		}
	}
	read(72)
	var rec record
	if _, err := r.readRecord(ctx, path, &rec); err != nil {
		t.Fatal(err)
	}
	rec.Item.Email = "updated@example.invalid"
	rec.Item.Revision++
	if err := r.writeRecord(ctx, path, rec); err != nil {
		t.Fatal(err)
	}
	page, err := r.List(ctx, Query{Search: "UPDATED@EXAMPLE"})
	if err != nil || page.Total != 1 || page.Items[0].ID != id || page.Items[0].Revision != rec.Item.Revision {
		t.Fatal("replacement not visible", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		read(-1)
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
		read(72)
		// Non-regular entries force the Darwin bulk walk to fall back. A
		// temporary file is ignored; a symlink in place of a real item fails.
		tmp := filepath.Join(dir, ".private-synthetic.tmp")
		if err := os.Symlink(path, tmp); err != nil {
			t.Fatal(err)
		}
		read(72)
		if err := os.Remove(tmp); err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(dir, fmt.Sprintf("%064x.json", 81))
		if err := os.Symlink(path, alias); err != nil {
			t.Fatal(err)
		}
		read(-1)
		if err := os.Remove(alias); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	read(71)
	if err := r.writeRecord(ctx, path, rec); err != nil {
		t.Fatal(err)
	}
	read(72)
	snapshot, err := r.Snapshot(ctx)
	if err != nil || len(snapshot) != 80 || !slices.IsSortedFunc(snapshot, func(a, b Item) int { return strings.Compare(a.ID, b.ID) }) {
		t.Fatal("snapshot order or tombstones changed", err)
	}
	snapshot[2].History[0].State = "changed"
	snapshot[2].Compatible[0] = "changed"
	detail, err := r.Get(ctx, id)
	if err != nil || detail.History[0].State != "available" || detail.Compatible[0] != "cpa" {
		t.Fatal("snapshot alias", err)
	}
}

// Use an independent writer and concurrent queries. A visible page must be
// complete and its count must describe the revision on that page. A read
// racing a replacement may fail closed, but the last committed write must
// be visible immediately to an already warm repository.
func TestPublicInventoryListConcurrentPublication(t *testing.T) {
	r := publicListFixture(t, 100)
	ctx := t.Context()
	writer := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
	id := fmt.Sprintf("%064x", 99)
	path := r.itemPath(id)
	rec, err := writer.load(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := r.List(ctx, Query{}); err != nil || p.Total != 90 {
		t.Fatal("warm-up", err)
	}
	read := func(final int64) {
		p, err := r.List(ctx, Query{})
		if err != nil {
			if final != 0 || !errors.Is(err, ErrUnavailable) || p.Items != nil || p.Total != 0 {
				t.Error("invalid read failure", err)
			}
			return
		}
		pos := slices.IndexFunc(p.Items, func(row Item) bool { return row.ID == id })
		if pos < 0 || p.Total != 90 || len(p.Items) != 25 {
			t.Error("incomplete list")
			return
		}
		row := p.Items[pos]
		count := int(1 - row.Revision%2)
		if final != 0 && row.Revision != final || (row.State == "paused") != (count == 1) || p.Counts["paused"] != count || p.Counts["available"] != 90-count {
			t.Error("mixed publication")
		}
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 3 {
		wg.Go(func() {
			<-start
			for range 15 {
				read(0)
			}
		})
	}
	close(start)
	for rev := int64(2); rev <= 6; rev++ {
		rec.Item.Revision = rev
		rec.Item.State = "available"
		if rev%2 == 0 {
			rec.Item.State = "paused"
		}
		if err := writer.writeRecord(ctx, path, rec); err != nil {
			wg.Wait()
			t.Fatal(err)
		}
	}
	wg.Wait()
	read(6)
}

// An external restore may replace the entire items directory. The cache
// must not keep every earlier inventory alive for the life of the service.
func TestInventoryCacheDropsRetiredDirectory(t *testing.T) {
	r := publicListFixture(t, 5)
	ctx := t.Context()
	records, err := r.scanRecords(ctx)
	if err != nil || len(records) != 5 {
		t.Fatal(err)
	}
	// Some platforms conservatively decline to cache recent files. Seed
	// untrusted entries there to exercise eviction without sleeping.
	for _, row := range records {
		if r.cache == nil {
			r.cache = make(map[string]cachedRecord)
		}
		if _, ok := r.cache[row.Item.ID]; !ok {
			r.cache[row.Item.ID] = cachedRecord{record: row}
		}
	}
	dir := filepath.Dir(r.itemPath("unused"))
	if err := os.Rename(dir, dir+"-retired"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	keep := fmt.Sprintf("%064x", 2)
	if err := os.Rename(filepath.Join(dir+"-retired", keep+".json"), r.itemPath(keep)); err != nil {
		t.Fatal(err)
	}
	page, err := r.List(ctx, Query{})
	if err != nil || page.Total != 1 || page.Items[0].ID != keep || len(r.cache) > 1 {
		t.Fatal("old rows retained after replacement", err)
	}
	for id := range r.cache {
		if id != keep {
			t.Fatal("unrelated cache entry retained")
		}
	}
	if err := os.Rename(dir, dir+"-empty"); err != nil {
		t.Fatal(err)
	}
	if page, err := r.List(ctx, Query{}); err != nil || page.Total != 0 || len(r.cache) != 0 {
		t.Fatal("absent directory retained stale rows", err)
	}
	// Eviction affects only new requests. References already in use by a
	// reader are immutable and must remain intact.
	if len(records) != 5 || records[0].Item.History[0].Code != "synthetic" {
		t.Fatal("eviction mutated a concurrent read")
	}
}
