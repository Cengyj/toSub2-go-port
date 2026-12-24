package replenish

import (
	"context"
	"errors"
	"hash/crc32"
	"os"
	"reflect"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

func historyHeads(runs []Run) []RunHistoryHead {
	heads := make([]RunHistoryHead, len(runs))
	for i, run := range runs {
		heads[i] = RunHistoryHead{OperationID: run.OperationID, Target: run.Target, At: run.At}
	}
	return heads
}

func TestRunHistoryHeadsMatchFullOrderAndOwnTheirValues(t *testing.T) {
	s := historyService(t, t.TempDir())
	for _, target := range []string{"", "cpa", "sub2api"} {
		if rows, err := s.RunHistoryHeads(t.Context(), target); err != nil || rows == nil || len(rows) != 0 {
			t.Fatal("empty heads must be []", target, rows, err)
		}
	}
	for i := range 57 {
		run := historyRun(i)
		if i%3 == 0 {
			run.Target = "cpa"
		}
		// Deliberately exercise the legacy unstable ordering of timestamp ties.
		run.At = historyRun(i % 7).At
		run.FinishedAt = run.At.Add(time.Second)
		writeHistoryRun(t, s, run)
	}
	for _, target := range []string{"", "cpa", "sub2api"} {
		want := historyHeads(fullHistory(t, s, target, ""))
		for _, read := range []func(context.Context, string) ([]RunHistoryHead, error){s.RunHistoryHeads, s.scanRunHistoryHeads} {
			for range 2 { // cold/warm index and portable fallback retain one order
				got, err := read(t.Context(), target)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatal("headers disagree with validated history order", target, got, want, err)
				}
				got[0].OperationID, got[0].Target, got[0].At = "caller-mutated", "other", time.Time{}
			}
		}
	}
}

func TestRunHistoryHeadsDoNotResolveUnfinishedReceipts(t *testing.T) {
	s := historyService(t, t.TempDir()) // no inventory repository is installed
	run := historyRun(1)
	run.Action, run.Code, run.FinishedAt = "execute", "started", time.Time{}
	run.Claims = []ClaimRef{{ID: "missing-inventory", OperationID: "pending-child", Generation: 1}}
	run.AdvanceUploads = []AdvanceUpload{{UploadResult: UploadResult{ID: "missing-inventory", OperationID: "pending-child", Outcome: "unknown"}}}
	writeHistoryRun(t, s, run)
	before, err := os.ReadFile(s.runPath(run.Target, run.OperationID))
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range []func(context.Context, string) ([]RunHistoryHead, error){s.RunHistoryHeads, s.scanRunHistoryHeads} {
		for range 2 {
			heads, err := read(t.Context(), run.Target)
			if err != nil || len(heads) != 1 || heads[0].OperationID != run.OperationID || !heads[0].At.Equal(run.At) {
				t.Fatal("header query required inventory recovery", heads, err)
			}
		}
	}
	after, err := os.ReadFile(s.runPath(run.Target, run.OperationID))
	if err != nil || string(before) != string(after) {
		t.Fatal("header query changed an unfinished journal", err)
	}
}

func TestRunHistoryHeadsRefreshAndRejectDamagedJournals(t *testing.T) {
	s := historyService(t, t.TempDir())
	a, b := historyRun(1), historyRun(2)
	writeHistoryRun(t, s, a)
	writeHistoryRun(t, s, b)
	if heads, err := s.RunHistoryHeads(t.Context(), a.Target); err != nil || len(heads) != 2 || heads[0].OperationID != b.OperationID {
		t.Fatal(heads, err)
	}
	a.At = b.At.Add(time.Minute)
	writeHistoryRun(t, s, a)
	if heads, err := s.RunHistoryHeads(t.Context(), a.Target); err != nil || len(heads) != 2 || heads[0].OperationID != a.OperationID || !heads[0].At.Equal(a.At) {
		t.Fatal("warm header index ignored replacement", heads, err)
	}
	bad := b
	bad.Target = "cpa"
	if err := commit(t.Context(), s.runPath(b.Target, b.OperationID), bad); err != nil {
		t.Fatal(err)
	}
	for _, read := range []func(context.Context, string) ([]RunHistoryHead, error){s.RunHistoryHeads, s.scanRunHistoryHeads} {
		if heads, err := read(t.Context(), b.Target); !errors.Is(err, ErrStorage) || heads != nil {
			t.Fatal("changed journal identity was hidden by headers", heads, err)
		}
	}
}

