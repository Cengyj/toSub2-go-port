package replenish

import (
	"bytes"
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/inventory"
)

func TestAccountSourceFallbackWithoutInventoryMaterialStore(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			f := newMixedSourceFixture(t, target, CredentialsFirst, 1, 1, 1, 1, 2)
			f.x.svc.repo = inventory.NewMetadata(f.x.svc.dataRoot)
			if f.x.svc.repo.Available() {
				t.Fatal("fixture unexpectedly has the inventory material key")
			}
			f.policy.PreUploadReview = PreUploadReview{Enabled: true, Count: 1, IntervalSeconds: 1}
			var err error
			f.policy, err = f.x.svc.Save(t.Context(), target, f.policy)
			if err != nil {
				t.Fatal(err)
			}
			preview, err := f.x.svc.Act(t.Context(), target, "preview", "metadata-account-preview", f.policy.Revision, f.x.c.Revision)
			if err != nil || preview.Planned != 1 || len(preview.AccountPlan) != 1 || len(preview.CandidatePlan) != 0 || f.accounts.preparationCount() != 0 {
				t.Fatal("preview lost available account source or started a login", err, preview.Code)
			}
			run := f.execute(t, "metadata-account-execute")
			f.assertWrites(t, run, []string{"account-00@example.invalid"}, 1)
			if len(run.Claims) != 0 {
				t.Fatal("missing material store fabricated a credential claim")
			}
		})
	}
}

func suspendMixedAccounts(t *testing.T, f *mixedSourceFixture) *atomic.Bool {
	t.Helper()
	ready := &atomic.Bool{}
	hooks := f.x.svc.deps.AccountSource
	prepare := hooks.Prepare
	project := func(p AccountPreparation) AccountPreparation {
		if !ready.Load() {
			p.Status, p.Settled, p.ExecutionDone, p.AuthorizationSaved = "waiting_input", false, false, false
		}
		return p
	}
	hooks.Prepare = func(ctx context.Context, request AccountSourceRequest, candidate AccountCandidate, id string) (AccountPreparation, error) {
		p, err := prepare(ctx, request, candidate, id)
		return project(p), err
	}
	hooks.Inspect = func(_ context.Context, _ AccountSourceRequest, p AccountPreparation) (AccountPreparation, error) {
		f.accounts.mu.Lock()
		defer f.accounts.mu.Unlock()
		return project(f.accounts.preparations[p.ChildID]), nil
	}
	return ready
}

func TestAccountWaitResumesOriginalManualOperationAcrossRestart(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			f := newMixedSourceFixture(t, target, AccountsFirst, 1, 0, 1, 2, 3)
			// Manual execute remains valid with future automatic replenishment off.
			f.policy.Enabled = false
			var err error
			f.policy, err = f.x.svc.Save(t.Context(), target, f.policy)
			if err != nil {
				t.Fatal(err)
			}
			f.x.svc.deps.AutomaticAllowed = func(string) bool { return false }
			ready := suspendMixedAccounts(t, f)
			run := f.execute(t, "manual-account-wait")
			if run.Code != "waiting_account" || !run.FinishedAt.IsZero() || len(run.AccountAttempts) != 1 {
				t.Fatal("did not suspend a real child", run.Code)
			}
			child := run.AccountAttempts[0].ChildID
			_, reads := f.upstream.snapshot()
			prepares := f.accounts.preparationCount()
			again, err := f.x.svc.Act(t.Context(), target, "execute", run.OperationID, f.policy.Revision, f.x.c.Revision)
			if err != nil || again.Code != "waiting_account" || f.accounts.preparationCount() != prepares {
				t.Fatal("Act retried an existing child", err)
			}
			if _, err := f.x.svc.Continue(t.Context(), target, run.OperationID); err != nil {
				t.Fatal(err)
			}
			writes, after := f.upstream.snapshot()
			if after != reads || len(writes) != 0 {
				t.Fatal("pending child polled remote service or uploaded")
			}
			unlock, err := f.x.svc.lock(target, "run")
			if err != nil {
				t.Fatal("suspension retained target lease", err)
			}
			_ = unlock()
			if end, err := f.x.svc.TryHoldControlUpdate(t.Context()); !errors.Is(err, ErrBusy) || end != nil {
				t.Fatal("durable wait allowed policy replacement", err)
			}
			old := f.x.svc
			restarted, err := New(old.dataRoot, f.x.repo, old.deps)
			if err != nil {
				t.Fatal(err)
			}
			if err := old.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.x.svc = restarted
			ready.Store(true)
			if err := restarted.ContinuePendingManual(t.Context()); err != nil {
				t.Fatal(err)
			}
			finished, err := restarted.readRun(target, run.OperationID)
			if err != nil || !finished.Settled() || finished.AccountAttempts[0].ChildID != child {
				t.Fatal("restart lost original receipt or child", err, finished.Code)
			}
			f.assertWrites(t, finished, []string{"account-00@example.invalid"}, 1)
			_, after = f.upstream.snapshot()
			if after <= reads {
				t.Fatal("prepared child did not require a fresh observation")
			}
			if err := restarted.ContinuePendingManual(t.Context()); err != nil {
				t.Fatal(err)
			}
			writes, _ = f.upstream.snapshot()
			if len(writes) != 1 {
				t.Fatal("completed manual operation was replayed")
			}
			end, err := restarted.TryHoldControlUpdate(t.Context())
			if err != nil {
				t.Fatal("finished wait still blocked policy save", err)
			}
			end()
		})
	}
}

