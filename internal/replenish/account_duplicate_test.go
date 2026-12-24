package replenish

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func (f *mixedSourceFixture) accountAction(t *testing.T, action string) Run {
	t.Helper()
	r, err := f.x.svc.Act(t.Context(), f.target, action, newID(), f.policy.Revision, f.x.c.Revision)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *mixedSourceFixture) reopenAccounts(t *testing.T) {
	t.Helper()
	old := f.x.svc
	if err := old.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	s, err := New(old.dataRoot, f.x.repo, old.deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(t.Context()) })
	f.x.svc = s
}

func TestAccountReplenishmentSkipsPreviousDeliveryBeforeLimit(t *testing.T) {
	for _, mode := range []string{"visible", "unlisted", "other-group", "note-hidden", "cpa", "cpa-deleted"} {
		t.Run(mode, func(t *testing.T) {
			target := "sub2api"
			if mode == "cpa" || mode == "cpa-deleted" {
				target = "cpa"
			}
			f := newMixedSourceFixture(t, target, AccountsFirst, 2, 0, 3, 1, 4)
			a, b := f.accounts.candidates[0], f.accounts.candidates[1]
			first := f.accountAction(t, "auto-maintain")
			f.assertWrites(t, first, []string{a.Email}, 1)
			f.upstream.mu.Lock()
			switch mode {
			case "cpa-deleted":
				clear(f.upstream.files)
			case "unlisted":
				f.upstream.hidden[a.Email] = true
			case "other-group":
				f.upstream.rows[a.Email]["group_ids"] = []int{9}
			case "note-hidden":
				delete(f.upstream.rows[a.Email], "notes")
			}
			f.upstream.mu.Unlock()
			f.reopenAccounts(t)
			preview := f.accountAction(t, "preview")
			if len(preview.AccountPlan) != 1 || preview.AccountPlan[0] != b || f.accounts.preparationCount() != 1 {
				t.Error("preview did not skip the saved owner, or started new work")
			}
			next := f.accountAction(t, "auto-maintain")
			writes, _ := f.upstream.snapshot()
			if len(writes) != 2 || writes[1].Email != b.Email || next.Accepted != 1 || next.Dispatched != 1 ||
				len(next.AccountAttempts) != 1 || next.AccountAttempts[0].Candidate != b || f.accounts.preparationCount() != 2 {
				t.Fatalf("second round reused A or starved B: writes=%d accepted=%d prepared=%d", len(writes), next.Accepted, f.accounts.preparationCount())
			}
			last := f.accountAction(t, "execute")
			writes, _ = f.upstream.snapshot()
			if last.Dispatched != 0 || last.Accepted != 0 || len(writes) != 2 || f.accounts.preparationCount() != 2 {
				t.Fatal("persistent deficit caused a third delivery or login")
			}
		})
	}
}

func TestAccountReplenishmentChecksPreparedOwnerAcrossAliases(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			f := newMixedSourceFixture(t, target, AccountsFirst, 3, 0, 2, 3, 4)
			a, alias, b := f.accounts.candidates[0], f.accounts.candidates[1], f.accounts.candidates[2]
			first := f.accounts.material[a.SourceID]["credentials"].(map[string]any)
			second := f.accounts.material[alias.SourceID]["credentials"].(map[string]any)
			for _, field := range []string{"chatgpt_user_id", "chatgpt_account_id"} {
				second[field] = first[field]
			}
			f.upstream.hidden[a.Email] = true
			run := f.accountAction(t, "auto-maintain")
			f.assertWrites(t, run, []string{a.Email, b.Email}, 2)
			if len(run.AccountAttempts) != 3 || run.AccountAttempts[1].Delivery.Outcome != "not_sent" ||
				f.accounts.beforeSend[alias.Email] != 0 || len(f.accounts.completed) != 2 {
				t.Fatal("different local account IDs authorized the same remote owner twice")
			}
		})
	}
}