func TestRunHistoryHeadsCancellationAndInvalidScope(t *testing.T) {
	s := historyService(t, t.TempDir())
	for i := range 24 {
		writeHistoryRun(t, s, historyRun(i))
	}
	if heads, err := s.RunHistoryHeads(t.Context(), "invalid"); !errors.Is(err, ErrPolicy) || heads != nil {
		t.Fatal("invalid target accepted", heads, err)
	}
	for _, read := range []func(context.Context, string) ([]RunHistoryHead, error){s.RunHistoryHeads, s.scanRunHistoryHeads} {
		for _, boundary := range []int{1, 8} {
			parent, cancel := context.WithCancel(t.Context())
			ctx := &historyBudget{Context: parent, remaining: boundary, stop: cancel}
			heads, err := read(ctx, "sub2api")
			cancel()
			if !errors.Is(err, context.Canceled) || heads != nil || len(s.historyWalk[0]) != 0 || len(s.historyWalk[1]) != 0 {
				t.Fatal("cancellation leaked a partial result or reader gate", boundary, heads, err)
			}
		}
	}
}

func TestRunHistoryHeadsFallbackUsesOnePublication(t *testing.T) {
	s := historyService(t, t.TempDir())
	a, b := historyRun(1), historyRun(2)
	b.Target = "cpa"
	a1, b1 := a, b
	a1.At, b1.At = a.At.Add(time.Hour), b.At.Add(time.Hour)
	for boundary := 1; boundary <= 9; boundary++ {
		writeHistoryRun(t, s, a)
		writeHistoryRun(t, s, b)
		ctx := &historyBudget{Context: t.Context(), remaining: boundary, stop: func() {
			writeHistoryRun(t, s, a1)
			writeHistoryRun(t, s, b1)
		}}
		heads, err := s.scanRunHistoryHeads(ctx, "")
		if err != nil || len(heads) != 2 {
			t.Fatal("fallback headers", boundary, heads, err)
		}
		var aAt, bAt time.Time
		for _, head := range heads {
			if head.OperationID == a.OperationID {
				aAt = head.At
			} else if head.OperationID == b.OperationID {
				bAt = head.At
			}
		}
		if aAt.Equal(a.At) && bAt.Equal(b1.At) {
			t.Fatal("header scan combined publications that never existed", boundary)
		}
		if len(s.history) != 0 {
			t.Fatal("fallback published an unversioned index")
		}
	}
}

