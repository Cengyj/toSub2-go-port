package jobs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func selectedJobFixture(t *testing.T, queued bool) (*Manager, *Job) {
	t.Helper()
	m := NewManager(t.Context(), 1, nil, nil)
	t.Cleanup(m.cancel)
	j, err := m.Submit(Spec{ID: "chosen", Email: "chosen@synthetic.invalid", ImportOnly: !queued})
	if err != nil {
		t.Fatal(err)
	}
	return m, j
}

func TestCancelAllRequiresCurrentScopeAndPendingBulkSave(t *testing.T) {
	m, j := selectedJobFixture(t, true)
	if ids, err := m.CancelAllSelected(""); !errors.Is(err, ErrAccountActionChanged) || len(ids) != 0 || m.QueuePosition(j.ID) == 0 {
		t.Fatal("an unversioned stop affected the queue")
	}
	scope := m.PublicAccountsFiltered(nil).Cancellation
	if ids, err := m.CancelAllSelected(scope.Version); err != nil || len(ids) != 1 || ids[0] != j.ID {
		t.Fatal("the current stop confirmation was not honored")
	}
	m.mu.Lock()
	m.recordMetadataResultLocked(errors.New("unrelated save failed"))
	m.mu.Unlock()
	if ids, err := m.CancelAllSelected("empty"); !errors.Is(err, ErrAccountActionChanged) || len(ids) != 0 {
		t.Fatal("unrelated save failure authorized an empty bulk stop")
	}
}

func TestSelectedCommandRechecksInsideAdmission(t *testing.T) {
	for _, op := range []string{"retry", "relogin", "setup-2fa", "add-password", "complete-2fa"} {
		t.Run(op, func(t *testing.T) {
			m, j := selectedJobFixture(t, false)
			m.mu.Lock()
			m.jobs[j.ID].Email = "another@synthetic.invalid"
			m.mu.Unlock()
			released := 0
			got, err := m.SubmitSelectedAction(t.Context(), j, op, nil, func() { released++ })
			if !errors.Is(err, ErrAccountActionChanged) || got != nil || released != 0 || len(m.pending) != 0 {
				t.Fatalf("stale operation escaped queue gate: released=%d queued=%d", released, len(m.pending))
			}
		})
	}
}
func TestSelectedSwitchRechecksAfterRelease(t *testing.T) {
	for _, change := range []string{"new-record", "new-run", "replaced-object", "shutdown", "progress"} {
		t.Run(change, func(t *testing.T) {
			m, j := selectedJobFixture(t, false)
			released := 0
			next, err := m.SubmitSelectedAction(t.Context(), j, "setup-2fa", nil, func() {
				released++
				m.mu.Lock()
				defer m.mu.Unlock()
				cur := m.jobs[j.ID]
				switch change {
				case "new-record":
					cur.CreatedAt = cur.CreatedAt.Add(time.Nanosecond)
				case "new-run":
					cur.LastOperationAt = cur.LastOperationAt.Add(time.Nanosecond)
				case "replaced-object":
					m.jobs[j.ID] = cloneJob(cur)
				case "shutdown":
					m.closing = true
				case "progress":
					cur.UpdatedAt = cur.UpdatedAt.Add(time.Nanosecond)
				}
			})
			if released != 1 {
				t.Fatalf("expected one release of the original operation, got %d, err=%v", released, err)
			}
			if change == "progress" {
				if err != nil || next == nil || len(m.pending) != 1 {
					t.Fatalf("own release progress blocked selected action: %v", err)
				}
			} else if next != nil || err == nil || len(m.pending) != 0 {
				t.Fatal("new account or operation admitted after release")
			}
		})
	}
}

func TestSelectedCommandConcurrentAdmissionAndCancellation(t *testing.T) {
	m, j := selectedJobFixture(t, false)
	var wg sync.WaitGroup
	start := make(chan struct{})
	out := make(chan error, 2)
	for range 2 {
		wg.Go(func() { <-start; _, err := m.SubmitSelectedAction(t.Context(), j, "retry", nil, nil); out <- err })
	}
	close(start)
	wg.Wait()
	close(out)
	accepted, refused := 0, 0
	for err := range out {
		if err == nil {
			accepted++
		} else if errors.Is(err, ErrAccountActionChanged) {
			refused++
		}
	}
	if accepted != 1 || refused != 1 || len(m.pending) != 1 {
		t.Fatalf("admitted=%d refused=%d pending=%d", accepted, refused, len(m.pending))
	}
	if _, stopped, err := m.CancelSelected(j); !errors.Is(err, ErrAccountActionChanged) || stopped || len(m.pending) != 1 {
		t.Fatal("old row stopped the replacement run")
	}
	selected, _ := m.Get(j.ID)
	if _, stopped, err := m.CancelSelected(selected); err != nil || !stopped || len(m.pending) != 0 {
		t.Fatal("new confirmation could not stop its run")
	}
}

