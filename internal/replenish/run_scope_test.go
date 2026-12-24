package replenish

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Count the fixed object and the capacities of all backing stores, not just
// their used lengths. Fail if an index starts keeping names, Runs or maps.
func historyFootprint(t *testing.T, index *runIndex) uintptr {
	t.Helper()
	var backing func(reflect.Value) uintptr
	backing = func(v reflect.Value) uintptr {
		var bytes uintptr
		switch v.Kind() {
		case reflect.Array:
			if v.Type().Elem().Kind() != reflect.Uint8 {
				for i := range v.Len() {
					bytes += backing(v.Index(i))
				}
			}
		case reflect.Struct:
			for i := range v.NumField() {
				bytes += backing(v.Field(i))
			}
		case reflect.Pointer:
			if !v.IsNil() {
				bytes += v.Elem().Type().Size() + backing(v.Elem())
			}
		case reflect.Slice:
			switch v.Type().Elem().Kind() {
			case reflect.Uint8, reflect.Uint16:
				bytes += uintptr(v.Cap()) * v.Type().Elem().Size()
			default:
				t.Fatalf("unexpected index buffer: %s", v.Type())
			}
		case reflect.Int, reflect.Uint32, reflect.Uint64, reflect.Bool:
		default:
			t.Fatalf("unexpected retained state: %s", v.Type())
		}
		return bytes
	}
	return backing(reflect.ValueOf(index))
}

func checkHistoryBudget(t *testing.T, s *Service) {
	t.Helper()
	// The old upper bound was three sets of 16,384 ranks (2 bytes) and
	// lossless instants (up to 14 bytes), even before the group headers.
	var total uintptr
	for target, idx := range s.history {
		if !validTarget(target) || !idx.valid(target) || cap(idx.ranks) > maxIndexedRuns {
			t.Fatalf("unbounded or invalid scope %q", target)
		}
		total += historyFootprint(t, idx)
	}
	if total > 2*352<<10 {
		t.Fatalf("retained %d bytes, exceeds two target budgets", total)
	}
}

func TestRunHistoryCombinedUsesValidatedTargetOrders(t *testing.T) {
	_, s := seedHistoryPaths(t, 57)
	for i := range 39 {
		r := historyRun(i)
		r.At = historyRun(i % 4).At
		r.Target = "cpa"
		// A suffix matters when one operation ID prefixes the next.
		r.OperationID = "same-name" + strings.Repeat("-", i)
		writeHistoryRun(t, s, r)
	}
	for _, target := range []string{"sub2api", "cpa", "", "cpa", ""} {
		want := fullHistory(t, s, target, "")
		for _, size := range []int{1, 15, 100} {
			for start := 0; start < len(want)+size; start += size {
				rows, n, err := s.Runs(target, "", 1+start/size, size)
				if err != nil || n != len(want) || !reflect.DeepEqual(rows, want[min(start, n):min(start+size, n)]) {
					t.Fatal("global ordering diverged", target, start, size, n, err)
				}
			}
		}
		checkHistoryBudget(t, s)
	}
}

func TestRunHistoryLookupChecksOwnershipAndOffPageDamage(t *testing.T) {
	root, s := seedHistoryPaths(t, 270)
	peer := historyService(t, root)
	const child = "owner-multi"
	for i := range 46 {
		r := historyRun(i)
		r.At = historyRun(i % 4).At
		if i%3 == 0 {
			r.Target = "cpa"
		}
		switch i % 5 {
		case 0:
			r.ReceiptChecks = []ReceiptCheck{{OperationID: child}}
		case 1:
			r.Claims = []ClaimRef{{OperationID: child}, {OperationID: child}}
		default:
			r.Results = []UploadResult{{OperationID: child}}
		}
		writeHistoryRun(t, peer, r)
	}
	check := func(id string) {
		t.Helper()
		for _, target := range []string{"sub2api", "cpa", ""} {
			want := fullHistory(t, s, target, id)
			for p := 1; p <= 4; p++ {
				got, n, err := s.Runs(target, id, p, 15)
				start := min((p-1)*15, len(want))
				if err != nil || n != len(want) || !reflect.DeepEqual(got, want[start:min(start+15, len(want))]) {
					t.Fatal("lookup mismatch", target, p, n, len(want), err)
				}
			}
		}
	}
	check(child)
	check("not-owned")
	// Exact IDs suppress child matches only in the same target.
	direct := historyRun(800)
	direct.OperationID, direct.Target = child, "cpa"
	writeHistoryRun(t, peer, direct)
	check(child)
	r := historyRun(90)
	path := s.runPath(r.Target, r.OperationID)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[0] = '!'
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{child, "not-owned"} {
		if got, n, err := s.Runs("", id, 1, 15); !errors.Is(err, ErrStorage) || got != nil || n != 0 {
			t.Fatal("damaged noncandidate went unnoticed", id, n, err)
		}
	}
	r.Claims = []ClaimRef{{OperationID: child}}
	writeHistoryRun(t, peer, r)
	check(child)
	r.Claims = nil
	writeHistoryRun(t, peer, r)
	check(child)
	checkHistoryBudget(t, s)
}