func TestRunHistoryArchiveAndAccountPositionsTrackValidatedGroups(t *testing.T) {
	s := historyService(t, t.TempDir())
	// Concentrate the rows so that position 128 collides with position 0,
	// without needing a large filesystem or relying on enumeration order.
	var runs []Run
	for i := 0; len(runs) < 130; i++ {
		run := historyRun(i)
		if crc32.ChecksumIEEE([]byte(run.OperationID+".json"))%runGroups == 0 {
			runs = append(runs, run)
		}
	}
	build := func(prior *runIndex, version uint64, withAccount bool) runTargetView {
		t.Helper()
		w := &runWalk{completionsOnly: true}
		for j, run := range runs {
			inode := uint64(j + 1)
			if j == 128 {
				inode = version
			}
			w.add(prior, 1, []byte(run.OperationID+".json"), runVersion{Version: privatefile.Version{Inode: inode}})
		}
		opened := 0
		w.coldJournal = func(name runName, r *Run) (privatefile.Version, error) {
			*r = runs[opened]
			inode := uint64(opened + 1)
			if opened == 128 {
				inode = version
				if withAccount {
					r.Action = "execute"
					r.AccountAttempts = []AccountAttempt{{AccountPreparation: AccountPreparation{Status: "running"}}}
					r.Code = "waiting_account"
					r.FinishedAt = time.Time{}
				}
			}
			opened++
			return privatefile.Version{Inode: inode}, nil
		}
		changed, reorder, err := s.refreshRunGroups(t.Context(), w, prior)
		if err != nil {
			t.Fatal(err)
		}
		if changed && opened != len(runs) || !changed && opened != 0 {
			t.Fatal("index performed unexpected journal reads", opened)
		}
		view := runTargetView{walk: w, index: prior, updated: changed, reorder: reorder}
		if err := view.finish(t.Context(), "sub2api", false); err != nil {
			t.Fatal(err)
		}
		if !view.index.valid("sub2api") {
			t.Fatal("invalid history index")
		}
		return view
	}
	cold := build(nil, 1001, true)
	warm := build(cold.index, 1001, true)
	if warm.updated {
		t.Fatal("unchanged group required a fresh scan")
	}
	for _, v := range []runTargetView{cold, warm} {
		stamp := &v.index.groups[0]
		if !stamp.mayHaveAccounts(128) || !stamp.mayHaveAccounts(0) || stamp.mayHaveAccounts(1) {
			t.Fatal("account collision omitted a possible owner or included an unrelated position")
		}
		exceptions := historyHints(&[2]runTargetView{1: v}, ActivityAny)
		for pos, name := range v.walk.groups[0].entries {
			if pos != 0 && pos != 128 {
				if _, ok := exceptions[name]; ok {
					t.Fatal("unrelated receipt needs recheck", pos)
				}
				continue
			}
			if exceptions[name].archive != archiveVerify {
				t.Fatal("collision did not request exact check", pos)
			}
			if !exceptions[name].verifyActivity || exceptions[name].activity != ActivityRelogin {
				t.Fatal("folded activity requires the exact receipt", pos)
			}
			run := runs[pos]
			if pos == 128 {
				run.Code = "waiting_account"
				run.FinishedAt = time.Time{}
			}
			writeHistoryRun(t, s, run)
			head := RunHistoryHead{OperationID: run.OperationID, Target: run.Target, At: run.At, archive: exceptions[name].archive}
			if s.ArchiveSettled(t.Context(), head) != (pos == 0) {
				t.Fatal("incorrect settlement for folded position", pos)
			}
		}
	}
	for _, field := range []string{"account", "open", "missing", "cpa", "activity"} {
		bad := *cold.index
		masks := *bad.groups[0].positions
		bad.groups[0].positions = &masks
		switch field {
		case "activity":
			masks.activities[0][0] ^= 1
		case "account":
			masks.accounts[0] ^= 1
		case "open":
			masks.open[0] ^= 1
		case "missing":
			bad.groups[0].positions = nil
		case "cpa":
			bad.groups[0].checkInventory = !bad.groups[0].checkInventory
		}
		if bad.valid("sub2api") {
			t.Fatal("unsealed evidence", field)
		}
	}
	replaced := build(cold.index, 1002, false)
	if !replaced.updated || replaced.reorder || replaced.index.groups[0].mayHaveAccounts(128) || replaced.index.groups[0].positions != nil {
		t.Fatal("replacement with same ordering reused stale evidence")
	}
	if !cold.index.groups[0].mayHaveAccounts(128) || !cold.index.valid("sub2api") {
		t.Fatal("replacement changed a published index")
	}
}

func TestRunHistoryArchiveUnconfirmedCPAProof(t *testing.T) {
	s := historyService(t, t.TempDir())
	run := historyRun(1)
	run.Target, run.Action, run.Code = "cpa", "cleanup", "delete_unknown"
	run.CleanupResults = []CleanupResult{{Outcome: "unknown", InventoryID: "missing-owner", RemoteID: "example.json", OperationID: run.OperationID, VerificationCode: "delete_confirmed"}}
	writeHistoryRun(t, s, run)
	for _, read := range []func(context.Context, string) ([]RunHistoryHead, error){s.RunHistoryHeads, s.scanRunHistoryHeads} {
		heads, err := read(t.Context(), run.Target)
		if err != nil || len(heads) != 1 || heads[0].archive != archiveVerify || s.ArchiveSettled(t.Context(), heads[0]) {
			t.Fatal("embedded verification without the independent receipt hid the CPA operation", err)
		}
	}
}