func TestAccountReplenishmentExistingSub2MemberWithoutLocalHistory(t *testing.T) {
	for _, field := range []string{"same-member", "other-workspace", "other-user", "display-only", "member-no-windows", "explicit-email", "other-email"} {
		t.Run(field, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 3, 1, 5)
			a := f.accounts.candidates[0]
			member := map[string]any{"chatgpt_user_id": "user-account-00", "chatgpt_account_id": "workspace-account-00"}
			switch field {
			case "other-user":
				member["chatgpt_user_id"] = "another-user"
			case "other-workspace":
				member["chatgpt_account_id"] = "another-workspace"
			case "display-only":
				member = nil
			}
			row := map[string]any{"id": 19, "name": a.Email, "credentials": member,
				"created_at": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano), "current_concurrency": 0,
				"status": "active", "platform": "openai", "type": "oauth", "group_ids": []int{7}}
			switch field {
			case "member-no-windows":
				delete(row, "current_concurrency")
				row["name"] = "alias"
			case "explicit-email", "other-email":
				mail := "another@example.invalid"
				if field == "explicit-email" {
					mail = a.Email
				}
				row["credentials"] = map[string]any{"email": mail}
			}
			f.upstream.rows["remote"] = row
			run := f.accountAction(t, "auto-maintain")
			switch field {
			case "explicit-email":
				f.assertWrites(t, run, nil, 0)
				if len(run.AccountAttempts) != 0 || f.accounts.preparationCount() != 0 {
					t.Fatal("explicit email did not veto a duplicate before preparation")
				}
			case "same-member", "member-no-windows":
				f.assertWrites(t, run, nil, 0)
				if len(run.AccountAttempts) != 1 || run.AccountAttempts[0].Delivery.Code != "identity_conflict" || len(f.accounts.beforeSend) != 0 {
					t.Fatal("remote owner did not veto the duplicate before dispatch")
				}
			default:
				f.assertWrites(t, run, []string{a.Email}, 1)
			}
		})
	}
}

func TestAccountReplenishmentRetainsLocalHistoryAfterSub2Deletion(t *testing.T) {
	x := setup(t)
	s, ctx := x.svc, t.Context()
	at := time.Now().UTC().Add(-time.Hour)
	d, _ := accountReceiptFixture("sub2api", x.c, "42", at)
	if err := s.saveAccountDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{
		"absent", "same-time", "older", "rejected", "unknown", "different-id", "different-instance",
		"bad-counters", "missing-journal", "still-visible", "moved-marker", "confirmed", "automatic-cleaned",
	} {
		t.Run(scenario, func(t *testing.T) {
			op := newID()
			observed := at.Add(time.Minute)
			history := Run{Schema: 1, Target: d.Target, Action: "delete-account", OperationID: op, RemoteID: d.RemoteID,
				SelectedAt: observed, At: observed, FinishedAt: observed.Add(time.Second), Code: "delete_confirmed", Cleaned: 1,
				CleanupDispatched: 1, ConfigRevision: x.c.Revision, CleanupResults: []CleanupResult{
					{RemoteID: d.RemoteID, OperationID: op, ObservedAt: observed, Outcome: "deleted", Code: "delete_confirmed", HTTPStatus: 200},
				}}
			row := &history.CleanupResults[0]
			instance := d.Instance
			view := roundObservation{}
			switch scenario {
			case "same-time":
				history.SelectedAt, row.ObservedAt = at, at
			case "older":
				history.SelectedAt, row.ObservedAt = at.Add(-time.Minute), at.Add(-time.Minute)
			case "rejected":
				history.Code, history.Cleaned = "delete_rejected", 0
				row.Code, row.Outcome, row.HTTPStatus = history.Code, "rejected", 409
			case "unknown":
				history.Code, history.Cleaned, history.Pending = "delete_unknown", 0, 1
				row.Code, row.Outcome, row.HTTPStatus = history.Code, "unknown", 0
			case "different-id":
				history.RemoteID, row.RemoteID = "43", "43"
			case "different-instance":
				instance = "https://second.example.invalid"
			case "bad-counters":
				history.CleanupDispatched = 0
			case "still-visible":
				view.summary.Records = []remote.Record{{RemoteID: d.RemoteID}}
			case "moved-marker":
				view.summary.Records = []remote.Record{{RemoteID: "43", ProjectMarker: d.Marker}}
			case "automatic-cleaned":
				history.Action, history.Code, history.RemoteID, history.FinishedAt = "auto-maintain", "started", "", time.Time{}
				history.CleanupStage = &RunStage{Code: "cleanup_complete", Dispatched: 1, Cleaned: 1}
				history.ReplenishStage = &RunStage{Code: "started"}
			}
			if scenario != "absent" {
				if err := commit(ctx, s.selectedDeletionPath(instance, d.RemoteID), op); err != nil {
					t.Fatal(err)
				}
				if scenario != "missing-journal" {
					if err := commit(ctx, s.runPath(d.Target, op), history); err != nil {
						t.Fatal(err)
					}
				}
				t.Cleanup(func() { _ = os.Remove(s.selectedDeletionPath(instance, d.RemoteID)) })
			}
			owners, err := s.accountOwners(ctx, &Run{Target: d.Target}, x.c, &view)
			if err != nil || !owners.HasEmail(d.Email) || owners.Conflict("alias@example.invalid", d.UserID, d.WorkspaceID) == "" ||
				owners.Conflict("other@example.invalid", d.UserID, "different-workspace") != "" {
				t.Fatal("remote deletion erased local upload history", err)
			}
		})
	}
}

