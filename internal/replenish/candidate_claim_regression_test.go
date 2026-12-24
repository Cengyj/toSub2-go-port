package replenish

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/inventory"
)

func TestCandidateFailuresContinueWithoutSpendingDeliverySlots(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		for _, failure := range []string{"account busy", "claim busy", "snapshot raced", "material missing", "material corrupt", "quality rejected", "all quality rejected", "all expired"} {
			t.Run(target+"/"+failure, func(t *testing.T) {
				x := setup(t)
				if target == "sub2api" {
					x.c.Adapter = sub2QuotaFixture{x.f}
				}
				var items []inventory.Item
				if failure == "all expired" {
					items = x.addWithExpiry(t, 3, true, "2000-01-01T00:00:00Z")
				} else {
					items = x.add(t, 3, true)
				}
				slices.SortFunc(items, inventory.CompareCandidates)
				p := candidatePolicy(t, x, target, false)
				var raced bool
				qualityAttempts := make(map[string]int)
				switch failure {
				case "account busy":
					release, err := accountlock.Acquire(x.svc.deps.Origin, items[0].Email)
					if err != nil {
						t.Fatal(err)
					}
					defer release()
				case "claim busy":
					namespace, err := accountlock.DirectoryIdentity(x.svc.dataRoot)
					if err != nil {
						t.Fatal(err)
					}
					release, err := accountlock.Acquire("https://credential-inventory.invalid", namespace+"/item/"+items[0].ID)
					if err != nil {
						t.Fatal(err)
					}
					defer release()
				case "snapshot raced":
					connection := x.svc.deps.Connection
					x.svc.deps.Connection = func(target string) Connection {
						// observe persists the current remote snapshot after obtaining
						// the stock snapshot, then checks admission. Race that exact
						// public candidate with another task's queue edit.
						if !raced {
							if _, err := os.Stat(x.svc.path(target, "observation")); err == nil {
								raced = true
								changes, err := x.repo.Activate(t.Context(), selections(items[0]), false)
								if err != nil || changes[0].State != "paused" {
									t.Error("failed to race stock snapshot", changes, err)
								}
							}
						}
						return connection(target)
					}
				case "material missing", "material corrupt":
					path := filepath.Join(x.svc.dataRoot, "credential-inventory", "v1", "materials", items[0].ID, strconv.FormatInt(items[0].Generation, 10)+".json")
					var err error
					if failure == "material missing" {
						err = os.Remove(path)
					} else {
						err = os.WriteFile(path, []byte(`{"synthetic":"corrupt"}`), 0600)
					}
					if err != nil {
						t.Fatal(err)
					}
				case "quality rejected", "all quality rejected":
					quality := x.svc.deps.Quality
					x.svc.deps.Quality = func(ctx context.Context, item inventory.Item, account map[string]any, check func() error, record func(string) error) (func() error, error) {
						qualityAttempts[item.ID]++
						if failure == "all quality rejected" || item.ID == items[0].ID {
							return nil, errors.New("synthetic per-account quality refusal")
						}
						return quality(ctx, item, account, check, record)
					}
				}
				run, err := x.svc.Act(t.Context(), target, "execute", newID(), p.Revision, x.c.Revision)
				allBlocked := failure == "all quality rejected" || failure == "all expired"
				wantSends := 1
				if allBlocked {
					wantSends = 0
				}
				if err != nil || run.Accepted != wantSends || run.Dispatched != wantSends || x.f.creates != wantSends || x.f.deletes != 0 {
					t.Fatalf("creates=%d accepted=%d dispatched=%d skipped=%d code=%s error=%v", x.f.creates, run.Accepted, run.Dispatched, len(run.CandidateSkips), run.Code, err)
				}
				if failure == "snapshot raced" && !raced {
					t.Fatal("test did not race public snapshot")
				}
				if allBlocked {
					if run.Code != "inventory_empty" || len(run.CandidateSkips) != len(items) {
						t.Fatal("exhausted inventory did not settle once", run.Code, len(run.CandidateSkips))
					}
				} else if len(run.CandidateSkips) != 1 || run.CandidateSkips[0].ID != items[0].ID {
					t.Fatal("missing exact skipped candidate", run.CandidateSkips)
				}
				for id, n := range qualityAttempts {
					if n != 1 {
						t.Fatalf("candidate %s attempted %d times", id, n)
					}
				}
				if wantSends == 1 {
					found := false
					for _, claim := range run.Claims {
						if claim.ID == items[1].ID {
							found = true
						}
					}
					stored, err := x.repo.Get(t.Context(), items[1].ID)
					if !found || err != nil || deliveryOutcome(stored.State, stored.Code) != "saved" {
						t.Fatal("second independent candidate was not saved", stored.State, err)
					}
				}
			})
		}
	}
}

func TestStaticPreviewAndExecutionShareCandidateOrder(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			x := setup(t)
			if target == "sub2api" {
				x.c.Adapter = sub2QuotaFixture{x.f}
			}
			items := x.add(t, 4, true)
			slices.SortFunc(items, inventory.CompareCandidates)
			p := candidatePolicy(t, x, target, false)
			p.TargetCount, p.RoundLimit = 3, 3
			p, err := x.svc.Save(t.Context(), target, p)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := x.svc.Act(t.Context(), target, "preview", newID(), p.Revision, x.c.Revision)
			if err != nil || len(plan.CandidatePlan) != 3 || x.f.creates != 0 || x.calls != 0 {
				t.Fatal("preview had side effects or wrong plan", plan.Code, err)
			}
			run, err := x.svc.Act(t.Context(), target, "execute", newID(), p.Revision, x.c.Revision)
			if err != nil || run.Accepted != 3 || x.f.creates != 3 || len(run.Claims) != 3 {
				t.Fatal("execution failed to fill planned slots", run.Code, err)
			}
			for n, choice := range plan.CandidatePlan {
				if choice.ID != items[n].ID || run.Claims[n].ID != choice.ID {
					t.Fatalf("candidate %d differs: plan=%s execution=%s expected=%s", n, choice.ID, run.Claims[n].ID, items[n].ID)
				}
			}
		})
	}
}
