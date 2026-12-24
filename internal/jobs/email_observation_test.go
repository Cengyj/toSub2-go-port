package jobs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/credentials"
)

func emailObservationLease(t *testing.T, m *Manager, ctx context.Context, email string) *EmailObservationLease {
	t.Helper()
	lease, err := m.ReserveEmailObservation(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lease.Release)
	return lease
}

func TestEmailObservationReservesWithoutJobOrMetadata(t *testing.T) {
	m, disk := accountQueryManager(t)
	before, beforeErr := os.ReadFile(disk.Path("job-meta.json"))
	lease := emailObservationLease(t, m, t.Context(), " Owner@Example.test ")
	if !lease.Valid() || lease.Context().Err() != nil || len(m.List()) != 0 {
		t.Fatal("observation created an account or lacked independent ownership")
	}
	if state := m.ActivitySnapshot(); state.Queries != 1 || state.Queued != 0 || state.Running != 0 || state.Drained {
		t.Fatalf("observation was omitted from scheduler activity: %+v", state)
	}
	if other, err := m.ReserveEmailObservation(t.Context(), "owner@example.test"); other != nil || !errors.Is(err, ErrAccountQueryBusy) {
		if other != nil {
			other.Release()
		}
		t.Fatal("normalized email admitted overlapping observations", err)
	}
	emailObservationLease(t, m, t.Context(), "different@example.test").Release()
	lease.Release()
	lease.Release()
	after, afterErr := os.ReadFile(disk.Path("job-meta.json"))
	sameRead := beforeErr == nil && afterErr == nil || errors.Is(beforeErr, os.ErrNotExist) && errors.Is(afterErr, os.ErrNotExist)
	if !bytes.Equal(before, after) || !sameRead || len(m.List()) != 0 || !m.ActivitySnapshot().Drained {
		t.Fatal("read-only observation changed metadata, history or queue", beforeErr, afterErr)
	}
}

