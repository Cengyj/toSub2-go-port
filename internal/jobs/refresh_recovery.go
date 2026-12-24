package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const refreshRecoveryFilename = ".sub2api-import-oauth.json.refresh-grant-recovery.json"
const refreshRecoveryStage = "refresh_output_pending"

// Even an unreadable or malformed recovery file must prevent a fresh login
// or reuse of an already-rotated token. Its contents never enter Job.
func hasRefreshRecovery(root, id string) bool {
	if root == "" || !safeID(id) {
		return false
	}
	_, err := os.Lstat(filepath.Join(root, id, refreshRecoveryFilename))
	return !errors.Is(err, os.ErrNotExist)
}

// pendingRefreshOperation is only a routing hint. The production runner owns
// all identity, permissions, hash and grant validation before replacing output.
func pendingRefreshOperation(root, id, previous string) string {
	if !hasRefreshRecovery(root, id) {
		return ""
	}
	switch op := strings.ToLower(strings.TrimSpace(previous)); op {
	case "refresh", "regenerate", "reauthorize":
		return op
	default:
		return "refresh"
	}
}

func (m *Manager) pendingRefreshOperation(job *Job) string {
	if m.store == nil || job == nil {
		return ""
	}
	return pendingRefreshOperation(m.store.Root, job.ID, job.Operation)
}

// CheckInventoryAccount checks the live export boundary, then all retained
// jobs for this account. A newer import cannot hide another job's ownership.
func (m *Manager) CheckInventoryAccount(ctx context.Context, email string) (busy bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// Keep the second live TOTP generation check and the inventory view
	// under one lock. Neither the first snapshot nor a previous admission
	// can stand in for current ownership and fresh recovery evidence.
	account := inventoryAccount{trimmed: strings.TrimSpace(email)}
	if err := m.checkTOTPExportContext(ctx, "", email, false, &account); err != nil {
		return false, err
	}
	if account.busy {
		return true, nil
	}
	return false, account.checkRefreshRecovery(ctx)
}

type inventoryAccount struct {
	root, trimmed string
	ids           []string
	busy          bool
}

// Only refresh recovery and job ownership include legacy Unicode folding.
// The TOTP export gate uses the manager's canonical email key alone.
func (a *inventoryAccount) matches(candidate string, sameKey bool) bool {
	return sameKey || strings.EqualFold(strings.TrimSpace(candidate), a.trimmed)
}

func (a *inventoryAccount) checkPendingLocked(m *Manager, key string) {
	// Resumption after interactive input can queue a job in working status.
	if a.busy || len(a.ids) == 0 {
		return
	}
	for _, job := range m.pending {
		if a.matches(job.Email, emailKey(job.Email) == key) {
			a.busy = true
			return
		}
	}
}

// CheckRefreshRecovery checks only recovery evidence, independent of activity.
func (m *Manager) CheckRefreshRecovery(email string) error {
	key := emailKey(email)
	a := inventoryAccount{trimmed: strings.TrimSpace(email)}
	m.mu.Lock()
	if m.store != nil {
		a.root = m.store.Root
	}
	for _, j := range m.jobs {
		if a.matches(j.Email, emailKey(j.Email) == key) {
			a.ids = append(a.ids, j.ID)
		}
	}
	m.mu.Unlock()
	return a.checkRefreshRecovery(context.Background())
}

func (a inventoryAccount) checkRefreshRecovery(ctx context.Context) error {
	for _, id := range a.ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if hasRefreshRecovery(a.root, id) {
			return errors.New("授权刷新有未完成的恢复记录")
		}
	}
	return ctx.Err()
}
