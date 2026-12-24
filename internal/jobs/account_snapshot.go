package jobs

import (
	"sort"
	"time"
)

// MatchesAccountIdentity uses the same grouping as the directory. Unicode
// simple folding alone can merge two distinct mailbox keys. A paused legacy
// history may have no creation time and can only match its explicit zero.
func (j *Job) MatchesAccountIdentity(id, email string, createdAt time.Time) bool {
	return j != nil && j.ID == id && emailKey(j.Email) == emailKey(email) && j.CreatedAt.Equal(createdAt)
}

// AccountOperationTime preserves the legacy fallback when the operation
// timestamp was omitted. A later expiry edit did not start a new operation.
func (j *Job) AccountOperationTime() time.Time {
	if j.LastOperationAt.IsZero() {
		return j.queryUpdatedAt()
	}
	return j.LastOperationAt
}

// SameAccountOperation compares a returned snapshot with the account selected
// before an asynchronous read. A method omitted in an old job denotes the
// default. A different method, attempt or recovery state is never a display edit.
func (j *Job) SameAccountOperation(expected *Job) bool {
	if expected == nil || !j.MatchesAccountIdentity(expected.ID, expected.Email, expected.CreatedAt) {
		return false
	}
	if j.AuthorizationMethod != expected.AuthorizationMethod {
		if _, err := NormalizeAuthorizationMethod(j.AuthorizationMethod); err != nil {
			return false
		}
		if _, err := NormalizeAuthorizationMethod(expected.AuthorizationMethod); err != nil {
			return false
		}
	}
	// Publishing another result need not advance LastOperationAt, and a
	// display edit need not invalidate an ongoing private read. Use the same
	// metadata exception as the directory and query leases, even on new jobs.
	return j.Attempts == expected.Attempts && j.LastOperationAt.Equal(expected.LastOperationAt) &&
		j.queryUpdatedAt().Equal(expected.queryUpdatedAt()) && j.ProxyConfigured == expected.ProxyConfigured &&
		j.OAuthResultID == expected.OAuthResultID && j.ResultSaved == expected.ResultSaved &&
		j.TOTPRecoveryPending == expected.TOTPRecoveryPending && j.TOTPCredentialInvalidated == expected.TOTPCredentialInvalidated
}

// MatchesAccountOperation checks a retained job immediately before releasing
// private results. It needs no history, logs or copies of the input. Display
// metadata can change independently of the account and its operation.
func (m *Manager) MatchesAccountOperation(expected *Job) bool {
	if expected == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.jobs[expected.ID]
	return current.SameAccountOperation(expected) && !m.deleting[emailKey(current.Email)]
}

// AccountSnapshot is a read-only account-list projection. Availability and
// queue position are captured with the account under one lock; no credential,
// recovery file, or network request is read to produce it. Job contains no
// input, temporary enrollment material, or historical log tail.
type AccountSnapshot struct {
	Job               *Job
	PasswordAvailable bool
	TOTPAvailable     bool
	AutoEmailOTP      bool
	QueuePosition     int
}

// AccountStatistics counts the latest record for each normalized email.
// Available retains the existing saved-result display contract; it does not
// replace the live authorization and recovery checks before an operation.
type AccountStatistics struct {
	Active, Queued, Completed, Available int
}

// AccountSummary reports the number of locally known accounts. Discovery
// may be temporarily incomplete even though those accounts remain usable.
type AccountSummary struct {
	Total               int
	DiscoveryIncomplete bool
}

// AccountListSnapshot keeps global counts and the matched account views at
// the same manager state. It carries no HTTP pagination or execution authority.
type AccountListSnapshot struct {
	Accounts []AccountSnapshot
	AccountSummary
	Stats        AccountStatistics
	Cancellation CancellationScope
}

// PublicAccounts selects the newest record per normalized email without
// cloning historical records. History remains available through List/Get and
// the explicit log API. Its ordering matches the console's existing contract:
// newest creation first, with descending ID as the deterministic tie breaker.
func (m *Manager) PublicAccounts() []AccountSnapshot {
	return m.PublicAccountsFiltered(nil).Accounts
}

const maxAccountScratchJobs = 4096