func TestAccountReplenishmentRechecksReceiptAfterAdmission(t *testing.T) {
	for _, when := range []string{"waiting", "after-probe", "other-instance"} {
		t.Run(when, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 2, 1, 4)
			a := f.accounts.candidates[0]
			prior, _ := accountReceiptFixture(f.target, f.x.c, "82", time.Now().UTC())
			prior.Email = a.Email
			publish := func() error { return f.x.svc.saveAccountDelivery(t.Context(), prior) }
			if when == "after-probe" {
				hooks := f.x.svc.deps.AccountSource
				acquire := hooks.Acquire
				hooks.Acquire = func(ctx context.Context, q AccountSourceRequest, p AccountPreparation) (*AccountGrantLease, error) {
					lease, err := acquire(ctx, q, p)
					if err != nil {
						return nil, err
					}
					check := lease.Quality
					lease.Quality = func(ctx context.Context, validate func() error) (func() error, error) {
						guard, err := check(ctx, validate)
						if err == nil {
							err = publish()
						}
						return guard, err
					}
					return lease, nil
				}
			}
			resume := suspendMixedAccounts(t, f)
			run := f.accountAction(t, "auto-maintain")
			if run.Code != "waiting_account" || f.accounts.preparationCount() != 1 {
				t.Fatal("did not suspend exactly one account", run.Code)
			}
			if when != "after-probe" {
				if when == "other-instance" {
					prior.Instance = "https://other.example.invalid"
				}
				if err := publish(); err != nil {
					t.Fatal(err)
				}
			}
			resume.Store(true)
			final, err := f.x.svc.Continue(t.Context(), f.target, run.OperationID)
			if err != nil || f.accounts.preparationCount() != 1 || len(final.AccountAttempts) != 1 {
				t.Fatal("continuation replayed or lost a login", err)
			}
			if when == "other-instance" {
				f.assertWrites(t, final, []string{a.Email}, 1)
			} else {
				f.assertWrites(t, final, nil, 0)
				d := final.AccountAttempts[0].Delivery
				if d.Outcome != "not_sent" || d.Code != "identity_conflict" || len(f.accounts.beforeSend) != 0 {
					t.Fatal("new matching receipt did not veto the send", d.Code)
				}
			}
		})
	}
}

