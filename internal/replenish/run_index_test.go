package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// Cancel at a known enumeration boundary without relying on scheduler timing.
type historyBudget struct {
	context.Context
	remaining int
	stop      context.CancelFunc
}

func (c *historyBudget) Err() error {
	c.remaining--
	if c.remaining == 0 {
		c.stop()
	}
	return c.Context.Err()
}

func TestRunHistoryCancelBeforeAndDuringScan(t *testing.T) {
	s := historyService(t, t.TempDir())
	for i := range 25 {
		writeHistoryRun(t, s, historyRun(i))
	}
	for _, id := range []string{"", "no-match"} {
		for _, when := range []int{1, 8} {
			parent, stop := context.WithCancel(t.Context())
			ctx := &historyBudget{parent, when, stop}
			rows, total, err := s.RunsContext(ctx, "sub2api", id, 1, 15)
			stop()
			if !errors.Is(err, context.Canceled) || rows != nil || total != 0 || len(s.history) != 0 {
				t.Fatalf("cancellation leaked a partial page id=%s when=%d n=%d err=%v", id, when, total, err)
			}
		}
	}
	if rows, total, e := s.Runs("sub2api", "", 1, 15); e != nil || total != 25 || len(rows) != 15 {
		t.Fatal("cancel poisoned subsequent read", total, e)
	}
}

func TestRunHistoryCrossProcess(t *testing.T) {
	const key = "TOSUB2_SYNTHETIC_HISTORY_CHILD"
	if root := os.Getenv(key); root != "" {
		s := historyService(t, root)
		r := historyRun(0)
		r.At = historyRun(30).At
		writeHistoryRun(t, s, r)
		return
	}
	root := t.TempDir()
	s := historyService(t, root)
	for i := range 20 {
		writeHistoryRun(t, s, historyRun(i))
	}
	rows, total, err := s.Runs("sub2api", "", 1, 15)
	if err != nil || total != 20 || rows[0].OperationID != historyRun(19).OperationID {
		t.Fatal(total, err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRunHistoryCrossProcess$", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), key+"="+root)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("synthetic replacement failed: %v %s", err, output)
	}
	rows, total, err = s.Runs("sub2api", "", 1, 15)
	if err != nil || total != 20 || rows[0].OperationID != historyRun(0).OperationID {
		t.Fatal("peer update absent", total, err)
	}
}

func TestRunHistoryConcurrentReadersAndReplacement(t *testing.T) {
	s := historyService(t, t.TempDir())
	for i := range 20 {
		writeHistoryRun(t, s, historyRun(i))
	}
	if _, _, err := s.Runs("sub2api", "", 1, 15); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var group sync.WaitGroup
	for reader := range 5 {
		group.Go(func() {
			<-start
			for round := range 24 {
				page := 1 + (round+reader)%2
				rows, total, err := s.RunsContext(t.Context(), "sub2api", "", page, 15)
				if err != nil || total != 20 || len(rows) != min(15, 20-15*(page-1)) {
					t.Errorf("reader %d round %d: count=%d error=%v", reader, round, total, err)
					return
				}
				for j, r := range rows {
					if r.OperationID != historyRun(19-(page-1)*15-j).OperationID || r.Code != "plan_ready" || len(r.Results) > 0 && r.Results[0].Code != fmt.Sprint(r.Planned) {
						t.Error("mixed publications or page drift")
						return
					}
					if len(r.Results) > 0 {
						r.Results[0].Code = "request-owned"
					}
				}
			}
		})
	}
	close(start)
	for i := 1; i <= 20; i++ {
		r := historyRun(19)
		r.Planned = i
		r.Results = []UploadResult{{Code: fmt.Sprint(i)}}
		writeHistoryRun(t, s, r)
	}
	group.Wait()
	got, _, err := s.Runs("sub2api", "", 1, 15)
	if err != nil || got[0].Planned != 20 {
		t.Fatal("reader overwrote newer journal", err)
	}
}

func TestRunHistoryWarmIndexRefusesUnsafeSubstitution(t *testing.T) {
	s := historyService(t, t.TempDir())
	for i := range 2 {
		writeHistoryRun(t, s, historyRun(i))
	}
	if _, _, err := s.Runs("sub2api", "", 1, 1); err != nil {
		t.Fatal(err)
	}
	path := s.runPath("sub2api", historyRun(0).OperationID)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.runPath("sub2api", historyRun(1).OperationID), path); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("test symlink unavailable")
		}
		t.Fatal(err)
	}
	if _, _, err := s.Runs("sub2api", "", 1, 1); !errors.Is(err, ErrStorage) {
		t.Fatal("unsafe off-page replacement survived", err)
	}
}

