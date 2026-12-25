package replenish

import (
	"context"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/privatefile"
)

// An empty remote list cannot erase an earlier local delivery. Vary the
// destination type and address independently, with A still first in the queue.
func TestReplenishmentGlobalAccountHistory(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		other := map[string]string{"sub2api": "cpa", "cpa": "sub2api"}[target]
		for _, action := range []string{"auto-maintain", "execute"} {
			for _, tc := range []struct {
				name, prior, outcome string
				newAddress           bool
				count, want          int // candidate index, or -1 if none remain
			}{
				{"same", target, "saved", false, 2, 1},
				{"address", target, "saved", true, 2, 1},
				{"type", other, "saved", false, 2, 1},
				{"both", other, "saved", true, 2, 1},
				{"fresh", "", "", false, 2, 0},
				{"onlyA", other, "saved", true, 1, -1},
				{"pending", other, "unknown", true, 2, 1},
				{"rejected", other, "rejected", true, 2, 0},
			} {
				t.Run(target+"/"+action+"/"+tc.name, func(t *testing.T) {
					f := newMixedSourceFixture(t, target, AccountsFirst, tc.count, 0, 2, 1, 4)
					if tc.prior != "" {
						d, _ := accountReceiptFixture(tc.prior, f.x.c, "42", time.Now().Add(-time.Hour))
						if tc.newAddress {
							d.Instance = "https://prior.example.invalid"
						}
						// The old local ID need not exist in the directory any more.
						d.Email = strings.ToUpper(f.accounts.candidates[0].Email)
						d.UserID, d.WorkspaceID = "user-account-00", "workspace-account-00"
						if tc.outcome != "saved" {
							d.Outcome, d.UploadedAt, d.RemoteID = tc.outcome, time.Time{}, ""
							d.Code = map[string]string{"rejected": "upload_rejected", "unknown": "account_upload_unknown"}[tc.outcome]
						}
						if err := f.x.svc.saveAccountDelivery(t.Context(), d); err != nil {
							t.Fatal(err)
						}
					}
					f.reopenAccounts(t)
					preview := f.accountAction(t, "preview")
					if writes, _ := f.upstream.snapshot(); len(writes) != 0 || f.accounts.preparationCount() != 0 ||
						len(preview.AccountAttempts) != 0 || preview.Dispatched != 0 || preview.Accepted != 0 {
						t.Fatal("preview started work")
					}
					run := f.accountAction(t, action)
					if !run.Settled() || !preview.Settled() {
						t.Fatal("unfinished run", preview.Code, run.Code)
					}
					if tc.want < 0 {
						f.assertWrites(t, run, nil, 0)
						reason := run.Code
						if run.ReplenishStage != nil {
							reason = run.ReplenishStage.Code
						}
						if preview.Code != "inventory_empty" || reason != "inventory_empty" || preview.Planned != 0 ||
							len(preview.AccountPlan) != 0 || len(run.AccountAttempts) != 0 || f.accounts.preparationCount() != 0 {
							t.Fatal("expected exhausted candidates without preparation", preview.Code, reason)
						}
						return
					}
					want := f.accounts.candidates[tc.want]
					if len(preview.AccountPlan) != 1 || preview.AccountPlan[0] != want || len(run.AccountAttempts) != 1 ||
						run.AccountAttempts[0].Candidate != want || f.accounts.preparationCount() != 1 {
						t.Fatal("wrong preview or preparation", preview.Code, run.Code)
					}
					f.assertWrites(t, run, []string{want.Email}, 1)
					f.reopenAccounts(t)
					d, err := f.x.svc.readAccountDelivery(t.Context(), target, run.AccountAttempts[0].ChildID)
					if err != nil || d.Outcome != "saved" || d.ParentOperationID != run.OperationID || d.Instance != f.x.c.BaseURL || d.Email != want.Email {
						t.Fatal("new delivery did not retain its own destination and parent", err)
					}
				})
			}
		}
	}
}

