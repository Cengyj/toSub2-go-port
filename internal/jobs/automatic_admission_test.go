package jobs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAutomaticPublicationPolicyVetoCannotBecomeLeaseAfterReenable(t *testing.T) {
	m, prior, values := cpaAutoRepairFixture(t)
	queued, err := m.QueueCPAAutoRepair(prior.ID, "cpa-backend", values)
	if err != nil {
		t.Fatal(err)
	}
	var guarded atomic.Int32
	m.SetAutoRepairGuard(func(context.Context, string) (func(), error) {
		guarded.Add(1)
		return func() {}, nil
	})
	m.SetCPAAutoRepairPolicy(AutoRepairPolicy{})
	release, admissionErr := m.acquireAutomaticRepairGuard(t.Context(), queued)
	if release != nil {
		release()
		t.Fatal("disabled intent acquired a lease")
	}
	// Model the publication between the helper returning and run taking the
	// manager lock. The now-enabled policy cannot authorize that old attempt:
	// its admission result must still be a veto with no lease.
	m.SetCPAAutoRepairPolicy(AutoRepairPolicy{Enabled: true, Backend: "cpa-backend"})
	m.mu.Lock()
	reason := m.autoRepairSkipReasonLocked(m.jobs[prior.ID])
	m.mu.Unlock()
	if reason != "" || guarded.Load() != 0 || !errors.Is(admissionErr, errAutomaticAdmissionDenied) {
		t.Fatal("reenabling policy converted an unleased denial into admission", reason, guarded.Load(), admissionErr)
	}
	// A later, separately admitted attempt still uses the guard normally.
	release, err = m.acquireAutomaticRepairGuard(t.Context(), queued)
	if err != nil || release == nil || guarded.Load() != 1 {
		t.Fatal("new admission did not acquire its own lease", err)
	}
	release()
	// Deliver that completed denial at the runner's admission boundary while
	// the policy is enabled. The classification must retain the veto, even
	// when the runner itself would ignore context and attempt external work.
	var runs atomic.Int32
	m.SetAutoRepairGuard(func(context.Context, string) (func(), error) { return nil, admissionErr })
	m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { runs.Add(1); return nil })
	m.Start()
	current := waitAutoRepairOutcome(t, m, prior.ID, "skipped")
	if runs.Load() != 0 || !current.ResultSaved || current.Attempts != queued.Attempts {
		t.Fatal("a reenabled policy let an unleased attempt reach the runner")
	}
}

func TestAutomaticPublicationPausePreservesQueueAndManualAdmission(t *testing.T) {
	for _, tc := range []struct {
		name             string
		apply, sameEmail bool
	}{
		{"failed-save-restores-policy", false, false},
		{"committed-mode-switch", true, false},
		{"failed-save-newer-account", false, true},
		{"committed-switch-newer-account", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, prior, values := cpaAutoRepairFixture(t)
			queued, err := m.QueueCPAAutoRepair(prior.ID, "cpa-backend", values)
			if err != nil {
				t.Fatal(err)
			}
			resume := m.PauseAutomaticRepairs()
			defer resume()
			outer := m.PauseAutomaticRepairs()
			defer outer()
			m.SetCPAAutoRepairPolicy(AutoRepairPolicy{})
			email := "other@example.test"
			if tc.sameEmail {
				email = prior.Email
			}
			if _, err := m.Submit(Spec{ID: "manual-during-save", Email: email}); err != nil {
				t.Fatal(err)
			}
			var guarded, automatic atomic.Int32
			manual := make(chan struct{})
			m.SetAutoRepairGuard(func(context.Context, string) (func(), error) {
				guarded.Add(1)
				return func() {}, nil
			})
			m.SetRunner(func(_ context.Context, job *Job, _ func(JobEvent)) error {
				if job.ID == "manual-during-save" {
					close(manual)
				} else {
					automatic.Add(1)
				}
				return nil
			})
			m.Start()
			select {
			case <-manual:
			case <-time.After(3 * time.Second):
				t.Fatal("short automatic publication pause blocked a manual job")
			}
			resume()
			resume() // duplicate release cannot release the outer writer
			current, _ := m.Get(prior.ID)
			if current.Status != StatusQueued || current.Attempts != queued.Attempts || guarded.Load() != 0 || automatic.Load() != 0 {
				t.Fatal("temporary policy was interpreted as a queued-work veto")
			}
			want := "skipped"
			if !tc.apply {
				m.SetCPAAutoRepairPolicy(AutoRepairPolicy{Enabled: true, Backend: "cpa-backend"})
				// Rolling back a policy publication cannot roll back an
				// independent same-email replacement of the queued account.
				if !tc.sameEmail {
					want = "succeeded"
				}
			}
			m.InvalidateQueuedAutoRepairs()
			outer()
			current = waitAutoRepairOutcome(t, m, prior.ID, want)
			if tc.apply {
				if automatic.Load() != 0 || guarded.Load() != 0 || !current.ResultSaved || current.Attempts != queued.Attempts {
					t.Fatal("committed switch lost authorization or started the old queued intent")
				}
			} else if tc.sameEmail {
				if automatic.Load() != 0 || !current.ResultSaved || current.Attempts != queued.Attempts || !strings.Contains(current.AutoRepairSkippedReason, "同邮箱") {
					t.Fatal("restored policy authorized a superseded account")
				}
			} else if automatic.Load() != 1 || guarded.Load() != 1 || current.Attempts != queued.Attempts+1 {
				t.Fatal("failed save lost or duplicated the queued attempt")
			}
		})
	}
}

