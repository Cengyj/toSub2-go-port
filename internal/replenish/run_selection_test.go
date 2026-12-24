package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// A local in-place edit does not necessarily advance the directory timestamp.
// Change the file between selecting an owner and rereading it under its lease.
func TestRunHistoryRechecksSelectionBeforeProjection(t *testing.T) {
	const child = "child-before"
	for _, path := range []string{"page", "group", "scan"} {
		for _, change := range []string{"owner", "time", "finish"} {
			t.Run(path+"/"+change, func(t *testing.T) {
				s := historyService(t, t.TempDir())
				r := historyRun(1)
				r.Code, r.Action, r.FinishedAt = "started", "manual-upload", time.Time{}
				r.Results = []UploadResult{{ID: "synthetic", OperationID: child, State: "checking"}}
				writeHistoryRun(t, s, r)
				file := s.runPath(r.Target, r.OperationID)
				info, err := os.Stat(file)
				if err != nil {
					t.Fatal(err)
				}
				next := r
				next.Code, next.FinishedAt = "manual_upload_complete", r.At.Add(2*time.Hour)
				id := child
				switch change {
				case "owner":
					next.Results = []UploadResult{{ID: "synthetic", OperationID: "child-after", State: "verified"}}
				case "time":
					id = ""
					next.At = r.At.Add(time.Hour)
				}
				raw, err := json.Marshal(next)
				if err != nil {
					t.Fatal(err)
				}
				w := &runWalk{query: id, keep: 128}
				w.add(nil, 1, []byte(info.Name()), journalVersion(info))
				var key runSortKey
				for i := range w.groups {
					for _, name := range w.groups[i].entries {
						key = runSortKey{name: name, at: r.At}
					}
				}
				when := 2 // page or group entry, then the operation lease
				if path == "scan" {
					when++
				} // target, entry, operation lease
				injected := false
				ctx := &historyBudget{t.Context(), when, func() {
					injected = true
					if err := os.WriteFile(file, raw, 0600); err != nil {
						t.Fatal(err)
					}
				}}
				var rows []Run
				switch path {
				case "page":
					rows, _, err = s.loadRunPage(ctx, id, []runSortKey{key}, 1)
				case "group":
					_, _, err = s.refreshRunGroups(ctx, w, nil)
					if err == nil {
						for i := range w.groups {
							for _, k := range w.groups[i].loaded {
								if k.first != nil {
									rows = append(rows, *k.first)
								}
							}
						}
					}
				case "scan":
					rows, _, err = s.scanRunPage(ctx, r.Target, id, 1, 15)
				}
				if !injected {
					t.Fatal("lease read boundary was not reached")
				}
				if change == "finish" {
					if err != nil || len(rows) != 1 || rows[0].Code != next.Code {
						t.Fatal("same owner and rank must allow a completed receipt", len(rows), err)
					}
					return
				}
				if !errors.Is(err, errRunRetry) || len(rows) != 0 {
					t.Fatalf("stale selection returned %d rows, err=%v", len(rows), err)
				}
				rows, n, err := s.Runs(r.Target, id, 1, 15)
				if err != nil || change == "owner" && (n != 0 || len(rows) != 0) ||
					change == "time" && (n != 1 || len(rows) != 1 || !rows[0].At.Equal(next.At)) {
					t.Fatal("retry did not observe the current record", n, err)
				}
			})
		}
	}
}

func TestRunHistoryRawOwnerSurvivesInterruptedProjection(t *testing.T) {
	s := historyService(t, t.TempDir())
	const child = "legacy-child"
	r := historyRun(5)
	r.Action, r.Code, r.FinishedAt = "execute", "started", time.Time{}
	// Interrupted execute reconstructs Results from Claims. Only the raw
	// historical Results still mentions the original child in this fixture.
	r.Claims = []ClaimRef{{ID: "current", OperationID: "other-child"}}
	r.Results = []UploadResult{{ID: "former", OperationID: child}}
	writeHistoryRun(t, s, r)
	for _, read := range []func(context.Context, string, string, int, int) ([]Run, int, error){s.RunsContext, s.scanRuns} {
		got, n, err := read(t.Context(), r.Target, child, 1, 15)
		if err != nil || n != 1 || len(got) != 1 || got[0].OperationID != r.OperationID ||
			got[0].Code != "interrupted_check_receipts" || got[0].ownsUploadOperation(child) {
			t.Fatal("raw ownership was lost or inferred from presentation fields", n, err)
		}
	}
}

// Page entries larger than the request's retention limit are decoded again.
// A second-row failure must never leak the first row or a stale total.
func TestRunHistoryLargePageOwnsEachRow(t *testing.T) {
	s := historyService(t, t.TempDir())
	w := &runWalk{}
	var keys []runSortKey
	for i := range 2 {
		r := historyRun(i)
		r.Results = []UploadResult{{ID: r.OperationID, OperationID: "large-child", Code: strings.Repeat("x", 9<<10)}}
		writeHistoryRun(t, s, r)
		info, err := os.Stat(s.runPath(r.Target, r.OperationID))
		if err != nil {
			t.Fatal(err)
		}
		w.add(nil, 1, []byte(info.Name()), journalVersion(info))
		for group := range w.groups {
			for _, name := range w.groups[group].entries {
				if name.id() == r.OperationID {
					keys = append(keys, runSortKey{name: name, at: r.At})
				}
			}
		}
	}
	read := func() ([]Run, int, error) { return s.loadRunPage(t.Context(), "large-child", keys, 2) }
	for range 2 {
		got, n, err := read()
		if err != nil || n != 2 || len(got) != 2 {
			t.Fatal("large page", n, err)
		}
		for i := range got {
			if len(got[i].Results) != 1 || got[i].Results[0].ID != historyRun(i).OperationID {
				t.Fatal("aliased or reordered row", i)
			}
			got[i].Results[0].ID = "caller-edited"
		}
	}
	second := historyRun(1)
	file := s.runPath(second.Target, second.OperationID)
	for _, bad := range []Run{historyRun(2), func() Run { r := second; r.Target = "cpa"; return r }()} {
		if err := commit(t.Context(), file, bad); err != nil {
			t.Fatal(err)
		}
		if rows, n, err := read(); !errors.Is(err, ErrStorage) || rows != nil || n != 0 {
			t.Fatal("partial page after wrong identity", n, err)
		}
	}
}