func TestRunHistoryIndexLifecycle(t *testing.T) {
	if !historyVersions {
		t.Skip("full scan platform")
	}
	s := historyService(t, t.TempDir())
	writeHistoryRun(t, s, historyRun(0))
	if _, _, err := s.Runs("sub2api", "", 1, 1); err != nil {
		t.Fatal(err)
	}
	idx := s.history["sub2api"]
	if idx == nil {
		t.Skip("volume lacks stable journal versions")
	}
	// Missing or damaged lookup information must cause a verified reload.
	idx.ranks[0] = 10000
	if rows, n, err := s.Runs("sub2api", "", 1, 1); err != nil || n != 1 || rows[0].Code != "plan_ready" {
		t.Fatal(n, err)
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(s.history) != 0 {
		t.Fatal("closed service retained its history index")
	}
}

func TestJournalRequiresExplicitCounters(t *testing.T) {
	run := scheduledHistoryRun(1, 7)
	encode := func(value any) []byte {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	// Both an empty completion and a new in-flight stage explicitly write
	// zero. The single-operation preview does not have maintenance stages.
	active := scheduledHistoryRun(2, 7)
	active.Code, active.ReplenishStage.Code = "started", "started"
	active.FinishedAt, active.NextInspectionAt = time.Time{}, time.Time{}
	for _, r := range []Run{run, active, historyRun(3)} {
		var current Run
		if err := decodeJournal(encode(r), r.Target, r.OperationID, &current); err != nil || !reflect.DeepEqual(r, current) {
			t.Fatalf("%s: an explicit empty operation did not round-trip: %v", r.Code, err)
		}
	}
	var raw map[string]any
	if err := json.Unmarshal(encode(run), &raw); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"run", "cleanupStage", "replenishStage"} {
		fields := raw
		names := []string{"planned", "dispatched", "accepted", "cleaned", "pending", "remaining"}
		if scope == "run" {
			names = append(names, "cleanupDispatched")
		} else {
			fields = raw[scope].(map[string]any)
		}
		for _, name := range names {
			t.Run(scope+"/"+name, func(t *testing.T) {
				original := fields[name]
				defer func() { fields[name] = original }()
				for _, bad := range []string{"omitted", "null", "negative"} {
					switch bad {
					case "omitted":
						delete(fields, name)
					case "null":
						fields[name] = nil
					case "negative":
						fields[name] = -1
					}
					var got Run
					if err := decodeJournal(encode(raw), run.Target, run.OperationID, &got); !errors.Is(err, ErrStorage) {
						t.Errorf("accepted %s counter", bad)
					}
				}
			})
		}
	}
}

func TestRunHistoryLegacyShapeAndEmptyJournal(t *testing.T) {
	s := historyService(t, t.TempDir())
	r := historyRun(0)
	r.PolicyRevision = 9007199254740993
	writeHistoryRun(t, s, r)
	if rows, n, err := s.Runs(r.Target, "", 1, 15); err != nil || n != 1 || rows[0].PolicyRevision != r.PolicyRevision || !rows[0].At.Equal(r.At) {
		t.Fatal("current receipt lost its exact revision or start time", n, err)
	}
	legacy := map[string]any{"schema": 1, "operationId": r.OperationID, "target": r.Target, "action": "preview", "policyRevision": int64(9007199254740993), "results": []any{}}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(s.runPath(r.Target, r.OperationID), data, 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		rows, n, err := s.Runs(r.Target, "", 1, 15)
		if !errors.Is(err, ErrStorage) || n != 0 || len(rows) != 0 {
			t.Fatal("incomplete journal replaced an explicit empty result", n, err)
		}
	}
	if err := os.RemoveAll(s.runDir(r.Target)); err != nil {
		t.Fatal(err)
	}
	rows, n, err := s.Runs(r.Target, "", 1, 15)
	if err != nil || n != 0 || rows == nil {
		t.Fatal(n, err)
	}
}

func TestRunHistoryMultipleCloseWaiters(t *testing.T) {
	s := historyService(t, t.TempDir())
	done, err := s.admit("sub2api", "synthetic-owner")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if done != nil {
			done()
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var waiter chan struct{}
	for range 32 {
		if err := s.Close(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal("unreleased owner reported a successful close", err)
		}
		if waiter == nil {
			waiter = s.drained
		}
		if waiter == nil || waiter != s.drained {
			t.Fatal("close replaced the shared drain waiter")
		}
	}
	done()
	done = nil
	end, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := s.Close(end); err != nil {
		t.Fatal(err)
	}
}

func TestInspectionIndexRejectsSameLengthCorruption(t *testing.T) {
	s := historyService(t, t.TempDir())
	file := s.path("sub2api", "auto-inspections")
	idx := inspectionIndex{Schema: 1, Target: "sub2api", Items: map[string]inspectionEntry{}}
	if err := commit(t.Context(), file, idx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.inspectionIndex("sub2api"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	data[0] = '!'
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.inspectionIndex("sub2api"); !errors.Is(err, ErrStorage) {
		t.Fatal("inspection cache hid corruption", err)
	}
	if err = commit(t.Context(), file, idx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.inspectionIndex("sub2api"); err != nil {
		t.Fatal("repair did not invalidate stale data", err)
	}
}

func TestRunHistoryRefreshSameRankAndResort(t *testing.T) {
	s := historyService(t, t.TempDir())
	for n := range 40 {
		row := historyRun(n)
		row.At = historyRun(n % 3).At
		writeHistoryRun(t, s, row)
	}
	check := func() {
		t.Helper()
		want := fullHistory(t, s, "sub2api", "")
		for page := 1; page <= 3; page++ {
			start := (page - 1) * 15
			got, count, err := s.Runs("sub2api", "", page, 15)
			if err != nil || count != len(want) || !reflect.DeepEqual(got, want[start:min(start+15, len(want))]) {
				t.Fatal("order changed", page, count, err)
			}
		}
	}
	check()
	for _, i := range []int{0, 19, 39} {
		r := historyRun(i)
		r.At = historyRun(i % 3).At
		r.Planned = i + 1
		writeHistoryRun(t, s, r)
	}
	check()
	r := historyRun(39)
	r.At = historyRun(66).At
	writeHistoryRun(t, s, r)
	if err := os.Remove(s.runPath(r.Target, historyRun(33).OperationID)); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestRunHistoryCancellationWhileResolving(t *testing.T) {
	s := historyService(t, t.TempDir())
	r := historyRun(1)
	r.Code = "started"
	r.FinishedAt = time.Time{}
	writeHistoryRun(t, s, r)
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := s.resolveStarted(ctx, r); !errors.Is(err, context.Canceled) {
		t.Fatal("abandoned operation projected after cancellation", err)
	}
}

func TestRunHistoryBoundedIndex(t *testing.T) {
	if !historyVersions {
		t.Skip("no retained index on this platform")
	}
	_, s := seedHistoryPaths(t, maxIndexedRuns+1)
	for range 2 {
		rows, n, err := s.Runs("sub2api", "", 1, 15)
		if err != nil || n != maxIndexedRuns+1 || len(rows) != 15 || rows[0].OperationID != historyRun(maxIndexedRuns).OperationID {
			t.Fatal("oversized journal was truncated", n, err)
		}
		// No full permutation above the existing rank limit. Group times
		// and all candidate filters must also fit the stricter byte budget.
		checkHistoryBudget(t, s)
		if idx := s.history["sub2api"]; idx != nil && len(idx.ranks) != 0 {
			t.Fatal("oversized permutation retained")
		}
	}
}

// Invoke a peer after directory selection, while the original request is
// walking its entries. The write must not wait for the reader's scan permit.
func TestRunHistoryAtomicReplacementDuringEnumeration(t *testing.T) {
	root := t.TempDir()
	s, peer := historyService(t, root), historyService(t, root)
	for i := range 25 {
		writeHistoryRun(t, s, historyRun(i))
	}
	if _, _, err := s.Runs("sub2api", "", 1, 15); err != nil {
		t.Fatal(err)
	}
	called := false
	ctx := &historyBudget{t.Context(), 8, func() {
		r := historyRun(0)
		r.At = historyRun(26).At
		r.Planned = 41
		writeHistoryRun(t, peer, r)
		called = true
	}}
	got, n, err := s.RunsContext(ctx, "sub2api", "", 1, 15)
	if !called || err != nil || n != 25 || len(got) != 15 {
		t.Fatal("concurrent publication", called, n, err)
	}
	if historyVersions && s.history["sub2api"] != nil && (got[0].OperationID != historyRun(0).OperationID || got[0].Planned != 41) {
		t.Fatal("indexed read mixed page ranks")
	}
	got, n, err = s.Runs("sub2api", "", 1, 15)
	if err != nil || n != 25 || !reflect.DeepEqual(got, fullHistory(t, s, "sub2api", "")[:15]) {
		t.Fatal("refresh after replacement", n, err)
	}
}

// Cancel exactly as the combined reader starts waiting for its second
// directory. No sleeps or polling for a scheduler-dependent interleaving.
type cancelSecondWalk struct {
	context.Context
	calls  int
	cancel context.CancelFunc
}

func (c *cancelSecondWalk) Done() <-chan struct{} {
	c.calls++
	if c.calls == 2 {
		c.cancel()
	}
	return c.Context.Done()
}

func TestRunHistoryCanceledWaitReleasesOtherTarget(t *testing.T) {
	if !historyVersions {
		t.Skip("no index on this platform")
	}
	s := historyService(t, t.TempDir())
	s.historyWalk[1] <- struct{}{}
	defer func() { <-s.historyWalk[1] }()
	parent, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ctx := &cancelSecondWalk{parent, 0, cancel}
	if _, _, err := s.indexedRuns(ctx, "", "", 1, 15); !errors.Is(err, context.Canceled) || ctx.calls != 2 || len(s.historyWalk[0]) != 0 {
		t.Fatal("canceled read did not release target 0", err)
	}
	if _, n, err := s.Runs("cpa", "", 1, 15); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

// Exercise multiple groups, the boundary between targets and equal-time
// rows. Compare every page after each kind of publication.
func TestRunHistoryGroupRefresh(t *testing.T) {
	root, s := seedHistoryPaths(t, 2*runGroups+7)
	peer := historyService(t, root)
	r := historyRun(5)
	r.Target = "cpa"
	writeHistoryRun(t, peer, r)
	check := func() {
		t.Helper()
		want := fullHistory(t, s, "", "")
		for _, size := range []int{15, 100} {
			var got []Run
			for p := 1; p <= (len(want)+size-1)/size+1; p++ {
				rows, n, err := s.Runs("", "", p, size)
				if err != nil || n != len(want) || rows == nil {
					t.Fatalf("page %d of %d, n=%d err=%v", p, size, n, err)
				}
				got = append(got, rows...)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatal("page mismatch after group replacement")
			}
		}
	}
	check()
	r = historyRun(runGroups)
	r.Results = []UploadResult{{Code: "changed"}}
	writeHistoryRun(t, peer, r)
	check()
	r.At = historyRun(2).At
	writeHistoryRun(t, peer, r)
	check()
	writeHistoryRun(t, peer, historyRun(3*runGroups))
	check()
	if err := os.Remove(s.runPath(r.Target, r.OperationID)); err != nil {
		t.Fatal(err)
	}
	check()
	if idx := s.history["sub2api"]; idx != nil {
		idx.ranks[0], idx.ranks[1] = idx.ranks[1], idx.ranks[0]
		check()
		s.history["sub2api"].groups[0].digest[0]++
		check()
		s.history["sub2api"].times = nil
		check()
	}
}

func TestRunHistoryIDAlphabet(t *testing.T) {
	previous := regexp.MustCompile("^[A-Za-z0-9_-]{8,96}$")
	check := func(id string) {
		if ValidID(id) != previous.MatchString(id) {
			t.Fatalf("operation ID validation changed for %q", id)
		}
	}
	for i := range 99 {
		check(strings.Repeat("x", i))
	}
	for i := range 256 {
		check("local-000" + string([]byte{byte(i)}))
	}
	for _, id := range []string{"合成记录identifier", "example\x00fixture", "aa-ab_cd", "aaaBBB00", "x\n_testabc"} {
		check(id)
	}
}

func TestRunHistoryOrderingInstantRoundTrip(t *testing.T) {
	zone := time.FixedZone("fixture", 5*60*60+45*60)
	instants := []time.Time{
		time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC),
		time.Date(2263, 3, 21, 8, 1, 2, 13, zone),
		time.Unix(0, 999999999), time.Unix(0, 1), time.Unix(0, 0),
		time.Unix(-1, 999999999), {}, {},
		time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	var idx runIndex
	var previous int64
	for _, instant := range instants {
		idx.times = appendRunTime(idx.times, previous, instant)
		previous = instant.Unix()
	}
	for start := range len(instants) + 1 {
		for end := start; end <= len(instants); end++ {
			got := idx.readTimes(start, end)
			if got == nil || len(got) != end-start {
				t.Fatal("missing time range", start, end)
			}
			for i, at := range got {
				if !at.Equal(instants[start+i]) {
					t.Fatal("lost time precision", start+i, at)
				}
			}
		}
	}
	for i := range len(idx.times) {
		truncated := runIndex{times: idx.times[:i]}
		if truncated.readTimes(0, len(instants)) != nil {
			t.Fatal("accepted a partial time sequence", i)
		}
	}
	invalid := runIndex{times: []byte{2, 255, 255, 255, 255}}
	if invalid.readTimes(0, 1) != nil {
		t.Fatal("out-of-range nanoseconds changed the ordering second")
	}
}

func TestRunHistoryTornWalkDoesNotDuplicateRow(t *testing.T) {
	s := historyService(t, t.TempDir())
	r := historyRun(0)
	writeHistoryRun(t, s, r)
	info, err := os.Stat(s.runPath(r.Target, r.OperationID))
	if err != nil {
		t.Fatal(err)
	}
	var w runWalk
	for range 2 {
		w.add(nil, 1, []byte(r.OperationID+".json"), journalVersion(info))
	}
	if _, _, err := s.refreshRunGroups(t.Context(), &w, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.sortPage(t.Context(), nil, 0, 2); !errors.Is(err, errRunRetry) {
		t.Fatal("duplicate name during concurrent enumeration must retry", err)
	}
}

func TestRunHistoryRetainsRankButRevalidatesGroup(t *testing.T) {
	root, s := seedHistoryPaths(t, 2*runGroups+1)
	target := "sub2api"
	peer := historyService(t, root)
	read := func() {
		t.Helper()
		got, total, err := s.Runs(target, "", 1, 15)
		if err != nil || total != 2*runGroups+1 || !reflect.DeepEqual(got, fullHistory(t, s, target, "")[:15]) {
			t.Fatal("current page changed", total, err)
		}
	}
	read()
	r := historyRun(2 * runGroups)
	r.Results = []UploadResult{{Code: "updated"}}
	before := s.history[target]
	writeHistoryRun(t, peer, r)
	read()
	after := s.history[target]
	if before != nil && after != nil {
		// The filesystem may enumerate in a new order after a rename.
		same := true
		for i, old := range before.groups {
			same = same && old.order == after.groups[i].order
		}
		if same && &before.ranks[0] != &after.ranks[0] {
			t.Fatal("a new result with unchanged order forced a resort")
		}
	}
	if _, n, err := s.Runs("", "", 1, 15); err != nil || n != 2*runGroups+1 {
		t.Fatal("combined page", n, err)
	}
	r.Target = "cpa"
	writeHistoryRun(t, peer, r)
	if err := os.Remove(s.runPath(target, r.OperationID)); err != nil {
		t.Fatal(err)
	}
	got, total, err := s.Runs("", "", 1, 15)
	if err != nil || total != 2*runGroups+1 || got[0].Target != "cpa" || !reflect.DeepEqual(got, fullHistory(t, s, "", "")[:15]) {
		t.Fatal("name and timestamp alone cannot identify a row", total, err)
	}
}
