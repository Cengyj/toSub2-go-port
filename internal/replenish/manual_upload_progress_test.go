package replenish

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

type manualProgressAdapter struct {
	*fixtureRemote
	beforeObservation func()
}

func (a manualProgressAdapter) Observe(ctx context.Context) (remote.Observation, error) {
	a.beforeObservation()
	return a.fixtureRemote.Observe(ctx)
}

func activeManualRun(t *testing.T, svc *Service, id string) Run {
	t.Helper()
	runs, total, err := svc.Runs("cpa", id, 1, 1)
	if err != nil || total != 1 || len(runs) != 1 {
		t.Fatalf("lookup of active batch returned %d runs, error %v", total, err)
	}
	r := runs[0]
	if r.OperationID != id || r.Action != "manual-upload" || r.Code != "started" || !r.FinishedAt.IsZero() {
		t.Fatalf("expected the original active batch: %+v", r)
	}
	return r
}

func TestManualUploadProgressDuringChecksSendAndObservation(t *testing.T) {
	x := setup(t)
	items := x.add(t, 2, true)
	id := newID()
	selected := selections(items...)
	var operations []string
	check := func(index int, state, code, outcome string) {
		t.Helper()
		run := activeManualRun(t, x.svc, id)
		if state == "dispatching" && run.HistoryActivity() != ActivityOther {
			t.Fatal("live manual dispatch lost its activity")
		}
		if !slices.Equal(run.Selections, selected) || len(run.Results) != len(selected) ||
			run.Dispatched != index || run.Accepted != index || run.Pending != index || run.Remaining != len(selected)-index {
			t.Fatalf("incorrect batch progress at %s: %+v", code, run)
		}
		for n, row := range run.Results {
			if row.ID != items[n].ID {
				t.Fatalf("result %d changed selection", n)
			}
			switch {
			case n < index:
				if row.OperationID != operations[n] || row.State != "accepted" || row.Outcome != "saved" || row.RemoteID != operations[n] {
					t.Fatalf("lost a settled result: %+v", row)
				}
			case n == index:
				if row.OperationID != operations[n] || row.State != state || row.Code != code || row.Outcome != outcome || row.RemoteID != "" {
					t.Fatalf("expected %s/%s for the active operation, got %+v", state, code, row)
				}
			default:
				if row.OperationID != "" || row.State != "not_attempted" || row.Outcome != "not_sent" {
					t.Fatalf("advanced an unstarted result: %+v", row)
				}
			}
		}
	}
	x.svc.deps.Quality = func(_ context.Context, item inventory.Item, _ map[string]any, validate func() error, record func(string) error) (func() error, error) {
		index := len(operations)
		operations = append(operations, item.OperationID)
		check(index, "claimed", "CLAIMED", "not_sent")
		for _, stage := range []string{"quality_probe_started", "quality_probe_passed"} {
			if err := record(stage); err != nil {
				t.Fatal(err)
			}
			check(index, "claimed", stage, "not_sent")
		}
		return validate, nil
	}
	x.f.beforeCreate = func() {
		check(x.f.creates, "dispatching", "upload_intent", "")
	}
	observations := 0
	x.c.Adapter = manualProgressAdapter{x.f, func() {
		observations++
		check(len(selected), "", "", "")
		run, err := x.svc.loadRun("cpa", id)
		if err != nil || len(run.Results) != len(selected) || run.Accepted != len(selected) || run.Results[len(selected)-1].Code != "remote_accepted" {
			t.Fatalf("receipts were not checkpointed before observation: %+v, %v", run, err)
		}
	}}
	run := x.manual(t, "cpa", id, selected)
	if run.Code != "manual_upload_complete" || run.Pending != 0 || run.Accepted != len(selected) || observations != 1 || x.f.creates != len(selected) {
		t.Fatalf("unexpected completed batch: %+v, observations %d", run, observations)
	}
	for _, row := range run.Results {
		if row.State != "verified" || row.Outcome != "saved" {
			t.Fatalf("missing final verification: %+v", row)
		}
	}
}

func TestManualUploadProgressBeforeClaimIgnoresPriorReceipt(t *testing.T) {
	x := setup(t)
	item := x.add(t, 1, true)[0]
	previous := x.manual(t, "cpa", newID(), selections(item))
	if previous.Results[0].State != "verified" {
		t.Fatal(previous.Results)
	}
	id := newID()
	row := UploadResult{ID: item.ID, OperationID: newID(), State: "checking", Code: "selection_check", Outcome: "not_sent"}
	unlock, err := x.svc.lock("cpa", "operation/"+id)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	run := Run{Schema: 1, Target: "cpa", OperationID: id, Code: "started", Action: "manual-upload", Planned: 1, Results: []UploadResult{row}}
	if err := commit(t.Context(), x.svc.runPath("cpa", id), run); err != nil {
		t.Fatal(err)
	}
	got := activeManualRun(t, x.svc, id)
	if !slices.Equal(got.Results, run.Results) || got.Accepted != 0 || got.Dispatched != 0 || got.Pending != 0 {
		t.Fatalf("prior operation changed the current selection: %+v", got)
	}
}

func TestManualUploadProgressCheckpointFailurePreservesReceipt(t *testing.T) {
	x := setup(t)
	item := x.add(t, 1, true)[0]
	id := newID()
	x.f.beforeCreate = func() {
		// Block the next batch journal publication while leaving the item
		// and its independent receipt store available.
		path := x.svc.runPath("cpa", id)
		if err := os.Rename(path, path+".previous"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	x.c.Adapter = manualProgressAdapter{x.f, func() {
		t.Fatal("ran the optional observation after the journal write failed")
	}}
	run, err := x.svc.ManualUpload(t.Context(), "cpa", id, x.p.Revision, x.c.Revision, selections(item))
	if !errors.Is(err, ErrStorage) || run.Code != "local_write_failed" || run.Dispatched != 1 || run.Accepted != 1 || run.Pending != 1 || len(run.Results) != 1 {
		t.Fatalf("checkpoint failure lost a confirmed delivery: %+v, %v", run, err)
	}
	row := run.Results[0]
	attempt, err := x.repo.ReadUploadAttempt(t.Context(), item.ID, row.OperationID)
	if err != nil || !attempt.Intent || attempt.Result.State != "accepted" || row.Outcome != "saved" || row.RemoteID != attempt.Result.RemoteID {
		t.Fatalf("independent saved receipt unavailable: %+v, %v", row, err)
	}
}
