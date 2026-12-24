package jobs

import (
	"context"
	"errors"
	"sync"

	"tosub2-go-port/internal/accountlock"
)

// Both kinds of read-only queries own the same email reservation. The
// scheduler, deletion and shutdown must retain it until transport cleanup;
// only an account query may also bind a Job or commit account observations.
type accountQueryReservation interface {
	cancelQuery()
	tryBorrowAccountLock() func() error
}

// EmailObservationLease reserves an email for a credential-backed observation
// without creating, selecting or changing a Job. The caller owns credential
// identity validation and must keep this lease through its final local commit.
type EmailObservationLease struct {
	manager            *Manager
	key                string
	ctx                context.Context
	cancel             context.CancelFunc
	stopRoot           func() bool
	once               sync.Once
	releaseAccountLock func() error
	accountLockMu      sync.Mutex
}

// ReserveEmailObservation takes local scheduler ownership before the OS
// account lock. Callers must acquire credential/item ownership afterwards and
// release it before releasing this lease. OS acquisition runs outside m.mu.
func (m *Manager) ReserveEmailObservation(ctx context.Context, email string) (*EmailObservationLease, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	key := emailKey(email)
	if err := m.accountQueryAdmissionLocked(ctx, key); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	queryCtx, cancel := context.WithCancel(ctx)
	lease := &EmailObservationLease{manager: m, key: key, ctx: queryCtx, cancel: cancel}
	lease.stopRoot = context.AfterFunc(m.rootCtx, cancel)
	if m.accountQueries == nil {
		m.accountQueries = make(map[string]accountQueryReservation)
	}
	m.accountQueries[key] = lease
	m.queryWG.Add(1)
	acquire := m.accountOperationLease
	m.mu.Unlock()
	if acquire == nil {
		acquire = func(email string) (func() error, error) { return accountlock.Acquire("https://chatgpt.com", email) }
	}
	release, err := acquire(key)
	if err != nil || release == nil {
		if release != nil {
			_ = release()
		}
		lease.Release()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if errors.Is(err, accountlock.ErrBusy) {
			return nil, ErrAccountQueryBusy
		}
		return nil, ErrAccountQueryLockUnavailable
	}
	lease.accountLockMu.Lock()
	lease.releaseAccountLock = release
	lease.accountLockMu.Unlock()
	// A peer may publish recovery evidence while local admission waits for
	// OS ownership. Never carry the preliminary verdict across that boundary.
	m.mu.Lock()
	valid := lease.validLocked()
	recoveryPending := valid && (m.totpBlockedLocked(key) || m.unresolvedTOTPJournalLocked(key))
	m.mu.Unlock()
	if !valid || recoveryPending {
		lease.Release()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if recoveryPending {
			return nil, ErrTOTPRecoveryPending
		}
		return nil, ErrAccountQuerySuperseded
	}
	return lease, nil
}

// accountQueryAdmissionLocked is shared by job-backed and credential-backed
// reads. A queued login has priority even before a worker owns its email.
func (m *Manager) accountQueryAdmissionLocked(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.closing || m.rootCtx.Err() != nil {
		return ErrAccountQuerySuperseded
	}
	if key == "" || m.deleting[key] || m.importing[key] || m.emailUse[key] != "" || m.accountQueries[key] != nil {
		return ErrAccountQueryBusy
	}
	for _, candidate := range m.jobs {
		if emailKey(candidate.Email) == key && (m.active[candidate.ID] != nil || containsPending(m.pending, candidate.ID) || candidate.Status == StatusQueued) {
			return ErrAccountQueryBusy
		}
	}
	if m.totpBlockedLocked(key) || m.unresolvedTOTPJournalLocked(key) {
		return ErrTOTPRecoveryPending
	}
	return nil
}

func (l *EmailObservationLease) Context() context.Context { return l.ctx }

func (l *EmailObservationLease) Valid() bool {
	if l == nil || l.ctx.Err() != nil {
		return false
	}
	m := l.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	return l.validLocked()
}

func (l *EmailObservationLease) validLocked() bool {
	m := l.manager
	return !m.closing && m.rootCtx.Err() == nil && l.ctx.Err() == nil &&
		m.accountQueries[l.key] == l && !m.deleting[l.key] && !m.importing[l.key]
}

func (l *EmailObservationLease) cancelQuery() { l.cancel() }

// Cancellation only invalidates the grant. Real HTTP work and local result
// handling may still be unwinding; their owner must call Release afterwards.
func (l *EmailObservationLease) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		l.cancel()
		l.stopRoot()
		l.accountLockMu.Lock()
		if l.releaseAccountLock != nil {
			_ = l.releaseAccountLock()
			l.releaseAccountLock = nil
		}
		l.accountLockMu.Unlock()
		m := l.manager
		m.mu.Lock()
		if m.accountQueries[l.key] == l {
			delete(m.accountQueries, l.key)
		}
		m.mu.Unlock()
		m.queryWG.Done()
		m.wakeScheduler()
	})
}

// A local vault edit may borrow the email lock and cancel this query exactly
// as for an account query. It never borrows the caller's credential item lock.
func (l *EmailObservationLease) tryBorrowAccountLock() func() error {
	if !l.accountLockMu.TryLock() {
		return nil
	}
	if l.releaseAccountLock == nil {
		l.accountLockMu.Unlock()
		return nil
	}
	return func() error { l.accountLockMu.Unlock(); return nil }
}