func TestAccountWaitKeepsSharedCapacityAcrossSuspension(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			f := newMixedSourceFixture(t, target, CredentialsFirst, 3, 1, 2, 2, 2)
			f.upstream.hidden["credential-00@example.invalid"] = true
			ready := suspendMixedAccounts(t, f)
			run := f.execute(t, "mixed-capacity-wait")
			if run.Code != "waiting_account" || run.Dispatched != 1 || len(run.RoundSaves) != 1 {
				t.Fatal("first saved creation lost its reservation", run.Code, run.Dispatched)
			}
			ready.Store(true)
			finished, err := f.x.svc.Continue(t.Context(), target, run.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			f.assertWrites(t, finished, []string{"credential-00@example.invalid", "account-00@example.invalid"}, 2)
			if len(finished.AccountAttempts) != 1 {
				t.Fatal("suspension reset shared limits")
			}
		})
	}
}

func TestAccountWaitRefusesIncompleteRoundBudget(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			// A count of two and a round limit of three make a missing hold
			// observable while the first accepted item is still invisible.
			f := newMixedSourceFixture(t, target, CredentialsFirst, 3, 1, 2, 3, 2)
			f.upstream.hidden["credential-00@example.invalid"] = true
			ready := suspendMixedAccounts(t, f)
			run := f.execute(t, "incomplete-round-budget")
			if run.Code != "waiting_account" || run.Dispatched != 1 || run.Accepted != 1 || len(run.RoundSaves) != 1 || len(run.Claims) != 1 {
				t.Fatal("expected suspended preparation after one save", run.Code, run.Dispatched)
			}
			ready.Store(true)
			s := f.x.svc
			path := s.runPath(target, run.OperationID)
			_, reads := f.upstream.snapshot()
			for _, test := range []struct {
				name            string
				breakCheckpoint func(*Run)
			}{
				{"missing", func(r *Run) { r.RoundSaves = nil }},
				{"missing-count", func(r *Run) { r.RoundSaves, r.Accepted, r.Dispatched = nil, 0, 0 }},
				{"negative", func(r *Run) { r.Dispatched = -1 }},
				{"extra-send", func(r *Run) { r.Dispatched++ }},
				{"wrong-owner", func(r *Run) { r.RoundSaves[0].OperationID = newID() }},
				{"wrong-source", func(r *Run) { r.RoundSaves[0].Source = "account" }},
				{"duplicate", func(r *Run) {
					r.RoundSaves = append(r.RoundSaves, r.RoundSaves[0])
					r.Accepted, r.Dispatched = 2, 2
				}},
				{"missing-claim", func(r *Run) { r.Claims = nil }},
				{"missing-attempt-result", func(r *Run) {
					r.Claims, r.RoundSaves, r.Accepted, r.Dispatched = nil, nil, 0, 0
				}},
			} {
				t.Run(test.name, func(t *testing.T) {
					bad := run
					bad.RoundSaves = []RoundSave{run.RoundSaves[0]}
					test.breakCheckpoint(&bad)
					original, err := encodeAndCommit(t.Context(), path, bad)
					if err != nil {
						t.Fatal(err)
					}
					got, err := s.Continue(t.Context(), target, run.OperationID)
					writes, after := f.upstream.snapshot()
					if !errors.Is(err, ErrStorage) || got.Code != "waiting_account" || len(writes) != 1 || after != reads || f.accounts.preparationCount() != 1 {
						t.Fatalf("invalid checkpoint resumed: code=%s err=%v writes=%d additional reads=%d", got.Code, err, len(writes), after-reads)
					}
					raw, _, err := readMetadataFile(path, os.Open)
					if err != nil || !bytes.Equal(raw, original) {
						t.Fatal("failed admission rewrote the checkpoint", err)
					}
					if indexed, err := s.HasAccountWait(target, run.OperationID); err != nil || !indexed {
						t.Fatal("failed admission retired the wait index", err)
					}
					stored, err := s.loadRun(target, run.OperationID)
					if test.name == "negative" {
						// Negative counters are rejected at decode, before the
						// round's independent evidence can be reconciled.
						if !errors.Is(err, ErrStorage) {
							t.Fatal("negative dispatch count became readable", err)
						}
					} else if err != nil || stored.Code != "waiting_account" || !stored.FinishedAt.IsZero() {
						t.Fatal("failed admission retired the wait", err, stored.Code)
					}
				})
				if t.Failed() {
					return
				}
			}
			if err := commit(t.Context(), path, run); err != nil {
				t.Fatal(err)
			}
			end, err := s.Continue(t.Context(), target, run.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			f.assertWrites(t, end, []string{"credential-00@example.invalid", "account-00@example.invalid"}, 2)
		})
	}
}