// Discovery can be slow enough for a concurrent manual transfer to finish.
// Model the console's own limit so filtering the stale slice alone cannot pass.
func TestReplenishmentRechecksHistoryAfterDirectoryLookup(t *testing.T) {
	for _, action := range []string{"preview", "execute", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			f := newMixedSourceFixture(t, "cpa", AccountsFirst, 2, 0, 2, 1, 4)
			a, b := f.accounts.candidates[0], f.accounts.candidates[1]
			grant := f.accounts.material[a.SourceID]
			lookups := 0
			f.x.svc.deps.AccountSource.Candidates = func(ctx context.Context, q AccountSourceRequest) ([]AccountCandidate, error) {
				lookups++
				if lookups > 2 || q.Limit != 1 {
					t.Fatal("unexpected directory lookup", lookups, q.Limit)
				}
				for _, row := range []AccountCandidate{a, b} {
					if q.SkipAccount(row.JobID, row.Email) {
						continue
					}
					if lookups == 1 {
						if _, err := f.x.repo.ProjectUploadMarker(ctx, "sub2api", f.x.c.BaseURL, grant, ""); err != nil {
							t.Fatal(err)
						}
						done, err := f.x.repo.StartProjectUpload(ctx, "sub2api", f.x.c.BaseURL, grant, "")
						if err != nil || done(inventory.LegacyUploadSaved) != nil {
							t.Fatal("manual upload failed", err)
						}
					}
					return []AccountCandidate{row}, nil
				}
				return nil, nil
			}
			run := f.accountAction(t, action)
			if action == "preview" {
				if len(run.AccountPlan) != 1 || run.AccountPlan[0] != b || f.accounts.preparationCount() != 0 {
					t.Fatal("preview used the stale directory slot", run.Code)
				}
				return
			}
			if len(run.AccountAttempts) != 1 || run.AccountAttempts[0].Candidate != b || f.accounts.preparationCount() != 1 {
				t.Fatal("new delivery consumed the only preparation slot", run.Code)
			}
			f.assertWrites(t, run, []string{b.Email}, 1)
		})
	}
}

func TestReplenishmentRefillsRemainingDirectorySlot(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 3, 0, 3, 2, 5)
	a, b, c := f.accounts.candidates[0], f.accounts.candidates[1], f.accounts.candidates[2]
	hooks := f.x.svc.deps.AccountSource
	hooks.Candidates = func(_ context.Context, q AccountSourceRequest) ([]AccountCandidate, error) {
		var rows []AccountCandidate
		for _, row := range []AccountCandidate{a, b, c} {
			if !q.SkipAccount(row.JobID, row.Email) {
				rows = append(rows, row)
				if len(rows) == q.Limit {
					break
				}
			}
		}
		return rows, nil
	}
	prepare := hooks.Prepare
	hooks.Prepare = func(ctx context.Context, q AccountSourceRequest, row AccountCandidate, child string) (AccountPreparation, error) {
		if row == a {
			d, _ := accountReceiptFixture("cpa", f.x.c, "other.json", time.Now())
			d.Email = b.Email
			if err := f.x.svc.saveAccountDelivery(ctx, d); err != nil {
				t.Fatal(err)
			}
		}
		return prepare(ctx, q, row, child)
	}
	run := f.accountAction(t, "execute")
	f.assertWrites(t, run, []string{a.Email, c.Email}, 2)
	if f.accounts.preparationCount() != 2 || len(run.AccountAttempts) != 2 || run.AccountAttempts[1].Candidate != c {
		t.Fatal("cached directory consumed an extra preparation", run.Code)
	}
}

func TestReplenishmentRechecksMixedPreviewAfterDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name, preference string
		accounts         int
	}{
		{"account-first", AccountsFirst, 1},
		{"credential-first", CredentialsFirst, 1},
		{"empty-directory", AccountsFirst, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMixedSourceFixture(t, "cpa", tc.preference, tc.accounts, 1, 3, 2, 5)
			items, err := f.x.repo.Snapshot(t.Context())
			if err != nil || len(items) != 1 {
				t.Fatal("missing credential", err)
			}
			hooks := f.x.svc.deps.AccountSource
			candidates := hooks.Candidates
			hooks.Candidates = func(ctx context.Context, q AccountSourceRequest) ([]AccountCandidate, error) {
				d, _ := accountReceiptFixture("sub2api", f.x.c, "42", time.Now())
				d.Email = items[0].Email
				if err := f.x.svc.saveAccountDelivery(ctx, d); err != nil {
					return nil, err
				}
				return candidates(ctx, q)
			}
			run := f.accountAction(t, "preview")
			if run.Planned != tc.accounts || len(run.AccountPlan) != tc.accounts || len(run.CandidatePlan) != 0 || run.LocalCandidates == nil || *run.LocalCandidates != 0 ||
				len(run.CandidateSkips) != 1 || run.CandidateSkips[0].ID != items[0].ID || run.CandidateSkips[0].Code != "identity_conflict" ||
				f.accounts.preparationCount() != 0 || run.Dispatched != 0 {
				t.Fatal("preview kept a newly ineligible credential", run.Code, run.Planned)
			}
		})
	}
}

