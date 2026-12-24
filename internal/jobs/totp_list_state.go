package jobs

import "time"

// TOTPListState is a read-only presentation result. It grants no execution or
// export authority; commands still run their live credential and journal gates.
type TOTPListState struct {
	CompletionPending bool
	ExportPending     bool
	CompletionError   error
	// OperationInFlight means a same-email setup, reset or local completion
	// still owns a queue entry or runner. It is independent of recovery evidence:
	// normal in-flight work is isolated too, and cancellation retains runner
	// ownership until cleanup returns. A saved status alone proves no owner.
	OperationInFlight bool
	// OwnOperationAt identifies the existing presentation generation only
	// when this row owns a TOTP operation. Peers and retained status fields
	// cannot supply it. This timestamp grants no execution authority.
	OwnOperationAt time.Time
}

func (m *Manager) totpRelatedJobsLocked(email string) []*Job {
	key := emailKey(email)
	var related []*Job
	for _, job := range m.jobs {
		if emailKey(job.Email) == key {
			related = append(related, job)
		}
	}
	return related
}

// TOTPListStates groups all retained history once. Each selected account's
// actual private journal is inspected on every call; there is no persistent
// cache that could hide new cross-process recovery evidence. Healthy lists
// never open the credential store. Valid completions use the existing exact
// completion gate, restricted to the already collected account history.
func (m *Manager) TOTPListStates(ids []string) map[string]TOTPListState {
	m.mu.Lock()
	defer m.mu.Unlock()
	// A group's presence is the filter. Record a requested ID once in the
	// result, even if the page repeats it or another history shares its email.
	groups := make(map[string][]*Job, len(ids))
	states := make(map[string]TOTPListState, len(ids))
	for _, id := range ids {
		if job := m.jobs[id]; job != nil {
			groups[emailKey(job.Email)] = nil
			states[id] = TOTPListState{}
		}
	}
	if len(states) == 0 {
		return states
	}
	for _, job := range m.jobs {
		key := emailKey(job.Email)
		if related, wanted := groups[key]; wanted {
			groups[key] = append(related, job)
		}
	}
	pendingIDs := make(map[string]bool, len(m.pending))
	for _, job := range m.pending {
		pendingIDs[job.ID] = true
	}
	for email, related := range groups {
		var blocked, inFlight bool
		for _, job := range related {
			path := m.totpJournalToCheckLocked(job)
			pending := path != "" && m.totpResetCompletionPendingLocked(job)
			owned := pendingIDs[job.ID] || m.active[job.ID] != nil
			ownOperation := owned && totpOperation(job.Operation)
			inFlight = inFlight || ownOperation
			if state, wanted := states[job.ID]; wanted && (pending || ownOperation) {
				state.CompletionPending = pending
				if ownOperation {
					state.OwnOperationAt = job.LastOperationAt
				}
				states[job.ID] = state
			}
			// Setup ownership explains an existing journal gate, but does not
			// introduce the reset-only export gate before such evidence exists.
			if pending || job.TOTPRecoveryPending || job.TOTPCredentialInvalidated || resetOperation(job.Operation) && owned {
				blocked = true
			}
			blocked = blocked || m.unresolvedTOTPJournalAtLocked(job, email, path)
		}
		if !blocked && !inFlight {
			continue
		}
		for _, job := range related {
			state, wanted := states[job.ID]
			if !wanted {
				continue
			}
			state.ExportPending, state.OperationInFlight = blocked, inFlight
			if state.CompletionPending {
				state.CompletionError = m.canCompleteTOTPResetForJobsLocked(job.ID, true, related, pendingIDs)
			}
			states[job.ID] = state
		}
	}
	return states
}
