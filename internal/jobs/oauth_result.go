package jobs

import (
	"errors"
	"path/filepath"
)

// OAuthGrantPath identifies an already-issued token result for one operation.
// It contains no authentication state. Older results retain their own paths
// and can still be explicitly completed by the CLI without starting a login.
func OAuthGrantPath(root string, job *Job) string {
	name := "oauth-grant.json"
	if job.OAuthResultID != "" {
		if !safeID(job.OAuthResultID) {
			// Callers must reject invalid metadata before file or network work.
			return ""
		}
		name = "oauth-grant-" + job.OAuthResultID + ".json"
	}
	return filepath.Join(root, job.ID, name)
}

func beginOAuthResult(j *Job) {
	switch j.Operation {
	case "resume", "complete-oauth-grant", "complete-2fa":
		return
	}
	j.OAuthResultID = newID()
}

// OAuthReplacementCommit ties a verified replacement to this operation.
// Until the old block is durably retired, startup needs the issued grant to
// distinguish this login from a pre-existing, superficially compatible file.
func (m *Manager) OAuthReplacementCommit(job *Job) func() error {
	if !job.unsupportedOutput {
		return nil
	}
	id, email, resultID, operationAt := job.ID, job.Email, job.OAuthResultID, job.LastOperationAt
	return func() error {
		m.mu.Lock()
		defer m.mu.Unlock()
		current := m.jobs[id]
		if m.store == nil || current == nil || !current.unsupportedOutput || !safeID(resultID) ||
			current.Email != email || current.OAuthResultID != resultID || !current.LastOperationAt.Equal(operationAt) ||
			current.AuthorizationMethod != AuthorizationMethodChatGPT {
			return errors.New("本次授权与当前任务不匹配，未清理授权结果")
		}
		current.unsupportedOutput = false
		if err := m.persistLocked(); err != nil {
			current.unsupportedOutput = true
			return err
		}
		return nil
	}
}
