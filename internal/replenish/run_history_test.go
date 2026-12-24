package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

func historyService(t testing.TB, root string) *Service {
	t.Helper()
	s, err := New(root, nil, Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return s
}

func writeHistoryRun(t testing.TB, s *Service, run Run) {
	t.Helper()
	if err := commit(t.Context(), s.runPath(run.Target, run.OperationID), run); err != nil {
		t.Fatal(err)
	}
}

func historyRun(n int) Run {
	at := time.Unix(1700000000+int64(n), 0).UTC()
	return Run{Schema: 1, OperationID: fmt.Sprintf("local-%08d", n), Target: "sub2api", At: at,
		FinishedAt: at.Add(time.Second), Action: "preview", Code: "plan_ready"}
}

// Keep a test-only oracle for the previous full scan. For equal timestamps
// the old unstable sort depends on the input order and the number of rows.
func fullHistory(t *testing.T, s *Service, target, id string) []Run {
	t.Helper()
	rows := []Run{}
	for _, name := range []string{"cpa", "sub2api"} {
		if target != "" && name != target {
			continue
		}
		if id != "" {
			r, err := s.readRun(name, id)
			if err == nil {
				rows = append(rows, r)
				continue
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
		entries, err := os.ReadDir(s.runDir(name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			op, ok := strings.CutSuffix(e.Name(), ".json")
			if !ok || !ValidID(op) {
				continue
			}
			if id != "" {
				raw, err := s.loadRun(name, op)
				if err != nil {
					t.Fatal(err)
				}
				if !raw.ownsUploadOperation(id) {
					continue
				}
			}
			r, err := s.readRun(name, op)
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, r)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].At.After(rows[j].At) })
	return rows
}

func TestRunHistoryPagesAndOwnership(t *testing.T) {
	s := historyService(t, t.TempDir())
	if rows, total, err := s.Runs("", "", 1, 15); err != nil || total != 0 || rows == nil || len(rows) != 0 {
		t.Fatal("empty history must be []", total, err)
	}
	for i := range 42 {
		r := historyRun(i)
		if i%2 == 0 {
			r.Target = "cpa"
		}
		switch i {
		case 0:
			r.FinishedAt = time.Time{}
			r.Code = ""
		case 3:
			r.Claims = []ClaimRef{{ID: "synthetic", OperationID: "child-claim", Generation: 2}}
			r.Results = []UploadResult{{ID: "synthetic", OperationID: "child-result", Code: "synthetic"}}
			r.PolicySnapshot = &RunPolicy{GroupIDs: []int{}, TargetCount: 42}
		case 9:
			r.ReceiptChecks = []ReceiptCheck{{OperationID: "child-result"}, {OperationID: "mention-only"}}
		}
		writeHistoryRun(t, s, r)
	}
	cross := historyRun(3)
	cross.Target = "cpa"
	cross.At = cross.At.Add(200 * time.Millisecond)
	writeHistoryRun(t, s, cross)
	if err := os.WriteFile(filepath.Join(s.runDir("sub2api"), ".private-ignored.tmp"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		target, id string
		count      int
	}{
		{"", "", 43}, {"cpa", "", 22}, {"sub2api", "", 21}, {"", cross.OperationID, 2}, {"sub2api", cross.OperationID, 1},
		{"", "child-claim", 1}, {"", "child-result", 1}, {"cpa", "child-claim", 0}, {"", "mention-only", 0}, {"", "no-match", 0},
	} {
		want := fullHistory(t, s, tc.target, tc.id)
		if len(want) != tc.count {
			t.Fatal("invalid reference fixture", tc, len(want))
		}
		for _, size := range []int{1, 15, 100} {
			for _, page := range []int{1, 2, max(1, (len(want)+size-1)/size), 1000000} {
				start := min(len(want), (page-1)*size)
				rows, total, err := s.Runs(tc.target, tc.id, page, size)
				if err != nil || total != len(want) || !reflect.DeepEqual(rows, want[start:min(start+size, len(want))]) {
					t.Fatalf("history mismatch %+v page=%d size=%d total=%d err=%v", tc, page, size, total, err)
				}
			}
		}
	}
	for _, tc := range []struct {
		target, id string
		p, n       int
	}{{"other", "", 1, 15}, {"", "../path", 1, 15}, {"", "", 0, 15}, {"", "", 1000001, 15}, {"", "", 1, 0}, {"", "", 1, 101}} {
		rows, total, err := s.Runs(tc.target, tc.id, tc.p, tc.n)
		if !errors.Is(err, ErrPolicy) || rows != nil || total != 0 {
			t.Fatal("invalid request accepted", tc)
		}
	}
	rows, _, err := s.Runs("sub2api", "", 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.OperationID == cross.OperationID {
			r.Results[0].Code = "mutated"
			r.Claims[0].Generation++
			r.PolicySnapshot.TargetCount = 0
		}
	}
	again, _, err := s.Runs("sub2api", "", 1, 100)
	if err != nil || !reflect.DeepEqual(again, fullHistory(t, s, "sub2api", "")) {
		t.Fatal("caller mutated another result", err)
	}
}

func TestRunHistoryEqualTimes(t *testing.T) {
	s := historyService(t, t.TempDir())
	for i := range 56 {
		r := historyRun(i)
		if i%3 == 0 {
			r.Target = "cpa"
		}
		r.At = historyRun(i % 4).At
		writeHistoryRun(t, s, r)
	}
	want := fullHistory(t, s, "", "")
	var got []Run
	for p := 1; p <= 5; p++ {
		rows, total, err := s.Runs("", "", p, 15)
		if err != nil || total != len(want) {
			t.Fatal(p, total, err)
		}
		got = append(got, rows...)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("equal-time pages changed order, duplicated or lost records")
	}
	ids := make([]string, 0, 15)
	for _, r := range got[:15] {
		ids = append(ids, r.Target+"/"+r.OperationID)
	}
	t.Logf("first page under the original time-only comparator: %v", ids)
}

func TestRunHistoryRechecksEveryJournal(t *testing.T) {
	root := t.TempDir()
	s := historyService(t, root)
	peer := historyService(t, root)
	for i := range 20 {
		writeHistoryRun(t, s, historyRun(i))
	}
	r := historyRun(0)
	target := r.Target
	first := func(want string, count int) {
		t.Helper()
		rows, total, err := s.Runs(target, "", 1, 15)
		if err != nil || total != count || len(rows) != 15 || rows[0].OperationID != want {
			t.Fatalf("unexpected page, total=%d err=%v", total, err)
		}
	}
	first(historyRun(19).OperationID, 20)
	r.At = historyRun(25).At
	r.Results = []UploadResult{{ID: "synthetic", Code: "changed"}}
	writeHistoryRun(t, peer, r)
	first(r.OperationID, 20)
	writeHistoryRun(t, peer, historyRun(21))
	first(r.OperationID, 21)
	p := s.runPath(target, historyRun(2).OperationID)
	prev, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	bytes, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	bytes[0] = '!'
	if err := os.WriteFile(p, bytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, prev.ModTime(), prev.ModTime()); err != nil {
		t.Fatal(err)
	}
	reject := func() {
		t.Helper()
		if rows, total, err := s.Runs(target, "", 1, 15); !errors.Is(err, ErrStorage) || rows != nil || total != 0 {
			t.Fatal("off-page damage was hidden", total, err)
		}
		if rows, total, err := s.Runs(target, r.OperationID, 1, 15); err != nil || total != 1 || rows[0].Results[0].Code != "changed" {
			t.Fatal("direct lookup read unrelated history", err)
		}
	}
	reject()
	writeHistoryRun(t, peer, historyRun(2))
	first(r.OperationID, 21)
	if runtime.GOOS != "windows" {
		if err := os.Chmod(p, 0644); err != nil {
			t.Fatal(err)
		}
		reject()
		if err := os.Chmod(p, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	first(r.OperationID, 20)
	if err := os.WriteFile(s.path(target, "last"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	first(r.OperationID, 20)
	restarted := historyService(t, root)
	got, total, err := restarted.Runs(target, "", 1, 15)
	if err != nil || total != 20 || !reflect.DeepEqual(got, fullHistory(t, s, target, "")[:15]) {
		t.Fatal("restart did not rebuild from journals", err)
	}
}

func TestRunHistoryActiveInterruptedAndFinished(t *testing.T) {
	s := historyService(t, t.TempDir())
	r := historyRun(0)
	r.Code = "started"
	r.FinishedAt = time.Time{}
	writeHistoryRun(t, s, r)
	check := func(code string) {
		t.Helper()
		rows, n, e := s.Runs(r.Target, "", 1, 15)
		if e != nil || n != 1 || rows[0].Code != code {
			t.Fatalf("state %v count %d error %v", rows, n, e)
		}
	}
	release, e := s.lock(r.Target, "operation/"+r.OperationID)
	if e != nil {
		t.Fatal(e)
	}
	func() { defer release(); check("started") }()
	check("interrupted_check_receipts")
	writeHistoryRun(t, s, historyRun(0))
	check("plan_ready")
}

func TestRunHistoryMalformedRows(t *testing.T) {
	s := historyService(t, t.TempDir())
	r := historyRun(0)
	writeHistoryRun(t, s, r)
	for _, fault := range []string{"target", "operation", "schema", "duplicate", "empty"} {
		if _, n, err := s.Runs("", "", 1, 15); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		bad := r
		switch fault {
		case "target":
			bad.Target = "cpa"
		case "operation":
			bad.OperationID = "alias-123"
		case "schema":
			bad.Schema++
		}
		b, err := json.Marshal(bad)
		if err != nil {
			t.Fatal(err)
		}
		if fault == "duplicate" {
			b = append([]byte(`{"schema":1,`), b[1:]...)
		}
		if fault == "empty" {
			b = nil
		}
		if err := os.WriteFile(s.runPath(r.Target, r.OperationID), b, 0600); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"", r.OperationID, "child-123"} {
			if rows, total, err := s.Runs("", id, 1, 15); !errors.Is(err, ErrStorage) || rows != nil || total != 0 {
				t.Fatalf("fault=%s id=%q total=%d err=%v", fault, id, total, err)
			}
		}
		writeHistoryRun(t, s, r)
	}
}
