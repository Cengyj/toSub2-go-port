package replenish

import (
	"context"
	"net/http"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
)

func TestRoundSourcePreviewOnlyRequiresSelectedSources(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		for _, test := range []struct {
			name, order string
			need, reads int
		}{
			{"filled", CredentialsFirst, 1, 0},
			{"fallback", CredentialsFirst, 2, 1},
			{"preferred", AccountsFirst, 1, 1},
		} {
			t.Run(target+"/"+test.name, func(t *testing.T) {
				f := newMixedSourceFixture(t, target, test.order, 1, 1, test.need, 2, 4)
				reads := 0
				f.x.svc.deps.AccountSource.Candidates = func(context.Context, AccountSourceRequest) ([]AccountCandidate, error) {
					reads++
					return nil, ErrProjectUploads
				}
				r, err := f.x.svc.Act(t.Context(), target, "preview", "preview-select-sources", f.policy.Revision, f.x.c.Revision)
				writes, _ := f.upstream.snapshot()
				if err != nil || len(writes) != 0 || f.accounts.preparationCount() != 0 || reads != test.reads {
					t.Fatal("unexpected preview activity", r.Code, reads, err)
				}
				if test.reads == 0 {
					if r.Code != "plan_ready" || r.Planned != 1 || len(r.CandidatePlan) != 1 || len(r.AccountPlan) != 0 {
						t.Fatal("fully supplied preview lost its plan", r.Code)
					}
				} else if r.Code != "project_uploads_unavailable" || r.Planned != 0 || len(r.CandidatePlan)+len(r.AccountPlan) != 0 {
					t.Fatal("failed source returned a partial or out-of-order plan", r.Code, r.Planned)
				}
			})
		}
	}
}

func TestRoundSourceResumeHonorsInterveningCooldown(t *testing.T) {
	const target = "sub2api"
	const email = "credential-00@example.invalid"
	ctx := t.Context()
	f := newMixedSourceFixture(t, target, CredentialsFirst, 1, 1, 1, 2, 4)
	f.policy.CooldownMinutes = 5
	var err error
	f.policy, err = f.x.svc.Save(ctx, target, f.policy)
	if err != nil {
		t.Fatal(err)
	}
	ready := suspendMixedAccounts(t, f)
	f.upstream.status[email] = http.StatusBadRequest
	a := f.execute(t, "round-a-cred-rejected")
	if a.Code != "waiting_account" || a.Dispatched != 1 || a.Accepted != 0 {
		t.Fatal("first round did not suspend after rejection", a.Code, a.Dispatched, a.Accepted)
	}
	f.upstream.mu.Lock()
	f.upstream.status[email] = http.StatusOK
	f.upstream.mu.Unlock()
	b := f.execute(t, "round-b-cred-saved")
	if b.Accepted != 1 || b.Dispatched != 1 {
		t.Fatal("second round did not save", b.Code, b.Dispatched, b.Accepted)
	}
	f.upstream.mu.Lock()
	f.upstream.rows[email]["schedulable"] = false
	f.upstream.mu.Unlock()
	preview, err := f.x.svc.Act(ctx, target, "preview", "check-b-clock", f.policy.Revision, f.x.c.Revision)
	if err != nil || preview.Code != "cooldown" {
		t.Fatal("clock missing", preview.Code, err)
	}
	ready.Store(true)
	resumed, err := f.x.svc.Continue(ctx, target, a.OperationID)
	writes, _ := f.upstream.snapshot()
	if err != nil || resumed.Code != "cooldown" || resumed.Dispatched != 1 || len(writes) != 2 || !resumed.Settled() {
		t.Fatal("resumption bypassed a newer, independent cooldown", resumed.Code, resumed.Dispatched, len(writes), err)
	}
}

