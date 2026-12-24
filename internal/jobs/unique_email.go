package jobs

import (
	"errors"
	"reflect"
	"slices"
	"time"
)

// SubmitUniqueEmail performs the legacy console's find-or-update operation in
// the same critical section as creation. Concurrent batch and single requests
// therefore produce one record for each normalized email address.
func (m *Manager) SubmitUniqueEmail(spec Spec) (job *Job, created bool, err error) {
	// Validate the supplied identity before email deduplication. A reference
	// from another resource namespace must never select or modify an account
	// merely because its display email matches an existing job.
	if spec.ID != "" && !safeAccountID(spec.ID) {
		return nil, false, errors.New("invalid job id")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.admissionPaused {
		return nil, false, ErrAdmissionPaused
	}
	manualExpiry, expiryProvided, err := manualExpiryForValues("", spec.Input)
	if err != nil {
		return nil, false, err
	}
	if _, err := AuthorizationMethodForValues("", spec.Input); err != nil {
		return nil, false, err
	}
	if m.closing || m.rootCtx.Err() != nil {
		return nil, false, errors.New("job manager is shutting down")
	}
	key := emailKey(spec.Email)
	if m.trashContainsLocked(spec.ID, key) {
		return nil, false, ErrAccountInTrash
	}
	if key == "" {
		return nil, false, errors.New("email is required")
	}
	if m.deleting[key] || m.importing[key] {
		return nil, false, errors.New("account is being deleted or restored")
	}
	existing := m.findByEmailLocked(key)
	if existing != nil {
		if err := m.checkSubmissionDirectoryLocked(spec); err != nil {
			return nil, false, err
		}
		if len(spec.Input) == 0 {
			return cloneJob(existing), false, nil
		}
		// A batch may repeat profile values alongside a new expiry. Only a
		// display edit can keep the current operation and query. Additional
		// changed inputs must still go through normal update validation.
		changed, displayOnly := false, expiryProvided
		for name, value := range spec.Input {
			if name == "manualExpiresAt" {
				continue
			}
			previous := existing.Input[name]
			if value == "" && previous == nil || reflect.DeepEqual(value, previous) {
				continue
			}
			displayOnly = false
			if name == "authorizationMethod" || slices.Contains(credentialInputKeys, name) {
				changed = true
				break
			}
		}
		if onlyManualExpiryValues(spec.Input) || spec.ImportOnly && displayOnly {
			updated, err := m.setManualExpiryLocked(m.rootCtx, existing.ID, manualExpiry)
			return updated, false, err
		}
		var beforeImport *Job
		if spec.ImportOnly {
			if !changed && (!expiryProvided || existing.ManualExpiresAt == manualExpiry) {
				return cloneJob(existing), false, nil
			}
			for _, related := range m.jobs {
				if emailKey(related.Email) == key && (related.Status == StatusQueued || m.active[related.ID] != nil || containsPending(m.pending, related.ID)) {
					return nil, false, errors.New("账号正在执行或排队，请等待任务结束后再导入修改资料")
				}
			}
			beforeImport = cloneJob(existing)
			if err := m.archiveAutomaticChildLocked(existing); err != nil {
				return nil, false, err
			}
			existing.Automation, existing.AutomationResultSaved, existing.automaticReceiptFinal = AutomationRef{}, false, false
			existing.LastOperationType, existing.LastOperationAt = "account_update", time.Now().UTC()
		}
		updated, err := m.updateLocked(existing.ID, spec.Input)
		if err != nil && beforeImport != nil {
			*existing = *beforeImport
		}
		if err == nil && changed && !spec.ImportOnly {
			if cancel, active := m.active[existing.ID]; active {
				// Requeue only after the previous runner has released its browser,
				// transport and email lock; no two identities overlap.
				// Until then the operation timestamp still belongs to the old
				// runner. Every accepted change supersedes older stop selections.
				existing.restartRevision++
				updated.restartRevision = existing.restartRevision
				m.restart[existing.ID] = true
				cancel.cancel()
			}
		}
		return updated, false, err
	}
	job, err = m.submitLocked(spec)
	return job, err == nil, err
}
