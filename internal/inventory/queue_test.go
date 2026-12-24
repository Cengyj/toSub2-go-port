package inventory

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// A second handle can republish the same item while an observer holds a
// target-local view. An existing queue view must keep its original identity,
// eligibility and claim version, even after fresh readers replace cache entries.
func TestQueueHoldsOneValidatedScan(t *testing.T) {
	r := publicListFixture(t, 6)
	ctx := t.Context()
	base := "https://queue-review.invalid"
	id := fmt.Sprintf("%064x", 2)
	rec, err := r.load(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	rec.Item.UserID = "fixed-user"
	rec.Item.Workspace = "A"
	rec.Item.Target = "sub2api"
	rec.Item.Instance = base
	rec.Item.History = []Event{{State: "accepted", Target: "sub2api", Instance: base, OperationID: "prior"}}
	if err = r.writeRecord(ctx, r.itemPath(id), rec); err != nil {
		t.Fatal(err)
	}
	stock, err := r.TargetStock(ctx, "cpa", base)
	if err != nil || len(stock.Activity) != 0 || stock.Len() != 6 {
		t.Fatal(err)
	}
	var entry QueueEntry
	for _, q := range stock.Queue() {
		if q.ID() == id {
			entry = q
		}
	}
	oldVersion := entry.ClaimVersion()
	now := time.Now()
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for k := range 800 {
			q := stock.Queue()
			if len(q) != 5 {
				t.Errorf("existing queue changed length at %d", k)
				return
			}
			if state, reason := entry.Eligibility("cpa", false, now); state != "available" || reason != "" {
				t.Errorf("old queue mutated at %d", k)
				return
			}
			if _, usr, workspace := entry.Identity(); usr != "fixed-user" || workspace != "A" || entry.Selection().Revision != oldVersion.Revision {
				t.Error("new record changed an old reference")
				return
			}
		}
	}()
	close(start)
	for k := range 5 {
		rec.Item.Revision++
		rec.Item.State = "paused"
		rec.Item.Compatible[0] = "removed"
		rec.Item.UserID = fmt.Sprint(k)
		rec.Item.History[0].Target = "cpa"
		if err = r.writeRecord(ctx, r.itemPath(id), rec); err != nil {
			t.Fatal(err)
		}
		newer, e := r.TargetStock(ctx, "cpa", base)
		if e != nil || len(newer.Activity) != 1 || len(newer.Queue()) != 4 {
			t.Fatalf("wrong fresh projection %d, err=%v", k, e)
		}
		newer.Activity[0].History[0].OperationID = "detached"
		newer.Activity[0].Compatible[0] = "changed"
	}
	wg.Wait()
	if e := entry.ClaimVersion(); e.ID != oldVersion.ID || e.Revision != oldVersion.Revision || e.Generation != oldVersion.Generation {
		t.Fatal("stale queue silently refreshed")
	}
	got, err := r.Get(ctx, id)
	if err != nil || got.History[0].OperationID != "prior" || got.Compatible[0] != "removed" {
		t.Fatal("cache was changed", err)
	}
}