func TestAccountWaitVerifiesPriorCredentialDelivery(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		for _, change := range []string{"remote", "marker", "unsent"} {
			t.Run(target+"/"+change, func(t *testing.T) {
				f := newMixedSourceFixture(t, target, CredentialsFirst, 3, 1, 2, 3, 2)
				f.upstream.hidden["credential-00@example.invalid"] = true
				ready := suspendMixedAccounts(t, f)
				run := f.execute(t, "wait-credential-receipt")
				if run.Code != "waiting_account" || run.Accepted != 1 || len(run.RoundSaves) != 1 || len(run.Claims) != 1 {
					t.Fatal("expected suspended preparation after one save", run.Code, run.Dispatched)
				}
				switch change {
				case "remote":
					run.RoundSaves[0].RemoteID = "999"
					if target == "cpa" {
						run.RoundSaves[0].RemoteID = "other@example.invalid.json"
					}
				case "marker":
					run.RoundSaves[0].Marker = "tosub2-stock-" + advanceKey("another-save")
				case "unsent":
					claim := run.Claims[0]
					run.RoundSaves, run.Accepted, run.Dispatched = nil, 0, 0
					run.CandidateSkips = []UploadResult{{ID: claim.ID, OperationID: claim.OperationID, State: "skipped", Outcome: "not_sent", Code: "account_busy"}}
				}
				s := f.x.svc
				if err := commit(t.Context(), s.runPath(target, run.OperationID), run); err != nil {
					t.Fatal(err)
				}
				ready.Store(true)
				got, err := s.Continue(t.Context(), target, run.OperationID)
				writes, _ := f.upstream.snapshot()
				if !errors.Is(err, ErrStorage) || len(writes) != 1 || f.accounts.preparationCount() != 1 || got.Settled() {
					t.Fatal("claim contradicted its independent evidence", err, got.Code, len(writes))
				}
			})
		}
	}
}

func TestAccountWaitVerifiesPriorAccountDelivery(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 3, 0, 2, 3, 2)
	f.upstream.hidden["account-00@example.invalid"] = true
	ready := suspendMixedAccounts(t, f)
	ready.Store(true)
	hooks := f.x.svc.deps.AccountSource
	acquire := hooks.Acquire
	hooks.Acquire = func(ctx context.Context, req AccountSourceRequest, a AccountPreparation) (*AccountGrantLease, error) {
		ready.Store(false)
		return acquire(ctx, req, a)
	}
	run := f.execute(t, "wait-account-receipt")
	if run.Code != "waiting_account" || run.Accepted != 1 || len(run.RoundSaves) != 1 || len(run.AccountAttempts) != 2 {
		t.Fatal("expected the second preparation to suspend", run.Code, run.Accepted)
	}
	s := f.x.svc
	path := s.runPath(f.target, run.OperationID)
	bad := run
	bad.RoundSaves = []RoundSave{run.RoundSaves[0]}
	bad.RoundSaves[0].RemoteID = "999"
	if err := commit(t.Context(), path, bad); err != nil {
		t.Fatal(err)
	}
	_, reads := f.upstream.snapshot()
	ready.Store(true)
	_, err := s.Continue(t.Context(), f.target, run.OperationID)
	if writes, after := f.upstream.snapshot(); !errors.Is(err, ErrStorage) || len(writes) != 1 || after != reads {
		t.Fatal("prior account lost its reserved slot", err, len(writes), after-reads)
	}
	if err := commit(t.Context(), path, run); err != nil {
		t.Fatal(err)
	}
	end, err := s.Continue(t.Context(), f.target, run.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	f.assertWrites(t, end, []string{"account-00@example.invalid", "account-01@example.invalid"}, 2)
}