func TestSelectedStopFollowsQueuedRunIntoExecution(t *testing.T) {
	m, j := selectedJobFixture(t, true)
	before := m.PublicAccountsFiltered(nil).Cancellation
	requests := 0
	m.mu.Lock()
	m.pending = nil
	live := m.jobs[j.ID]
	live.Status = StatusRunning
	live.Attempts++
	live.UpdatedAt = live.UpdatedAt.Add(time.Nanosecond)
	m.active[j.ID] = &executionAttempt{cancel: func() { requests++ }}
	m.mu.Unlock()
	if current := m.PublicAccountsFiltered(nil).Cancellation; current != before {
		t.Fatal("the same operation changed cancellation scope while starting")
	}
	if _, stopped, err := m.CancelSelected(j); err != nil || !stopped || requests != 1 {
		t.Fatalf("same queued operation lost stop request at worker start: calls=%d err=%v", requests, err)
	}
}

func TestSelectedStopCannotWithdrawRestartAcceptedDuringOriginalRun(t *testing.T) {
	for _, order := range []string{"edit-first", "stop-first", "concurrent"} {
		for _, mode := range []string{"single", "all"} {
			t.Run(order+"/"+mode, func(t *testing.T) {
				m, _, job, request := automaticChildFixture(t)
				cleanup, finish := blockAutomaticChildGuardRelease(t, m)
				hold := make(chan struct{})
				leaveRunner := sync.OnceFunc(func() { close(hold) })
				t.Cleanup(leaveRunner)
				entered := make(chan struct{})
				restarted := make(chan struct{})
				var calls atomic.Int32
				m.SetRunner(func(ctx context.Context, _ *Job, _ func(JobEvent)) error {
					switch calls.Add(1) {
					case 1:
						close(entered)
						<-ctx.Done()
						<-hold
						return ctx.Err()
					case 2:
						close(restarted)
					}
					return nil
				})
				if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
					t.Fatal(err)
				}
				m.Start()
				receiveAutomaticSignal(t, entered)
				original, _ := m.Get(job.ID)
				scope := m.PublicAccountsFiltered(nil).Cancellation
				var stopped bool
				var cancelErr, editErr error
				stop := func() {
					if mode == "single" {
						_, stopped, cancelErr = m.CancelSelected(original)
						return
					}
					ids, err := m.CancelAllSelected(scope.Version)
					stopped, cancelErr = len(ids) != 0, err
				}
				edit := func() {
					_, _, editErr = m.SubmitUniqueEmail(Spec{Email: job.Email, Input: map[string]any{"password": "synthetic-edit"}})
				}
				switch order {
				case "edit-first":
					edit()
					leaveRunner()
					receiveAutomaticSignal(t, cleanup)
					stop()
				case "stop-first":
					stop()
					edit()
				case "concurrent":
					start := make(chan struct{})
					var wg sync.WaitGroup
					wg.Go(func() { <-start; stop() })
					wg.Go(func() { <-start; edit() })
					close(start)
					wg.Wait()
				}
				if editErr != nil {
					t.Fatal(editErr)
				}
				accepted := stopped && cancelErr == nil
				stale := !stopped && errors.Is(cancelErr, ErrAccountActionChanged)
				if !accepted && !stale || order == "stop-first" && !accepted || order == "edit-first" && !stale {
					t.Fatalf("incorrect stop admission: stopped=%t err=%v", stopped, cancelErr)
				}
				if order != "edit-first" {
					leaveRunner()
					receiveAutomaticSignal(t, cleanup)
				}
				if calls.Load() != 1 || m.ActivitySnapshot().Running != 1 {
					t.Fatal("cleanup released the account too soon")
				}
				finish()
				receiveAutomaticSignal(t, restarted)
				waitForSettledStatus(t, m, job.ID, StatusSucceeded)
				if calls.Load() != 2 || !m.ActivitySnapshot().Drained {
					t.Fatal("replacement did not finish exactly once")
				}
			})
		}
	}
}
