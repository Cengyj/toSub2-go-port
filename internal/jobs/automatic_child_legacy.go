package jobs

// HasLegacyAutomaticWork reports old automatic repairs which are still queued
// or own an execution attempt, including terminal status during cleanup. The
// first unified-policy save calls it after pausing automatic dispatch and
// acquiring the exclusive policy fence. It does not cancel, drain, or modify
// a task, and unrelated manual work does not block that migration.
func (m *Manager) HasLegacyAutomaticWork() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	legacy := func(job *Job) bool {
		return isAutomaticRepair(job) && job.Automation == (AutomationRef{})
	}
	for _, job := range m.pending {
		if legacy(job) {
			return true
		}
	}
	for id, job := range m.jobs {
		if legacy(job) && (job.Status == StatusQueued || m.active[id] != nil) {
			return true
		}
	}
	return false
}
