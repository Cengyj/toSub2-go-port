package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"tosub2-go-port/internal/accountlock"
)

// An existing directory manifest must identify one active v2 job matching
// the directory. Unsupported or ambiguous metadata never authorizes an
// import, including through an otherwise recoverable file beside it.
func discoverDirectoryJob(ctx context.Context, root, id string, startup bool) *Job {
	path := filepath.Join(root, id, "job-meta.json")
	raw, err := readRegularJSON(path)
	if err == nil {
		rows, exclusive, err := decodeDirectoryOwners(ctx, id, raw)
		if err != nil || !exclusive || emailKey(rows[0].Email) == "" {
			return nil
		}
		// A CLI command publishes its aggregate before doing any work.
		// Wait for a later scan if that command is still updating the result.
		identity, err := accountlock.DirectoryIdentity(root)
		if err != nil {
			return nil
		}
		unlock, err := accountlock.Acquire(accountPublicationOrigin, identity+"/"+emailKey(rows[0].Email))
		if err != nil {
			return nil
		}
		current, err := readRegularJSON(path)
		if unlock() != nil || err != nil || !bytes.Equal(raw, current) {
			return nil
		}
		return rows[0]
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if email, _, _ := inspectRecoveryExport(root, id, ""); email != "" {
		return &Job{ID: id, Email: email}
	}
	// Startup also recovers interrupted reset evidence without an export.
	if startup {
		b, err := readRegularJSON(filepath.Join(root, id, "totp-setup-result.json"))
		var result map[string]any
		if err == nil && json.Unmarshal(b, &result) == nil && resultBool(result, "reset_totp_requested") {
			if email := resultString(result, "email"); email != "" {
				return &Job{ID: id, Email: email}
			}
		}
	}
	return nil
}

// SyncOutputs discovers CLI outputs without reloading existing live records.
// Disk and credential reads run without holding the scheduler's global lock.
func (m *Manager) SyncOutputs(ctx context.Context, force bool) (scanErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.store == nil {
		return nil
	}
	// Register before waiting for the single scanner. Shutdown closes
	// admission under the same lock, then waits for both the reservation
	// and the gate to be released. No disk read holds the manager lock.
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return context.Canceled
	}
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()
	select {
	case m.importGate <- struct{}{}:
		defer func() { <-m.importGate }()
	case <-ctx.Done():
		return ctx.Err()
	case <-m.rootCtx.Done():
		return m.rootCtx.Err()
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.rootCtx, cancel)
	defer stop()
	defer cancel()
	m.mu.Lock()
	if m.restorePending {
		m.mu.Unlock()
		return errRecoveryPending
	}
	if m.closing || (!force && time.Since(m.lastOutputSyncAt) < 2*time.Second) {
		m.mu.Unlock()
		return nil
	}
	m.lastOutputSyncAt = time.Now()
	vault := m.vault
	acquire := m.accountOperationLease
	m.mu.Unlock()
	// Only a completed scan may clear a previous warning. A throttled read
	// or a maintenance refusal has no new evidence about local outputs.
	defer func() {
		m.mu.Lock()
		m.outputSyncIncomplete = scanErr != nil
		m.mu.Unlock()
	}()
	entries, err := os.ReadDir(m.store.Root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !safeAccountID(entry.Name()) {
			continue
		}
		id := entry.Name()
		m.mu.Lock()
		_, exists := m.jobs[id]
		retained := m.trashContainsLocked(id, "") || !exists && m.accountAliasLocked(id)
		m.mu.Unlock()
		if exists || retained {
			continue
		}
		job := discoverDirectoryJob(ctx, m.store.Root, id, false)
		if job == nil {
			continue
		}
		restoreCredentialPresentation(job)
		key := emailKey(job.Email)
		m.mu.Lock()
		_, exists = m.jobs[id]
		if exists || m.trashContainsLocked(id, key) || m.accountAliasLocked(id) || m.closing || m.deleting[key] || m.importing[key] || m.emailUse[key] != "" {
			m.mu.Unlock()
			continue
		}
		if m.accountQueries[key] != nil {
			m.cancelAccountQueryLocked(key)
			m.mu.Unlock()
			continue
		}
		// Reserve this account so recovery cannot overwrite credentials while a
		// login, deletion, or another explicit account operation is in progress.
		m.importing[key] = true
		m.mu.Unlock()
		importCtx, importCancel := context.WithTimeout(ctx, 3*time.Second)
		err := m.prepareRestoredJob(importCtx, id, job, vault, acquire)
		importCancel()
		m.mu.Lock()
		delete(m.importing, key)
		_, exists = m.jobs[id]
		info, diskErr := os.Lstat(filepath.Join(m.store.Root, id))
		if err == nil && diskErr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 && !exists && !m.trashContainsLocked(id, key) && !m.accountAliasLocked(id) && !m.closing && ctx.Err() == nil {
			m.jobs[id] = job
			if saveErr := m.persistLocked(); saveErr != nil {
				// A replaced document already includes this record. Keep it
				// reachable, skip cleanup and never re-import it on the next poll.
				if metadataReplaced(saveErr) {
					m.discoveryUnconfirmed = true
				} else {
					delete(m.jobs, id)
					m.removePendingLocked(id)
				}
				err = saveErr
			} else {
				err = m.cleanupRestoredResults(job)
			}
		}
		m.mu.Unlock()
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return ctx.Err()
}