// PublicAccountSummary returns the unfiltered navigation count. It shares
// identity rules and scratch ownership with full pages, without materializing
// queue, presentation, availability or selection data.
func (m *Manager) PublicAccountSummary() AccountSummary {
	m.mu.Lock()
	latest := m.latestAccountsLocked()
	summary := m.accountSummaryLocked(latest)
	m.releaseAccountScratchLocked(latest)
	m.mu.Unlock()
	return summary
}

func (m *Manager) accountSummaryLocked(latest map[string]*Job) AccountSummary {
	return AccountSummary{Total: len(latest), DiscoveryIncomplete: m.outputSyncIncomplete || m.discoveryUnconfirmed}
}

func (m *Manager) latestAccountsLocked() map[string]*Job {
	// Reuse only the empty table under mu. Always rebuild it from the live
	// jobs, and never retain a large table or an account between polls.
	latest := m.accountScratch
	if latest == nil || len(m.jobs) > maxAccountScratchJobs {
		latest = make(map[string]*Job, len(m.jobs))
	}
	for _, job := range m.jobs {
		key := emailKey(job.Email)
		previous := latest[key]
		if previous == nil || newerAccountRecord(job, previous) {
			latest[key] = job
		}
	}
	return latest
}

func (m *Manager) releaseAccountScratchLocked(latest map[string]*Job) {
	if !m.closing && len(m.jobs) <= maxAccountScratchJobs {
		clear(latest)
		m.accountScratch = latest
	} else {
		m.accountScratch = nil
	}
}

// PublicAccountsFiltered builds full public views only for matching emails.
// Empty or whitespace-only filters keep the existing all-accounts contract.
// Counts include all latest accounts, independently of the requested filter.
func (m *Manager) PublicAccountsFiltered(emails []string) AccountListSnapshot {
	wanted := make(map[string]bool, len(emails))
	for _, email := range emails {
		if key := emailKey(email); key != "" {
			wanted[key] = true
		}
	}
	m.mu.Lock()
	latest := m.latestAccountsLocked()
	positions := make(map[string]int, len(m.pending))
	for i, job := range m.pending {
		if job.Status == StatusQueued {
			positions[job.ID] = i + 1
		}
	}
	capacity := len(latest)
	if len(wanted) > 0 {
		capacity = min(capacity, len(wanted))
	}
	result := AccountListSnapshot{Accounts: make([]AccountSnapshot, 0, capacity), AccountSummary: m.accountSummaryLocked(latest)}
	result.Cancellation, _ = m.cancellationScopeLocked()
	knownSecrets := make([][]string, 0, capacity)
	for email, job := range latest {
		if job.ResultSaved && !job.TOTPRecoveryPending && !job.TOTPCredentialInvalidated {
			result.Stats.Available++
		}
		switch {
		case IsActiveStatus(job.Status):
			result.Stats.Active++
		case job.Status == StatusQueued:
			result.Stats.Queued++
		case job.Status == StatusSucceeded:
			result.Stats.Completed++
		}
		if len(wanted) > 0 && !wanted[email] {
			continue
		}
		password, _ := job.Input["password"].(string)
		totp, _ := job.Input["totpSecret"].(string)
		view := *job
		view.Logs, view.LogEntries = nil, nil
		// Capture the complete redaction context before discarding private
		// input. Every mutable public field is detached while holding the lock.
		knownSecrets = append(knownSecrets, jobKnownSecrets(job))
		result.Accounts = append(result.Accounts, AccountSnapshot{
			Job:               clonePublicJob(&view),
			PasswordAvailable: password != "",
			TOTPAvailable:     totp != "",
			AutoEmailOTP:      job.MailAPIURL != "",
			QueuePosition:     positions[job.ID],
		})
	}
	m.releaseAccountScratchLocked(latest)
	m.mu.Unlock()
	for i, account := range result.Accounts {
		sanitizePublicJobSnapshot(account.Job, knownSecrets[i], nil)
	}
	sort.Slice(result.Accounts, func(i, j int) bool {
		return newerAccountRecord(result.Accounts[i].Job, result.Accounts[j].Job)
	})
	return result
}

func newerAccountRecord(a, b *Job) bool {
	return a.CreatedAt.After(b.CreatedAt) || a.CreatedAt.Equal(b.CreatedAt) && a.ID > b.ID
}
