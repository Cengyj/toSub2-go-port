package jobs

import (
	"context"
	"strings"
)

// SetAuthorizationSyncCheck installs an application-owned preflight boundary.
// It runs outside the manager lock and inside the caller's workflow ownership.
func (m *Manager) SetAuthorizationSyncCheck(check func(context.Context, string, map[string]any) error) {
	m.mu.Lock()
	m.authorizationSyncCheck = check
	m.mu.Unlock()
}

func (m *Manager) CheckAuthorizationSync(ctx context.Context, id string, account map[string]any) (bool, error) {
	m.mu.Lock()
	check := m.authorizationSyncCheck
	m.mu.Unlock()
	if check == nil {
		return false, nil
	}
	return true, check(ctx, id, account)
}

// FindUploadAccount returns the oldest eligible job ID and reports whether
// this email has any retained jobs or multiple eligible jobs. An empty
// selection includes all jobs. Only scalar identity fields are examined.
func (m *Manager) FindUploadAccount(email string, selected map[string]struct{}) (id string, known, ambiguous bool) {
	email = strings.TrimSpace(email)
	if email == "" {
		return "", false, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var oldest *Job
	for _, job := range m.jobs {
		if !strings.EqualFold(strings.TrimSpace(job.Email), email) {
			continue
		}
		known = true
		if _, included := selected[job.ID]; len(selected) > 0 && !included {
			continue
		}
		if oldest != nil {
			ambiguous = true
		}
		if oldest == nil || job.CreatedAt.Before(oldest.CreatedAt) || job.CreatedAt.Equal(oldest.CreatedAt) && job.ID < oldest.ID {
			oldest = job
		}
	}
	if oldest != nil {
		id = oldest.ID
	}
	return id, known, ambiguous
}

// ActiveAccountOperation is a read-only ownership check for application code
// already running in the scheduler. It does not admit or release an operation.
func (m *Manager) ActiveAccountOperation(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.closing && m.rootCtx.Err() == nil && m.active[id] != nil
}
