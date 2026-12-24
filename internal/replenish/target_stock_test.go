package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/privatefile"
)

// Apply a delayed rejection from the current operation under the original
// receipt and item locks. The already-read stock must reflect the new revision.
func TestStockSeesReconciledRejection(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			ctx := t.Context()
			x, intent, r := responseIntent(t, target)
			other := x.addDistinctStock(t, "unrelated")
			namespace, err := accountlock.DirectoryIdentity(x.svc.dataRoot)
			if err != nil {
				t.Fatal(err)
			}
			release, err := accountlock.Acquire("https://credential-inventory.invalid", namespace+"/item/"+intent.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = x.repo.Transition(ctx, intent.ID, intent.OperationID, inventory.Update{State: "available", Code: "management_forbidden"})
			if unlockErr := release(); unlockErr != nil {
				t.Fatal(unlockErr)
			}
			if !errors.Is(err, inventory.ErrConflict) {
				t.Fatal("expected projection lock", err)
			}
			stock, err := x.repo.TargetStock(ctx, target, x.c.BaseURL)
			if err != nil || stock.Len() != 2 || len(stock.Activity) != 1 || stock.Activity[0].ID != intent.ID {
				t.Fatal("wrong projection", err)
			}
			if q := stock.Queue(); len(q) != 1 || q[0].ID() != other.ID {
				t.Fatal("unsettled grant is not eligible")
			}
			if _, err = x.svc.reconcile(ctx, target, x.c, stock.Activity, Summary{At: time.Now(), Complete: true}, false, &r); err != nil {
				t.Fatal(err)
			}
			restored, err := x.repo.Get(ctx, intent.ID)
			if err != nil || restored.State != "available" || restored.Revision <= intent.Revision {
				t.Fatal(restored.State, err)
			}
			after := r.planCandidates(target, x.p, stock, &uploadOwners{live: remote.NewCandidateIndex(target, nil, 0)}, map[string]bool{})
			if len(after) != 2 || !slices.ContainsFunc(after, func(q inventory.QueueEntry) bool {
				return q.ID() == intent.ID && q.Selection().Revision == restored.Revision
			}) {
				t.Fatal("lost recovered selection")
			}
			if x.f.creates+x.f.deletes+x.calls != 0 {
				t.Fatal("unexpected remote work")
			}
		})
	}
}