// A failed read of another ledger must stop new writes. When our own
// transfer finishes as unsent, it must not require a manual release.
func TestReplenishmentUnreadableHistoryDuringTransfer(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			ctx := t.Context()
			f := newMixedSourceFixture(t, target, AccountsFirst, 1, 1, 2, 1, 4)
			other := map[string]string{"sub2api": "cpa", "cpa": "sub2api"}[target]
			path := f.x.svc.accountDeliveryPath(other, newID())
			hooks := f.x.svc.deps.AccountSource
			acquire := hooks.Acquire
			hooks.Acquire = func(ctx context.Context, q AccountSourceRequest, p AccountPreparation) (*AccountGrantLease, error) {
				lease, err := acquire(ctx, q, p)
				if err != nil {
					return nil, err
				}
				before := lease.BeforeSend
				lease.BeforeSend = func(ctx context.Context) error {
					if err := before(ctx); err != nil {
						return err
					}
					return commit(ctx, path, storedAccountDelivery{Schema: 1})
				}
				return lease, nil
			}
			op := newID()
			run := f.execute(t, op)
			f.assertWrites(t, run, nil, 0)
			if !run.Settled() || run.Code != "project_uploads_unavailable" || len(run.Claims) != 0 ||
				len(run.AccountAttempts) != 1 || run.AccountAttempts[0].Delivery.Outcome != "not_sent" ||
				len(f.accounts.completed) != 1 || f.accounts.completed[0].Outcome != "not_sent" {
				t.Fatal("unreadable history left an uncertain transfer or started fallback", run.Code)
			}
			hooks.Acquire = acquire
			f.reopenAccounts(t)
			preview := f.accountAction(t, "preview")
			if preview.Code != run.Code || preview.Planned != 0 {
				t.Fatal("damaged history treated as an empty ledger", preview.Code)
			}
			if err := privatefile.Remove(ctx, path); err != nil {
				t.Fatal(err)
			}
			replay := f.execute(t, op)
			if !replay.Settled() || replay.HasPendingTransfer() || f.accounts.preparationCount() != 1 {
				t.Fatal("reopening the original operation replayed or stranded the child", replay.Code)
			}
			f.assertWrites(t, f.execute(t, newID()), []string{f.accounts.candidates[0].Email}, 1)
		})
	}
}