func TestAccountReplenishmentProbeBlockIsNotDelivery(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		for _, fallback := range []bool{false, true} {
			count, label := 0, "without-fallback"
			if fallback {
				count, label = 1, "independent-credential"
			}
			t.Run(target+"/"+label, func(t *testing.T) {
				f := newMixedSourceFixture(t, target, AccountsFirst, 1, count, 1, 1, 2)
				f.accounts.qualityError = accountquality.ErrUploadBlocked
				run := f.accountAction(t, "auto-maintain")
				var want []string
				if fallback {
					want = []string{mixedSourceEmail("credential", 0)}
				}
				f.assertWrites(t, run, want, count)
				if len(run.AccountAttempts) != 1 || !run.AccountAttempts[0].AuthorizationSaved || run.ReplenishStage == nil ||
					run.ReplenishStage.Accepted != count || run.ReplenishStage.Dispatched != count || run.Pending != 0 ||
					len(f.accounts.completed) != 0 || len(f.accounts.beforeSend) != 0 {
					t.Fatal("probe block changed the actual delivery counts")
				}
				d := run.AccountAttempts[0].Delivery
				if d.Outcome != "not_sent" || d.Code != "quality_gate_blocked" || d.RemoteID != "" || !d.UploadedAt.IsZero() || d.Digest != "" {
					t.Fatal("blocked account acquired delivery evidence")
				}
				if _, err := f.x.svc.readAccountDelivery(t.Context(), target, d.OperationID); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("blocked probe published a transfer intent", err)
				}
				f.reopenAccounts(t)
				restored, err := f.x.svc.RunReceipt(t.Context(), target, run.OperationID)
				if err != nil || restored.Accepted != count || restored.Dispatched != count || len(restored.AccountAttempts) != 1 ||
					restored.AccountAttempts[0].Delivery != d || f.accounts.preparationCount() != 1 {
					t.Fatal("receipt recovery turned a blocked login into an upload", err)
				}
			})
		}
	}
}

func TestAccountReplenishmentPriorGrantVetoPreservesIndependentSource(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 1, 1, 1, 2)
	f.x.svc.deps.AccountSource.Acquire = func(context.Context, AccountSourceRequest, AccountPreparation) (*AccountGrantLease, error) {
		return nil, inventory.ErrGrantOwned
	}
	run := f.accountAction(t, "auto-maintain")
	f.assertWrites(t, run, []string{mixedSourceEmail("credential", 0)}, 1)
	if len(run.AccountAttempts) != 1 || run.AccountAttempts[0].Delivery.Code != "account_guard_blocked" || run.AccountAttempts[0].Delivery.Outcome != "not_sent" ||
		len(f.accounts.beforeSend) != 0 || len(f.accounts.completed) != 0 {
		t.Fatal("prior grant ownership was not retained as an unsent account result")
	}
}

func TestAccountReplenishmentUnlistedMembersProtectBothSourceOrders(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			f := newMixedSourceFixture(t, target, AccountsFirst, 1, 2, 3, 3, 4)
			x := f.x
			stock, err := x.repo.TargetStock(t.Context(), target, x.c.BaseURL)
			if err != nil || len(stock.Queue()) != 2 {
				t.Fatal("fixture stock", err)
			}
			a, b := stock.Queue()[0], stock.Queue()[1]
			mail, user, workspace := a.Identity()
			for _, via := range []string{"account", "credentials"} {
				r := Run{Target: target, RoundSaves: []RoundSave{{
					Source: via, OperationID: "earlier", Email: "alias@example.invalid", UserID: user, WorkspaceID: workspace,
				}}}
				view := roundObservation{summary: Summary{Complete: true}, stock: stock}
				owners, err := x.svc.accountOwners(t.Context(), &r, x.c, &view)
				if err != nil || owners.Conflict(mail, user, workspace) == "" {
					t.Fatal("prepared account could duplicate a saved member", via, err)
				}
				got := r.planCandidates(target, f.policy, stock, owners, map[string]bool{})
				if len(got) != 1 || got[0].ID() != b.ID() || len(r.CandidateSkips) != 1 || r.CandidateSkips[0].ID != a.ID() ||
					r.CandidateSkips[0].Code != "identity_conflict" || r.CandidateSkips[0].Outcome != "not_sent" {
					t.Fatal("credential source ignored a saved member", via, len(got))
				}
			}
		})
	}
}