func TestTargetStockDifferential(t *testing.T) {
	x := setup(t)
	dir := filepath.Join(x.svc.dataRoot, "credential-inventory", "v1", "items")
	if err := privatefile.EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	var items []inventory.Item
	var o Summary
	for n := range 120 {
		id := advanceKey(fmt.Sprintf("candidate-%03d", n))
		at := time.Unix(int64(n%13), 0).UTC()
		item := inventory.Item{ID: id, State: "available", Email: fmt.Sprintf("address-%d@example.invalid", n%87), UserID: fmt.Sprint(n), Workspace: "workspace", Generation: 1, Revision: 2, ImportedAt: at, EnabledAt: at, Compatible: []string{"cpa", "sub2api"}, History: []inventory.Event{{State: "available"}}}
		if n%9 == 0 {
			item.LastClaimAt = at.Add(time.Hour)
		}
		if n%11 == 0 {
			item.UserID = ""
		}
		if n%19 == 0 {
			item.Compatible = []string{"sub2api"}
		}
		if n%6 == 0 {
			o.Records = append(o.Records, remote.Record{Email: item.Email, UserID: item.UserID, AccountID: item.Workspace})
		}
		switch n % 5 {
		case 1:
			item.Target, item.Instance = "cpa", x.c.BaseURL
		case 2:
			item.Target, item.Instance = "sub2api", x.c.BaseURL
		case 3:
			item.Target, item.Instance = "cpa", "https://different.invalid"
		}
		if n%7 == 0 {
			item.History = append(item.History, inventory.Event{State: "accepted", OperationID: "earlier-use", Target: "sub2api", Instance: x.c.BaseURL, RemoteID: fmt.Sprint(n + 1)})
		}
		schema := 1
		switch n % 12 {
		case 1:
			item.State = "paused"
		case 2:
			item.State = "pending"
		case 3:
			item.State = "needs_update"
		case 4:
			item.State = "needs_update"
			item.Code = "refresh_rejected"
		case 5:
			schema = 3
			item.RemovalRequestedAt = at
		case 6:
			schema = 3
			item.RemovalRequestedAt, item.RemovedAt = at, at
		}
		raw, err := json.Marshal(map[string]any{"schema": schema, "fingerprint": id, "materialOperation": "synthetic", "item": item})
		if err != nil {
			t.Fatal(err)
		}
		if err := privatefile.Write(t.Context(), filepath.Join(dir, id+".json"), raw); err != nil {
			t.Fatal(err)
		}
		items = append(items, item)
	}
	for _, target := range []string{"cpa", "sub2api"} {
		for _, instance := range []string{x.c.BaseURL, "https://different.invalid", ""} {
			stock, err := x.repo.TargetStock(t.Context(), target, instance)
			if err != nil {
				t.Fatal(err)
			}
			original, err := x.repo.Snapshot(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if stock.Len() != len(original) {
				t.Fatal("stock length")
			}
			var wantCounts StockShortfall
			for _, i := range original {
				if !i.RemovedAt.IsZero() {
					continue
				}
				wantCounts.Total++
				if i.State == "paused" {
					wantCounts.Paused++
				}
				if i.State == "pending" {
					wantCounts.Pending++
				}
			}
			if *summarizeStock(stock) != wantCounts {
				t.Fatal("changed shortage totals")
			}
			for _, refresh := range []bool{false, true} {
				p := DefaultPolicy()
				p.RefreshEnabled = refresh
				prior := map[string]bool{items[0].ID: true, items[3].ID: true}
				next := maps.Clone(prior)
				var before, after Run
				want := before.referenceCandidates(target, p, original, o, prior)
				got := after.planCandidates(target, p, stock, &uploadOwners{live: remote.NewCandidateIndex(target, o.Records, 0)}, next)
				if len(got) != len(want) || !slices.Equal(before.CandidateSkips, after.CandidateSkips) || !maps.Equal(prior, next) {
					t.Fatal("changed skip reason, order or count")
				}
				for n, q := range got {
					v := q.ClaimVersion()
					if q.ID() != want[n].ID || q.Selection().Revision != want[n].Revision || v.Generation != want[n].Generation {
						t.Fatal("changed queue or generation")
					}
					if v.Compatible != nil || v.History != nil || v.AutoInspection != nil {
						t.Fatal("exposed mutable projection")
					}
					v.ID = "changed"
				}
				again, err := x.repo.Snapshot(t.Context())
				if err != nil || !reflect.DeepEqual(again, original) {
					t.Fatal("mutation of cache", err)
				}
			}
		}
	}
	stop, cancel := context.WithCancel(t.Context())
	cancel()
	if s, err := x.repo.TargetStock(stop, "cpa", x.c.BaseURL); !errors.Is(err, context.Canceled) || s.Len() != 0 {
		t.Fatal("canceled view exposed")
	}
	if err := os.WriteFile(filepath.Join(dir, items[0].ID+".json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := x.repo.TargetStock(t.Context(), "cpa", x.c.BaseURL); err == nil || s.Len() != 0 {
		t.Fatal("unrelated damaged file omitted")
	}
}

func (r *Run) referenceCandidates(target string, p Policy, items []inventory.Item, o Summary, attempted map[string]bool) []*inventory.Item {
	// The caller owns this snapshot. Sort only references to queue entries,
	// leaving both the inventory order and all item projections unchanged.
	ordered := make([]*inventory.Item, 0, len(items))
	for n := range items {
		item := &items[n]
		if (item.State == "available" || item.State == "needs_update") &&
			item.RemovalRequestedAt.IsZero() && item.RemovedAt.IsZero() {
			ordered = append(ordered, item)
		}
	}
	slices.SortFunc(ordered, (*inventory.Item).CompareCandidate)
	candidates := ordered[:0]
	var identities *remote.CandidateIndex
	now := time.Now()
	for _, item := range ordered {
		if attempted[item.ID] {
			continue
		}
		reason := ""
		if !item.CanPlan(target, p.RefreshEnabled, now) {
			switch {
			case !slices.Contains(item.Compatible, target):
				reason = "target_incompatible"
			case item.ScopedReferences && !item.UseTargetSettings:
				reason = "source_mapping_required"
			case item.UserID == "":
				reason = "user_identity_unknown"
			default:
				reason = "authorization_expired"
			}
		} else {
			if identities == nil {
				identities = remote.NewCandidateIndex(target, o.Records, len(ordered))
			}
			reason = identities.CheckAndAdd(item.Email, item.UserID, item.Workspace)
		}
		if reason != "" {
			attempted[item.ID] = true
			r.CandidateSkips = append(r.CandidateSkips, UploadResult{ID: item.ID, State: item.State, Code: reason, Outcome: "not_sent"})
			continue
		}
		candidates = append(candidates, item)
	}
	return candidates
}
