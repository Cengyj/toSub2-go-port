package replenish

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/inventory"
)

func TestQualityRevisionChangesDuringUploadIntent(t *testing.T) {
	testQualityGuardDuringUploadIntent(t, accountquality.ErrSuperseded, "revision_changed")
}

func TestQualityUnavailableDuringUploadIntent(t *testing.T) {
	testQualityGuardDuringUploadIntent(t, accountquality.ErrSettingsUnavailable, "quality_settings_unavailable")
}

func testQualityGuardDuringUploadIntent(t *testing.T, refusal error, want string) {
	for _, source := range []string{AccountsFirst, CredentialsFirst} {
		t.Run(source, func(t *testing.T) {
			const target = "sub2api"
			f := newMixedSourceFixture(t, target, source, 1, 1, 1, 1, 2)
			s := f.x.svc
			op := newID()
			var changed atomic.Bool
			var probes atomic.Int32
			guard := func(current func() error) func() error {
				probes.Add(1)
				return func() error {
					if err := current(); err != nil {
						return err
					}
					if changed.Load() {
						return refusal
					}
					return nil
				}
			}
			original := s.deps.Connection
			s.deps.Connection = func(tgt string) Connection {
				c := original(tgt)
				if changed.Load() {
					return c
				}
				r, err := s.loadRun(target, op)
				if err != nil {
					return c
				}
				if len(r.AccountAttempts) == 1 && r.AccountAttempts[0].Delivery.Outcome == "dispatching" {
					changed.Store(true)
				} else if len(r.Claims) == 1 {
					item, err := f.x.repo.GetState(t.Context(), r.Claims[0].ID)
					if err == nil && item.State == "dispatching" {
						changed.Store(true)
					}
				}
				return c
			}
			acquire := s.deps.AccountSource.Acquire
			s.deps.AccountSource.Acquire = func(ctx context.Context, q AccountSourceRequest, p AccountPreparation) (*AccountGrantLease, error) {
				l, err := acquire(ctx, q, p)
				if err != nil {
					return nil, err
				}
				check := l.Quality
				l.Quality = func(ctx context.Context, validate func() error) (func() error, error) {
					g, err := check(ctx, validate)
					if err != nil {
						return nil, err
					}
					return guard(g), nil
				}
				return l, nil
			}
			s.deps.Quality = func(_ context.Context, _ inventory.Item, _ map[string]any, current func() error, _ func(string) error) (func() error, error) {
				return guard(current), nil
			}
			r := f.execute(t, op)
			if !changed.Load() || r.Code != want || r.Dispatched != 0 || r.Accepted != 0 || r.Pending != 0 || !r.Settled() || probes.Load() != 1 {
				t.Fatalf("stale quality policy survived the intent: code=%s probes=%d dispatched=%d accepted=%d", r.Code, probes.Load(), r.Dispatched, r.Accepted)
			}
			f.assertWrites(t, r, nil, 0)
			if source == AccountsFirst {
				if len(r.AccountAttempts) != 1 || r.AccountAttempts[0].TransferPending || r.AccountAttempts[0].Delivery.Outcome != "not_sent" ||
					len(f.accounts.completed) != 1 || f.accounts.completed[0].Outcome != "not_sent" || len(r.Claims) != 0 {
					t.Fatal("account quality veto left a transfer or started fallback")
				}
			} else {
				if len(r.Claims) != 1 || len(r.AccountAttempts) != 0 || len(r.Results) != 1 || r.Results[0].Outcome != "not_sent" {
					t.Fatal("credential quality veto started an account login")
				}
				item, err := f.x.repo.GetState(t.Context(), r.Claims[0].ID)
				if err != nil || item.State != "available" || item.Binding != "" {
					t.Fatal("unsent credential still reserved", err)
				}
			}
			f.reopenAccounts(t)
			replayed := f.execute(t, op)
			f.assertWrites(t, replayed, nil, 0)
			if probes.Load() != 1 || replayed.Code != r.Code {
				t.Fatal("restarted old operation reran quality or changed its result")
			}
			s = f.x.svc
			s.deps.Connection = original
			changed.Store(false)
			next := f.execute(t, newID())
			first, _ := mixedSourceOrder(source)
			f.assertWrites(t, next, []string{mixedSourceEmail(first, 0)}, 1)
			if probes.Load() != 2 {
				t.Fatal("fresh operation did not run exactly one new quality check")
			}
		})
	}
}

