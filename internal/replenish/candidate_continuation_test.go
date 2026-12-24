package replenish

import (
	"context"
	"errors"
	"os"
	"testing"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func TestPolicyExecuteRechecksTargetAfterCandidatePreparation(t *testing.T) {
	x := setup(t)
	x.add(t, 1, true)
	x.svc.deps.Quality = func(ctx context.Context, _ inventory.Item, _ map[string]any, check func() error, _ func(string) error) (func() error, error) {
		_, err := x.svc.SelectAutomaticTarget(ctx, "sub2api", 0)
		return check, err
	}
	r := x.act(t, "execute")
	if r.Code != "automatic_target_changed" || r.Dispatched != 0 || x.f.creates != 0 {
		t.Fatalf("target change during preparation still created: %s creates=%d", r.Code, x.f.creates)
	}
}

func TestQualitySettingsFailureStopsWholeRound(t *testing.T) {
	x := setup(t)
	x.add(t, 2, true)
	calls := 0
	x.svc.deps.Quality = func(context.Context, inventory.Item, map[string]any, func() error, func(string) error) (func() error, error) {
		calls++
		return nil, accountquality.ErrSettingsUnavailable
	}
	r := x.act(t, "execute")
	if r.Code != "quality_settings_unavailable" || calls != 1 || x.f.creates != 0 {
		t.Fatalf("global quality settings failure treated as account rejection: %s calls=%d creates=%d", r.Code, calls, x.f.creates)
	}
}

func TestPolicyExecutePersistsEachSavedReceipt(t *testing.T) {
	x := setup(t)
	items := x.add(t, 1, true)
	r := x.act(t, "execute")
	if r.Accepted != 1 || len(r.Results) != 1 || r.Results[0].ID != items[0].ID || r.Results[0].Outcome != "saved" {
		t.Fatalf("saved policy upload lacks its account receipt: accepted=%d results=%+v", r.Accepted, r.Results)
	}
	found, total, err := x.svc.Runs("cpa", r.Results[0].OperationID, 1, 1)
	if err != nil || total != 1 || len(found[0].Results) != 1 || found[0].Results[0] != r.Results[0] {
		t.Fatal("original operation did not retain its saved receipt", err)
	}
}

func TestIndependentCandidateSurvivesHeadFailure(t *testing.T) {
	for _, failure := range []string{"remote_exists", "identity_conflict", "account_busy", "account_guard_blocked", "quality_gate_blocked", qualityProbePaymentRequired} {
		for _, action := range []string{"execute", "auto-maintain"} {
			t.Run(failure+"/"+action, func(t *testing.T) {
				x := setup(t)
				items := x.add(t, 2, true)
				x.p.TargetCount, x.p.RoundLimit, x.p.QuotaEnabled = 1, 1, false
				var err error
				x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
				if err != nil {
					t.Fatal(err)
				}
				switch failure {
				case "remote_exists", "identity_conflict":
					r := record("already-there", 0)
					r.Email, r.UserID, r.AccountID = items[0].Email, items[0].UserID, items[0].Workspace
					r.State = remote.Limited
					if failure == "identity_conflict" {
						r.UserID = "another-user"
					}
					x.f.rows = []remote.Record{r}
					preview := x.act(t, "preview")
					if preview.Planned != 1 || x.f.creates != 0 {
						t.Fatal("preview did not select B", preview)
					}
				case "account_busy":
					release, err := accountlock.Acquire(x.svc.deps.Origin, items[0].Email)
					if err != nil {
						t.Fatal(err)
					}
					defer release()
				case "account_guard_blocked":
					x.svc.deps.Guard = func(_ context.Context, item inventory.Item) error {
						if item.ID == items[0].ID {
							return errors.New("account protection")
						}
						return nil
					}
				case "quality_gate_blocked", qualityProbePaymentRequired:
					x.svc.deps.Quality = func(_ context.Context, item inventory.Item, _ map[string]any, check func() error, _ func(string) error) (func() error, error) {
						if item.ID == items[0].ID {
							if failure == qualityProbePaymentRequired {
								return nil, accountquality.ErrInventoryProbePaymentRequired
							}
							return nil, errors.New("account quality")
						}
						return check, nil
					}
				}
				r := x.act(t, action)
				if x.f.creates != 1 || x.f.deletes != 0 || r.Dispatched != 1 || r.Accepted != 1 || len(r.Claims) == 0 || r.Claims[len(r.Claims)-1].ID != items[1].ID {
					t.Fatalf("head %s stopped B: code=%s creates=%d dispatched=%d accepted=%d claims=%+v", failure, r.Code, x.f.creates, r.Dispatched, r.Accepted, r.Claims)
				}
				if failure == qualityProbePaymentRequired {
					item, err := x.repo.Get(t.Context(), items[0].ID)
					if err != nil || item.State != "paused" || item.Code != failure || len(r.CandidateSkips) != 1 || r.CandidateSkips[0].Outcome != "not_sent" || r.CandidateSkips[0].Code != failure {
						t.Fatalf("probe 402 was not retained as a per-account unsent result: state=%q code=%q skips=%+v err=%v", item.State, item.Code, r.CandidateSkips, err)
					}
				}
			})
		}
	}
}

func TestHistoricalVisibilityIndexDoesNotAuthorizeIndependentCandidate(t *testing.T) {
	for _, action := range []string{"preview", "execute", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			x := setup(t)
			items := x.add(t, 2, true)
			x.f.unhealthy = true
			first := x.manual(t, "cpa", newID(), selections(items[0]))
			if first.Accepted != 1 {
				t.Fatal(first)
			}
			x.f.rows, x.f.unhealthy = nil, false
			x.p.TargetCount, x.p.RoundLimit, x.p.QuotaEnabled = 1, 1, false
			var err error
			x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(x.svc.path("cpa", "auto-inspections"), []byte("damaged historical visibility index"), 0600); err != nil {
				t.Fatal(err)
			}
			r := x.act(t, action)
			want := 1
			if action != "preview" {
				want++
			}
			if r.Planned != 1 || x.f.creates != want {
				t.Fatalf("unrelated visibility history vetoed B: code=%s plan=%d creates=%d", r.Code, r.Planned, x.f.creates)
			}
		})
	}
}
