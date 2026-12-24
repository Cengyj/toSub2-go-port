package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/privatefile"
)

const (
	AutomaticPurposeRepair401        = "repair401"
	AutomaticPurposeReplenishAccount = "replenish-account"
)

var (
	ErrAutomaticChildNotFound    = errors.New("automatic child has no admission receipt")
	ErrAutomaticChildChanged     = errors.New("automatic child or account operation changed")
	ErrAutomaticChildStorage     = errors.New("automatic child receipt could not be confirmed")
	ErrAutomaticChildInvalid     = errors.New("invalid automatic child request")
	ErrAutomaticChildNotAdmitted = errors.New("automatic child was not admitted")
)

// AutomationRef is non-secret provenance, not authority by itself. The
// application guard must confirm its cycle, phase, saved policy and connection.
type AutomationRef struct {
	CycleID        string `json:"cycleId"`
	ChildID        string `json:"childId"`
	Purpose        string `json:"purpose"`
	PolicyRevision int64  `json:"policyRevision"`
	Target         string `json:"target"`
	ConfigRevision string `json:"configRevision"`
}

type AutomaticChildRequest struct {
	Ref                   AutomationRef
	JobID                 string
	Backend               string
	DeferUpload           bool
	Values                map[string]any
	RemoteAccountIDs      []int
	RemotePlanTypes       []string
	ExpectedOperationAt   time.Time
	ExpectedOAuthResultID string
}

// Settled describes this child's preparation/repair phase only. For a deferred
// account preparation it never asserts remote capacity or an upload receipt.
// ExecutionDone and NeedsReview are independent: a stopped HTTP request can
// still have an unknown delivery or an unfinished protected local recovery.
type AutomaticChildState struct {
	Ref                    AutomationRef `json:"ref"`
	JobID                  string        `json:"jobId"`
	OperationAt            time.Time     `json:"operationAt,omitzero"`
	OAuthResultID          string        `json:"oauthResultId,omitempty"`
	Status                 string        `json:"status"`
	Code                   string        `json:"code,omitempty"`
	Admitted               bool          `json:"admitted"`
	ExecutionDone          bool          `json:"executionDone"`
	Settled                bool          `json:"settled"`
	PersistenceConfirmed   bool          `json:"persistenceConfirmed"`
	AuthorizationSaved     bool          `json:"authorizationSaved"`
	UploadStatus           string        `json:"uploadStatus,omitempty"`
	RejectedRepairRevision string        `json:"rejectedRepairRevision,omitempty"`
	NeedsReview            bool          `json:"needsReview"`
	FinishedAt             time.Time     `json:"finishedAt,omitzero"`
}

type automaticChildRecord struct {
	Schema      int  `json:"schema"`
	DeferUpload bool `json:"deferUpload"`
	AutomaticChildState
}

func notAdmitted(err error) error { return errors.Join(ErrAutomaticChildNotAdmitted, err) }

// Account replenishment prepares a grant only. Imported account inputs may
// contain a former repair workflow, so normalize after that merge as well as
// the current action input. The application's saved target policy is separate.
func deferredAutomaticLoginValues(values map[string]any) map[string]any {
	values = cloneMap(values)
	if values == nil {
		values = make(map[string]any)
	}
	for _, key := range []string{"sub2apiConfig", "cpaConfig", "uploadTarget", "cpaRepairAccountId", "cpaRepairFilename", "sub2RepairID", "sub2RepairIdentity", "sub2RepairRevision", "totpIntentId"} {
		delete(values, key)
	}
	for _, key := range []string{"uploadAfterRelogin", "uploadAfterTotp", "reloginAfterTotp", "logoutAllDevicesAfterTotp", "resetTotp"} {
		values[key] = false
	}
	return values
}

func automaticTerminalStatus(status string) bool {
	switch status {
	case "succeeded", "failed", "canceled", "skipped", "interrupted", "superseded":
		return true
	}
	return false
}

func automaticUploadPending(status string) bool {
	switch status {
	case "unknown", "recovery_unconfirmed", "pending", "running":
		return true
	}
	return false
}

