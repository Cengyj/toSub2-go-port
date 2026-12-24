package replenish

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// This longer native check reads every page against the full-scan oracle.
// One directory pair grows across both sides of the old rank boundary, so
// the same exercise covers cold build, append, transition and warm reads.
func TestRunHistoryCapacityMatrix(t *testing.T) {
	if os.Getenv("TOSUB2_HISTORY_MATRIX") != "1" {
		t.Skip("large full-page comparison requires explicit opt-in")
	}
	if !historyVersions {
		t.Skip("no versioned walk on this platform")
	}
	for _, mode := range []string{"one", "empty", "split", "skew"} {
		t.Run(mode, func(t *testing.T) {
			s := historyService(t, t.TempDir())
			for _, name := range historyTargets {
				if err := os.MkdirAll(s.runDir(name), 0700); err != nil {
					t.Fatal(err)
				}
			}
			target := ""
			if mode == "one" {
				target = "sub2api"
			}
			previous := 0
			for _, n := range []int{16383, 16384, 16385, 32768, 65537} {
				for i := previous; i < n; i++ {
					r := historyRun(i)
					if mode == "split" && i%2 == 0 || mode == "skew" && i%100 == 0 {
						r.Target = "cpa"
					}
					// Force ties within and across targets and at page boundaries.
					r.At = historyRun(i / 7).At
					r.Planned = i
					if i%401 == 0 {
						r.Claims = []ClaimRef{{ID: "fixture", OperationID: "matrix-owner"}}
					}
					if i%373 == 0 {
						r.Results = []UploadResult{{OperationID: "matrix-owner", Code: "plan_ready"}}
					}
					r.ReceiptChecks = []ReceiptCheck{{OperationID: "matrix-mention"}}
					data, err := json.Marshal(r)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(s.runPath(r.Target, r.OperationID), data, 0600); err != nil {
						t.Fatal(err)
					}
				}
				previous = n
				for _, id := range []string{"", "matrix-owner", "matrix-mention"} {
					want := fullHistory(t, s, target, id)
					if id == "" && len(want) != n || id == "matrix-owner" && len(want) == 0 || id == "matrix-mention" && len(want) != 0 {
						t.Fatal("invalid matrix reference", mode, n)
					}
					// Exercise the UI's page length and check all records using
					// the maximum supported size, including an empty page past EOF.
					var pages, rows int
					for _, size := range []int{15, 100} {
						last := (len(want)+size-1)/size + 1
						for page := 1; page <= last; page++ {
							if size == 15 && page > 2 && page < last-1 {
								continue
							}
							got, count, err := s.Runs(target, id, page, size)
							start := min((page-1)*size, len(want))
							if err != nil || count != len(want) || got == nil || !reflect.DeepEqual(got, want[start:min(start+size, len(want))]) {
								t.Fatalf("mode=%s n=%d key=%q page=%d size=%d nrows=%d err=%v", mode, n, id, page, size, count, err)
							}
							pages++
							if size == 100 {
								rows += len(got)
							}
						}
					}
					if rows != len(want) {
						t.Fatal("incomplete reproduction")
					}
					checkHistoryBudget(t, s)
					if s.history["sub2api"] == nil {
						t.Fatal("versioned reader did not publish")
					}
					t.Logf("matrix scope=%s files=%d key=%s pages=%d rows=%d", mode, n, map[string]string{"": "all", "matrix-owner": "owner", "matrix-mention": "mention"}[id], pages, rows)
				}
			}
		})
	}
}

func TestRunHistoryCandidateCollisionsNeedOriginalOwnership(t *testing.T) {
	_, s := seedHistoryPaths(t, 40)
	const owner = "owned-here"
	const collision = "unowned-172194"
	if ownerBits(collision) != ownerBits(owner) || owner == collision {
		t.Fatal("missing collision fixture")
	}
	for i := range 40 {
		row := historyRun(i)
		row.Claims = []ClaimRef{{OperationID: owner}}
		row.ReceiptChecks = []ReceiptCheck{{OperationID: collision}}
		writeHistoryRun(t, s, row)
	}
	for range 2 {
		for _, id := range []string{owner, collision} {
			want := fullHistory(t, s, "sub2api", id)
			if id == owner && len(want) != 40 || id == collision && len(want) != 0 {
				t.Fatal("invalid oracle")
			}
			for page := 1; page <= 4; page++ {
				got, n, err := s.Runs("sub2api", id, page, 15)
				start := min((page-1)*15, len(want))
				if err != nil || n != len(want) || !reflect.DeepEqual(got, want[start:min(start+15, n)]) {
					t.Fatal("candidate mask substituted for ownership", id, n, err)
				}
			}
		}
	}
}
