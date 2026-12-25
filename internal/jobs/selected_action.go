package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"sort"
	"strconv"
	"time"
)

var ErrAccountActionChanged = errors.New("账号记录或操作已变化，请重新读取后确认")

// RestartVersion distinguishes a requested replacement from the worker still
// cleaning up. It carries no edited data and is local to this execution.
func (j *Job) RestartVersion() string {
	if j == nil || j.restartRevision == 0 {
		return ""
	}
	return strconv.FormatUint(j.restartRevision, 10)
}

// AccountAttempt keeps the identity of work that can outlive the current
// row, without retaining its input, diagnostics or authentication material.
type AccountAttempt struct {
	ID, Email              string
	createdAt, operationAt time.Time
	attempt                int
}

func (j *Job) AccountAttempt() AccountAttempt {
	if j == nil {
		return AccountAttempt{}
	}
	return AccountAttempt{ID: j.ID, Email: j.Email, createdAt: j.CreatedAt, operationAt: j.LastOperationAt, attempt: j.Attempts}
}

func (a AccountAttempt) Matches(j *Job) bool {
	return a.ID != "" && j.MatchesAccountIdentity(a.ID, a.Email, a.createdAt) &&
		j.Attempts == a.attempt && j.LastOperationAt.Equal(a.operationAt)
}

// SameAccountAttempt is stable while the selected worker reports progress.
func (j *Job) SameAccountAttempt(expected *Job) bool {
	return expected.AccountAttempt().Matches(j)
}

func (j *Job) matchesSelectedAction(expected *Job) bool {
	return j.SameAccountOperation(expected) && j.Status == expected.Status && j.Operation == expected.Operation
}

// SubmitSelectedAction keeps the exact read used for the capability check
// through admission. The existing operation-specific validators still apply.
// A switch can release the selected phone lease outside the jobs lock.
func (m *Manager) SubmitSelectedAction(ctx context.Context, selected *Job, action string, values map[string]any, release func()) (*Job, error) {
	if selected == nil {
		return nil, ErrAccountActionChanged
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch action {
	case "retry":
		return m.retryWithValues(selected.ID, values, selected)
	case "setup-2fa", "reset-2fa", "add-password":
		return m.switchOperation(ctx, selected.ID, action, values, selected, release)
	default:
		m.mu.Lock()
		defer m.mu.Unlock()
		if !m.jobs[selected.ID].matchesSelectedAction(selected) {
			return nil, ErrAccountActionChanged
		}
		return m.queueOperationLocked(selected.ID, action, values)
	}
}

// CancelSelected returns the receipt from the same critical section. Reading
// by ID after releasing the lock could return the next occupant of that ID.
func (m *Manager) CancelSelected(selected *Job) (*Job, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if selected == nil {
		return nil, false, ErrAccountActionChanged
	}
	j := m.jobs[selected.ID]
	if j == nil || j.restartRevision != selected.restartRevision {
		return nil, false, ErrAccountActionChanged
	}
	// The scheduler increments Attempts when it hands queued work to the
	// runner. The admission time and owner are unchanged at that boundary.
	started := selected.Status == StatusQueued && m.active[selected.ID] != nil &&
		j.MatchesAccountIdentity(selected.ID, selected.Email, selected.CreatedAt) &&
		!selected.LastOperationAt.IsZero() && j.LastOperationAt.Equal(selected.LastOperationAt) &&
		j.Attempts == selected.Attempts+1
	if !started && !j.SameAccountAttempt(selected) {
		return nil, false, ErrAccountActionChanged
	}
	canceled, err := m.cancelLocked(selected.ID)
	return cloneJob(j), canceled, err
}

// CancellationScope covers stoppable work, including older history hidden
// by a newer representative. Cleanup without a pending restart still counts
// in ActivitySnapshot, but no longer authorizes another stop.
type CancellationScope struct {
	Count   int    `json:"count"`
	Version string `json:"version"`
}

func (m *Manager) cancellationScopeLocked() (CancellationScope, []string) {
	ids := m.stoppableIDsLocked()
	if len(ids) == 0 {
		return CancellationScope{Version: "empty"}, nil
	}
	sort.Strings(ids)
	h := sha256.New()
	var buf [96]byte
	for _, id := range ids {
		j := m.jobs[id]
		if j == nil {
			// A missing owner must not yield an actionable confirmation.
			return CancellationScope{Count: len(ids)}, ids
		}
		row := append(buf[:0], j.AccountRecordVersion()...)
		row = j.AccountOperationTime().UTC().AppendFormat(append(row, '|'), time.RFC3339Nano)
		if j.restartRevision != 0 {
			row = strconv.AppendUint(append(row, '|'), j.restartRevision, 10)
		}
		h.Write(append(row, '\n'))
	}
	return CancellationScope{Count: len(ids), Version: base64.RawURLEncoding.EncodeToString(h.Sum(nil))}, ids
}

// CancelAllSelected verifies membership and issues stop requests under one
// lock. Only leases for the returned IDs may be released by the caller.
func (m *Manager) CancelAllSelected(version string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	scope, ids := m.cancellationScopeLocked()
	// With an empty queue only a failed bulk save may be retried. The
	// original nonempty selection can never authorize the retry.
	if version == "" || scope.Version != version || scope.Count == 0 && !m.cancelAllSavePending {
		return nil, ErrAccountActionChanged
	}
	return m.cancelAllLocked(ids)
}