// ConfirmedTerminal is the shared boundary for the worker receipt, its
// cached parent projection and deferred account preparation. A failed or
// canceled worker may be terminal, but an uncertain upload cannot be.
func (s AutomaticChildState) ConfirmedTerminal() bool {
	if !s.Settled || !s.ExecutionDone || !s.PersistenceConfirmed || s.NeedsReview || s.FinishedAt.IsZero() || automaticUploadPending(s.UploadStatus) {
		return false
	}
	if !s.Admitted {
		return s.Status == "not_admitted"
	}
	return automaticTerminalStatus(s.Status)
}

func (s AutomaticChildState) failedSub2Login() bool {
	return s.Ref.Target == UploadTargetSub2API && s.Ref.Purpose == AutomaticPurposeRepair401 &&
		s.ConfirmedTerminal() && s.Status == StatusFailed && !s.AuthorizationSaved && s.UploadStatus == "skipped"
}

func (m *Manager) automaticGrantRecoveryPending(job *Job) bool {
	if m.store == nil || job.AutomationResultSaved {
		return false
	}
	path := OAuthGrantPath(m.store.Root, job)
	if path == "" {
		return true
	}
	// A failed read is not evidence that an issued grant never existed.
	// Only the explicit completion path validates its private content. Even
	// a malformed, inaccessible or non-regular result must retain the fence.
	_, err := os.Lstat(path)
	return !errors.Is(err, os.ErrNotExist)
}

func (r AutomationRef) valid() bool {
	return safeID(r.CycleID) && safeID(r.ChildID) && r.PolicyRevision >= 0 && r.PolicyRevision < 1<<53-1 &&
		(r.Target == UploadTargetCPA || r.Target == UploadTargetSub2API) && strings.TrimSpace(r.ConfigRevision) == r.ConfigRevision &&
		r.ConfigRevision != "" && len(r.ConfigRevision) <= 256 &&
		(r.Purpose == AutomaticPurposeRepair401 || r.Purpose == AutomaticPurposeReplenishAccount)
}

func (m *Manager) automaticChildPath(id string) string {
	return filepath.Join(m.store.Root, "pool-children-v1", id+".json")
}

func (m *Manager) readAutomaticChildLocked(ref AutomationRef) (automaticChildRecord, error) {
	var record automaticChildRecord
	if m.store == nil || !ref.valid() {
		return record, ErrAutomaticChildInvalid
	}
	path := m.automaticChildPath(ref.ChildID)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return record, ErrAutomaticChildNotFound
	}
	if err != nil || !info.Mode().IsRegular() {
		return record, ErrAutomaticChildStorage
	}
	file, err := os.Open(path)
	if err != nil {
		return record, ErrAutomaticChildStorage
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || privatefile.Verify(file) != nil {
		return record, ErrAutomaticChildStorage
	}
	data, err := privatefile.ReadSized(file, opened.Size(), 16<<10, nil)
	if err != nil || authmaterial.DecodeMetadata(data, &record) != nil {
		return record, ErrAutomaticChildStorage
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&record) != nil || record.Schema != 1 || !record.Ref.valid() || !safeAccountID(record.JobID) ||
		record.DeferUpload != (record.Ref.Purpose == AutomaticPurposeReplenishAccount) ||
		record.Settled && !record.ConfirmedTerminal() ||
		record.RejectedRepairRevision != "" && (!record.failedSub2Login() ||
			len(record.RejectedRepairRevision) != 64 || strings.Trim(record.RejectedRepairRevision, "0123456789abcdef") != "") ||
		record.Admitted && (record.OperationAt.IsZero() || !safeID(record.OAuthResultID)) {
		return automaticChildRecord{}, ErrAutomaticChildStorage
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, after) {
		return automaticChildRecord{}, ErrAutomaticChildStorage
	}
	if record.Ref != ref {
		return automaticChildRecord{}, ErrAutomaticChildChanged
	}
	validStatus := false
	switch record.Status {
	case "admission_unknown":
		validStatus = !record.Admitted && !record.ExecutionDone && !record.Settled && record.NeedsReview
	case "queued", "running", "waiting_input", "finalizing":
		validStatus = record.Admitted && !record.ExecutionDone && !record.Settled
	case "not_admitted":
		validStatus = !record.Admitted && record.ExecutionDone && !record.FinishedAt.IsZero()
	default:
		validStatus = automaticTerminalStatus(record.Status) && record.Admitted && record.ExecutionDone && !record.FinishedAt.IsZero()
	}
	if !validStatus {
		return automaticChildRecord{}, ErrAutomaticChildStorage
	}
	// A prior process can leave a visible rename whose directory sync was
	// uncertain. Confirm the observed file before using its settled receipt.
	proof := m.automaticChildProofs[ref.ChildID]
	if proof == nil || !os.SameFile(proof, after) || proof.Size() != after.Size() || !proof.ModTime().Equal(after.ModTime()) {
		if err := privatefile.SyncDirectory(filepath.Dir(path)); err != nil {
			return automaticChildRecord{}, ErrAutomaticChildStorage
		}
		if m.automaticChildProofs == nil || len(m.automaticChildProofs) >= 64 {
			m.automaticChildProofs = make(map[string]os.FileInfo)
		}
		m.automaticChildProofs[ref.ChildID] = after
	}
	return record, nil
}