// The in-flight operation owns its original target even if the service
// publishes a replacement while the inventory intent is being committed.
func TestDeliveryCommitBoundaryConnectionChange(t *testing.T) {
	const target = "sub2api"
	original := newMixedSourceFixture(t, target, CredentialsFirst, 0, 1, 1, 1, 2)
	replacement := newMixedSourceFixture(t, target, CredentialsFirst, 0, 1, 1, 1, 2)
	x, ctx := original.x, t.Context()
	page, err := x.repo.List(ctx, inventory.Query{})
	if err != nil || len(page.Items) != 1 {
		t.Fatal("unexpected fixture stock", len(page.Items), err)
	}
	stock := page.Items[0]
	before := x.svc.deps.Connection(target)
	after := replacement.x.svc.deps.Connection(target)
	after.Revision = "abc002"
	after.Version = Version(after.Revision)
	if before.BaseURL == after.BaseURL || before.Version == after.Version {
		t.Fatal("expected two distinct local destinations")
	}

	// Stop at the first connection read that can see the durable intent.
	// The state transition determines the order even on slow filesystems.
	published := make(chan struct{})
	publish := sync.OnceFunc(func() { close(published) })
	defer publish()
	intent := make(chan inventory.Item, 1)
	var stoppedAtIntent atomic.Bool
	x.svc.deps.Connection = func(string) Connection {
		select {
		case <-published:
			return after
		default:
		}
		item, err := x.repo.GetState(ctx, stock.ID)
		if err != nil {
			t.Error("cannot inspect local intent", err)
			return Connection{}
		}
		if item.State == "dispatching" && stoppedAtIntent.CompareAndSwap(false, true) {
			intent <- item
			<-published
			return after
		}
		return before
	}
	runID := newID()
	act := func(id, revision string) (Run, error) {
		return x.svc.Act(ctx, target, "execute", id, original.policy.Revision, revision)
	}
	type result struct {
		run Run
		err error
	}
	done := make(chan result, 1)
	go func() {
		r, err := act(runID, before.Revision)
		done <- result{r, err}
	}()
	var entry inventory.Item
	select {
	case early := <-done:
		t.Fatal("did not recheck connection after commit", early.run.Code, early.err)
	case entry = <-intent:
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for the durable upload intent")
	}
	attempt, err := x.repo.ReadUploadAttempt(ctx, stock.ID, entry.OperationID)
	if err != nil || !attempt.Intent || attempt.Result.State != "dispatching" || attempt.Result.Code != "upload_intent" ||
		attempt.Result.Instance != before.BaseURL || attempt.Result.ConfigVersion != before.Version ||
		attempt.Result.PolicyVersion != original.policy.Revision || attempt.Result.Generation != stock.Generation {
		t.Fatal("missing original durable intent", attempt.Result.State, attempt.Result.Code, err)
	}
	if _, err := act(runID, before.Revision); !errors.Is(err, ErrBusy) {
		t.Fatal("concurrent duplicate bypassed target lease", err)
	}
	publish()
	stopped := <-done
	checkStopped := func(r Run, err error) {
		t.Helper()
		if err != nil || !r.Settled() || r.OperationID != runID || r.ConfigRevision != before.Revision ||
			r.Code != "revision_changed" || r.Dispatched != 0 || r.Accepted != 0 || r.Pending != 0 ||
			len(r.Claims) != 1 || len(r.Results) != 1 || r.Results[0].OperationID != entry.OperationID ||
			r.Results[0].Code != "revision_changed" || r.Results[0].Outcome != "not_sent" || x.svc.Activity() != 0 {
			t.Fatal("did not settle the original unsent attempt", r.Code, r.Dispatched, r.Accepted, r.Pending, err)
		}
	}
	checkStopped(stopped.run, stopped.err)
	item, err := x.repo.GetState(ctx, stock.ID)
	if err != nil || item.State != "available" || item.Generation != stock.Generation || item.Binding != "" ||
		item.Digest != "" || item.RemoteID != "" || !item.UploadedAt.IsZero() {
		t.Fatal("definitely unsent item remained bound", item.State, err)
	}

	previous := x.svc
	if err := previous.Close(ctx); err != nil {
		t.Fatal(err)
	}
	x.svc, err = New(previous.dataRoot, x.repo, previous.deps)
	if err != nil {
		t.Fatal(err)
	}
	checkStopped(act(runID, before.Revision))
	if _, err := act(runID, after.Revision); !errors.Is(err, ErrRevision) {
		t.Fatal("old operation was rebound to a new connection", err)
	}
	if _, err := act(newID(), before.Revision); !errors.Is(err, ErrRevision) {
		t.Fatal("stale request started another operation", err)
	}
	oldWrites, oldReads := original.upstream.snapshot()
	newWrites, newReads := replacement.upstream.snapshot()
	if len(oldWrites)+len(newWrites) != 0 || oldReads != 2 || newReads != 0 {
		t.Fatal("unexpected I/O before a new decision", len(oldWrites), oldReads, len(newWrites), newReads)
	}
	fresh, err := act(newID(), after.Revision)
	if err != nil || !fresh.Settled() || fresh.Dispatched != 1 || fresh.Accepted != 1 || len(fresh.Claims) != 1 ||
		fresh.Claims[0].ID != stock.ID || fresh.Claims[0].OperationID == entry.OperationID {
		t.Fatal("new observation could not reuse the released item", fresh.Code, err)
	}
	checkStopped(x.svc.RunReceipt(ctx, target, runID))
	item, err = x.repo.Get(ctx, stock.ID)
	if err != nil || item.OperationID != fresh.Claims[0].OperationID || item.Instance != after.BaseURL ||
		item.ConfigVersion != after.Version || item.Generation != stock.Generation || item.UploadedAt.IsZero() {
		t.Fatal("new delivery lacks its own inventory receipt", item.State, err)
	}
	prior := item.UploadAttempt(entry.OperationID)
	if !prior.Intent || prior.Result.Code != "revision_changed" || prior.Result.Instance != before.BaseURL ||
		prior.Result.ConfigVersion != before.Version || !prior.Result.UploadedAt.IsZero() {
		t.Fatal("new delivery replaced the prior intent outcome", prior.Result.Code)
	}
	oldWrites, oldReads = original.upstream.snapshot()
	newWrites, newReads = replacement.upstream.snapshot()
	if len(oldWrites) != 0 || oldReads != 2 || len(newWrites) != 1 || newReads != 3 || newWrites[0].Source != "credential" {
		t.Fatal("unexpected destinations or request counts", len(oldWrites), oldReads, len(newWrites), newReads)
	}
}
