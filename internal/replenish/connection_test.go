package replenish

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func saveConnectionPolicy(t *testing.T, x *fixture, target string) Policy {
	t.Helper()
	p, err := x.svc.policy(target)
	if err != nil {
		t.Fatal(err)
	}
	p.Enabled, p.CountEnabled, p.QuotaEnabled, p.CleanupEnabled = true, true, false, true
	p.TargetCount, p.CooldownMinutes, p.ConfigRevision = 1, 0, x.c.Revision
	p, err = x.svc.Save(t.Context(), target, p)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewOperationsUseCurrentServiceConnectionWithoutPolicyRebinding(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		for _, action := range []string{"execute", "manual-upload"} {
			t.Run(target+"/"+action, func(t *testing.T) {
				x := setup(t)
				p := saveConnectionPolicy(t, x, target)
				item := x.add(t, 1, action == "execute")[0]
				previous := x.c.Revision
				newTarget := &fixtureRemote{}
				x.c.BaseURL, x.c.Revision, x.c.Version, x.c.Adapter = "https://changed-target.invalid", "fed234", Version("fed234"), newTarget
				x.f.err = remote.ErrManagementForbidden
				var run Run
				var err error
				if action == "manual-upload" {
					run, err = x.svc.ManualUpload(t.Context(), target, newID(), p.Revision, x.c.Revision, selections(item))
				} else {
					run, err = x.svc.Act(t.Context(), target, action, newID(), p.Revision, x.c.Revision)
				}
				if err != nil || run.Accepted != 1 || run.Dispatched != 1 || newTarget.creates != 1 || x.f.creates != 0 || run.ConfigRevision != x.c.Revision {
					t.Fatalf("current saved service was not used: run=%+v old=%d new=%d err=%v", run, x.f.creates, newTarget.creates, err)
				}
				stored, err := x.repo.Get(t.Context(), item.ID)
				if err != nil || stored.Instance != x.c.BaseURL || stored.ConfigVersion != x.c.Version || stored.Target != target {
					t.Fatal("dispatch did not retain its actual destination", stored.Instance, stored.ConfigVersion, err)
				}
				currentPolicy, err := x.svc.policy(target)
				if err != nil || currentPolicy != p || currentPolicy.ConfigRevision != previous {
					t.Fatal("operation rewrote the saved policy", currentPolicy, err)
				}
				if _, err := x.svc.Act(t.Context(), target, "execute", newID(), p.Revision, previous); !errors.Is(err, ErrRevision) {
					t.Fatal("stale queued request was accepted", err)
				}
				if _, err := x.svc.Act(t.Context(), target, "execute", newID(), p.Revision-1, x.c.Revision); !errors.Is(err, ErrRevision) {
					t.Fatal("stale policy request was accepted", err)
				}
			})
		}
	}
}

func TestScheduledChecksFollowConfirmedServiceConfiguration(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			x := setup(t)
			p := saveConnectionPolicy(t, x, target)
			x.add(t, 1, true)
			newTarget := &fixtureRemote{}
			x.c.Revision, x.c.Version, x.c.Adapter = "fed234", Version("fed234"), newTarget
			var schedule targetSchedule
			x.svc.runScheduled(t.Context(), target, &schedule)
			runs, total, err := x.svc.Runs(target, "", 1, 10)
			if err != nil || total != 1 || newTarget.creates != 1 || x.f.creates != 0 || schedule.due.IsZero() {
				t.Fatalf("new service configuration did not run both phases: total=%d new=%d due=%v err=%v", total, newTarget.creates, schedule.due, err)
			}
			for _, run := range runs {
				if run.ConfigRevision != x.c.Revision || run.PolicyRevision != p.Revision || run.CleanupStage == nil || run.ReplenishStage == nil {
					t.Fatal("scheduled receipt lost admission revisions", run)
				}
			}
		})
	}
}