func (m *Manager) writeAutomaticChildLocked(ctx context.Context, record automaticChildRecord) error {
	if m.store == nil || !record.Ref.valid() {
		return ErrAutomaticChildInvalid
	}
	path := m.automaticChildPath(record.Ref.ChildID)
	if err := privatefile.EnsureDir(filepath.Dir(path)); err != nil {
		return ErrAutomaticChildStorage
	}
	data, err := json.Marshal(record)
	if err != nil {
		return ErrAutomaticChildStorage
	}
	write := m.automaticChildWriter
	if write == nil {
		write = privatefile.Write
	}
	if err := write(ctx, path, append(data, '\n')); err != nil {
		return errors.Join(ErrAutomaticChildStorage, err)
	}
	checked, err := m.readAutomaticChildLocked(record.Ref)
	if err != nil || checked != record {
		return ErrAutomaticChildStorage
	}
	return nil
}

// QueueAutomaticChild is idempotent by child ID, including uncertain admission.
// The parent must save its intent first. A retained intent never grants replay:
// retries return its receipt, or require review if admission was interrupted.
func (m *Manager) QueueAutomaticChild(ctx context.Context, request AutomaticChildRequest) (AutomaticChildState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !request.Ref.valid() || !safeAccountID(request.JobID) || request.ExpectedOperationAt.IsZero() ||
		request.DeferUpload != (request.Ref.Purpose == AutomaticPurposeReplenishAccount) {
		return AutomaticChildState{}, notAdmitted(ErrAutomaticChildInvalid)
	}
	if err := ctx.Err(); err != nil {
		return AutomaticChildState{}, notAdmitted(err)
	}
	m.mu.Lock()
	prior, priorErr := m.readAutomaticChildLocked(request.Ref)
	if priorErr == nil {
		if prior.JobID != request.JobID || prior.DeferUpload != request.DeferUpload {
			m.mu.Unlock()
			return AutomaticChildState{}, ErrAutomaticChildChanged
		}
		state := m.automaticChildStateLocked(prior)
		m.mu.Unlock()
		return state, nil
	}
	m.mu.Unlock()
	if !errors.Is(priorErr, ErrAutomaticChildNotFound) {
		return AutomaticChildState{}, priorErr
	}
	// A policy publication can also overlap the very first admission.
	// Wait only at the guard, before taking the child lease or writing
	// any intent. Never retry a queue operation or an uncertain write.
	release, err := m.acquireAutomaticChildGuard(ctx, request.Ref)
	if err != nil {
		return AutomaticChildState{}, notAdmitted(err)
	}
	defer release()
	work, err := maintenance.AcquireTask(m.store.Root)
	if err != nil {
		return AutomaticChildState{}, notAdmitted(err)
	}
	defer work()
	identity, err := accountlock.DirectoryIdentity(m.store.Root)
	if err != nil {
		return AutomaticChildState{}, notAdmitted(ErrAutomaticChildStorage)
	}
	unlock, err := accountlock.Acquire("https://pool-child-admission.invalid", identity+"/"+request.Ref.ChildID)
	if err != nil {
		// Another process may be writing this very receipt. It is
		// unsafe to tell a parent that the child was never admitted.
		if errors.Is(err, accountlock.ErrBusy) {
			return AutomaticChildState{}, ErrAutomaticAdmissionBusy
		}
		return AutomaticChildState{}, ErrAutomaticChildStorage
	}
	defer unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AutomaticChildState{}, notAdmitted(err)
	}
	if m.closing || m.admissionPaused || m.rootCtx.Err() != nil {
		return AutomaticChildState{}, notAdmitted(ErrAdmissionPaused)
	}
	if prior, err := m.readAutomaticChildLocked(request.Ref); err == nil {
		if prior.JobID != request.JobID || prior.DeferUpload != request.DeferUpload {
			return AutomaticChildState{}, ErrAutomaticChildChanged
		}
		return m.automaticChildStateLocked(prior), nil
	} else if !errors.Is(err, ErrAutomaticChildNotFound) {
		return AutomaticChildState{}, err
	}
	job := m.jobs[request.JobID]
	// A later import may supersede the selected account without modifying
	// that job. Existing child receipts above remain independently readable.
	if job == nil || !job.LastOperationAt.Equal(request.ExpectedOperationAt) || job.OAuthResultID != request.ExpectedOAuthResultID ||
		m.findByEmailLocked(job.Email) != job {
		return AutomaticChildState{}, notAdmitted(ErrAutomaticChildChanged)
	}
	if m.active[job.ID] != nil || containsPending(m.pending, job.ID) || job.Status == StatusQueued || job.RecoveryPaused || job.AutoRepairSyncPaused || job.SecurityCheckRequired {
		return AutomaticChildState{}, notAdmitted(ErrAccountQueryBusy)
	}
	if err := m.archiveAutomaticChildLocked(job); err != nil {
		return AutomaticChildState{}, notAdmitted(err)
	}
	values := request.Values
	if request.DeferUpload {
		if upload, _ := values["uploadAfterRelogin"].(bool); upload || values["sub2apiConfig"] != nil || values["cpaConfig"] != nil {
			return AutomaticChildState{}, notAdmitted(ErrAutomaticChildInvalid)
		}
		values = cloneMap(values)
	} else if request.Ref.Target == UploadTargetCPA {
		values, err = freezeCPAAutoRepairValues(values)
		if err != nil {
			return AutomaticChildState{}, notAdmitted(err)
		}
	} else {
		if len(job.AutoRepairPendingAccountIDs) != 0 {
			return AutomaticChildState{}, notAdmitted(ErrAccountQueryBusy)
		}
		if method, err := NormalizeAuthorizationMethod(job.AuthorizationMethod); err != nil || method != AuthorizationMethodChatGPT {
			return AutomaticChildState{}, notAdmitted(ErrAutomaticChildInvalid)
		}
		values, err = freezeSub2RepairValues(request)
		if err != nil {
			return AutomaticChildState{}, notAdmitted(err)
		}
	}
	record := automaticChildRecord{Schema: 1, DeferUpload: request.DeferUpload, AutomaticChildState: AutomaticChildState{
		Ref: request.Ref, JobID: request.JobID, Status: "admission_unknown", Code: "admission_not_confirmed", NeedsReview: true,
	}}
	if err := m.writeAutomaticChildLocked(ctx, record); err != nil {
		return record.AutomaticChildState, err
	}
	var admitted *Job
	if request.Ref.Purpose == AutomaticPurposeRepair401 {
		admitted, err = m.queueAutoRepairLocked(request.JobID, request.RemoteAccountIDs, request.Backend, values, &request.Ref, request.RemotePlanTypes...)
	} else {
		admitted, err = m.queueOperationAutomaticLocked(request.JobID, "relogin", values, &request.Ref)
	}
	if err != nil {
		pending := record.AutomaticChildState
		if !errors.Is(err, ErrAdmissionUncertain) {
			record.Status, record.Code, record.ExecutionDone, record.Settled, record.NeedsReview = "not_admitted", "admission_rejected", true, true, false
			record.PersistenceConfirmed, record.FinishedAt = true, time.Now().UTC()
			err = notAdmitted(err)
		}
		if writeErr := m.writeAutomaticChildLocked(context.WithoutCancel(ctx), record); writeErr != nil {
			// Only the earlier admission intent is durable. The candidate
			// refusal must never authorize the parent's next stage.
			return pending, errors.Join(err, writeErr)
		}
		return record.AutomaticChildState, err
	}
	record.OperationAt, record.OAuthResultID, record.Admitted = admitted.LastOperationAt, admitted.OAuthResultID, true
	record.Status, record.Code, record.NeedsReview, record.PersistenceConfirmed = "queued", "", false, true
	if err := m.writeAutomaticChildLocked(context.WithoutCancel(ctx), record); err != nil {
		// Job metadata already admitted this child. Never roll it back or
		// offer another login because the secondary receipt was not confirmed.
		return m.automaticChildStateLocked(record), err
	}
	return record.AutomaticChildState, nil
}

