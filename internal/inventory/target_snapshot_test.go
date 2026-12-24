package inventory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"
)

// An earlier upload remains relevant even when another target, local removal
// or later generation owns the visible state. A journal that is included must
// keep predecessor events, not just the subset belonging to this target.
func TestTargetSnapshotPreservesInterleavedHistory(t *testing.T) {
	r := publicListFixture(t, 10)
	ctx := t.Context()
	for n := range 10 {
		id := fmt.Sprintf("%064x", n+1)
		rec, err := r.load(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		row := &rec.Item
		for k := range n % 5 {
			target, instance := "cpa", "https://one.invalid"
			if k%2 == 1 {
				target = "sub2api"
			}
			if k > 1 {
				instance = "https://two.invalid"
			}
			at := time.Unix(int64(10*k+1), 0).UTC()
			event := Event{State: "claimed", Code: "CLAIMED", OperationID: fmt.Sprintf("op-%d", k), Target: target, Instance: instance, Generation: 1, At: at}
			row.History = append(row.History, event)
			event.State, event.Code, event.Binding, event.RemoteID = "accepted", "remote_accepted", event.OperationID, fmt.Sprint(k+1)
			row.History = append(row.History, event)
		}
		if err := r.writeRecord(ctx, r.itemPath(id), rec); err != nil {
			t.Fatal(err)
		}
	}
	full, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"cpa", "sub2api"} {
		for _, instance := range []string{"", "https://one.invalid", "https://two.invalid", "https://absent.invalid"} {
			stock, err := r.TargetStock(ctx, target, instance)
			if err != nil || stock.Len() != len(full) {
				t.Fatal("missing items", err)
			}
			remaining := make(map[string]bool, len(stock.local))
			for _, record := range stock.local {
				remaining[record.Item.ID] = true
			}
			n := 0
			for i, source := range full {
				relevant := source.Target == target && (instance == "" || instance == source.Instance) ||
					slices.ContainsFunc(source.History, func(event Event) bool {
						return event.OperationID != "" && event.Target == target && (instance == "" || instance == event.Instance)
					})
				if !relevant {
					if !remaining[source.ID] {
						t.Fatal("local row missing from stock")
					}
					for _, historical := range []bool{false, true} {
						if len(referenceTargetUses(source, target, instance, historical)) != 0 {
							t.Fatal("local row contributed to ownership")
						}
					}
					continue
				}
				if n >= len(stock.Activity) || !reflect.DeepEqual(stock.Activity[n], source) {
					t.Fatal("target activity lost public data or changed order")
				}
				got := &stock.Activity[n]
				for _, historical := range []bool{false, true} {
					if !slices.Equal(slices.Collect(got.TargetUses(target, instance, historical)), referenceTargetUses(source, target, instance, historical)) {
						t.Fatalf("ownership changed for %s %s row %d", target, instance, i)
					}
				}
				got.History[0].Code = "mutated"
				got.Compatible[0] = "mutated"
				n++
			}
			if n != len(stock.Activity) {
				t.Fatal("unrelated activity in target projection")
			}
		}
	}
	for _, row := range full {
		state, err := r.GetState(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		expect := row
		expect.History = nil
		if !reflect.DeepEqual(state, expect) {
			t.Fatal("selection differs from detail")
		}
		state.Compatible[0] = "mutated"
	}
	if after, err := r.Snapshot(ctx); err != nil || !reflect.DeepEqual(after, full) {
		t.Fatal("returned values share cache", err)
	}
	stop, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.TargetStock(stop, "cpa", ""); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation lost", err)
	}
}

func TestTargetActivityKeepsCurrentAndPriorOwners(t *testing.T) {
	r := publicListFixture(t, 12)
	ctx := t.Context()
	const base = "https://destination.invalid"
	id := func(n int) string { return fmt.Sprintf("%064x", n) }
	// Row 1 is a local tombstone. Row 2 is a pre-history current assignment.
	// Row 3 is currently assigned elsewhere. The other rows include one
	// current use of a different instance and one other target's upload.
	for n := 1; n <= 5; n++ {
		rec, err := r.load(ctx, id(n))
		if err != nil {
			t.Fatal(err)
		}
		i := &rec.Item
		i.Target, i.Instance = "cpa", base
		if n == 3 || n == 5 {
			i.Target = "sub2api"
		}
		if n == 4 {
			i.Instance = "https://other.invalid"
		}
		if n != 2 {
			event := i.event(time.Unix(2, 0), "accepted", "remote_accepted")
			event.OperationID = fmt.Sprintf("previous-%d", n)
			if n == 3 {
				event.Target = "cpa"
			}
			i.History = append(i.History, event)
		}
		if err = r.writeRecord(ctx, r.itemPath(i.ID), rec); err != nil {
			t.Fatal(err)
		}
	}
	full, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		dest string
		want []Item
	}{{base, full[:3]}, {"", full[:4]}, {"https://other.invalid", full[3:4]}, {"https://unused.invalid", full[:0]}} {
		rows, total, err := r.TargetActivity(ctx, "cpa", test.dest)
		if err != nil || total != len(full) || !reflect.DeepEqual(rows, test.want) {
			t.Fatalf("activity scope %q count %d/%d: %v", test.dest, len(rows), total, err)
		}
		for k := range rows {
			rows[k].Compatible[0] = "changed"
			rows[k].History[0].Code = "changed"
		}
	}
	if check, err := r.Snapshot(ctx); err != nil || !reflect.DeepEqual(check, full) {
		t.Fatal("caller changed public projection", err)
	}
	// Unrelated unreadable rows may hide a past operation. Never return a
	// partial set of owners or an apparently empty authoritative inventory.
	if err := os.WriteFile(r.itemPath(id(12)), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if rows, _, err := r.TargetActivity(ctx, "cpa", base); err == nil || rows != nil {
		t.Fatal("damaged row hidden by target filtering")
	}
}