func TestConnectionChangeDoesNotRewritePolicyDuringStatusOrRestart(t *testing.T) {
	x := setup(t)
	p := saveConnectionPolicy(t, x, "sub2api")
	path := x.svc.path("sub2api", "policy")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	x.c.Revision, x.c.Version = "fed234", Version("fed234")
	for range 3 {
		state, err := x.svc.Status("sub2api")
		if err != nil || state.Policy != p || state.Connection.Revision != x.c.Revision {
			t.Fatal("read did not preserve policy and expose current service", state, err)
		}
	}
	old := x.svc
	if err := old.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	x.svc, err = New(old.dataRoot, x.repo, old.deps)
	if err != nil {
		t.Fatal(err)
	}
	state, err := x.svc.Status("sub2api")
	if err != nil || state.Policy != p || state.Connection.Revision != x.c.Revision {
		t.Fatal("restart changed policy or discarded confirmed service", state, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) || x.calls != 0 || x.f.creates != 0 || x.f.deletes != 0 {
		t.Fatal("status/restart mutated policy or performed remote work", err)
	}
	x.add(t, 1, true)
	if run, err := x.svc.Act(t.Context(), "sub2api", "execute", newID(), p.Revision, x.c.Revision); err != nil || run.Accepted != 1 {
		t.Fatal("restarted service required a policy rebind", run, err)
	}
}

func TestMidflightConnectionChangeStopsClaimAndPreservesReceiptIdentity(t *testing.T) {
	x := setup(t)
	p := saveConnectionPolicy(t, x, "sub2api")
	item := x.add(t, 1, true)[0]
	started, release := make(chan struct{}), make(chan struct{})
	x.f.started, x.f.release = started, release
	oldRevision := x.c.Revision
	id := newID()
	type result struct {
		run Run
		err error
	}
	finished := make(chan result, 1)
	go func() {
		run, err := x.svc.Act(t.Context(), "sub2api", "automatic", id, p.Revision, oldRevision)
		finished <- result{run, err}
	}()
	<-started
	x.c.Revision, x.c.Version = "fed234", Version("fed234")
	close(release)
	got := <-finished
	if got.err != nil || got.run.Code != "revision_changed" || got.run.ConfigRevision != oldRevision || got.run.Dispatched != 0 || len(got.run.Claims) != 0 {
		t.Fatal("old run crossed a configuration change", got)
	}
	stock, err := x.repo.Get(t.Context(), item.ID)
	if err != nil || stock.State != "available" || x.f.creates != 0 {
		t.Fatal("old run consumed inventory", stock.State, err)
	}
	if _, err := x.svc.Act(t.Context(), "sub2api", "automatic", id, p.Revision, x.c.Revision); !errors.Is(err, ErrRevision) {
		t.Fatal("old operation ID was retargeted", err)
	}
	original, err := x.svc.Act(t.Context(), "sub2api", "automatic", id, p.Revision, oldRevision)
	if err != nil || original.Code != got.run.Code || original.ConfigRevision != oldRevision || x.f.creates != 0 {
		t.Fatal("receipt lookup repeated or retargeted an operation", original, err)
	}
	next, err := x.svc.Act(t.Context(), "sub2api", "automatic", newID(), p.Revision, x.c.Revision)
	if err != nil || next.Accepted != 1 || next.ConfigRevision != x.c.Revision {
		t.Fatal("next run did not use the current service", next, err)
	}
}

func TestCleanupUsesCurrentConnectionButRetainsOwnershipChecks(t *testing.T) {
	x, item, f := prepareCleanup(t)
	previous := x.p.ConfigRevision
	x.c.Revision, x.c.Version = "fed234", Version("fed234")
	run, err := x.svc.Act(t.Context(), "cpa", "cleanup", newID(), x.p.Revision, x.c.Revision)
	if err != nil || run.Cleaned != 1 || f.deletes != 1 || run.ConfigRevision != x.c.Revision || x.p.ConfigRevision != previous {
		t.Fatal("owned cleanup required a policy rebind", run, err)
	}
	got, err := x.repo.Get(t.Context(), item.ID)
	if err != nil || got.State != "deleted" || got.CleanupConfigVersion != x.c.Version || got.ConfigVersion == x.c.Version {
		t.Fatal("cleanup replaced original upload provenance", got.State, err)
	}
}

func TestConnectionChangeAtQualityGateNeverSendsOldDispatch(t *testing.T) {
	x := setup(t)
	p := saveConnectionPolicy(t, x, "cpa")
	item := x.add(t, 1, true)[0]
	x.svc.deps.Quality = func(ctx context.Context, _ inventory.Item, _ map[string]any, check func() error, _ func(string) error) (func() error, error) {
		x.c.Revision, x.c.Version = "fed234", Version("fed234")
		return check, nil
	}
	run, err := x.svc.Act(t.Context(), "cpa", "execute", newID(), p.Revision, p.ConfigRevision)
	if err != nil || run.Code != "revision_changed" || run.Dispatched != 0 || x.f.creates != 0 {
		t.Fatal("configuration changed during quality check but old upload sent", run, err)
	}
	got, err := x.repo.Get(t.Context(), item.ID)
	if err != nil || got.State != "available" {
		t.Fatal("unsent stock did not return to available", got.State, err)
	}
}