func TestAutomaticPublicationBusyPreservesAlreadySelectedAttempt(t *testing.T) {
	for _, finalEnabled := range []bool{true, false} {
		name := "same-mode-or-failed-save"
		if !finalEnabled {
			name = "new-mode"
		}
		t.Run(name, func(t *testing.T) {
			m, prior, values := cpaAutoRepairFixture(t)
			queued, err := m.QueueCPAAutoRepair(prior.ID, "cpa-backend", values)
			if err != nil {
				t.Fatal(err)
			}
			entered, writerAcquired := make(chan struct{}), make(chan struct{})
			var calls, runs, releases atomic.Int32
			m.SetAutoRepairGuard(func(ctx context.Context, target string) (func(), error) {
				_ = m.ActivitySnapshot() // the callback must run outside m.mu
				if target != "cpa" {
					t.Error("wrong target", target)
				}
				if calls.Add(1) == 1 {
					close(entered)
					select {
					case <-writerAcquired:
						return nil, ErrAutomaticAdmissionBusy
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return func() { releases.Add(1) }, nil
			})
			m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { runs.Add(1); return nil })
			m.Start()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("automatic attempt never reached admission")
			}
			resume := m.PauseAutomaticRepairs()
			defer resume()
			m.SetCPAAutoRepairPolicy(AutoRepairPolicy{})
			close(writerAcquired)
			// Waiting is channel-based during publication, not a spin on the
			// disk guard. This also covers the queued-to-active race window.
			time.Sleep(65 * time.Millisecond)
			current, _ := m.Get(prior.ID)
			if runs.Load() != 0 || calls.Load() != 1 || current.OperationStatus == "skipped" {
				t.Fatal("temporary writer contention discarded or ran the attempt")
			}
			m.SetCPAAutoRepairPolicy(AutoRepairPolicy{Enabled: finalEnabled, Backend: "cpa-backend"})
			resume()
			if finalEnabled {
				current = waitAutoRepairOutcome(t, m, prior.ID, "succeeded")
				if runs.Load() != 1 || calls.Load() != 2 || current.Attempts != queued.Attempts+1 {
					t.Fatal("recovered admission duplicated or lost the attempt")
				}
			} else {
				current = waitAutoRepairOutcome(t, m, prior.ID, "skipped")
				if runs.Load() != 0 || calls.Load() != 1 || current.Attempts != queued.Attempts || !current.ResultSaved {
					t.Fatal("final policy did not safely skip the old intent")
				}
			}
			if err := m.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			if finalEnabled && releases.Load() != 1 {
				t.Fatal("admission lease was not held and released through completion")
			}
		})
	}
}

func TestAutomaticPublicationWaitsStopAtShutdown(t *testing.T) {
	for _, pauseAfterEntry := range []bool{false, true} {
		name := "cross-process-contention"
		if pauseAfterEntry {
			name = "local-publication"
		}
		t.Run(name, func(t *testing.T) {
			m, prior, values := cpaAutoRepairFixture(t)
			if _, err := m.QueueCPAAutoRepair(prior.ID, "cpa-backend", values); err != nil {
				t.Fatal(err)
			}
			entered := make(chan struct{}, 1)
			var calls, runs atomic.Int32
			m.SetAutoRepairGuard(func(context.Context, string) (func(), error) {
				calls.Add(1)
				select {
				case entered <- struct{}{}:
				default:
				}
				return nil, ErrAutomaticAdmissionBusy
			})
			m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { runs.Add(1); return nil })
			m.Start()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("no admission attempt")
			}
			if pauseAfterEntry {
				resume := m.PauseAutomaticRepairs()
				defer resume()
			}
			time.Sleep(80 * time.Millisecond)
			if calls.Load() > 5 {
				t.Fatal("admission retry spun without a delay", calls.Load())
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := m.Shutdown(ctx); err != nil {
				t.Fatal("shutdown did not interrupt admission wait", err)
			}
			if runs.Load() != 0 {
				t.Fatal("canceled automatic admission reached the runner")
			}
		})
	}
}

func TestAutomaticPublicationPeerContentionEventuallyRunsOnce(t *testing.T) {
	m, prior, values := cpaAutoRepairFixture(t)
	queued, err := m.QueueCPAAutoRepair(prior.ID, "cpa-backend", values)
	if err != nil {
		t.Fatal(err)
	}
	var calls, runs, releases atomic.Int32
	var held atomic.Bool
	m.SetAutoRepairGuard(func(context.Context, string) (func(), error) {
		if calls.Add(1) < 3 {
			return nil, ErrAutomaticAdmissionBusy
		}
		held.Store(true)
		return func() { held.Store(false); releases.Add(1) }, nil
	})
	m.SetRunner(func(context.Context, *Job, func(JobEvent)) error {
		if !held.Load() {
			t.Error("runner started before acquiring the peer operation lease")
		}
		runs.Add(1)
		return nil
	})
	m.Start()
	current := waitAutoRepairOutcome(t, m, prior.ID, "succeeded")
	if err := m.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if runs.Load() != 1 || calls.Load() != 3 || releases.Load() != 1 || held.Load() || current.Attempts != queued.Attempts+1 {
		t.Fatal("transient peer contention canceled or duplicated a valid attempt")
	}
}