// Refusal consumes a send, but never a save. The same member cannot be
// retried through the other queue under another local operation ID.
func TestAccountReplenishmentRefusalCannotReplayThroughAlias(t *testing.T) {
	for _, preference := range []string{AccountsFirst, CredentialsFirst} {
		t.Run(preference, func(t *testing.T) {
			na, nc := 1, 2
			if preference == CredentialsFirst {
				na, nc = nc, na
			}
			f := newMixedSourceFixture(t, "sub2api", preference, na, nc, 1, 3, 3)
			a := f.accounts.candidates[0]
			grant := f.accounts.material[a.SourceID]["credentials"].(map[string]any)
			grant["chatgpt_user_id"], grant["chatgpt_account_id"] = "user-credential-00", "workspace-credential-00"
			first, second := mixedSourceOrder(preference)
			rejected := mixedSourceEmail(first, 0)
			f.upstream.status[rejected] = 400
			r := f.accountAction(t, "auto-maintain")
			f.assertWrites(t, r, []string{rejected, mixedSourceEmail(second, 1)}, 1)
			if r.Dispatched != 2 || r.Pending != 0 || !r.Settled() {
				t.Fatal("incorrect budget after alias refusal", r.Code)
			}
		})
	}
}

func TestLocalUploadHistoryCannotBeBypassedBySwitchingSource(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target+"/account-to-credentials", func(t *testing.T) {
			f := newMixedSourceFixture(t, target, CredentialsFirst, 0, 2, 3, 1, 4)
			stock, err := f.x.repo.TargetStock(t.Context(), target, f.x.c.BaseURL)
			if err != nil || len(stock.Queue()) != 2 {
				t.Fatal("missing local candidates", err)
			}
			a, b := stock.Queue()[0], stock.Queue()[1]
			_, user, workspace := a.Identity()
			other, _, _ := b.Identity()
			d, _ := accountReceiptFixture(target, f.x.c, "42", time.Now().Add(-time.Minute))
			d.Email, d.UserID, d.WorkspaceID = "alias@example.invalid", user, workspace
			if err := f.x.svc.saveAccountDelivery(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			f.reopenAccounts(t)
			preview := f.accountAction(t, "preview")
			if len(preview.CandidatePlan) != 1 || preview.CandidatePlan[0].ID != b.ID() {
				t.Error("preview proposed previously uploaded member")
			}
			run := f.accountAction(t, "auto-maintain")
			f.assertWrites(t, run, []string{other}, 1)
			if len(run.Claims) != 1 || run.Claims[0].ID != b.ID() {
				t.Fatal("claimed previously uploaded member")
			}
		})
		t.Run(target+"/manual-credentials-to-account", func(t *testing.T) {
			f := newMixedSourceFixture(t, target, AccountsFirst, 1, 1, 3, 1, 4)
			stock, err := f.x.repo.TargetStock(t.Context(), target, f.x.c.BaseURL)
			if err != nil || len(stock.Queue()) != 1 {
				t.Fatal("missing local candidate", err)
			}
			item := stock.Queue()[0]
			mail, user, workspace := item.Identity()
			creds := f.accounts.material[f.accounts.candidates[0].SourceID]["credentials"].(map[string]any)
			creds["chatgpt_user_id"], creds["chatgpt_account_id"] = user, workspace
			receipt := f.x.manual(t, target, newID(), []inventory.Selection{item.Selection()})
			if receipt.Accepted != 1 {
				t.Fatal("manual transfer failed", receipt.Code)
			}
			f.upstream.mu.Lock()
			clear(f.upstream.files)
			clear(f.upstream.rows)
			f.upstream.mu.Unlock()
			f.reopenAccounts(t)
			run := f.accountAction(t, "auto-maintain")
			writes, _ := f.upstream.snapshot()
			if len(writes) != 1 || writes[0].Email != mail || run.Dispatched != 0 || run.Accepted != 0 {
				t.Fatal("credential receipt allowed duplicate account upload")
			}
		})
	}
}