func TestRunHistoryChildWaitIsCancelableAndDirectBypassesScan(t *testing.T) {
	if !historyVersions {
		t.Skip("no versioned scan")
	}
	_, s := seedHistoryPaths(t, 5)
	s.historyWalk[1] <- struct{}{}
	defer func() { <-s.historyWalk[1] }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if rows, n, err := s.RunsContext(ctx, "sub2api", historyRun(0).OperationID, 1, 15); err != nil || n != 1 || len(rows) != 1 {
		t.Fatal("direct lookup waited for an unrelated scan", n, err)
	}
	wait, stop := context.WithCancel(ctx)
	defer stop()
	budget := &cancelSecondWalk{wait, 0, stop}
	if rows, n, err := s.RunsContext(budget, "", "child-synthetic", 1, 15); !errors.Is(err, context.Canceled) || rows != nil || n != 0 || len(s.historyWalk[0]) != 0 {
		t.Fatal("child lookup did not respect read admission", n, err)
	}
}

func TestRunHistoryBudgetAndUnretainedGroups(t *testing.T) {
	// Deliberately use expensive nanosecond deltas in a shuffled walk.
	// At least one group must not fit. Its full order must be unavailable
	// without invalidating the independently verified group version.
	const n = 32768
	w := new(runWalk)
	const rows = n / runGroups
	keys := make([]time.Time, n)
	for i := range keys {
		keys[i] = time.Unix(1_700_000_000+int64(i%2)*1_000_000_000, int64(i+1)).UTC()
		w.stamps[i/rows].count++
	}
	idx := &runIndex{groups: w.stamps, owners: new(runOwnerHints)}
	idx.packGroupInstants(keys)
	omitted, retained := 0, 0
	for i, group := range idx.large.byGroup {
		idx.owners[i] = make([]byte, ownerGroupBytes)
		if len(group) == 0 {
			omitted++
			if idx.groups[i].volatile || decodeRunTimes(group, 0, rows) != nil {
				t.Fatal("a missing time stream was treated as an untrusted version or a complete order")
			}
			continue
		}
		retained += cap(group)
		times := (&runIndex{times: group}).readTimes(0, rows)
		for j := range rows {
			if !times[j].Equal(keys[i*rows+j]) {
				t.Fatal("group instant changed", i, j)
			}
		}
	}
	if omitted == 0 || omitted == runGroups || retained > runTimeBudget || historyFootprint(t, idx) > 352<<10 {
		t.Fatal("partial coverage and retention", omitted, retained)
	}
	idx.seal = idx.checksum("cpa")
	if !idx.valid("cpa") || idx.valid("sub2api") {
		t.Fatal("scope mismatch")
	}
	idx.large.byGroup[0][0]++
	if idx.valid("cpa") {
		t.Fatal("damaged time summary remained valid")
	}
	idx.large.byGroup[0][0]--
	idx.large.head[5]++
	if idx.valid("cpa") {
		t.Fatal("damaged head remained valid")
	}
	idx.large.head[5]--
	idx.owners[3][10]++
	if idx.valid("cpa") {
		t.Fatal("damaged child candidates remained valid")
	}
	// Even a dense history with incompressible instants and a full
	// per-group filter must stay inside the same per-target allocation cap.
	dense := &runIndex{ranks: make([]uint16, maxIndexedRuns), times: make([]byte, 14*maxIndexedRuns), owners: idx.owners}
	if historyFootprint(t, dense) > 352<<10 {
		t.Fatal("dense budget exceeded")
	}
}

func TestRunHistoryOwnerFilterFolding(t *testing.T) {
	w := &runWalk{query: "lookup-id"}
	w.stamps[1].count = 3 * ownerGroupBytes
	for i := range w.stamps[1].count {
		r := Run{Claims: []ClaimRef{{OperationID: "other-id"}}, Results: []UploadResult{{OperationID: "lookup-id"}}}
		if !w.recordOwners(1, i, &r) || !r.ownsUploadOperation(w.query) {
			t.Fatal("lost folded candidate", i)
		}
	}
	bits := w.owners[1]
	if cap(bits) != ownerGroupBytes {
		t.Fatal("candidate size grew with history")
	}
	for i := range w.stamps[1].count {
		if !ownerBits(w.query).matches(ownerSlot(bits, ownerWidth(w.stamps[1].count), i)) {
			t.Fatal("false negative", i)
		}
	}
}

