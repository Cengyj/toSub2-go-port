package jobs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"tosub2-go-port/internal/protocol"
)

// OAuthGrantPath only addresses the issued result of a specific operation.
// Explicit CLI completion supplies its own path outside this lookup.
func OAuthGrantPath(root string, job *Job) string {
	if !safeID(job.OAuthResultID) {
		return ""
	}
	return filepath.Join(root, job.ID, "oauth-grant-"+job.OAuthResultID+".json")
}

func savedOAuthGrantAvailable(root, id, email, resultID string) bool {
	path := OAuthGrantPath(root, &Job{ID: id, OAuthResultID: resultID})
	if path == "" {
		return false
	}
	owner, supported, err := inspectIssuedGrant(path)
	return err == nil && supported && strings.EqualFold(owner, email)
}

// Identity is also needed for safe deletion. A storage error must not be
// mistaken for an absent owner, even when no operation can use this file.
func inspectIssuedGrant(path string) (owner string, supported bool, readErr error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	grant, err := protocol.ReadSavedOAuthGrant(path)
	if err != nil {
		var pathErr *os.PathError
		if !errors.Is(err, os.ErrNotExist) && errors.As(err, &pathErr) {
			return "", false, err
		}
		return "", false, nil
	}
	return grant.Email, grant.ClientID == protocol.DefaultCodexClientID && grant.AuthorizationMethod == AuthorizationMethodChatGPT, nil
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
