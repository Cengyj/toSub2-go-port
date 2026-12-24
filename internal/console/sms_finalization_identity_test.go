package console

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/providers"
)

type delayedSMSFinalization struct {
	smsTestProvider
	dispatched, reply chan struct{}
}

func (p *delayedSMSFinalization) settle(ctx context.Context) error {
	close(p.dispatched)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.reply:
		return nil
	}
}

func (p *delayedSMSFinalization) Complete(ctx context.Context, _ providers.NumberLease) error {
	p.completes.Add(1)
	return p.settle(ctx)
}

func (p *delayedSMSFinalization) Release(ctx context.Context, _ providers.NumberLease) error {
	p.releases.Add(1)
	if err := p.settle(ctx); err != nil {
		return err
	}
	return errors.New("synthetic unconfirmed reply")
}

func TestSMSFinalizationCannotPublishToALaterAttempt(t *testing.T) {
	for _, mode := range []string{"complete", "release-unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			s, m, root := trashConsole(t)
			p := &delayedSMSFinalization{dispatched: make(chan struct{}), reply: make(chan struct{})}
			p.blocking = true
			reply := sync.OnceFunc(func() { close(p.reply) })
			t.Cleanup(func() { reply(); _ = m.Shutdown(context.Background()) })
			firstDone := make(chan struct{})
			var calls atomic.Int32
			m.SetRunner(func(ctx context.Context, _ *jobs.Job, emit func(jobs.JobEvent)) error {
				if calls.Add(1) == 1 {
					emit(jobs.JobEvent{Stage: "phone_otp", Status: jobs.StatusWaitingInput})
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-firstDone:
						return nil
					}
				}
				emit(jobs.JobEvent{Stage: "phone", Status: jobs.StatusWaitingInput})
				<-ctx.Done()
				return ctx.Err()
			})
			j, err := m.Submit(jobs.Spec{ID: "delayed-receipt", Email: "delayed@synthetic.invalid"})
			if err != nil {
				t.Fatal(err)
			}
			m.Start()
			waitConsoleState(t, m, j.ID, func(j *jobs.Job) bool { return j.Status == "phone_otp" })
			order, _ := p.GetNumber(t.Context())
			l, ok := s.startSMSLease(j.ID, p, order, nil)
			if !ok {
				t.Fatal("fixture lease was not accepted")
			}
			finished := make(chan struct{})
			go func() { defer close(finished); s.finishSMS(j.ID, l, mode == "complete", "") }()
			wait := func(done <-chan struct{}) {
				t.Helper()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("missing provider event")
				}
			}
			wait(p.dispatched)
			close(firstDone)
			waitConsoleState(t, m, j.ID, func(current *jobs.Job) bool {
				return current.Status == jobs.StatusSucceeded && !m.ActiveAccountOperation(j.ID)
			})
			if _, err := m.QueueOperation(j.ID, "relogin", nil); err != nil {
				t.Fatal(err)
			}
			waitConsoleState(t, m, j.ID, func(current *jobs.Job) bool { return current.Status == "phone" && current.Attempts == 2 })
			before := actionMetadata(t, root)
			reply()
			wait(finished)
			current, _ := m.Get(j.ID)
			if p.releases.Load()+p.completes.Load() != 1 || (p.completes.Load() == 1) != (mode == "complete") || calls.Load() != 2 {
				t.Fatal("provider or worker was replayed")
			}
			if current.SMSStatus != "" || current.CurrentPhone != "" || current.SMSError != "" || !bytes.Equal(before, actionMetadata(t, root)) {
				t.Fatalf("receipt for the first attempt changed the second: status %q phone=%t warning=%t", current.SMSStatus, current.CurrentPhone != "", current.SMSError != "")
			}
			row := readDirectory(t, s, http.MethodGet, "/api/jobs/"+j.ID, nil)
			if row["smsStatus"] != "" || row["currentPhone"] != "" || row["smsError"] != "" || row["attempt"] != float64(2) {
				t.Fatal("the new task displayed an old order or warning")
			}
		})
	}
}

func TestSMSOrderSnapshotCannotBorrowAnotherOwnersVerification(t *testing.T) {
	s, m, _ := trashConsole(t)
	current, err := m.Submit(jobs.Spec{ID: "same-number", Email: "current@synthetic.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	m.UpdateSMS(current.ID, "luban", "synthetic", "", "verified", "", "current-label")
	original := *current
	original.Email = "prior@synthetic.invalid"
	l := &smsLease{owner: original.AccountAttempt(), provider: &providers.HTTPProvider{ID: "luban"}, action: "release"}
	s.smsMu.Lock()
	state, err := s.snapshotSMSLocked(current.ID, l)
	s.smsMu.Unlock()
	if err != nil || state.Email != original.Email || state.Action != "release" || state.ServiceLabel != "" {
		t.Fatal("private order state inherited a different owner's identity or completion")
	}
}