func TestRoundSourceCooldownOnlyExemptsOriginalSave(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		for _, clock := range []string{"own", "newer"} {
			t.Run(target+"/"+clock, func(t *testing.T) {
				ctx := t.Context()
				f := newMixedSourceFixture(t, target, CredentialsFirst, 1, 1, 2, 3, 5)
				f.policy.CooldownMinutes = 5
				var err error
				f.policy, err = f.x.svc.Save(ctx, target, f.policy)
				if err != nil {
					t.Fatal(err)
				}
				ready := suspendMixedAccounts(t, f)
				a := f.execute(t, "wait-after-credential")
				if a.Code != "waiting_account" || a.Dispatched != 1 || a.Accepted != 1 {
					t.Fatal("missing initial save", a.Code, a.Dispatched, a.Accepted)
				}
				if clock == "newer" {
					if err := f.x.svc.ensureDispatchTime(ctx, target, time.Now().UTC(), nil); err != nil {
						t.Fatal(err)
					}
				}
				ready.Store(true)
				r, err := f.x.svc.Continue(ctx, target, a.OperationID)
				writes, _ := f.upstream.snapshot()
				if err != nil || !r.Settled() || clock == "own" && (r.Accepted != 2 || len(writes) != 2) ||
					clock == "newer" && (r.Code != "cooldown" || r.Accepted != 1 || len(writes) != 1) {
					t.Fatal("wrong cooldown owner after resumption", r.Code, r.Accepted, len(writes), err)
				}
			})
		}
	}
}

func TestRoundSourceReviewFallback(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 1, 4)
	f.policy.PreUploadReview = PreUploadReview{Enabled: true, Count: 1, IntervalSeconds: 1}
	var err error
	f.policy, err = f.x.svc.Save(t.Context(), f.target, f.policy)
	if err != nil {
		t.Fatal(err)
	}
	hooks := f.x.svc.deps.AccountSource
	old := hooks.Prepare
	hooks.Prepare = func(ctx context.Context, req AccountSourceRequest, candidate AccountCandidate, child string) (AccountPreparation, error) {
		item := f.x.addDistinctStock(t, "new-during-preparation")
		f.upstream.mu.Lock()
		f.upstream.sources[item.Email] = "credential"
		f.upstream.mu.Unlock()
		return old(ctx, req, candidate, child)
	}
	f.accounts.busy[f.accounts.candidates[0].SourceID] = true
	r := f.execute(t, "account-review-fallback")
	sends, reads := f.upstream.snapshot()
	if len(sends) != 1 || sends[0].Source != "credential" || r.Accepted != 1 {
		t.Fatalf("stale stock after account fallback: code=%s summary=%v sent=%d", r.Code, r.StockShortfall, len(sends))
	}
	// Initial observation, one delayed review, adapter preflight and
	// post-send observation. The busy candidate spent no sending slot.
	if reads != 4 {
		t.Fatal("account fallback changed the per-slot read budget", reads)
	}
}

func TestRoundSourceReviewPerSlot(t *testing.T) {
	for _, test := range []struct {
		name, order                        string
		accounts, credentials, limit, busy int
		blockCredential                    bool
		want                               []string
	}{
		{"account", AccountsFirst, 1, 0, 1, 0, false, []string{"account"}},
		{"two-busy", AccountsFirst, 2, 1, 2, 2, false, []string{"credential"}},
		{"credential-to-account", CredentialsFirst, 1, 1, 1, 0, true, []string{"account"}},
		{"two-sends", AccountsFirst, 1, 1, 2, 0, false, []string{"account", "credential"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", test.order, test.accounts, test.credentials, len(test.want), test.limit, 4)
			for _, a := range f.accounts.candidates[:test.busy] {
				f.accounts.busy[a.SourceID] = true
			}
			if test.blockCredential {
				f.x.svc.deps.Guard = func(context.Context, inventory.Item) error { return ErrBusy }
			}
			f.policy.PreUploadReview = PreUploadReview{Enabled: true, Count: 1, IntervalSeconds: 1}
			var err error
			f.policy, err = f.x.svc.Save(t.Context(), f.target, f.policy)
			if err != nil {
				t.Fatal(err)
			}
			r := f.execute(t, "review-per-slot")
			writes, reads := f.upstream.snapshot()
			if len(writes) != len(test.want) || r.Accepted != len(writes) || reads != 1+3*len(writes) {
				t.Fatalf("code=%s writes=%d reads=%d", r.Code, len(writes), reads)
			}
			for n, source := range test.want {
				if writes[n].Source != source {
					t.Fatal("wrong source", n, writes[n].Source)
				}
			}
		})
	}
}