// AutomaticChild is read-only. Events are wakeups, not terminal evidence.
// Looking up a receipt during maintenance must never create a local write.
func (m *Manager) AutomaticChild(ctx context.Context, ref AutomationRef) (AutomaticChildState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return AutomaticChildState{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	record, err := m.readAutomaticChildLocked(ref)
	if err != nil {
		return AutomaticChildState{}, err
	}
	return m.automaticChildStateLocked(record), nil
}

func (m *Manager) automaticChildStateLocked(record automaticChildRecord) AutomaticChildState {
	job := m.jobs[record.JobID]
	if record.ExecutionDone && record.PersistenceConfirmed {
		if job != nil && job.Automation == record.Ref && m.active[job.ID] != nil {
			return m.projectAutomaticChildLocked(job)
		}
		return record.AutomaticChildState
	}
	if job == nil || job.Automation != record.Ref {
		state := record.AutomaticChildState
		state.NeedsReview, state.Settled, state.Code = true, false, "admission_not_confirmed"
		return state
	}
	state := m.projectAutomaticChildLocked(job)
	state.PersistenceConfirmed = record.PersistenceConfirmed && !state.ExecutionDone
	if state.ExecutionDone {
		state.Settled, state.NeedsReview, state.Code = false, true, "completion_not_confirmed"
	}
	return state
}

func (m *Manager) projectAutomaticChildLocked(job *Job) AutomaticChildState {
	state := AutomaticChildState{Ref: job.Automation, JobID: job.ID, OperationAt: job.LastOperationAt, OAuthResultID: job.OAuthResultID,
		Admitted: true, AuthorizationSaved: job.AutomationResultSaved, UploadStatus: job.ReloginUploadStatus}
	if m.active[job.ID] != nil {
		state.Status = "running"
		if job.FinishedAt != nil || automaticTerminalStatus(job.OperationStatus) || job.Stage == "finalizing" {
			state.Status = "finalizing"
		} else if job.OperationStatus == "waiting" || operationStatusForEvent(job.Status) == "waiting" {
			state.Status = "waiting_input"
		}
		return state
	}
	if containsPending(m.pending, job.ID) || job.Status == StatusQueued {
		state.Status = "queued"
		return state
	}
	state.Status = job.OperationStatus
	state.ExecutionDone = automaticTerminalStatus(state.Status)
	if !state.ExecutionDone {
		state.Status, state.NeedsReview, state.Code = "attention", true, "operation_unfinished"
		return state
	}
	if job.FinishedAt != nil {
		state.FinishedAt = *job.FinishedAt
	} else {
		state.NeedsReview, state.Code = true, "completion_time_unconfirmed"
	}
	if automaticUploadPending(job.ReloginUploadStatus) {
		state.NeedsReview, state.Code = true, "upload_unconfirmed"
	}
	if len(job.AutoRepairPendingAccountIDs) > 0 {
		state.NeedsReview, state.Code = true, "repair_transfer_pending"
	}
	if job.RecoveryPaused || job.TOTPRecoveryPending || job.TOTPCredentialInvalidated || m.pendingRefreshOperation(job) != "" ||
		m.automaticGrantRecoveryPending(job) ||
		job.AutoRepairSyncPaused && (isSub2RepairChild(job) || job.ReloginUploadStatus != "failed" && job.ReloginUploadStatus != "skipped") {
		state.NeedsReview, state.Code = true, "recovery_pending"
	}
	state.Settled = state.ExecutionDone && !state.NeedsReview
	return state
}

// A child's own journal remains the authority after a user replaces the Job's
// current operation. Finish it before clearing provenance; never infer an old
// result from the next operation's status or from a dropped event.
func (m *Manager) archiveAutomaticChildLocked(job *Job) error {
	return m.archiveChildOutcomeLocked(job, "")
}

func (m *Manager) archiveChildOutcomeLocked(job *Job, rejectedRevision string) error {
	if job == nil || job.Automation.ChildID == "" || job.automaticReceiptFinal {
		return nil
	}
	if !job.Automation.valid() {
		return ErrAutomaticChildStorage
	}
	prior, err := m.readAutomaticChildLocked(job.Automation)
	if err != nil {
		return err
	}
	if prior.ExecutionDone && prior.PersistenceConfirmed {
		job.automaticReceiptFinal = true
		return nil
	}
	state := m.projectAutomaticChildLocked(job)
	if !state.ExecutionDone {
		return ErrAccountQueryBusy
	}
	state.PersistenceConfirmed = true
	if state.failedSub2Login() && !job.ReloginAuthorizationSaved && !job.AutoRepairSyncPaused {
		state.RejectedRepairRevision = rejectedRevision
	}
	record := automaticChildRecord{Schema: 1, DeferUpload: job.Automation.Purpose == AutomaticPurposeReplenishAccount, AutomaticChildState: state}
	if err := m.writeAutomaticChildLocked(context.Background(), record); err != nil {
		return err
	}
	job.automaticReceiptFinal = true
	return nil
}

func (m *Manager) finishAutomaticChildrenLocked() {
	for _, job := range m.jobs {
		if job.Automation.ChildID == "" || job.automaticReceiptFinal || m.active[job.ID] != nil || containsPending(m.pending, job.ID) || job.Status == StatusQueued {
			continue
		}
		_ = m.archiveAutomaticChildLocked(job)
	}
}

// ConfirmAutomaticChild retries only local receipt publication after storage
// repair. It never enqueues authentication, sends an upload, or resolves an
// unknown remote outcome. Ordinary lookups deliberately do not perform this.
func (m *Manager) ConfirmAutomaticChild(ctx context.Context, ref AutomationRef) (AutomaticChildState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if m.store == nil || !ref.valid() {
		return AutomaticChildState{}, ErrAutomaticChildInvalid
	}
	release, err := maintenance.AcquireTask(m.store.Root)
	if err != nil {
		return AutomaticChildState{}, err
	}
	defer release()
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		return AutomaticChildState{}, ctx.Err()
	}
	record, err := m.readAutomaticChildLocked(ref)
	if err != nil {
		return AutomaticChildState{}, err
	}
	if job := m.jobs[record.JobID]; job != nil && job.Automation == ref && m.active[job.ID] == nil && !containsPending(m.pending, job.ID) {
		if err := m.archiveAutomaticChildLocked(job); err != nil {
			return m.automaticChildStateLocked(record), err
		}
		record, err = m.readAutomaticChildLocked(ref)
		if err != nil {
			return AutomaticChildState{}, err
		}
	}
	return m.automaticChildStateLocked(record), nil
}

func (m *Manager) SetAutomaticChildGuard(guard func(context.Context, AutomationRef) (func(), error)) {
	m.mu.Lock()
	m.automaticChildGuard = guard
	m.mu.Unlock()
	m.wakeScheduler()
}

func (m *Manager) acquireAutomaticChildGuard(ctx context.Context, ref AutomationRef) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m.mu.Lock()
		guard, resume := m.automaticChildGuard, m.autoRepairResume
		m.mu.Unlock()
		if resume != nil {
			select {
			case <-resume:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if guard == nil || !ref.valid() {
			return nil, errAutomaticAdmissionDenied
		}
		release, err := guard(ctx, ref)
		if err == nil {
			if release == nil {
				return nil, errAutomaticAdmissionDenied
			}
			return release, nil
		}
		if release != nil {
			release()
		}
		if !errors.Is(err, ErrAutomaticAdmissionBusy) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