func TestEmailObservationSharesAccountQueryOwnershipWithoutJobBinding(t *testing.T) {
	m, disk := accountQueryManager(t)
	job := accountQueryJob(t, m, "observation-account", "shared-observation@example.test")
	m.SetCredentialStore(credentials.NewMemoryStore())
	before := m.List()
	beforeDisk, err := os.ReadFile(disk.Path("job-meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	lease := emailObservationLease(t, m, t.Context(), job.Email)
	if other, err := m.ReserveAccountQuery(t.Context(), job.ID); other != nil || !errors.Is(err, ErrAccountQueryBusy) {
		if other != nil {
			other.Release()
		}
		t.Fatal("account query bypassed a credential observation", err)
	}
	// An unrelated account diagnostic may look up this email, but cannot
	// mistake the credential reservation for a job-backed query lease.
	if recorder := m.BeginAccountRequest(job.ID, "usage"); recorder == nil || recorder.queryLease != nil {
		t.Fatal("credential observation was attached to account request history")
	}
	if busy, err := m.CheckInventoryAccount(lease.Context(), job.Email); busy || err != nil {
		t.Fatal("observation rejected its own reservation", busy, err)
	}
	lease.Release()
	accountLease := accountQueryLease(t, m, t.Context(), job.ID)
	if other, err := m.ReserveEmailObservation(t.Context(), job.Email); other != nil || !errors.Is(err, ErrAccountQueryBusy) {
		if other != nil {
			other.Release()
		}
		t.Fatal("credential observation bypassed an account query", err)
	}
	accountLease.Release()
	afterDisk, err := os.ReadFile(disk.Path("job-meta.json"))
	if err != nil || !reflect.DeepEqual(before, m.List()) || !bytes.Equal(beforeDisk, afterDisk) {
		t.Fatal("observation changed an existing account", err)
	}
}

func TestEmailObservationKeepsLoginQueuedUntilHTTPExits(t *testing.T) {
	for _, operation := range []string{"relogin", "new-login"} {
		t.Run(operation, func(t *testing.T) {
			const origin, email = "https://email-observation-http.example.test", "http-observation@example.test"
			m, _ := accountQueryManager(t)
			m.SetAccountOperationLease(func(email string) (func() error, error) { return accountlock.Acquire(origin, email) })
			var job *Job
			if operation == "relogin" {
				job = accountQueryJob(t, m, "observation-relogin", email)
			}
			lease := emailObservationLease(t, m, t.Context(), email)
			entered, finishHTTP := make(chan struct{}), make(chan struct{})
			var finishOnce sync.Once
			finish := func() { finishOnce.Do(func() { close(finishHTTP) }) }
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				<-finishHTTP
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(func() { finish(); server.Close() })
			var httpExited atomic.Bool
			httpDone := make(chan error, 1)
			go func() {
				// Model a transport that does not return immediately when the
				// grant is canceled. Scheduler ownership must outlive it.
				req, err := http.NewRequestWithContext(context.WithoutCancel(lease.Context()), http.MethodGet, server.URL, nil)
				if err == nil {
					var response *http.Response
					response, err = server.Client().Do(req)
					if response != nil {
						_, readErr := io.Copy(io.Discard, response.Body)
						err = errors.Join(err, readErr, response.Body.Close())
					}
				}
				httpExited.Store(true)
				lease.Release()
				httpDone <- err
			}()
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("observation HTTP did not start")
			}
			started := make(chan error, 1)
			m.SetRunner(func(_ context.Context, j *Job, _ func(JobEvent)) error {
				if !httpExited.Load() {
					err := errors.New("login started before observation HTTP exited")
					started <- err
					return err
				}
				release, err := accountlock.Acquire(origin, j.Email)
				if release != nil {
					err = errors.Join(err, release())
				}
				started <- err
				return err
			})
			m.Start()
			var err error
			if operation == "relogin" {
				job, err = m.QueueOperation(job.ID, "relogin", nil)
			} else {
				job, err = m.Submit(Spec{ID: "observation-new-login", Email: " HTTP-OBSERVATION@EXAMPLE.TEST ", Operation: "login"})
			}
			if err != nil {
				t.Fatal(err)
			}
			if lease.Context().Err() == nil || lease.Valid() {
				t.Fatal("admitted login did not invalidate the observation")
			}
			m.mu.Lock()
			ready := m.nextRunnableLocked()
			m.mu.Unlock()
			state := m.ActivitySnapshot()
			if ready != -1 || state.Queued != 1 || state.Running != 0 || state.Queries != 1 {
				t.Fatalf("cancellation released observation before HTTP exit: %+v runnable=%d", state, ready)
			}
			select {
			case err := <-started:
				t.Fatal("runner dispatched while canceled HTTP remained active", err)
			default:
			}
			if release, err := accountlock.Acquire(origin, email); !errors.Is(err, accountlock.ErrBusy) {
				if release != nil {
					_ = release()
				}
				t.Fatal("cancellation released the OS lock before HTTP exit", err)
			}
			finish()
			select {
			case err := <-httpDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("observation failed to finish")
			}
			select {
			case err := <-started:
				if err != nil {
					t.Fatal("login could not own the account after observation cleanup", err)
				}
			case <-time.After(time.Second):
				t.Fatal("observation release did not wake the waiting login")
			}
			waitForStatus(t, m, job.ID, StatusSucceeded)
		})
	}
}

func TestEmailObservationRejectedAdmissionPreservesExistingQuery(t *testing.T) {
	m, _ := accountQueryManager(t)
	job := accountQueryJob(t, m, "observation-failed-admission", "failed-admission@example.test")
	lease := emailObservationLease(t, m, t.Context(), job.Email)
	m.mu.Lock()
	m.metadataWriter = func(context.Context, string, any) error { return os.ErrPermission }
	m.mu.Unlock()
	t.Cleanup(func() { m.mu.Lock(); m.metadataWriter = nil; m.mu.Unlock() })
	if result, err := m.QueueOperation(job.ID, "relogin", nil); result != nil || !errors.Is(err, ErrAdmissionPersistence) {
		t.Fatal("failed durable admission was treated as an accepted login", err)
	}
	if !lease.Valid() || lease.Context().Err() != nil {
		t.Fatal("rejected login canceled an already admitted observation")
	}
	if state := m.ActivitySnapshot(); state.Queries != 1 || state.Queued != 0 || state.Running != 0 {
		t.Fatalf("failed admission changed scheduler ownership: %+v", state)
	}
}

func TestEmailObservationRechecksOwnershipAfterOSAcquisition(t *testing.T) {
	const origin, email = "https://email-observation-acquire.example.test", "acquire-observation@example.test"
	m, _ := accountQueryManager(t)
	job := accountQueryJob(t, m, "observation-acquire", email)
	entered, finishAcquire := make(chan struct{}), make(chan struct{})
	var finishOnce sync.Once
	finish := func() { finishOnce.Do(func() { close(finishAcquire) }) }
	t.Cleanup(finish)
	var releases atomic.Int32
	m.SetAccountOperationLease(func(email string) (func() error, error) {
		if !m.mu.TryLock() {
			return nil, errors.New("OS acquisition held scheduler mutex")
		}
		m.mu.Unlock()
		release, err := accountlock.Acquire(origin, email)
		if err != nil {
			return nil, err
		}
		close(entered)
		<-finishAcquire
		return func() error {
			releases.Add(1)
			if !m.mu.TryLock() {
				t.Error("OS cleanup held scheduler mutex")
			} else {
				if m.accountQueries[emailKey(email)] == nil {
					t.Error("local reservation disappeared before OS cleanup")
				}
				m.mu.Unlock()
			}
			return release()
		}, nil
	})
	result := make(chan error, 1)
	go func() {
		lease, err := m.ReserveEmailObservation(t.Context(), email)
		if lease != nil {
			lease.Release()
		}
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("observation did not enter OS acquisition")
	}
	if _, err := m.QueueOperation(job.ID, "relogin", nil); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	ready := m.nextRunnableLocked()
	m.mu.Unlock()
	if ready != -1 {
		t.Fatal("login bypassed an observation still acquiring OS ownership")
	}
	finish()
	select {
	case err := <-result:
		if !errors.Is(err, ErrAccountQuerySuperseded) {
			t.Fatal("observation reused eligibility after a competing admission", err)
		}
	case <-time.After(time.Second):
		t.Fatal("superseded acquisition did not finish")
	}
	if releases.Load() != 1 || m.ActivitySnapshot().Queries != 0 {
		t.Fatal("superseded acquisition leaked or repeated ownership cleanup")
	}
	m.mu.Lock()
	ready = m.nextRunnableLocked()
	m.mu.Unlock()
	if ready != 0 {
		t.Fatal("login remained blocked after acquisition cleanup")
	}
}

func TestEmailObservationProcessOwnershipAndShutdown(t *testing.T) {
	const origin, email = "https://email-observation-process.example.test", "process-observation@example.test"
	m, _ := accountQueryManager(t)
	m.SetAccountOperationLease(func(email string) (func() error, error) { return accountlock.Acquire(origin, email) })
	stopPeer := holdAccountQueryProcessLock(t, origin, email)
	if lease, err := m.ReserveEmailObservation(t.Context(), email); lease != nil || !errors.Is(err, ErrAccountQueryBusy) {
		if lease != nil {
			lease.Release()
		}
		t.Fatal("observation bypassed another process", err)
	}
	if !m.ActivitySnapshot().Drained {
		t.Fatal("failed cross-process acquisition leaked local ownership")
	}
	stopPeer()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lease := emailObservationLease(t, m, ctx, email)
	cancel()
	if lease.Valid() || lease.Context().Err() == nil {
		t.Fatal("canceled observation retained grant authority")
	}
	assertAccountQueryProcessLock(t, origin, email, "busy")
	if other, err := m.ReserveEmailObservation(t.Context(), email); other != nil || !errors.Is(err, ErrAccountQueryBusy) {
		if other != nil {
			other.Release()
		}
		t.Fatal("canceled observation prematurely released local ownership", err)
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer closeCancel()
	if err := m.Shutdown(closeCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("shutdown omitted credential observation cleanup", err)
	}
	assertAccountQueryProcessLock(t, origin, email, "busy")
	lease.Release()
	lease.Release()
	assertAccountQueryProcessLock(t, origin, email, "acquired")
	if err := m.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestEmailObservationRejectsQueuedAndRecoveryWork(t *testing.T) {
	for _, state := range []string{"queued", "pending-input", "running", "deleting", "importing", "recovery"} {
		t.Run(state, func(t *testing.T) {
			m, _ := accountQueryManager(t)
			job := accountQueryJob(t, m, "observation-blocked", "blocked-observation@example.test")
			m.SetCredentialStore(&queryForbiddenVault{t: t})
			m.mu.Lock()
			live := m.jobs[job.ID]
			want := ErrAccountQueryBusy
			switch state {
			case "queued":
				live.Status = StatusQueued
			case "pending-input":
				live.Status = "awaiting_input"
				m.pending = append(m.pending, live)
			case "running":
				ctx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)
				m.active[job.ID] = &executionAttempt{ctx: ctx, cancel: cancel}
			case "deleting":
				m.deleting[emailKey(job.Email)] = true
			case "importing":
				m.importing[emailKey(job.Email)] = true
			case "recovery":
				live.TOTPRecoveryPending = true
				want = ErrTOTPRecoveryPending
			}
			m.mu.Unlock()
			lease, err := m.ReserveEmailObservation(t.Context(), job.Email)
			if lease != nil {
				lease.Release()
			}
			if lease != nil || !errors.Is(err, want) || m.ActivitySnapshot().Queries != 0 {
				t.Fatal("observation ignored existing activity or recovery evidence", err)
			}
		})
	}
}

func TestEmailObservationCredentialEditRetainsBorrowedOSOwnership(t *testing.T) {
	const origin, email = "https://email-observation-edit.example.test", "edit-observation@example.test"
	vault := &sharedWriterGatedVault{MemoryStore: credentials.NewMemoryStore()}
	m, _ := sharedVaultWriterManager(t, vault, origin)
	job, err := m.Submit(Spec{Email: email, ImportOnly: true, Input: map[string]any{"password": "synthetic-password"}})
	if err != nil {
		t.Fatal(err)
	}
	lease := emailObservationLease(t, m, t.Context(), email)
	gate := &sharedWriterSaveGate{entered: make(chan struct{}), proceed: make(chan struct{})}
	t.Cleanup(gate.release)
	vault.mu.Lock()
	vault.gate = gate
	vault.mu.Unlock()
	edited := make(chan error, 1)
	go func() { _, err := m.Update(job.ID, map[string]any{"mailRequestBody": "updated"}); edited <- err }()
	select {
	case <-gate.entered:
	case err := <-edited:
		t.Fatal("credential observation could not lend email ownership to local edit", err)
	case <-time.After(time.Second):
		t.Fatal("edit did not enter protected storage")
	}
	if lease.Context().Err() == nil {
		t.Error("credential edit did not cancel the observation")
	}
	released := make(chan struct{})
	go func() { lease.Release(); close(released) }()
	if release, err := accountlock.Acquire(origin, email); !errors.Is(err, accountlock.ErrBusy) {
		if release != nil {
			_ = release()
		}
		t.Error("observation released the OS lock during borrowed local edit", err)
	}
	gate.release()
	select {
	case err := <-edited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("edit did not finish")
	}
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("observation did not release after edit readback")
	}
	saved, err := vault.Load(email)
	if err != nil || saved.Password != "synthetic-password" || saved.MailBody != "updated" {
		t.Fatal("local edit lost retained credentials", err)
	}
}
