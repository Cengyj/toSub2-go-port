package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"runtime"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

// Every cold page must include only independently decoded rows. Validate
// unrelated bodies too, including a row far outside the requested page.
func TestRunHistoryColdReadIsolation(t *testing.T) {
	const count = 392
	root, s := seedHistoryPaths(t, count)
	const target = "sub2api"
	const child = "synthetic-owner"
	for i := 0; i < count; i += 2 {
		r := historyRun(i)
		r.Results = []UploadResult{{ID: r.OperationID, OperationID: child, State: "verified"}}
		r.PolicySnapshot = &RunPolicy{GroupIDs: []int{i + 1}}
		writeHistoryRun(t, s, r)
	}
	for _, id := range []string{"", child} {
		fresh := historyService(t, root)
		want := fullHistory(t, fresh, target, id)
		for _, page := range []int{1, 2} {
			rows, n, err := fresh.Runs(target, id, page, 100)
			start := min(len(want), (page-1)*100)
			if err != nil || n != len(want) || !reflect.DeepEqual(rows, want[start:min(len(want), start+100)]) {
				t.Fatal("cold row mismatch", id, page, n, err)
			}
			for j := range rows {
				if len(rows[j].Results) > 0 {
					rows[j].Results[0].State = "caller"
				}
				if rows[j].PolicySnapshot != nil {
					rows[j].PolicySnapshot.GroupIDs[0] = -1
				}
			}
		}
	}
	damaged := historyRun(1)
	path := s.runPath(target, damaged.OperationID)
	verifyFailure := func() {
		t.Helper()
		fresh := historyService(t, root)
		for _, id := range []string{"", child} {
			if rows, n, err := fresh.Runs(target, id, 1, 15); !errors.Is(err, ErrStorage) || rows != nil || n != 0 || len(fresh.history) != 0 {
				t.Fatal("off-page damage hidden", id, n, err)
			}
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		verifyFailure()
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(damaged)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range [][]byte{append([]byte(`{"schema":1,`), raw[1:]...), []byte("{")} {
		if err := privatefile.Write(t.Context(), path, v); err != nil {
			t.Fatal(err)
		}
		verifyFailure()
	}
	writeHistoryRun(t, s, damaged)
	if _, n, err := s.Runs(target, "", 1, 15); err != nil || n != count {
		t.Fatal("recovery failed", n, err)
	}
}

func TestRunHistoryColdReadCancellation(t *testing.T) {
	if !historyVersions {
		t.Skip("requires indexed walk")
	}
	const count = 320
	_, s := seedHistoryPaths(t, count)
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Cross the initial enumeration and cancel while checking the groups.
	ctx := &historyBudget{parent, count + 24, cancel}
	rows, n, err := s.RunsContext(ctx, "sub2api", "", 1, 15)
	if !errors.Is(err, context.Canceled) || rows != nil || n != 0 || len(s.history) != 0 {
		t.Fatal("cancellation published partial history", n, err)
	}
	if _, n, err = s.Runs("sub2api", "", 1, 15); err != nil || n != count {
		t.Fatal("retry after cancellation", n, err)
	}
}