func TestAccountWaitKeepsRemovedCredentialReceipts(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			ctx := t.Context()
			f := newMixedSourceFixture(t, target, CredentialsFirst, 2, 3, 4, 6, 4)
			for i := range 3 {
				f.upstream.hidden[mixedSourceEmail("credential", i)] = true
			}
			f.policy.CooldownMinutes = 5
			var err error
			f.policy, err = f.x.svc.Save(ctx, target, f.policy)
			if err != nil {
				t.Fatal(err)
			}
			ready := suspendMixedAccounts(t, f)
			run := f.execute(t, "wait-removal")
			writes, _ := f.upstream.snapshot()
			if run.Code != "waiting_account" || run.Accepted != 3 || len(writes) != 3 || len(run.Claims) != 3 {
				t.Fatal("expected suspended preparation after three saves", run.Code, run.Accepted)
			}
			// Remove the owner of the last cooldown from this synthetic
			// inventory. Its original receipt still owns a slot and clock.
			item, err := f.x.repo.Get(ctx, run.Claims[2].ID)
			if err != nil {
				t.Fatal(err)
			}
			changes, err := f.x.repo.Remove(ctx, selections(item))
			if err != nil || len(changes) != 1 || changes[0].Code != "LOCAL_REMOVED" {
				t.Fatal("fixture removal", err)
			}
			ready.Store(true)
			end, err := f.x.svc.Continue(ctx, target, run.OperationID)
			if err != nil || !end.Settled() {
				t.Fatal("lost original delivery after local removal", err, end.Code)
			}
			f.assertWrites(t, end, []string{writes[0].Email, writes[1].Email, writes[2].Email, "account-00@example.invalid"}, 4)
		})
	}
}

func TestAccountWaitRejectsChangedConnectionAndLiveFinish(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 1, 2)
	ready := suspendMixedAccounts(t, f)
	run := f.execute(t, "changed-account-wait")
	if _, err := f.x.svc.FinishWaitingAccount(t.Context(), f.target, run.OperationID); !errors.Is(err, ErrBusy) {
		t.Fatal("live waiting-input child was acknowledged", err)
	}
	f.x.c.Revision = "changed-connection"
	ready.Store(true)
	if _, err := f.x.svc.Continue(t.Context(), f.target, run.OperationID); !errors.Is(err, ErrRevision) {
		t.Fatal("continuation changed its destination", err)
	}
	writes, _ := f.upstream.snapshot()
	if len(writes) != 0 {
		t.Fatal("changed connection received a prepared grant")
	}
	stored, err := f.x.svc.loadRun(f.target, run.OperationID)
	if err != nil || stored.Code != "waiting_account" || !stored.FinishedAt.IsZero() {
		t.Fatal("failed continuation discarded pending evidence", err)
	}
}

func TestAccountWaitExplicitFinishPreservesMissingChildEvidence(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 1, 2)
	suspendMixedAccounts(t, f)
	run := f.execute(t, "missing-account-wait")
	hooks := f.x.svc.deps.AccountSource
	hooks.Inspect = func(context.Context, AccountSourceRequest, AccountPreparation) (AccountPreparation, error) {
		return AccountPreparation{}, errors.New("missing child receipt")
	}
	hooks.Inactive = func(context.Context, AccountSourceRequest, AccountPreparation) (bool, error) { return false, nil }
	if _, err := f.x.svc.FinishWaitingAccount(t.Context(), f.target, run.OperationID); !errors.Is(err, ErrBusy) {
		t.Fatal("absence was mistaken for no live child", err)
	}
	hooks.Inactive = func(context.Context, AccountSourceRequest, AccountPreparation) (bool, error) { return true, nil }
	finished, err := f.x.svc.FinishWaitingAccount(t.Context(), f.target, run.OperationID)
	if err != nil || finished.Code != "account_wait_ended_review" || finished.Settled() || !finished.AccountAttempts[0].NeedsReview {
		t.Fatal("explicit no-live acknowledgement invented a settled child", err, finished.Code)
	}
	if finished.AccountAttempts[0].ChildID != run.AccountAttempts[0].ChildID || finished.AccountAttempts[0].Candidate != run.AccountAttempts[0].Candidate {
		t.Fatal("acknowledgement lost child provenance")
	}
	writes, _ := f.upstream.snapshot()
	if len(writes) != 0 {
		t.Fatal("acknowledgement sent a remote request")
	}
	end, err := f.x.svc.TryHoldControlUpdate(t.Context())
	if err != nil {
		t.Fatal("acknowledged wait still blocks policy edits", err)
	}
	end()
}
