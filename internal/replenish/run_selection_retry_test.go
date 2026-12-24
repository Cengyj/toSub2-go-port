package replenish

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestRunHistoryReselectsOwnerInSameRequest(t *testing.T) {
	s := historyService(t, t.TempDir())
	r := historyRun(1)
	r.Code, r.Action, r.FinishedAt = "started", "manual-upload", time.Time{}
	r.Results = []UploadResult{{OperationID: "former-child", ID: "synthetic", State: "checking"}}
	writeHistoryRun(t, s, r)
	next := r
	next.Code, next.FinishedAt = "manual_upload_complete", r.At.Add(time.Minute)
	next.Results = []UploadResult{{OperationID: "another-child", ID: "synthetic", State: "verified"}}
	raw, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	injected := false
	// Fallback attempt, target, entry, then the read under its lease.
	ctx := &historyBudget{t.Context(), 4, func() {
		injected = true
		if err := os.WriteFile(s.runPath(r.Target, r.OperationID), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}}
	rows, n, err := s.scanRuns(ctx, r.Target, "former-child", 1, 15)
	if !injected || err != nil || n != 0 || len(rows) != 0 || len(s.historyWalk[1]) != 0 {
		t.Fatal("caller received a different owner's receipt", injected, n, err)
	}
	rows, n, err = s.Runs(r.Target, "another-child", 1, 15)
	if err != nil || n != 1 || len(rows) != 1 || rows[0].OperationID != r.OperationID {
		t.Fatal("new owner could not be resolved", n, err)
	}
}
