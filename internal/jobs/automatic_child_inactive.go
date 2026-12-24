package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"tosub2-go-port/internal/privatefile"
)

// AutomaticChildInactive is an ownership proof for an explicit parent-cycle
// resolution while the caller holds the exclusive policy fence and pipeline
// owner lease. It is never a successful child receipt or proof that a remote
// request was not sent. It does not modify missing/unknown evidence, clear a
// protected grant, admit work, or bypass a later account eligibility check.
func (m *Manager) AutomaticChildInactive(ctx context.Context, ref AutomationRef) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil || !ref.valid() {
		return false, ErrAutomaticChildInvalid
	}
	if m.restorePending || m.lastPersistError != nil {
		return false, ErrAutomaticChildStorage
	}
	record, err := m.readAutomaticChildLocked(ref)
	if err != nil && !errors.Is(err, ErrAutomaticChildNotFound) {
		return false, err
	}
	ids, emails := map[string]bool{}, map[string]bool{}
	if err == nil {
		ids[record.JobID] = true
	}
	include := func(job *Job) error {
		if job.Automation.ChildID == ref.ChildID && job.Automation != ref {
			return ErrAutomaticChildChanged
		}
		if job.Automation == ref || ids[job.ID] {
			ids[job.ID], emails[emailKey(job.Email)] = true, true
		}
		return nil
	}
	// The complete durable aggregate must remain readable. An empty manager
	// after failed initialization is not evidence that a prior child is gone.
	jobs, err := readRetainedMetadata(ctx, m.store.Path("job-meta.json"))
	if err != nil {
		return false, err
	}
	for _, job := range jobs {
		if err := include(job); err != nil {
			return false, err
		}
		if job.Automation == ref && (job.Status == StatusQueued || !automaticTerminalStatus(job.OperationStatus)) {
			return false, nil
		}
	}
	for _, job := range m.jobs {
		if err := include(job); err != nil {
			return false, err
		}
	}
	for _, entry := range m.trash {
		for _, job := range entry.Jobs {
			if err := include(job); err != nil {
				return false, err
			}
		}
	}
	for id := range ids {
		if m.active[id] != nil || containsPending(m.pending, id) || m.restart[id] {
			return false, nil
		}
		if _, preparing := m.inputPreparing[id]; preparing {
			return false, nil
		}
		if job := m.jobs[id]; job != nil && job.Automation == ref && !automaticTerminalStatus(job.OperationStatus) {
			return false, nil
		}
	}
	for email := range emails {
		if m.accountQueries[email] != nil || m.deleting[email] || m.importing[email] || m.emailUse[email] != "" {
			return false, nil
		}
	}
	return true, ctx.Err()
}

// A negative ownership check requires the complete durable v2 aggregate,
// including retained history. Read it without importing jobs or credentials.
func readRetainedMetadata(ctx context.Context, path string) ([]*Job, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrAutomaticChildStorage
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrAutomaticChildStorage
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || privatefile.Verify(file) != nil {
		return nil, ErrAutomaticChildStorage
	}
	data, err := privatefile.ReadSized(file, opened.Size(), int(MetadataJSONLimit), nil)
	if err != nil {
		return nil, ErrAutomaticChildStorage
	}
	var raw recoveryDocument
	if json.Unmarshal(data, &raw) != nil {
		return nil, ErrAutomaticChildStorage
	}
	jobs, err := decodeRetainedMetadata(ctx, raw)
	if err != nil {
		return nil, err
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, after) || opened.Size() != after.Size() || !opened.ModTime().Equal(after.ModTime()) || privatefile.SyncDirectory(filepath.Dir(path)) != nil {
		return nil, ErrAutomaticChildStorage
	}
	return jobs, ctx.Err()
}

func decodeRetainedMetadata(ctx context.Context, raw recoveryDocument) ([]*Job, error) {
	if string(raw["version"]) != "2" || len(raw["jobs"]) == 0 || len(raw["trash"]) == 0 {
		return nil, ErrAutomaticChildStorage
	}
	trash, trashedIDs, trashedEmails, err := decodeTrash(raw["trash"], true)
	if err != nil {
		return nil, ErrAutomaticChildStorage
	}
	var rows []json.RawMessage
	if json.Unmarshal(raw["jobs"], &rows) != nil || rows == nil {
		return nil, ErrAutomaticChildStorage
	}
	jobs, seen := make([]*Job, 0, len(rows)), map[string]bool{}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		job, valid := decodeJobRecord(row, "", true)
		if !valid || !safeAccountID(job.ID) || seen[job.ID] || trashedIDs[job.ID] || trashedEmails[emailKey(job.Email)] {
			return nil, ErrAutomaticChildStorage
		}
		seen[job.ID] = true
		jobs = append(jobs, job)
	}
	for _, entry := range trash {
		jobs = append(jobs, entry.Jobs...)
	}
	return jobs, ctx.Err()
}
