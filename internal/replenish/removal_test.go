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
