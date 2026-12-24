package jobs

import (
	"context"
	"errors"
	"os"
	"time"

	"tosub2-go-port/internal/credentials"
)

// DeleteAccounts preserves the console's email-scoped deletion semantics. It
// cancels runners first, waits for their worker/transport cleanup, then removes
// every matching legacy record, private output directory and saved credential.
// A blocked runner leaves a canceled record recoverable instead of deleting
// files underneath a live process that could recreate them.
func (m *Manager) DeleteAccounts(ctx context.Context, ids []string) (int, error) {
	m.mu.Lock()
	// Cancellation must be checked after acquiring the admission lock: the
	// caller may have disconnected while waiting for an earlier mutation.
	// Once admitted, cancellation still stops destructive cleanup below.
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return 0, err
	}
	if m.closing || m.rootCtx.Err() != nil {
		m.mu.Unlock()
		return 0, errors.New("job manager is shutting down")
	}
	emails := map[string]string{}
	for _, id := range ids {
		j, exists := m.jobs[id]
		if !exists {
			m.mu.Unlock()
			return 0, osErrNotFound(id)
		}
		key := emailKey(j.Email)
		if m.deleting[key] || m.importing[key] {
			m.mu.Unlock()
			return 0, errors.New("account is already being deleted or restored")
		}
		emails[key] = j.Email
	}
	for key := range emails {
		m.deleting[key] = true
		m.cancelAccountQueryLocked(key)
	}
	targets := []string{}
	for id, job := range m.jobs {
		if _, selected := emails[emailKey(job.Email)]; !selected {
			continue
		}
		targets = append(targets, id)
		delete(m.restart, id)
		delete(m.inputPreparing, id)
		m.removePendingLocked(id)
		if cancel, active := m.active[id]; active {
			cancel.cancel()
		} else if job.Status == StatusQueued {
			interruptTOTPWorkflow(job, "流程已取消，后续步骤未执行")
			job.Status = StatusCanceled
			job.OperationStatus, job.OperationError = "canceled", ""
			job.Prompt = "操作已取消"
			now := time.Now().UTC()
			job.UpdatedAt, job.FinishedAt = now, &now
		}
	}
	persistErr := m.persistLocked()
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		for key := range emails {
			delete(m.deleting, key)
		}
		m.mu.Unlock()
	}()
	if persistErr != nil {
		return 0, &jobStageError{stage: ErrCancellationPersistence, cause: persistErr}
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		m.mu.Lock()
		active := false
		for key := range emails {
			if m.accountQueries[key] != nil {
				active = true
			}
		}
		for _, id := range targets {
			if _, running := m.active[id]; running {
				active = true
			}
		}
		m.mu.Unlock()
		if !active {
			break
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-ticker.C:
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	directories := make([]accountDirectory, 0, len(targets))
	for _, id := range targets {
		dir, err := m.inspectAccountDirectory(id, m.jobs[id].Email, true)
		if err != nil {
			return 0, err
		}
		if err := m.retainLogArchive(ctx, m.jobs[id], &dir); err != nil {
			return 0, err
		}
		directories = append(directories, dir)
	}
	for _, id := range targets {
		if err := m.archiveAutomaticChildLocked(m.jobs[id]); err != nil {
			return 0, &jobStageError{stage: ErrAutomaticChildStorage, cause: err}
		}
	}
	for _, email := range emails {
		if m.vault != nil {
			if err := credentials.DeleteContext(ctx, m.vault, email); err != nil && !errors.Is(err, os.ErrNotExist) {
				return 0, errors.New("secure credential deletion failed")
			}
		}
	}
	if err := m.removeAccountDirectories(ctx, directories); err != nil {
		return 0, err
	}
	for _, id := range targets {
		delete(m.jobs, id)
	}
	m.persistLocked()
	if m.lastPersistError != nil {
		return len(emails), errors.New("job deletion metadata could not be saved")
	}
	return len(emails), nil
}

// QueuePosition reports the scheduler's FIFO position, independent of the
// reverse chronological order used by the web console.
func (m *Manager) QueuePosition(id string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, job := range m.pending {
		if job.ID == id && job.Status == StatusQueued {
			return i + 1
		}
	}
	return 0
}
