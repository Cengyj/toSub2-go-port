package replenish

import (
	"errors"
	"testing"
	"time"
)

func TestRunHistoryReadersDoNotImplyAnActiveWriter(t *testing.T) {
	root := t.TempDir()
	s, peer := historyService(t, root), historyService(t, root)
	r := historyRun(1)
	r.Action, r.Code, r.FinishedAt = "manual-upload", "started", time.Time{}
	r.Results = []UploadResult{{ID: "synthetic", OperationID: "lease-child", State: "checking"}}
	writeHistoryRun(t, s, r)

	// The first Err check is before the lease. The per-row check is inside
	// the interruption projection, while the first reader still holds it.
	var nested Run
	var nestedErr error
	observed := false
	ctx := &historyBudget{t.Context(), 2, func() {
		observed = true
		nested, nestedErr = peer.readRun(r.Target, r.OperationID)
		if release, err := peer.lock(r.Target, "operation/"+r.OperationID); !errors.Is(err, ErrBusy) {
			if release != nil {
				_ = release()
			}
			t.Fatalf("writer was not excluded during projection, err=%v", err)
		}
	}}
	outer, err := s.resolveStarted(ctx, r)
	if !observed || err != nil || outer.Code != "interrupted_check_receipts" || nestedErr != nil || nested.Code != outer.Code {
		t.Fatalf("two readers disagree about an interrupted run: %q/%q, err=%v/%v", outer.Code, nested.Code, err, nestedErr)
	}

	release, err := peer.lock(r.Target, "operation/"+r.OperationID)
	if err != nil {
		t.Fatal("read lease was not released", err)
	}
	defer release()
	active, err := s.readRun(r.Target, r.OperationID)
	if err != nil || active.Code != "started" {
		t.Fatal("real writer no longer recognized", active.Code, err)
	}
}