func TestRunHistoryOversizePageTransitions(t *testing.T) {
	if !historyVersions {
		t.Skip("no retained order")
	}
	if os.Getenv("TOSUB2_HISTORY_CAPACITY") != "1" {
		t.Skip("large disk fixture requires explicit opt-in")
	}
	root, s := seedHistoryPaths(t, maxIndexedRuns)
	peer := historyService(t, root)
	check := func(target string) {
		t.Helper()
		want := fullHistory(t, s, target, "")
		for _, size := range []int{15, 100} {
			for _, page := range []int{1, 2, 8, 20, len(want)/size + 1, 1000000} {
				got, n, err := s.Runs(target, "", page, size)
				start := min(len(want), (page-1)*size)
				if err != nil || n != len(want) || !reflect.DeepEqual(got, want[start:min(start+size, len(want))]) {
					t.Fatal("oversized ordering changed", target, page, size, n, err)
				}
			}
		}
		checkHistoryBudget(t, s)
	}
	check("sub2api")
	r := historyRun(maxIndexedRuns)
	writeHistoryRun(t, peer, r)
	check("sub2api")
	if index := s.history["sub2api"]; index != nil {
		if index.large == nil {
			t.Fatal("large representation absent")
		}
		index.large.head[0]++
		check("sub2api")
	}
	r.Planned = 7
	r.Results = []UploadResult{{OperationID: "child-now"}}
	writeHistoryRun(t, peer, r)
	if rows, n, err := s.Runs("", "child-now", 1, 15); err != nil || n != 1 || rows[0].Planned != 7 {
		t.Fatal("new child absent", n, err)
	}
	check("")
	peerRow := r
	peerRow.Target = "cpa"
	writeHistoryRun(t, peer, peerRow)
	check("")
	r.At = historyRun(10).At
	writeHistoryRun(t, peer, r)
	check("sub2api")
	if err := os.Remove(s.runPath(r.Target, r.OperationID)); err != nil {
		t.Fatal(err)
	}
	check("sub2api")
	if index := s.history["sub2api"]; index != nil && index.large != nil {
		t.Fatal("dense order not restored")
	}
}

func TestRunHistoryCloseDuringPublicationDropsBothViews(t *testing.T) {
	if !historyVersions {
		t.Skip("no retained order")
	}
	_, s := seedHistoryPaths(t, 16)
	peer := historyRun(17)
	peer.Target = "cpa"
	writeHistoryRun(t, s, peer)
	err := s.withRunViews(t.Context(), "", runIndexed, func(views *[len(historyTargets)]runTargetView) error {
		rows, total, err := s.readRunPage(t.Context(), "", "", 1, 15, views)
		if err != nil || total != 17 || len(rows) != 15 {
			t.Fatal("read before close", err)
		}
		for _, view := range views {
			if !view.updated || view.index == nil {
				t.Fatal("expected two unpublished views")
			}
		}
		// Both gates are held and publication has not yet crossed its fence.
		return s.Close(t.Context())
	})
	if err != nil || s.history != nil || len(s.historyWalk[0])+len(s.historyWalk[1]) != 0 {
		t.Fatal("close retained a view or reader permit", err)
	}
}

func TestRunHistoryLargeHeadUsesTraversalPositions(t *testing.T) {
	w := new(runWalk)
	for i := range maxIndexedRuns + 1025 {
		r := historyRun(i)
		w.add(nil, 1, []byte(r.OperationID+".json"), runVersion{})
	}
	// Deliberately leave many groups unselected. The positions are in
	// traversal order while ranks cross groups in both directions.
	var all []runName
	for i := range w.groups {
		for _, name := range w.groups[i].entries {
			all = append(all, name)
		}
	}
	var positions [runHeadSize]int
	for i := range positions {
		positions[i] = (len(all) - 1 + i*467) % len(all)
	}
	for start := range positions {
		end := min(len(positions), start+100)
		keys := make([]runSortKey, end-start)
		times := make([]time.Time, len(keys))
		for i := range times {
			times[i] = historyRun(start + i).At
		}
		w.fillHead(positions[start:end], keys, times)
		for i, key := range keys {
			if key.name != all[positions[start+i]] || !key.at.Equal(times[i]) {
				t.Fatal("invalid projected rank", start, i)
			}
		}
	}
}

func TestRunHistoryOwnerWidthsAndCollisions(t *testing.T) {
	for _, count := range []int{1, 85, 86, 102, 103, 127, 128, 129, 170, 171, 255, 256, 257, 511, 512, 513, 1024} {
		w := &runWalk{}
		w.stamps[1].count = count
		for i := range count {
			row := Run{Claims: []ClaimRef{{OperationID: historyRun(i).OperationID}}, Results: []UploadResult{{OperationID: "shared"}}}
			w.recordOwners(1, i, &row)
		}
		bits := w.owners[1]
		if cap(bits) > ownerGroupBytes {
			t.Fatal("excess allocation", count)
		}
		for i := range count {
			slot := ownerSlot(bits, ownerWidth(count), i)
			for _, id := range []string{historyRun(i).OperationID, "shared"} {
				if !ownerBits(id).matches(slot) {
					t.Fatal("lost candidate", count, i)
				}
			}
		}
	}
}