// A write on the other service can settle after the credential was planned.
// The listing for this target stays empty throughout.
func TestReplenishmentRechecksCredentialHistoryBeforeSend(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			f := newMixedSourceFixture(t, target, CredentialsFirst, 0, 2, 2, 1, 4)
			other := map[string]string{"sub2api": "cpa", "cpa": "sub2api"}[target]
			quality := f.x.svc.deps.Quality
			var first string
			f.x.svc.deps.Quality = func(ctx context.Context, i inventory.Item, a map[string]any, check func() error, record func(string) error) (func() error, error) {
				if first == "" {
					first = i.ID
					d, _ := accountReceiptFixture(other, f.x.c, "42", time.Now())
					d.Email, d.UserID, d.WorkspaceID = "alias@example.invalid", i.UserID, i.Workspace
					if err := f.x.svc.saveAccountDelivery(ctx, d); err != nil {
						return nil, err
					}
				}
				return quality(ctx, i, a, check, record)
			}
			run := f.accountAction(t, "execute")
			f.assertWrites(t, run, []string{mixedSourceEmail("credential", 1)}, 1)
			if !run.Settled() || first == "" || len(run.CandidateSkips) == 0 || run.CandidateSkips[0].ID != first ||
				run.CandidateSkips[0].Outcome != "not_sent" || run.CandidateSkips[0].Code != "identity_conflict" {
				t.Fatal("late conflict should skip only the original candidate")
			}
			// On the next observation, exclude A before claiming or probing.
			// A user who explicitly selects it still follows the manual path.
			f.reopenAccounts(t)
			preview := f.accountAction(t, "preview")
			if len(preview.CandidatePlan) != 0 || len(preview.CandidateSkips) != 1 ||
				preview.CandidateSkips[0].ID != first || preview.CandidateSkips[0].Code != "identity_conflict" {
				t.Fatal("later preview forgot the foreign account delivery", preview.Code)
			}
			item, err := f.x.repo.Get(t.Context(), first)
			if err != nil {
				t.Fatal(err)
			}
			manual := f.x.manual(t, target, newID(), selections(item))
			if writes, _ := f.upstream.snapshot(); !manual.Settled() || manual.Accepted != 1 ||
				manual.Dispatched != 1 || len(writes) != 2 || writes[1].Email != item.Email {
				t.Fatal("explicit manual upload was blocked or changed the selected item", manual.Code)
			}
		})
	}
}

// The inventory row is not in the new destination's Activity. A credential
// transferred by explicit selection still protects a later account candidate.
func TestReplenishmentKeepsForeignCredentialHistory(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		for _, match := range []string{"email", "member", "different-workspace"} {
			t.Run(target+"/"+match, func(t *testing.T) {
				f := newMixedSourceFixture(t, target, AccountsFirst, 2, 1, 2, 1, 4)
				ctx := t.Context()
				other := map[string]string{"sub2api": "cpa", "cpa": "sub2api"}[target]
				items, err := f.x.repo.Snapshot(ctx)
				if err != nil || len(items) != 1 {
					t.Fatal("missing credential", err)
				}
				item := items[0]
				current := f.x.c
				old := newMixedSourceUpstream(other, 0)
				old.sources[item.Email] = "credential"
				old.connect(t, &f.x.c)
				prior := f.x.manual(t, other, newID(), selections(item))
				f.x.c = current
				if writes, _ := old.snapshot(); !prior.Settled() || prior.Accepted != 1 || len(writes) != 1 || writes[0].Email != item.Email {
					t.Fatal("manual transfer did not settle", prior.Code)
				}
				item, err = f.x.repo.Get(ctx, item.ID)
				if err != nil {
					t.Fatal(err)
				}
				if removed, err := f.x.repo.Remove(ctx, selections(item)); err != nil || len(removed) != 1 || removed[0].Code != "LOCAL_REMOVED" {
					t.Fatal("failed to retire local material", err, removed)
				}
				f.reopenAccounts(t)
				a, b := &f.accounts.candidates[0], f.accounts.candidates[1]
				grant := f.accounts.material[a.SourceID]["credentials"].(map[string]any)
				want := *a
				if match == "email" {
					a.Email, grant["email"] = item.Email, item.Email
					want = b
				} else {
					grant["chatgpt_user_id"] = item.UserID
					if match == "member" {
						grant["chatgpt_account_id"] = item.Workspace
					}
				}
				plan := f.accountAction(t, "preview")
				if len(plan.AccountPlan) != 1 || plan.AccountPlan[0] != want || f.accounts.preparationCount() != 0 || plan.Pending != 0 {
					t.Fatal("wrong preview or foreign occupancy", plan.Code)
				}
				run := f.accountAction(t, "execute")
				if len(run.AccountAttempts) != 1 || run.AccountAttempts[0].Candidate != want || run.Pending != 0 || !run.Settled() {
					t.Fatal("wrong preparation or foreign hold", run.Code)
				}
				if match == "member" {
					f.assertWrites(t, run, nil, 0)
					if run.AccountAttempts[0].Delivery.Code != "identity_conflict" || len(f.accounts.beforeSend) != 0 {
						t.Fatal("alias not vetoed upon learning its identity")
					}
					return
				}
				f.assertWrites(t, run, []string{want.Email}, 1)
			})
		}
	}
}