func TestRoundSourceResumeKeepsSkippedCandidates(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", CredentialsFirst, 1, 0, 2, 2, 4)
	expired := f.x.addWithExpiry(t, 1, true, expiredFixture)[0]
	f.upstream.sources[expired.Email] = "credential"
	ready := suspendMixedAccounts(t, f)
	r := f.execute(t, "resume-skips")
	if r.Code != "waiting_account" || len(r.CandidateSkips) != 1 || r.CandidateSkips[0].ID != expired.ID ||
		r.CandidateSkips[0].Code != "authorization_expired" || len(r.Claims) != 0 {
		t.Fatal("expected one ineligible candidate before the wait", r.Code, len(r.CandidateSkips))
	}
	late := f.x.addDistinctStock(t, "available-during-wait")
	f.upstream.mu.Lock()
	f.upstream.sources[late.Email] = "credential"
	f.upstream.mu.Unlock()
	ready.Store(true)
	end, err := f.x.svc.Continue(t.Context(), f.target, r.OperationID)
	if err != nil || len(end.CandidateSkips) != 1 || end.CandidateSkips[0] != r.CandidateSkips[0] {
		t.Fatal("resume changed the round's original skips", err, len(end.CandidateSkips))
	}
	f.assertWrites(t, end, []string{late.Email, "account-00@example.invalid"}, 2)
}

func TestRoundSourceReviewFallbackRechecksGapAtSend(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 1, 1, 1, 4)
	f.policy.PreUploadReview = PreUploadReview{Enabled: true, Count: 1, IntervalSeconds: 1}
	var err error
	f.policy, err = f.x.svc.Save(t.Context(), f.target, f.policy)
	if err != nil {
		t.Fatal(err)
	}
	f.x.svc.deps.AccountSource.Acquire = func(context.Context, AccountSourceRequest, AccountPreparation) (*AccountGrantLease, error) {
		f.upstream.mu.Lock()
		defer f.upstream.mu.Unlock()
		f.upstream.rows["outside@example.invalid"] = map[string]any{"id": 1, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}}
		return nil, ErrBusy
	}
	r := f.execute(t, "fallback-gap-closed")
	writes, reads := f.upstream.snapshot()
	if r.Code != "gap_rechecked" || len(writes) != 0 || r.Dispatched != 0 || len(r.Claims) != 1 || reads != 3 {
		t.Fatal("late gap closure bypassed the final preflight", r.Code, len(writes), len(r.Claims), reads)
	}
}

func TestRoundSourceReviewDoesNotSurviveWait(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", CredentialsFirst, 1, 1, 1, 1, 4)
	f.policy.PreUploadReview = PreUploadReview{Enabled: true, Count: 1, IntervalSeconds: 1}
	var err error
	f.policy, err = f.x.svc.Save(t.Context(), f.target, f.policy)
	if err != nil {
		t.Fatal(err)
	}
	f.x.svc.deps.Guard = func(context.Context, inventory.Item) error { return ErrBusy }
	ready := suspendMixedAccounts(t, f)
	r := f.execute(t, "review-before-suspension")
	if writes, reads := f.upstream.snapshot(); r.Code != "waiting_account" || len(writes) != 0 || reads != 2 {
		t.Fatal("expected suspended preparation after one review", r.Code, len(writes), reads)
	}
	ready.Store(true)
	end, err := f.x.svc.Continue(t.Context(), f.target, r.OperationID)
	writes, reads := f.upstream.snapshot()
	if err != nil || len(writes) != 1 || end.Accepted != 1 || reads != 6 {
		t.Fatal("new admission reused pre-wait review", err, end.Code, len(writes), reads)
	}
}

func TestRoundSourceTriggerAfterWait(t *testing.T) {
	for _, action := range []string{"execute", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 2, 4)
			ready := suspendMixedAccounts(t, f)
			r, err := f.x.svc.Act(t.Context(), f.target, action, newID(), f.policy.Revision, f.x.c.Revision)
			if err != nil || r.Code != "waiting_account" || r.Trigger != "count_low" {
				t.Fatal("fixture", r.Code, r.Trigger, err)
			}
			f.upstream.mu.Lock()
			f.upstream.rows["outside@example.invalid"] = map[string]any{"id": 1, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}}
			f.upstream.mu.Unlock()
			ready.Store(true)
			end, err := f.x.svc.Continue(t.Context(), f.target, r.OperationID)
			if err != nil || end.Dispatched != 0 || end.Observation == nil || end.Observation.Reason != "satisfied" || end.Trigger != r.Trigger {
				t.Fatalf("trigger before=%s after=%s sends=%d err=%v", r.Trigger, end.Trigger, end.Dispatched, err)
			}
		})
	}
}

