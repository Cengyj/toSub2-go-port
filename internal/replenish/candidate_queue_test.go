package replenish

import (
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func TestCandidateQueueKeepsOrderAndSkippedReceipts(t *testing.T) {
	base := time.Unix(1700000000, 0).UTC()
	var items []inventory.Item
	for n, id := range []string{"last", "paused", "tried", "first", "repeat", "unknown", "mapping", "wrong", "expired", "retry", "rejected", "existing", "collision", "newer", "older", "a-tie", "removed", "removing", "independent"} {
		when := base.Add(time.Duration(n) * time.Minute)
		items = append(items, inventory.Item{ID: id, Email: id + "@example.invalid", UserID: id, Workspace: "team",
			State: "available", Compatible: []string{"cpa"}, ImportedAt: when, EnabledAt: when})
	}
	items[0].LastClaimAt = base.Add(time.Hour)
	items[1].State = "paused"
	items[4].Email, items[4].UserID = strings.ToUpper(items[3].Email), items[3].UserID
	items[5].UserID = ""
	items[6].ScopedReferences = true
	items[7].Compatible, items[7].UserID = []string{"sub2api"}, ""
	items[8].ExpiresAt = base
	items[9].State = "needs_update"
	items[10].State, items[10].Code = "needs_update", "refresh_rejected"
	items[12].UserID = items[11].UserID
	items[14].EnabledAt, items[15].EnabledAt = items[13].EnabledAt, items[13].EnabledAt
	items[14].ImportedAt, items[15].ImportedAt = base, base
	items[16].RemovedAt, items[17].RemovalRequestedAt = base, base
	items[18].Email = items[5].Email // a skipped item cannot reserve its identity
	listing := Summary{Records: []remote.Record{{Email: items[11].Email, UserID: items[11].UserID, AccountID: "team"}}}
	rng := rand.New(rand.NewPCG(17, 238))
	for _, refresh := range []bool{false, true} {
		p := DefaultPolicy()
		p.RefreshEnabled = refresh
		expected := []string{"first"}
		var skips []UploadResult
		seen := map[string]bool{"tried": true}
		skip := func(id, state, reason string) {
			skips = append(skips, UploadResult{ID: id, State: state, Code: reason, Outcome: "not_sent"})
			seen[id] = true
		}
		skip("repeat", "available", "remote_exists")
		skip("unknown", "available", "user_identity_unknown")
		skip("mapping", "available", "source_mapping_required")
		skip("wrong", "available", "target_incompatible")
		if refresh {
			expected = append(expected, "expired", "retry")
		} else {
			skip("expired", "available", "authorization_expired")
			skip("retry", "needs_update", "authorization_expired")
		}
		skip("rejected", "needs_update", "authorization_expired")
		skip("existing", "available", "remote_exists")
		skip("collision", "available", "identity_conflict")
		expected = append(expected, "a-tie", "older", "newer", "independent", "last")
		for range 16 {
			rng.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })
			before := slices.Clone(items)
			attempted := map[string]bool{"tried": true}
			var run Run
			got := run.planCandidates("cpa", p, inventory.TargetStock{Activity: items}, &uploadOwners{live: remote.NewCandidateIndex("cpa", listing.Records, 0)}, attempted)
			if len(got) != len(expected) || !slices.Equal(skips, run.CandidateSkips) || !maps.Equal(attempted, seen) || !reflect.DeepEqual(before, items) {
				t.Fatalf("refresh %t: queue changed input or receipts, selected %d, skips %v", refresh, len(got), run.CandidateSkips)
			}
			for i, id := range expected {
				if got[i].ID() != id {
					t.Fatalf("refresh %t: position %d got %q, expected %q", refresh, i, got[i].ID(), id)
				}
			}
		}
	}
}
