package replenish

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

// Exercise the two-target head budget without creating thousands of files.
// The only owner is also an unfinished account parent. Both hints must
// survive packing, but empty groups should not pay for either bitmap.
func TestRunHistoryArchiveSparseFootprint(t *testing.T) {
	s := historyService(t, t.TempDir())
	const total = maxIndexedRuns + 16
	var retained uintptr
	for target, name := range historyTargets {
		w := &runWalk{completionsOnly: true}
		for i := target; i < total; i += 2 {
			w.add(nil, target, []byte(historyRun(i).OperationID+".json"), runVersion{Version: privatefile.Version{Inode: uint64(i + 1)}})
		}
		w.coldJournal = func(n runName, r *Run) (privatefile.Version, error) {
			i, err := strconv.Atoi(n.id()[len("local-"):])
			if err != nil {
				t.Fatal(err)
			}
			*r = historyRun(i)
			r.Target = name
			if i == 2 {
				r.Results = []UploadResult{{OperationID: "child"}}
				r.AccountAttempts = []AccountAttempt{{}}
				r.Code, r.FinishedAt = "waiting_account", time.Time{}
			}
			return privatefile.Version{Inode: uint64(i + 1)}, nil
		}
		changed, reorder, err := s.refreshRunGroups(t.Context(), w, nil)
		if err != nil {
			t.Fatal(err)
		}
		v := runTargetView{walk: w, updated: changed, reorder: reorder}
		if err := v.finish(t.Context(), name, true); err != nil {
			t.Fatal(err)
		}
		if !v.index.valid(name) || (v.index.owners != nil) != (target == 0) {
			t.Fatal("lost order or owner hints", name)
		}
		found := false
		for group := range w.groups {
			for j, entry := range w.groups[group].entries {
				if entry.id() == "local-00000002" {
					stamp := &v.index.groups[group]
					found = stamp.mayHaveAccounts(j) && stamp.positions.open.contains(j)
				}
			}
		}
		if found != (target == 0) {
			t.Fatal("missing or misplaced account or archive position", name)
		}
		retained += historyFootprint(t, v.index)
	}
	t.Logf("sparse two-target history retains %d B", retained)
	if retained > 44<<10 {
		t.Fatal("sparse two-target history exceeds 44 KiB")
	}
}

// Exercise the cache after a cold read of more files than could ever
// share one dense order. Measure the backing capacity, including headers.
func TestRunHistoryWorkingSet(t *testing.T) {
	if !historyVersions {
		t.Skip("full scan reader")
	}
	if os.Getenv("TOSUB2_HISTORY_CAPACITY") != "1" {
		t.Skip("large disk fixture requires explicit opt-in")
	}
	for _, target := range []string{"sub2api", ""} {
		t.Run(fmt.Sprintf("split-%t", target == ""), func(t *testing.T) {
			root := t.TempDir()
			s, peer := historyService(t, root), historyService(t, root)
			for _, name := range historyTargets {
				if err := os.MkdirAll(s.runDir(name), 0700); err != nil {
					t.Fatal(err)
				}
			}
			const total = maxIndexedRuns + 1
			row := func(i int) Run {
				r := historyRun(i)
				if target == "" && i%2 == 0 {
					r.Target = "cpa"
				}
				return r
			}
			for i := range total {
				r := row(i)
				data, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(s.runPath(r.Target, r.OperationID), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			check := func(page int, count int) {
				t.Helper()
				want := fullHistory(t, s, target, "")
				start := min(100*(page-1), len(want))
				for i := range 2 {
					got, n, err := s.Runs(target, "", page, 100)
					if err != nil || n != count || n != len(want) || !reflect.DeepEqual(got, want[start:min(start+100, n)]) {
						t.Fatal("page or field drift", i, page, n, err)
					}
					checkHistoryBudget(t, s)
				}
			}
			retained := func() uintptr {
				var sum uintptr
				for _, idx := range s.history {
					sum += historyFootprint(t, idx)
				}
				if sum == 0 {
					t.Fatal("no index published")
				}
				return sum
			}
			check(1, total)
			cold := retained()
			if cold > 44<<10 {
				t.Fatalf("cold oversized read retained %d B", cold)
			}
			// A same-time change must not suppress updated owner evidence.
			edited := row(2)
			edited.Results = []UploadResult{{OperationID: "new-owner"}}
			writeHistoryRun(t, peer, edited)
			got, n, err := s.Runs(target, "new-owner", 1, 15)
			if err != nil || n != 1 || len(got) != 1 || !reflect.DeepEqual(got[0].Results, edited.Results) {
				t.Fatal("missing new child", n, err)
			}
			for i := range 16 {
				writeHistoryRun(t, peer, row(total+i))
				first, n, err := s.Runs(target, "", 1, 15)
				if err != nil || n != total+i+1 || len(first) != 15 || !reflect.DeepEqual(first[0], row(total+i)) {
					t.Fatal("append", i, n, err)
				}
			}
			check(1, total+16)
			changed := row(0)
			changed.At = historyRun(total + 19).At
			writeHistoryRun(t, peer, changed)
			check(1, total+16)
			latest := row(total + 14)
			if err := os.Remove(s.runPath(latest.Target, latest.OperationID)); err != nil {
				t.Fatal(err)
			}
			check(1, total+15)
			after := retained()
			t.Logf("working-set split=%t cold_bytes=%d updated_bytes=%d", target == "", cold, after)
			if after > 44<<10 {
				t.Fatalf("first-page writes retained %d B", after)
			}
			// Corruption outside the retained head is still fatal. A pair of
			// tied leaders forces a replay of the legacy global permutation.
			name := s.runPath(edited.Target, edited.OperationID)
			if err := os.WriteFile(name, []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
			if bad, _, err := s.Runs(target, "", 1, 100); !errors.Is(err, ErrStorage) || bad != nil {
				t.Fatal("off-page corruption", err)
			}
			writeHistoryRun(t, peer, edited)
			tied := row(1)
			tied.At = changed.At
			writeHistoryRun(t, peer, tied)
			check(1, total+15)
			check(17, total+15)
			check(165, total+15)
		})
	}
}
