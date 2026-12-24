package replenish

import (
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func TestLocalRemovalPreservesSourceScopeAndStopsFurtherRemoteMaintenance(t *testing.T) {
	x := setup(t)
	x.p.TargetCount, x.p.QuotaEnabled, x.p.CleanupEnabled = 1, false, true
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	items := x.add(t, 1, true)
	if run := x.act(t, "execute"); run.Accepted != 1 || x.f.creates != 1 {
		t.Fatal("upload fixture failed", run.Code)
	}
	i, err := x.repo.Get(t.Context(), items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := x.repo.Remove(t.Context(), []inventory.Selection{{ID: i.ID, Revision: i.Revision}})
	if err != nil || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatal("local removal failed", changes, err)
	}
	saveSource(t, x, SourceProject)
	if run := x.act(t, "observe"); run.Observation == nil || run.Observation.Normal != 1 || !run.Observation.CountComplete {
		t.Fatal("local deletion erased project remote ownership", run.Code)
	}
	x.f.rows[0].State, x.f.rows[0].CleanupProof, x.f.rows[0].ProofAt = remote.Invalid, "current-terminal", time.Now()
	if run := x.act(t, "cleanup-preview"); run.Planned != 0 || x.f.deletes != 0 {
		t.Fatal("removed local material became cleanup candidate", run.Code)
	}
	if run := x.act(t, "cleanup"); run.Cleaned != 0 || x.f.deletes != 0 {
		t.Fatal("local removal deleted remote account", run.Code)
	}
	if run := x.act(t, "execute"); run.Dispatched != 0 || x.f.creates != 1 {
		t.Fatal("local removal reused remote grant", run.Code)
	}
}

func TestCPACountWaitsForExactBindingAfterLocalRemoval(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	x.p.TargetCount, x.p.QuotaEnabled = 1, false
	var err error
	x.p, err = x.svc.Save(ctx, "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	items := x.add(t, 3, true)
	x.f.uncertain = true
	upload := x.manual(t, "cpa", newID(), selections(items[0]))
	if upload.Results[0].Outcome != "unknown" || x.f.creates != 1 {
		t.Fatal(upload)
	}
	original := x.f.rows[0]
	x.f.uncertain, x.f.rows = false, nil
	item, err := x.repo.Get(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if changes, err := x.repo.Remove(ctx, selections(item)); err != nil || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatal(changes, err)
	}
	if dispatch := x.act(t, "execute"); dispatch.Accepted != 1 || dispatch.Pending != 1 || len(dispatch.Claims) != 1 ||
		dispatch.Claims[0].ID != items[1].ID || x.f.creates != 2 {
		t.Fatalf("independent candidate was blocked by removed unknown upload: %+v creates=%d", dispatch, x.f.creates)
	}

	// Seeing the same filename on a different grant cannot settle this send.
	other := original
	other.UserID = "other-fixture-user"
	candidateRemote := x.f.rows[0]
	x.f.rows = []remote.Record{other, candidateRemote}
	if read := x.act(t, "observe"); read.Observation == nil || read.Observation.Normal != 2 || read.Code != "satisfied" || read.Pending != 0 || x.f.creates != 2 {
		t.Fatal("current listing included another operation in the observation", read)
	}
	attempt, err := x.repo.ReadUploadAttempt(ctx, item.ID, upload.Results[0].OperationID)
	if err != nil || !attempt.Intent || attempt.Result.State != "upload_unknown" {
		t.Fatal("wrong grant settled the old create", attempt.Result.State, err)
	}
	x.f.rows = []remote.Record{original, candidateRemote}
	if read := x.act(t, "observe"); read.Pending != 0 || x.f.creates != 2 {
		t.Fatal("exact bound grant did not settle the old create", read)
	}
	if err := x.svc.Close(ctx); err != nil {
		t.Fatal(err)
	}
	x.svc, err = New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	x.f.rows = nil
	run := x.act(t, "execute")
	if run.Accepted != 1 || len(run.Claims) != 1 || run.Claims[0].ID == item.ID || x.f.creates != 3 || x.f.deletes != 0 {
		t.Fatal("replacement did not use separate eligible stock", run)
	}
}

func TestCPASavedGrantSeenWithoutQuotaCanLeaveListing(t *testing.T) {
	x := setup(t)
	x.p.TargetCount, x.p.QuotaEnabled = 1, false
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	items := x.add(t, 2, true)
	x.f.unhealthy = true
	run := x.manual(t, "cpa", newID(), selections(items[0]))
	if run.Results[0].State != "accepted" || run.Results[0].Outcome != "saved" || x.f.creates != 1 {
		t.Fatal(run)
	}
	x.f.rows, x.f.unhealthy = nil, false
	next := x.act(t, "execute")
	if next.Accepted != 1 || len(next.Claims) != 1 || next.Claims[0].ID == items[0].ID || x.f.creates != 2 {
		t.Fatalf("a prior exact listing with unknown health blocked replenishment: code=%s pending=%d creates=%d", next.Code, next.Pending, x.f.creates)
	}
	receipts, _, err := x.svc.Runs("cpa", run.OperationID, 1, 1)
	if err != nil || len(receipts) != 1 || receipts[0].Results[0] != run.Results[0] {
		t.Fatal("later listing replaced the original delivery result", err)
	}
}
