package replenish

import (
	"os"
	"reflect"
	"testing"
)

// A status request may lead with a compressed summary. After the user
// asks for an interior page, later visits must not sort all names again.
func TestRunHistoryInteriorOrder(t *testing.T) {
	if !historyVersions || os.Getenv("TOSUB2_HISTORY_CAPACITY") != "1" {
		t.Skip("large fixture requires a versioned reader and explicit opt-in")
	}
	const target = "sub2api"
	const n = 10000
	root, s := seedHistoryPaths(t, n)
	s.deps.Connection = func(string) Connection { return Connection{} }
	peer := historyService(t, root)
	last := historyRun(n - 1)
	if err := commit(t.Context(), s.path(target, "last"), last); err != nil {
		t.Fatal(err)
	}
	checkStatus := func() {
		t.Helper()
		state, err := s.Status(target)
		if err != nil || state.LastRun == nil || !reflect.DeepEqual(*state.LastRun, last) {
			t.Fatal("wrong status", err)
		}
	}
	checkStatus()
	initial := s.history[target]
	if initial == nil || initial.large == nil || len(initial.large.packed) == 0 {
		t.Fatal("fixture did not use a compact status")
	}
	check := func() {
		t.Helper()
		want := fullHistory(t, s, target, "")
		for _, page := range []int{234, 235, 234} {
			got, total, err := s.Runs(target, "", page, 15)
			start := 15 * (page - 1)
			if err != nil || total != len(want) || !reflect.DeepEqual(got, want[start:start+15]) {
				t.Fatal("wrong interior page", page, err)
			}
			if index := s.history[target]; index == nil || index.large != nil || len(index.ranks) != total {
				t.Fatal("interior reads still require reconstructing the entire order")
			}
			checkHistoryBudget(t, s)
		}
		child, count, err := s.Runs(target, "child-synthetic", 1, 15)
		if err != nil || count != 1 || len(child) != 1 || child[0].OperationID != historyRun(0).OperationID {
			t.Fatal("lost owner during representation change", err)
		}
	}
	check()
	// A later status update must not downgrade this same in-budget order.
	last = historyRun(n)
	writeHistoryRun(t, peer, last)
	checkStatus()
	if s.history[target].large != nil {
		t.Fatal("status discarded an active dense order")
	}
	check()
}
