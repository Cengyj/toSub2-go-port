package jobs

import (
	"crypto/sha256"
	"encoding/base64"
	"sort"
	"strconv"
	"time"
)

// Only display metadata edits may carry a query version forward.
// Match the exact row timestamp so any other mutation automatically retires
// the exception. Snapshots can share the immutable pair.
type displayUpdate struct {
	At      time.Time `json:"at"`
	QueryAt time.Time `json:"queryAt"`
}

func (j *Job) queryUpdatedAt() time.Time {
	if edit := j.displayUpdate; edit != nil && edit.At.Equal(j.UpdatedAt) {
		return edit.QueryAt
	}
	return j.UpdatedAt
}

// QueryUpdatedAt excludes display-only changes when comparing the row to a
// previously verified subscription observation.
func (j *Job) QueryUpdatedAt() time.Time { return j.queryUpdatedAt() }

func (j *Job) markDisplayUpdate() {
	edit := &displayUpdate{At: time.Now().UTC(), QueryAt: j.queryUpdatedAt()}
	j.displayUpdate, j.UpdatedAt = edit, edit.At
}

// QueryAccount contains only the account identity/version and authorization
// eligibility needed by read-only services. It never copies credential input,
// prompts, diagnostics, logs, grants or temporary enrollment material.
// UpdatedAt is the last update relevant to a query, excluding display edits.
type QueryAccount struct {
	ID, Email, Status, AuthorizationMethod                   string
	CreatedAt, UpdatedAt, LastOperationAt                    time.Time
	Attempts                                                 int
	ResultSaved, ProxyConfigured, RecoveryBlocked, Executing bool
}

func (j *Job) queryAccount() QueryAccount {
	return QueryAccount{ID: j.ID, Email: j.Email, Status: j.Status, AuthorizationMethod: j.AuthorizationMethod,
		CreatedAt: j.CreatedAt, UpdatedAt: j.queryUpdatedAt(), LastOperationAt: j.LastOperationAt, Attempts: j.Attempts,
		ResultSaved: j.ResultSaved, ProxyConfigured: j.ProxyConfigured, RecoveryBlocked: j.TOTPRecoveryPending || j.TOTPCredentialInvalidated}
}

// AccountVersion joins an already captured directory row to observations.
// It needs no file reads, carries no plaintext identity in the status API,
// and is independent of the grant revision and its on-disk cache format.
func (j *Job) AccountVersion() string { return j.queryAccount().AccountVersion() }

// AccountRecordVersion is stable while a job emits events. A history request
// follows that record, not a particular operation or authorization.
func (j *Job) AccountRecordVersion() string {
	return j.recordVersionAt(j.CreatedAt)
}

func (j *Job) recordVersionAt(created time.Time) string {
	var buf [192]byte
	data := strconv.AppendQuote(buf[:0], j.ID)
	data = strconv.AppendQuote(data, emailKey(j.Email))
	return opaqueAccountVersion(created.UTC().AppendFormat(append(data, '|'), time.RFC3339Nano))
}

func (a QueryAccount) AccountVersion() string {
	method, err := NormalizeAuthorizationMethod(a.AuthorizationMethod)
	if err != nil {
		method = AuthorizationMethodUnsupported
	}
	var buf [256]byte
	data := strconv.AppendQuote(buf[:0], a.ID)
	data = strconv.AppendQuote(data, emailKey(a.Email))
	data = strconv.AppendQuote(data, method)
	data = strconv.AppendInt(data, int64(a.Attempts), 10)
	for _, at := range [...]time.Time{a.CreatedAt, a.LastOperationAt, a.UpdatedAt} {
		data = at.UTC().AppendFormat(append(data, '|'), time.RFC3339Nano)
	}
	data = strconv.AppendBool(data, a.ResultSaved)
	data = strconv.AppendBool(data, a.ProxyConfigured)
	data = strconv.AppendBool(data, a.RecoveryBlocked)
	return opaqueAccountVersion(data)
}

func opaqueAccountVersion(data []byte) string {
	sum := sha256.Sum256(data)
	// This opaque version also travels in URLs, headers and every off-page
	// selection. Keep the full digest without hex expansion or escaping.
	var dst [44]byte
	return string(base64.RawURLEncoding.AppendEncode(dst[:0], sum[:]))
}

func (m *Manager) queryAccountLocked(j *Job, running bool) QueryAccount {
	account := j.queryAccount()
	account.Executing = running && m.active[j.ID] != nil
	return account
}

// QueryAccount returns the same detached projection as QueryAccounts for one
// exact Job ID. Do not substitute another history with the same email.
func (m *Manager) QueryAccount(id string) (QueryAccount, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[id]
	if j == nil {
		return QueryAccount{}, false
	}
	return m.queryAccountLocked(j, !m.closing && m.rootCtx.Err() == nil), true
}

func (m *Manager) QueryAccounts() []QueryAccount {
	m.mu.Lock()
	out := make([]QueryAccount, 0, len(m.jobs))
	running := !m.closing && m.rootCtx.Err() == nil
	for _, j := range m.jobs {
		out = append(out, m.queryAccountLocked(j, running))
	}
	m.mu.Unlock()
	// This view contains only copied scalar values. Sorting cannot observe
	// or delay later account changes once the consistent snapshot is captured.
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// ReplenishmentAccounts selects the same representative as the directory
// before ordering candidates. A blocked or failed login must not take the
// first slot on every tick. Keep the original order for untouched accounts,
// then revisit prior preparations for this target least recently used first.
func (m *Manager) ReplenishmentAccounts(target string) []QueryAccount {
	m.mu.Lock()
	latest := m.latestAccountsLocked()
	rows := make([]QueryAccount, len(latest))
	first, last := 0, len(rows)
	running := !m.closing && m.rootCtx.Err() == nil
	for _, j := range latest {
		if j.Automation.Purpose == AutomaticPurposeReplenishAccount && j.Automation.Target == target {
			last--
			rows[last] = m.queryAccountLocked(j, running)
		} else {
			rows[first] = m.queryAccountLocked(j, running)
			first++
		}
	}
	m.releaseAccountScratchLocked(latest)
	m.mu.Unlock()

	newest := func(a, b QueryAccount) bool {
		return a.CreatedAt.After(b.CreatedAt) || a.CreatedAt.Equal(b.CreatedAt) && a.ID > b.ID
	}
	sort.Slice(rows[:first], func(i, j int) bool { return newest(rows[i], rows[j]) })
	retry := rows[last:]
	sort.Slice(retry, func(i, j int) bool {
		a, b := retry[i], retry[j]
		return a.LastOperationAt.Before(b.LastOperationAt) || a.LastOperationAt.Equal(b.LastOperationAt) && newest(a, b)
	})
	return rows
}
