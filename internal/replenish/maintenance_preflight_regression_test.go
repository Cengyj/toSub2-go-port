package replenish

import (
	"context"
	"strconv"
	"testing"
	"testing/synctest"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/maintenance"
)

func TestPolicyPreflightHonorsMaintenanceFromAnotherService(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		for _, action := range []string{"execute", "auto-maintain"} {
			for _, review := range []bool{false, true} {
				t.Run(target+"/"+action+"/review="+strconv.FormatBool(review), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						x := setup(t)
						if target == "sub2api" {
							x.c.Adapter = sub2QuotaFixture{x.f}
						}
						item := x.add(t, 1, true)[0]
						p := candidatePolicy(t, x, target, false)
						p.PreUploadReview = PreUploadReview{Enabled: review, Count: 1, IntervalSeconds: 1}
						p, err := x.svc.Save(t.Context(), target, p)
						if err != nil {
							t.Fatal(err)
						}
						// This independent coordinator publishes only the durable state;
						// it cannot set this Service's in-process paused flag.
						peer := maintenance.New(x.svc.dataRoot)
						t.Cleanup(func() { _ = peer.Close() })
						checked := false
						x.svc.deps.Quality = func(ctx context.Context, _ inventory.Item, _ map[string]any, check func() error, _ func(string) error) (func() error, error) {
							checked = true
							if err := peer.Change(ctx, true, 0); err != nil {
								t.Fatal("could not publish peer maintenance", err)
							}
							return check, nil
						}
						run, err := x.svc.Act(t.Context(), target, action, newID(), p.Revision, x.c.Revision)
						if err != nil || !checked || x.f.creates != 0 || run.Dispatched != 0 || run.Code != "paused" {
							t.Fatalf("peer maintenance after review crossed send boundary: quality=%v creates=%d dispatched=%d code=%s err=%v", checked, x.f.creates, run.Dispatched, run.Code, err)
						}
						stored, err := x.repo.Get(t.Context(), item.ID)
						if err != nil || stored.State != "available" {
							t.Fatal("unsent maintenance stop did not release stock", stored.State, err)
						}
					})
				})
			}
		}
	}
}