func TestRoundSourceCanceledAfterUnsent(t *testing.T) {
	for _, n := range []int{1, 2} {
		t.Run(string(rune('0'+n)), func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", AccountsFirst, n, 0, 1, 2, 4)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.x.svc.deps.AccountSource.Acquire = func(context.Context, AccountSourceRequest, AccountPreparation) (*AccountGrantLease, error) {
				cancel()
				return nil, ErrBusy
			}
			r, err := f.x.svc.Act(ctx, f.target, "execute", newID(), f.policy.Revision, f.x.c.Revision)
			issued, _ := f.upstream.snapshot()
			if err != nil || r.Code != "paused" || len(r.AccountAttempts) != 1 || len(issued) != 0 {
				t.Fatalf("canceled code=%s attempts=%d prepares=%d sends=%d err=%v", r.Code, len(r.AccountAttempts), f.accounts.preparationCount(), len(issued), err)
			}
		})
	}
}

func TestRoundSourceRefreshReceiptsAfterWait(t *testing.T) {
	for _, action := range []string{"execute", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 2, 4)
			item := f.x.addDistinctStock(t, "old")
			i, err := f.x.repo.ClaimSelected(t.Context(), f.target, f.x.c.BaseURL, f.x.c.Version, f.policy.Revision, newID(), selections(item)[0])
			if err != nil {
				t.Fatal(err)
			}
			i, err = f.x.repo.Transition(t.Context(), i.ID, i.OperationID, inventory.Update{State: "dispatching", Code: "upload_intent", Binding: "tosub2-stock-" + advanceKey(i.OperationID), Digest: advanceKey(i.OperationID)})
			if err != nil {
				t.Fatal(err)
			}
			i, err = f.x.repo.Transition(t.Context(), i.ID, i.OperationID, inventory.Update{State: "upload_unknown", Code: "upload_result_unknown"})
			if err != nil {
				t.Fatal(err)
			}
			ready := suspendMixedAccounts(t, f)
			r, err := f.x.svc.Act(t.Context(), f.target, action, newID(), f.policy.Revision, f.x.c.Revision)
			if err != nil || r.Code != "waiting_account" || r.Pending != 1 || len(r.ReceiptChecks) != 1 {
				t.Fatal("fixture", r.Code, r.Pending, len(r.ReceiptChecks), err)
			}
			f.upstream.mu.Lock()
			f.upstream.rows["old@example.invalid"] = map[string]any{"id": 1, "notes": i.Binding, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}}
			f.upstream.mu.Unlock()
			ready.Store(true)
			got, err := f.x.svc.Continue(t.Context(), f.target, r.OperationID)
			after, readErr := f.x.repo.Get(t.Context(), i.ID)
			if err != nil || readErr != nil || got.Pending != 0 || len(got.ReceiptChecks) != 0 || after.State != i.State {
				t.Fatalf("after wait code=%s pending=%d checks=%d receipt=%s->%s err=%v readErr=%v", got.Code, got.Pending, len(got.ReceiptChecks), i.State, after.State, err, readErr)
			}
		})
	}
}

func TestRoundSourceCPARefreshesWaitingClaimsWhenGapCloses(t *testing.T) {
	f := newMixedSourceFixture(t, "cpa", CredentialsFirst, 1, 1, 2, 2, 3)
	f.upstream.hidden["credential-00@example.invalid"] = true
	ready := suspendMixedAccounts(t, f)
	r := f.execute(t, "cpa-account-pending")
	if r.Code != "waiting_account" || r.Pending != 1 || len(r.ReceiptChecks) != 1 || len(r.Claims) != 1 {
		t.Fatal("expected suspended preparation with an unlisted save", r.Code, r.Pending)
	}
	f.upstream.mu.Lock()
	f.upstream.files["outside@example.invalid.json"] = map[string]any{"email": "outside@example.invalid", "chatgpt_user_id": "outside-id", "account_id": "outside-owner", "note": "unrelated-synthetic"}
	delete(f.upstream.hidden, "credential-00@example.invalid")
	f.upstream.mu.Unlock()
	ready.Store(true)
	got, err := f.x.svc.Continue(t.Context(), r.Target, r.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	item, err := f.x.repo.Get(t.Context(), got.Claims[0].ID)
	if err != nil || item.State != "verified" || got.Pending != 0 || len(got.ReceiptChecks) != 0 || len(got.Results) != 1 || got.Results[0].State != "verified" || got.Accepted != 1 || got.Dispatched != 1 {
		t.Fatal("updated listing and held receipts disagree", got.Code, item.State, got.Pending, err)
	}
}
