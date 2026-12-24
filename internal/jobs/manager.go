package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"log/slog"
	"os"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/resetlog"
	"tosub2-go-port/internal/store"
)

const (
	StatusImported     = "imported"
	StatusQueued       = "queued"
	StatusRunning      = "running"
	StatusWaitingInput = "waiting_input"
	StatusSucceeded    = "completed"
	StatusCompleted    = StatusSucceeded
	StatusFailed       = "failed"
	StatusCanceled     = "canceled"
)

type Job struct {
	restartRevision       uint64
	promptRevision        uint64
	passwordCleanup       bool
	totpSetupCleanup      bool
	recoveryCleanup       *privateResultCleanup
	automaticReceiptFinal bool
	Automation            AutomationRef `json:"automation,omitzero"`
	AutomationResultSaved bool          `json:"automationResultSaved,omitempty"`
	ID                    string        `json:"id"`
	Email                 string        `json:"email,omitempty"`
	Operation             string        `json:"operation,omitempty"`
	LastOperationType     string        `json:"lastOperationType,omitempty"`
	LastOperationAt       time.Time     `json:"lastOperationAt,omitempty"`
	OperationStatus       string        `json:"operationStatus,omitempty"`
	OperationError        string        `json:"operationError,omitempty"`
	Status                string        `json:"status"`
	Stage                 string        `json:"stage,omitempty"`
	Error                 string        `json:"error,omitempty"`
	// Prompt is a user-facing description of the current input requested by
	// the protocol. It is intentionally metadata only; sensitive values live
	// in Input and are never serialized.
	Prompt                     string                      `json:"prompt,omitempty"`
	SecurityActionReturnStatus string                      `json:"securityActionReturnStatus,omitempty"`
	QueuedAt                   time.Time                   `json:"queuedAt"`
	CreatedAt                  time.Time                   `json:"createdAt"`
	UpdatedAt                  time.Time                   `json:"updatedAt"`
	StartedAt                  *time.Time                  `json:"startedAt,omitempty"`
	FinishedAt                 *time.Time                  `json:"finishedAt,omitempty"`
	Attempts                   int                         `json:"attempts"`
	Logs                       []string                    `json:"logs,omitempty"`
	LogEntries                 []LogEntry                  `json:"logEntries,omitempty"`
	AccountRequestObservations []AccountRequestObservation `json:"accountRequestObservations,omitempty"`
	LastError                  string                      `json:"lastError,omitempty"`
	ResultSaved                bool                        `json:"resultSaved,omitempty"`
	PlanType                   string                      `json:"planType,omitempty"`
	ManualExpiresAt            string                      `json:"manualExpiresAt,omitempty"`
	SubscriptionExpiresAt      string                      `json:"subscriptionExpiresAt,omitempty"`
	SubscriptionPlanCheckedAt  *time.Time                  `json:"subscriptionPlanCheckedAt,omitempty"`
	SubscriptionPlanSource     string                      `json:"subscriptionPlanSource,omitempty"`
	SubscriptionPlanStale      bool                        `json:"subscriptionPlanStale,omitempty"`
	subscriptionPlanDigest     string
	subscriptionPlanAccountID  string
	replenishExportBinding     string
	displayUpdate              *displayUpdate
	logArchiveOrigin           *time.Time // immutable creation time at archive binding, even for legacy zero times
	LoginMode                  string     `json:"loginMode,omitempty"`
	AuthorizationMethod        string     `json:"authorizationMethod,omitempty"`
	unsupportedOutput          bool       // previous export remains blocked until an independent grant is saved
	OAuthResultID              string     `json:"-"`
	MailAPIURL                 string     `json:"-"`
	MailStatus                 string     `json:"mailStatus,omitempty"`
	MailAPIError               string     `json:"mailApiError,omitempty"`
	CurrentPhone               string     `json:"currentPhone,omitempty"`
	PhoneError                 string     `json:"phoneError,omitempty"`
	PhoneRetryRequired         bool       `json:"phoneRetryRequired,omitempty"`
	// TOTP setup material is process-local. It must never be written to the
	// ordinary job metadata file; an authorized one-time operation may expose
	// it through a dedicated flow if the UI needs to display it.
	TOTPSetupSecret                 string                       `json:"-"`
	TOTPSetupURI                    string                       `json:"-"`
	TOTPSetupError                  string                       `json:"totpSetupError,omitempty"`
	ResetTOTP                       bool                         `json:"resetTotp,omitempty"`
	TOTPResetStatus                 string                       `json:"totpResetStatus,omitempty"`
	TOTPResetPhase                  string                       `json:"totpResetPhase,omitempty"`
	TOTPResetError                  string                       `json:"totpResetError,omitempty"`
	TOTPIntentID                    string                       `json:"totpIntentId,omitempty"`
	TOTPIntentReceipts              map[string]TOTPIntentReceipt `json:"-"`
	TOTPResetOperationID            string                       `json:"-"`
	TOTPResetCommitted              bool                         `json:"totpResetCommitted,omitempty"`
	TOTPActivationVerified          bool                         `json:"totpActivationVerified,omitempty"`
	TOTPRecoveryPending             bool                         `json:"totpRecoveryPending,omitempty"`
	TOTPCredentialInvalidated       bool                         `json:"totpCredentialInvalidated,omitempty"`
	LogoutAllDevicesAfterTOTP       bool                         `json:"logoutAllDevicesAfterTotp,omitempty"`
	LogoutAllDevicesStatus          string                       `json:"logoutAllDevicesStatus,omitempty"`
	LogoutAllDevicesError           string                       `json:"logoutAllDevicesError,omitempty"`
	ReloginAfterTOTP                bool                         `json:"reloginAfterTotp,omitempty"`
	UploadAfterTOTP                 bool                         `json:"uploadAfterTotp,omitempty"`
	TOTPWorkflowStatus              string                       `json:"totpWorkflowStatus,omitempty"`
	TOTPWorkflowStep                string                       `json:"totpWorkflowStep,omitempty"`
	TOTPWorkflowError               string                       `json:"totpWorkflowError,omitempty"`
	TOTPReloginStatus               string                       `json:"totpReloginStatus,omitempty"`
	TOTPUploadStatus                string                       `json:"totpUploadStatus,omitempty"`
	UploadTarget                    string                       `json:"uploadTarget,omitempty"`
	UploadAfterRelogin              bool                         `json:"uploadAfterRelogin,omitempty"`
	ReloginAuthorizationSaved       bool                         `json:"reloginAuthorizationSaved,omitempty"`
	ReloginUploadStatus             string                       `json:"reloginUploadStatus,omitempty"`
	ReloginUploadError              string                       `json:"reloginUploadError,omitempty"`
	PasswordAddError                string                       `json:"passwordAddError,omitempty"`
	PasswordAddOutcome              PasswordAddOutcome           `json:"passwordAddOutcome,omitempty"`
	PasswordAddedAt                 *time.Time                   `json:"passwordAddedAt,omitempty"`
	HasTOTPKey                      bool                         `json:"hasTotpKey,omitempty"`
	HasPassword                     bool                         `json:"hasPassword,omitempty"`
	TOTPKnownEnabled                bool                         `json:"totpKnownEnabled,omitempty"`
	SMSProviderID                   string                       `json:"smsProviderId,omitempty"`
	SMSProviderName                 string                       `json:"smsProviderName,omitempty"`
	SMSServiceLabel                 string                       `json:"smsServiceLabel,omitempty"`
	SMSStatus                       string                       `json:"smsStatus,omitempty"`
	SMSError                        string                       `json:"smsError,omitempty"`
	SecurityCheckRequired           bool                         `json:"securityCheckRequired,omitempty"`
	ProxyConfigured                 bool                         `json:"proxyConfigured,omitempty"`
	AutoRepairBlocked               bool                         `json:"autoRepairBlocked,omitempty"`
	AutoRepairSyncPaused            bool                         `json:"autoRepairSyncPaused,omitempty"`
	RecoveryPaused                  bool                         `json:"recoveryPaused,omitempty"`
	AutoRepairBlockedReason         string                       `json:"autoRepairBlockedReason,omitempty"`
	AutoRepairPendingAccountIDs     []int                        `json:"autoRepairPendingAccountIds,omitempty"`
	AutoRepairBackend               string                       `json:"autoRepairBackend,omitempty"`
	AutoRepairLastAttemptAt         *time.Time                   `json:"autoRepairLastAttemptAt,omitempty"`
	AutoRepairLastSuccessAt         *time.Time                   `json:"autoRepairLastSuccessAt,omitempty"`
	AutoRepairLastError             string                       `json:"autoRepairLastError,omitempty"`
	AutoRepairSkippedReason         string                       `json:"autoRepairSkippedReason,omitempty"`
	AutoRepairQueuedPlanType        string                       `json:"autoRepairQueuedPlanType,omitempty"`
	AutoRepairQueuedRemotePlanTypes []string                     `json:"autoRepairQueuedRemotePlanTypes,omitempty"`
	LastAuthAutomated               bool                         `json:"lastAuthAutomated"`
	LastAuthAutomationReason        string                       `json:"lastAuthAutomationReason,omitempty"`
	LastAuthAutomatedAt             *time.Time                   `json:"lastAuthAutomatedAt,omitempty"`
	LastAuthRequirements            map[string]bool              `json:"lastAuthRequirements,omitempty"`
	Input                           map[string]any               `json:"-"`
}

type JobEvent struct {
	JobID  string         `json:"jobId"`
	Stage  string         `json:"stage,omitempty"`
	Status string         `json:"status"`
	Prompt string         `json:"prompt,omitempty"`
	Data   map[string]any `json:"data,omitempty"`
	At     time.Time      `json:"at"`
}

type Spec struct {
	ID         string
	Email      string
	Operation  string
	Input      map[string]any
	ImportOnly bool
}

// Runner performs protocol work for a job. Returning context cancellation is
// recorded as canceled; all other errors are retained as a safe message.
type Runner func(context.Context, *Job, func(JobEvent)) error

// Manager is a FIFO scheduler with a global concurrency limit and one active
// job per email address. Jobs are persisted as sanitized metadata.
type Manager struct {
	mu                     sync.Mutex
	jobs                   map[string]*Job
	accountScratch         map[string]*Job // empty between account reads, guarded by mu
	trash                  map[string]*TrashEntry
	trashArchives          map[string]logArchiveSnapshot
	trashPauseHook         func(context.Context, []*Job) error
	trashPurgeHook         func(context.Context, *TrashEntry) error
	authorizationSyncCheck func(context.Context, string, map[string]any) error
	accountOperationLease  func(string) (func() error, error)
	pending                []*Job
	active                 map[string]*executionAttempt
	inputPreparing         map[string]*inputPreparation
	emailUse               map[string]string
	accountQueries         map[string]accountQueryReservation
	queryWG                sync.WaitGroup
	restart                map[string]bool
	deleting               map[string]bool
	importing              map[string]bool
	importGate             chan struct{}
	lastOutputSyncAt       time.Time
	outputSyncIncomplete   bool
	discoveryUnconfirmed   bool // only another durable v2 commit can confirm this replacement
	max                    int
	runner                 Runner
	rootCtx                context.Context
	cancel                 context.CancelFunc
	wake                   chan struct{}
	events                 map[chan JobEvent]struct{}
	store                  *store.Store
	logger                 *slog.Logger
	vault                  credentials.Store
	vaultGeneration        uint64
	startOnce              sync.Once
	closing                bool
	drained                chan struct{} // one waiter after admission closes, even on timeout
	admissionPaused        bool
	lastPersistError       error                         // latest result for legacy callers and explicit save retries
	lastPersistFailure     atomic.Pointer[jobStageError] // bounded diagnostic, survives a later success
	restorePending         bool
	accountRequestClock    time.Time
	metadataWriter         func(context.Context, string, any) error
	metadataProjection     metadataProjectionCache
	directoryOwners        map[ownerFileName]*ownerFileProjection
	autoRepairPolicy       *AutoRepairPolicy
	cpaAutoRepairPolicy    *AutoRepairPolicy
	autoRepairGuard        func(context.Context, string) (func(), error)
	automaticChildGuard    func(context.Context, AutomationRef) (func(), error)
	automaticChildWriter   func(context.Context, string, []byte) error
	automaticChildProofs   map[string]os.FileInfo
	autoRepairPauses       int
	autoRepairResume       chan struct{}
	wg                     sync.WaitGroup
}

func NewManager(parent context.Context, max int, st *store.Store, logger *slog.Logger) *Manager {
	if max < 1 {
		max = 1
	}
	if max > 20 {
		max = 20
	}
	ctx, cancel := context.WithCancel(parent)
	return &Manager{jobs: make(map[string]*Job), trash: make(map[string]*TrashEntry), active: make(map[string]*executionAttempt), emailUse: make(map[string]string), restart: make(map[string]bool), deleting: make(map[string]bool), importing: make(map[string]bool), importGate: make(chan struct{}, 1), max: max, rootCtx: ctx, cancel: cancel, wake: make(chan struct{}, 1), events: make(map[chan JobEvent]struct{}), store: st, logger: logger}
}
func (m *Manager) SetRunner(r Runner) { m.mu.Lock(); m.runner = r; m.mu.Unlock() }
func (m *Manager) SetCredentialStore(v credentials.Store) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, lease := range m.accountQueries {
		lease.cancelQuery()
	}
	m.vault = v
	m.vaultGeneration++
}
func (m *Manager) Submit(spec Spec) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.submitLocked(spec)
}
func (m *Manager) submitLocked(spec Spec) (result *Job, err error) {
	if m.restorePending {
		// Any unconfirmed publication belongs to the previous recovery.
		// This new request has not reached the store.
		return nil, ErrAdmissionPersistence
	}
	if m.admissionPaused {
		return nil, ErrAdmissionPaused
	}
	if IsRemovedAuthenticationOperation(spec.Operation) {
		return nil, errors.New("旧的远端恢复操作已移除")
	}
	if m.trashContainsLocked(spec.ID, spec.Email) {
		return nil, ErrAccountInTrash
	}
	if err := m.checkSubmissionDirectoryLocked(spec); err != nil {
		return nil, err
	}
	manualExpiry, _, err := manualExpiryForValues("", spec.Input)
	if err != nil {
		return nil, err
	}
	method, err := AuthorizationMethodForValues("", spec.Input)
	if err != nil {
		return nil, err
	}
	if err := validateUploadTargetForOperation(spec.Input); err != nil {
		return nil, err
	}
	releaseEdit, err := m.acquireCredentialEditLeaseLocked(spec.Email, spec.Input)
	if err != nil {
		return nil, err
	}
	if releaseEdit != nil {
		defer func() { m.finishCredentialEditLocked(releaseEdit, result) }()
	}
	admissionOperation := spec.Operation
	if spec.ImportOnly {
		admissionOperation = ""
	}
	if err := m.checkTOTPActionLocked(spec.Email, &Job{ID: spec.ID, Operation: admissionOperation}); err != nil {
		return nil, err
	}
	if m.deleting[emailKey(spec.Email)] || m.importing[emailKey(spec.Email)] {
		return nil, errors.New("account is being deleted or restored")
	}
	if m.closing || m.rootCtx.Err() != nil {
		return nil, errors.New("job manager is shutting down")
	}
	id := spec.ID
	if id == "" {
		id = newID()
	}
	if _, exists := m.jobs[id]; exists {
		return nil, fmt.Errorf("job %s already exists", id)
	}
	now := time.Now().UTC()
	job := &Job{ID: id, Email: spec.Email, Operation: spec.Operation, Status: StatusQueued, QueuedAt: now, CreatedAt: now, UpdatedAt: now, LastOperationAt: now, Input: cloneMap(spec.Input), LoginMode: "email_otp"}
	job.AuthorizationMethod = method
	job.ManualExpiresAt = manualExpiry
	delete(job.Input, "manualExpiresAt")
	beginOperationState(job)
	job.ResetTOTP = resetOperation(spec.Operation)
	initializeTOTPWorkflow(job, spec.Input)
	if spec.ImportOnly {
		job.OperationStatus = ""
		job.Status, job.Stage, job.Operation, job.LastOperationType = StatusImported, StatusImported, "", "account_import"
		job.Prompt, job.QueuedAt = "已导入，请选择要执行的功能", time.Time{}
	}
	if v, ok := spec.Input["password"].(string); ok && v != "" {
		job.HasPassword = true
		job.LoginMode = "password"
	}
	if v, ok := spec.Input["totpSecret"].(string); ok && v != "" {
		job.HasTOTPKey = true
	}
	if v, ok := spec.Input["mailApiUrl"].(string); ok {
		job.MailAPIURL = v
	}
	if v, ok := spec.Input["proxyUrl"].(string); ok && v != "" {
		job.ProxyConfigured = true
	}
	m.jobs[id] = job
	if err := m.commitAdmissionLocked(job, nil, JobEvent{JobID: id, Status: job.Status, Stage: job.Status, At: now}); err != nil {
		return nil, err
	}
	if !onlyManualExpiryValues(spec.Input) {
		m.saveSecretsLocked(job, spec.Input)
	}
	return cloneJob(job), nil
}
func (m *Manager) Get(id string) (*Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok {
		return nil, false
	}
	return cloneJob(job), true
}
func (m *Manager) List() []*Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		out = append(out, cloneJob(j))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// FindByEmail returns the newest non-deleted job for an email address. Email
// comparisons follow the legacy console semantics (trimmed, case-insensitive)
// and the result is a defensive copy.
func (m *Manager) FindByEmail(email string) (*Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	found := m.findByEmailLocked(email)
	if found == nil {
		return nil, false
	}
	return cloneJob(found), true
}

// Keep the live pointer under m.mu so automatic admission and dispatch can
// check the same owner as the directory without cloning another account.
func (m *Manager) findByEmailLocked(email string) *Job {
	key := emailKey(email)
	var found *Job
	for _, j := range m.jobs {
		if (found == nil || newerAccountRecord(j, found)) && emailKey(j.Email) == key {
			found = j
		}
	}
	return found
}

// Update merges non-persistent input and optional metadata into a job. This is
// used by the compatibility console when a duplicate email is submitted. The
// input map is process-local and is deliberately excluded from job-meta.json.
func (m *Manager) Update(id string, values map[string]any) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.updateLocked(id, values)
}
func (m *Manager) updateLocked(id string, values map[string]any) (result *Job, err error) {
	if m.closing || m.rootCtx.Err() != nil {
		return nil, errors.New("job manager is shutting down")
	}
	j, ok := m.jobs[id]
	if !ok {
		return nil, osErrNotFound(id)
	}
	if (m.active[id] != nil || containsPending(m.pending, id)) && hasWorkflowControlInput(values, false) {
		return nil, errors.New("任务进行中，不能更改推送目标、配置或工作流选项")
	}
	manualExpiry, _, err := manualExpiryForValues(j.ManualExpiresAt, values)
	if err != nil {
		return nil, err
	}
	if onlyManualExpiryValues(values) {
		return m.setManualExpiryLocked(m.rootCtx, id, manualExpiry)
	}
	if attempt := m.active[id]; attempt != nil && attempt.finalizing {
		return nil, ErrAccountQueryBusy
	}
	method, err := AuthorizationMethodForValues(j.AuthorizationMethod, values)
	if err != nil {
		return nil, err
	}
	if err := validateUploadTargetForOperation(values); err != nil {
		return nil, err
	}
	if email, ok := values["email"].(string); ok && strings.TrimSpace(email) != "" && emailKey(email) != emailKey(j.Email) {
		return nil, errors.New("a job email identity cannot be changed")
	}
	if m.active[id] == nil {
		releaseEdit, err := m.acquireCredentialEditLeaseLocked(j.Email, values)
		if err != nil {
			return nil, err
		}
		if releaseEdit != nil {
			defer func() { m.finishCredentialEditLocked(releaseEdit, result) }()
		}
	}
	requestedOperation, _ := values["operation"].(string)
	// Updating inputs does not execute a local grant recovery. Do not supply
	// an artifact ID that could exempt this write from the quarantine check.
	if err := m.checkTOTPActionLocked(j.Email, &Job{Operation: requestedOperation}); err != nil {
		return nil, err
	}
	if m.deleting[emailKey(j.Email)] || m.importing[emailKey(j.Email)] {
		return nil, errors.New("account is being deleted or restored")
	}
	if m.active[id] == nil && !containsPending(m.pending, id) {
		if err := m.archiveAutomaticChildLocked(j); err != nil {
			return nil, err
		}
	}
	m.cancelAccountQueryLocked(j.Email)
	before := cloneJob(j)
	if url, supplied := values["mailApiUrl"].(string); supplied && url != j.MailAPIURL {
		// Each endpoint owns its request credentials. Only explicitly supplied
		// headers, body and method may accompany a replacement mailbox URL.
		values = cloneMap(values)
		for key, clear := range map[string]any{"mailRequestHeaders": nil, "mailRequestBody": "", "mailRequestMethod": ""} {
			if _, supplied := values[key]; !supplied {
				values[key] = clear
			}
		}
	}
	if j.Input == nil {
		j.Input = map[string]any{}
	}
	j.AuthorizationMethod = method
	j.ManualExpiresAt = manualExpiry
	for k, v := range values {
		if k != "manualExpiresAt" {
			j.Input[k] = cloneValue(v)
		}
	}
	if op, ok := values["operation"].(string); ok && strings.TrimSpace(op) != "" {
		j.Automation, j.AutomationResultSaved, j.automaticReceiptFinal = AutomationRef{}, false, false
		j.replenishExportBinding = ""
		j.Operation = strings.TrimSpace(op)
		j.ResetTOTP = resetOperation(j.Operation)
		initializeTOTPWorkflow(j, values)
		j.LastOperationType, j.LastOperationAt = j.Operation, time.Now().UTC()
	}
	if v, ok := values["mailApiUrl"].(string); ok {
		j.MailAPIURL = v
	}
	if v, ok := values["password"].(string); ok {
		j.HasPassword = v != ""
		j.LoginMode = "email_otp"
		if v != "" {
			j.LoginMode = "password"
		}
	}
	if v, ok := values["totpSecret"].(string); ok {
		j.HasTOTPKey = v != ""
	}
	if v, ok := values["proxyUrl"].(string); ok {
		j.ProxyConfigured = v != ""
	}
	j.UpdatedAt = time.Now().UTC()
	m.persistLocked()
	if m.lastPersistError != nil {
		*j = *before
		return nil, admissionPersistenceError(m.lastPersistError)
	}
	m.saveSecretsLocked(j, values)
	return cloneJob(j), nil
}

// LoadCredentials reads a job's credential material from the configured secure
// store for an explicit source export. It never exposes credentials in Job.
func (m *Manager) LoadCredentials(id string) (credentials.Credentials, error) {
	return m.LoadCredentialsContext(m.rootCtx, id)
}

func (m *Manager) LoadCredentialsContext(ctx context.Context, id string) (credentials.Credentials, error) {
	m.mu.Lock()
	j, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return credentials.Credentials{}, osErrNotFound(id)
	}
	if m.deleting[emailKey(j.Email)] || m.importing[emailKey(j.Email)] {
		m.mu.Unlock()
		return credentials.Credentials{}, errors.New("account is being deleted or restored")
	}
	vault, email, vaultGeneration := m.vault, j.Email, m.vaultGeneration
	version := captureCredentialReadVersion(j)
	m.mu.Unlock()
	if vault == nil {
		return credentials.Credentials{}, errors.New("secure credential store unavailable")
	}
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(m.rootCtx, cancel)
	defer stop()
	saved, err := credentials.LoadContext(readCtx, vault, email)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.jobs[id] != j || m.vaultGeneration != vaultGeneration || m.deleting[emailKey(email)] || m.importing[emailKey(email)] {
		return credentials.Credentials{}, ErrCredentialReadSuperseded
	}
	if readCtx.Err() != nil {
		return credentials.Credentials{}, readCtx.Err()
	}
	if saved.TOTPResetPending || m.totpBlockedLocked(email) {
		return credentials.Credentials{}, ErrTOTPRecoveryPending
	}
	if saved.PendingTOTPSecret != "" || saved.PendingTOTPURI != "" || saved.PendingTOTPFactorID != "" {
		return credentials.Credentials{}, ErrTOTPSetupVerificationPending
	}
	if m.unresolvedTOTPJournalLocked(email) {
		return credentials.Credentials{}, ErrTOTPRecoveryPending
	}
	for _, candidate := range m.jobs {
		if emailKey(candidate.Email) == emailKey(email) && resetOperation(candidate.Operation) && (containsPending(m.pending, candidate.ID) || m.active[candidate.ID] != nil) {
			return credentials.Credentials{}, ErrTOTPRecoveryRequired
		}
	}
	// Preserve the specific pending-recovery contract above. Once a newer
	// operation has completed, those gates clear; its generation still must
	// invalidate this older vault read even though the same Job pointer lives.
	if !version.matches(j) {
		return credentials.Credentials{}, ErrCredentialReadSuperseded
	}
	if err != nil {
		return credentials.Credentials{}, err
	}
	return saved, nil
}

// InputCopy is intentionally explicit: callers that need to execute a
// protocol operation may inspect process-local input, while HTTP responses
// should use the public job representation instead.
func (m *Manager) InputCopy(id string) (map[string]any, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return nil, false
	}
	out := make(map[string]any, len(j.Input))
	for k, v := range j.Input {
		out[k] = cloneValue(v)
	}
	return out, true
}

// ConsumeInput atomically removes a submitted value so rejected OTPs cannot
// be reused in a tight retry loop. Secrets remain process-local.
func (m *Manager) ConsumeInput(id string, keys ...string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return "", false
	}
	passwordInput := false
	for _, key := range keys {
		if key == "password" {
			passwordInput = true
			break
		}
	}
	for _, key := range keys {
		v, ok := j.Input[key].(string)
		if !passwordInput {
			v = strings.TrimSpace(v)
		}
		if ok && v != "" {
			for _, alias := range keys {
				delete(j.Input, alias)
			}
			return v, true
		}
	}
	return "", false
}

// AutoRepairState stores monitor bookkeeping without any credentials.
func (m *Manager) UpdateAutoRepair(id string, accountIDs []int, backend, lastError string, blocked bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return false
	}
	j.AutoRepairPendingAccountIDs = append([]int(nil), accountIDs...)
	j.AutoRepairBackend = backend
	j.AutoRepairLastError = lastError
	j.AutoRepairBlocked = blocked
	if blocked {
		j.AutoRepairBlockedReason = safeError(errors.New(lastError))
		if j.AutoRepairBlockedReason == "" {
			j.AutoRepairBlockedReason = "账号已确认封禁、删除或永久停用"
		}
		j.AutoRepairPendingAccountIDs = nil
		j.AutoRepairBackend = ""
	}
	if len(j.AutoRepairPendingAccountIDs) == 0 {
		j.AutoRepairSkippedReason = ""
	}
	now := time.Now().UTC()
	j.AutoRepairLastAttemptAt = &now
	j.UpdatedAt = now
	m.persistLocked()
	return true
}
func (m *Manager) ClearAutoRepair(id string, success bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return false
	}
	j.AutoRepairPendingAccountIDs = nil
	j.AutoRepairBackend = ""
	j.AutoRepairLastError = ""
	j.AutoRepairSkippedReason = ""
	if success {
		now := time.Now().UTC()
		j.AutoRepairLastSuccessAt = &now
		j.AutoRepairBlocked = false
		j.AutoRepairBlockedReason = ""
	}
	j.UpdatedAt = time.Now().UTC()
	m.persistLocked()
	return true
}

// UpdateSMS records non-secret phone provider state for the console. Provider
// credentials and leases remain process-local in the console server.
func (m *Manager) UpdateSMS(id, providerID, providerName, number, status, smsError string, serviceLabel ...string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.updateSMSLocked(m.jobs[id], providerID, providerName, number, status, smsError, serviceLabel...)
}

// UpdateSMSForPrompt never publishes an asynchronous provider response to a
// later prompt, even when the same worker asks for the same kind of input.
func (m *Manager) UpdateSMSForPrompt(selected *Job, providerID, providerName, number, status, smsError string, serviceLabel ...string) bool {
	if selected == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[selected.ID]
	if !j.SameAccountPrompt(selected) || m.active[selected.ID].canceled() {
		return false
	}
	return m.updateSMSLocked(j, providerID, providerName, number, status, smsError, serviceLabel...)
}

// UpdateSMSForAttempt publishes order bookkeeping even after the original
// prompt closes, but never on the next attempt. A release preserves the
// current number (nil) under the same lock as the ownership check.
func (m *Manager) UpdateSMSForAttempt(owner AccountAttempt, providerID, providerName string, number *string, status, smsError string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[owner.ID]
	if !owner.Matches(j) {
		return false
	}
	current := j.CurrentPhone
	if number != nil {
		current = *number
	}
	return m.updateSMSLocked(j, providerID, providerName, current, status, smsError)
}

func (m *Manager) updateSMSLocked(j *Job, providerID, providerName, number, status, smsError string, serviceLabel ...string) bool {
	if j == nil {
		return false
	}
	if j.SMSProviderID != providerID || status == "idle" {
		j.SMSServiceLabel = ""
	}
	if len(serviceLabel) > 0 && status != "idle" {
		j.SMSServiceLabel = SanitizeSMSServiceLabel(serviceLabel[0])
	}
	j.SMSProviderID = providerID
	j.SMSProviderName = providerName
	j.CurrentPhone = number
	j.SMSStatus = status
	j.SMSError = smsError
	j.UpdatedAt = time.Now().UTC()
	m.persistLocked()
	return true
}

// UpdateResult changes metadata under the manager lock after protocol work.
func (m *Manager) UpdateResult(id string, saved bool, prompt string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updateResultLocked(id, saved, prompt, nil)
}

func (m *Manager) updateResultLocked(id string, saved bool, prompt string, receipt *protocol.ExportReceipt) {
	if j, ok := m.jobs[id]; ok {
		m.cancelAccountQueryLocked(j.Email)
		j.ResultSaved = saved
		if saved {
			j.unsupportedOutput = false
		}
		if j.Automation.ChildID != "" {
			if j.Automation.Purpose == AutomaticPurposeReplenishAccount {
				m.bindReplenishExportLocked(j, saved, receipt)
			}
			j.AutomationResultSaved = saved
		}
		if j.Operation == "relogin" && j.UploadAfterRelogin && j.ReloginUploadStatus == "pending" {
			j.ReloginAuthorizationSaved = saved
		}
		if saved && m.store != nil {
			applySavedSubscriptionMetadata(m.store.Root, j)
		} else if !saved && j.SubscriptionPlanCheckedAt != nil {
			j.SubscriptionPlanStale = true
		}
		j.Prompt = prompt
		j.UpdatedAt = time.Now().UTC()
		m.persistLocked()
	}
}

// UpdateTOTPSetup keeps the setup secret only in memory for the dedicated
// authenticated setup response. It is excluded from job-meta.json via the
// json:"-" fields on Job.
func (m *Manager) UpdateTOTPSetup(id, secret, uri, setupErr string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		j.TOTPSetupSecret, j.TOTPSetupURI, j.TOTPSetupError = secret, uri, setupErr
		j.TOTPKnownEnabled = enabled
		if enabled && secret != "" {
			j.HasTOTPKey = true
		}
		j.UpdatedAt = time.Now().UTC()
		m.persistLocked()
		if m.lastPersistError != nil {
			return errors.New("无法可靠保存 2FA 状态，恢复资料已保留，已停止后续操作")
		}
		return nil
	}
	return osErrNotFound(id)
}

// MarkTOTPSetupUnverified records remote activation independently of local
// seed verification. Protected pending material and prior credentials remain
// untouched, but neither is advertised as the newly usable key.
func (m *Manager) MarkTOTPSetupUnverified(id, message string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return osErrNotFound(id)
	}
	j.TOTPSetupSecret, j.TOTPSetupURI = "", ""
	j.TOTPSetupError = message
	j.HasTOTPKey, j.TOTPKnownEnabled = false, true
	delete(j.Input, "totpSecret")
	j.UpdatedAt = time.Now().UTC()
	m.persistLocked()
	if m.lastPersistError != nil {
		return errors.New("无法可靠保存 2FA 核实状态；候选密钥和恢复记录已保留")
	}
	return nil
}
func (m *Manager) UpdatePasswordAdded(id string, added bool, passwordErr string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		j.PasswordAddError = passwordErr
		if added {
			j.HasPassword = true
			j.PasswordAddOutcome = PasswordOutcomeAdded
			j.LoginMode = "password"
			now := time.Now().UTC()
			j.PasswordAddedAt = &now
		}
		j.UpdatedAt = time.Now().UTC()
		m.persistLocked()
		if m.lastPersistError != nil {
			return errors.New("添加密码状态尚未确认保存；已保留凭据和恢复记录，请仅重试本地保存")
		}
		return nil
	}
	return osErrNotFound(id)
}

// MarkPasswordExisting retains the verified existing password without claiming
// that this operation added one or changing the historical creation timestamp.
func (m *Manager) MarkPasswordExisting(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return osErrNotFound(id)
	}
	j.HasPassword, j.LoginMode, j.PasswordAddError = true, "password", ""
	j.PasswordAddOutcome = PasswordOutcomeExisting
	j.UpdatedAt = time.Now().UTC()
	m.persistLocked()
	if m.lastPersistError != nil {
		return errors.New("已有密码状态尚未确认保存；未执行远端添加密码，请检查本地存储")
	}
	return nil
}
func (m *Manager) Cancel(id string) bool {
	canceled, _ := m.CancelWithError(id)
	return canceled
}

// CancelWithError reports whether stopping was requested and whether local
// cancellation metadata was saved. An active runner still owns its cleanup;
// accepting its cancellation is not proof that remote work has stopped.
func (m *Manager) CancelWithError(id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cancelLocked(id)
}

// A canceled or returning runner still owns its resources, but a second
// stop cannot act on it. An edit can request a restart during this window.
// That intent remains cancelable until finishExecutionAttempt consumes it.
func (m *Manager) canStopAttemptLocked(id string, attempt *executionAttempt) bool {
	return attempt != nil && (m.restart[id] || !attempt.finalizing && !attempt.canceled())
}

func (m *Manager) signalStopLocked(id string) {
	delete(m.restart, id)
	delete(m.inputPreparing, id)
	if attempt := m.active[id]; attempt != nil && !attempt.canceled() {
		attempt.cancel()
	}
}

func (m *Manager) cancelLocked(id string) (bool, error) {
	if job := m.jobs[id]; job != nil && m.deleting[emailKey(job.Email)] {
		return false, errors.New("account is being deleted or restored")
	}
	attempt := m.active[id]
	if attempt != nil && !m.canStopAttemptLocked(id, attempt) {
		return false, nil
	}
	m.signalStopLocked(id)
	if attempt != nil {
		return true, nil
	}
	if job, ok := m.jobs[id]; ok && job.Status == StatusQueued {
		interruptTOTPWorkflow(job, "流程已取消，后续步骤未执行")
		job.Status = StatusCanceled
		if !restoreCanceledSuboperation(job) {
			job.Prompt = "操作已取消"
		}
		job.OperationStatus, job.OperationError = "canceled", ""
		if isAutomaticRepair(job) {
			clearAutoRepairTargets(job)
		}
		now := time.Now().UTC()
		job.UpdatedAt = now
		job.FinishedAt = &now
		m.removePendingLocked(id)
		event := m.applyEventLocked(JobEvent{JobID: id, Status: job.Status, Stage: "cancel", Prompt: job.Prompt, At: now})
		m.persistLocked()
		if m.lastPersistError != nil {
			return true, ErrCancellationPersistence
		}
		m.publishEventLocked(event)
		return true, nil
	}
	// A previous stop may have removed the queue entry but failed to save.
	// Allow explicit confirmation after disk repair without re-admitting work.
	if job, ok := m.jobs[id]; ok && job.OperationStatus == "canceled" && m.lastPersistError != nil {
		m.persistLocked()
		if m.lastPersistError != nil {
			return false, ErrCancellationPersistence
		}
	}
	return false, nil
}
func (m *Manager) CancelAll() int {
	count, _ := m.CancelAllWithError()
	return count
}

// CancelAllWithError retains the in-process stop even if saving fails. Its
// count is the number of cancellation requests, not completed remote actions.
func (m *Manager) CancelAllWithError() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids, err := m.cancelAllLocked(m.stoppableIDsLocked())
	return len(ids), err
}

func (m *Manager) stoppableIDsLocked() []string {
	ids := make([]string, 0, len(m.active)+len(m.pending))
	for id, attempt := range m.active {
		if m.canStopAttemptLocked(id, attempt) {
			ids = append(ids, id)
		}
	}
	for _, job := range m.pending {
		ids = append(ids, job.ID)
	}
	return ids
}

// Use exactly the IDs confirmed under mu, including the entire pending
// queue. The same list decides the count and which orders may be released.
func (m *Manager) cancelAllLocked(ids []string) ([]string, error) {
	if len(ids) == 0 && m.lastPersistError == nil {
		return nil, nil
	}
	for _, id := range ids {
		job := m.jobs[id]
		if job == nil || m.deleting[emailKey(job.Email)] {
			return nil, errors.New("account is being deleted or restored")
		}
	}
	for _, id := range ids {
		m.signalStopLocked(id)
	}
	now := time.Now().UTC()
	events := make([]JobEvent, 0, len(m.pending))
	for _, job := range m.pending {
		interruptTOTPWorkflow(job, "流程已取消，后续步骤未执行")
		job.Status = StatusCanceled
		if !restoreCanceledSuboperation(job) {
			job.Prompt = "操作已取消"
		}
		job.OperationStatus, job.OperationError = "canceled", ""
		if isAutomaticRepair(job) {
			clearAutoRepairTargets(job)
		}
		job.UpdatedAt = now
		job.FinishedAt = &now
		events = append(events, m.applyEventLocked(JobEvent{JobID: job.ID, Status: job.Status, Stage: "cancel", Prompt: job.Prompt, At: now}))
	}
	m.pending = nil
	m.persistLocked()
	if m.lastPersistError != nil {
		return ids, ErrCancellationPersistence
	}
	for _, event := range events {
		m.publishEventLocked(event)
	}
	return ids, nil
}

// Delete removes jobs that are not currently running and returns the number removed.
func (m *Manager) Delete(ids []string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	removed := 0
	for id := range set {
		if _, running := m.active[id]; running {
			continue
		}
		job, ok := m.jobs[id]
		if !ok || m.deleting[emailKey(job.Email)] || m.importing[emailKey(job.Email)] {
			continue
		}
		if err := m.archiveAutomaticChildLocked(job); err != nil {
			continue
		}
		m.cancelAccountQueryLocked(job.Email)
		delete(m.jobs, id)
		m.removePendingLocked(id)
		removed++
	}
	if removed > 0 {
		m.persistLocked()
	}
	return removed
}

func (m *Manager) Retry(id string) (*Job, error) {
	return m.RetryWithValues(id, nil)
}

// RetryWithValues validates eligibility and applies edited credentials under
// the same lock, so a rejected retry cannot mutate a completed account.
func (m *Manager) RetryWithValues(id string, values map[string]any) (*Job, error) {
	return m.retryWithValues(id, values, nil)
}

func (m *Manager) retryWithValues(id string, values map[string]any, selected *Job) (result *Job, err error) {
	if hasSub2RepairInput(values) {
		return nil, ErrAutomaticChildInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if selected != nil && !m.jobs[id].matchesSelectedAction(selected) {
		return nil, ErrAccountActionChanged
	}
	if m.admissionPaused {
		return nil, ErrAdmissionPaused
	}
	if m.closing || m.rootCtx.Err() != nil {
		return nil, errors.New("job manager is shutting down")
	}
	job, ok := m.jobs[id]
	if !ok {
		return nil, osErrNotFound(id)
	}
	method, err := AuthorizationMethodForValues(job.AuthorizationMethod, values)
	if err != nil {
		return nil, err
	}
	// Retry starts authentication (or completes an issued grant); a previous
	// setup operation must not make that new intent look like re-enrollment.
	localCandidate := &Job{ID: job.ID, Email: job.Email, Operation: "full"}
	if m.store != nil && savedOAuthGrantAvailable(m.store.Root, id, job.Email, job.OAuthResultID) {
		localCandidate = &Job{ID: id, Email: job.Email, Operation: "resume"}
	} else if job.unsupportedOutput {
		return nil, errUnknownAuthorizationClient
	}
	if err := m.checkTOTPActionLocked(job.Email, localCandidate); err != nil {
		return nil, err
	}
	if m.deleting[emailKey(job.Email)] || m.importing[emailKey(job.Email)] {
		return nil, errors.New("account is being deleted or restored")
	}
	if job.Status != StatusImported && job.Status != StatusFailed && job.Status != StatusCanceled && job.Status != "resume_available" && job.Status != "reauth_required" {
		return nil, fmt.Errorf("job %s is not retryable", id)
	}
	editIntent := values
	if job.Status == StatusImported {
		// Resolving an imported action can add saved fields to its delta. Own
		// the account before reading that source, not only before the write.
		editIntent = map[string]any{"password": nil}
	}
	releaseEdit, err := m.acquireCredentialEditLeaseLocked(job.Email, editIntent)
	if err != nil {
		return nil, err
	}
	if releaseEdit != nil {
		defer func() { m.finishCredentialEditLocked(releaseEdit, result) }()
	}
	writeCandidate := localCandidate
	if hasCredentialDelta(editIntent) {
		// Editing credentials is not a pure local grant completion. Recheck
		// after ownership, without borrowing that recovery's exemption.
		writeCandidate = &Job{Operation: "full"}
	}
	if err := m.checkTOTPActionLocked(job.Email, writeCandidate); err != nil {
		return nil, err
	}
	if job.Status == StatusImported {
		var err error
		values, err = m.prepareImportedActionLocked(job, values)
		if err != nil {
			return nil, err
		}
	}
	before := cloneJob(job)
	now := time.Now().UTC()
	resume := m.store != nil && savedOAuthGrantAvailable(m.store.Root, id, job.Email, job.OAuthResultID)
	if job.unsupportedOutput && !resume {
		return nil, errUnknownAuthorizationClient
	}
	pendingRefresh := m.pendingRefreshOperation(job)
	finalizingRepair := before.LastOperationType == "automatic_relogin" && len(before.AutoRepairPendingAccountIDs) > 0 && before.AutoRepairBackend != "" && (pendingRefresh != "" || (resume && m.store != nil && savedOAuthGrantAvailable(m.store.Root, id, job.Email, job.OAuthResultID)))
	if pendingRefresh != "" {
		job.Operation, job.LastOperationType = pendingRefresh, "reauthorize"
		resume = false
	} else if resume {
		job.Operation = "resume"
		job.LastOperationType = "resume"
	} else {
		job.Operation = "full"
		job.LastOperationType = "reauthorize"
		if job.Attempts == 0 {
			job.LastOperationType = "initial_authorization"
		}
	}
	job.SecurityActionReturnStatus = ""
	job.AuthorizationMethod = method
	job.ResetTOTP = false
	initializeTOTPWorkflow(job, nil)
	if job.Input == nil {
		job.Input = map[string]any{}
	}
	clearAuthenticationInputCandidates(job)
	for key, value := range values {
		job.Input[key] = cloneValue(value)
	}
	if proxy, ok := values["proxyUrl"].(string); ok {
		job.ProxyConfigured = proxy != ""
	}
	if password, ok := values["password"].(string); ok {
		job.HasPassword = password != ""
		job.LoginMode = "email_otp"
		if password != "" {
			job.LoginMode = "password"
		}
	}
	if totp, ok := values["totpSecret"].(string); ok {
		job.HasTOTPKey = totp != ""
	}
	if mailURL, ok := values["mailApiUrl"].(string); ok {
		job.MailAPIURL = mailURL
	}
	if !resume {
		job.CurrentPhone = ""
		job.PhoneRetryRequired = false
	}
	clearManualRepairState(job)
	beginOperationState(job)
	if finalizingRepair {
		// This retry only completes an already saved one-time result. Retain
		// its original synchronization targets; a fresh manual login must not.
		job.AutoRepairPendingAccountIDs = append([]int(nil), before.AutoRepairPendingAccountIDs...)
		job.AutoRepairBackend = before.AutoRepairBackend
		job.LastOperationType = "automatic_relogin"
		job.AutoRepairQueuedPlanType = before.AutoRepairQueuedPlanType
		job.AutoRepairQueuedRemotePlanTypes = append([]string(nil), before.AutoRepairQueuedRemotePlanTypes...)
	}
	job.LastOperationAt = now
	job.LastError = ""
	job.Stage, job.Prompt = "queued", "正在重新建立登录会话"
	if pendingRefresh != "" {
		job.Prompt = "正在完成已保存的刷新授权"
	} else if resume {
		job.Prompt = "正在保存已取得的授权令牌"
	}
	job.Status = StatusQueued
	job.QueuedAt = now
	job.Error = ""
	job.FinishedAt = nil
	job.UpdatedAt = now
	if err := m.commitAdmissionLocked(job, before, JobEvent{JobID: job.ID, Status: StatusQueued, Stage: "queued", Prompt: job.Prompt, At: now}); err != nil {
		return nil, err
	}
	m.saveSecretsLocked(job, values)
	return cloneJob(job), nil
}

// Input records a user supplied OTP or phone code without persisting the
// value in ordinary job metadata. The runner receives it through the in-memory
// Input map while the process is alive.
func (m *Manager) Input(id string, values map[string]any) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inputLocked(id, "", values)
}

// InputForStage atomically checks the prompt and accepts its response. Once
// accepted, the console must stop offering that prompt while validation runs.
func (m *Manager) InputForStage(id, stage string, values map[string]any) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if stage == "" {
		return false
	}
	return m.inputLocked(id, stage, values)
}

// InputAutomaticSMS checks the retry pause under the same lock that admits
// the code. Subscriber delivery may lag behind a deferred protocol event, so
// a console-side snapshot alone must never authorize an automatic submission.
func (m *Manager) InputAutomaticSMS(id, code string) bool {
	return m.InputAutomaticSMSForPrompt(id, code, nil)
}

func (m *Manager) InputAutomaticSMSForPrompt(id, code string, selected *Job) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok || job.PhoneRetryRequired || selected != nil && !job.SameAccountPrompt(selected) {
		return false
	}
	return m.inputLocked(id, "phone_otp", map[string]any{"phone_otp": code})
}

type inputPreparation struct {
	job         *Job
	attempts    int
	operationAt time.Time
}

// InputForStageWithPreparation closes the current prompt before preparing
// dependent state, but publishes no value until preparation has finished.
// SMS polling/release uses this to prevent a fast runner from verifying a code
// before its lease has been paused. A cancellation or new prompt invalidates
// the reservation instead of seeding input into a later run.
func (m *Manager) InputForStageWithPreparation(id, stage string, values map[string]any, prepare func()) bool {
	return m.inputForStageWithPreparation(id, stage, nil, values, prepare)
}

func (m *Manager) inputForStageWithPreparation(id, stage string, expected *InputExpectation, values map[string]any, prepare func()) bool {
	if hasWorkflowControlInput(values, true) {
		return false
	}
	if prepare == nil {
		if expected != nil {
			return m.InputForStageExpected(id, *expected, values)
		}
		return m.InputForStage(id, stage, values)
	}
	m.mu.Lock()
	job, ok := m.jobs[id]
	if !ok || stage == "" || job.Status != stage || m.closing || m.rootCtx.Err() != nil || m.deleting[emailKey(job.Email)] || m.importing[emailKey(job.Email)] || m.active[id].canceled() || expected != nil && !m.matchesInputExpectationLocked(id, *expected) {
		m.mu.Unlock()
		return false
	}
	if attempt := m.active[id]; attempt != nil && attempt.finalizing {
		m.mu.Unlock()
		return false
	}
	if m.admissionPaused && m.active[id] == nil && !containsPending(m.pending, id) {
		m.mu.Unlock()
		return false
	}
	if m.inputPreparing == nil {
		m.inputPreparing = make(map[string]*inputPreparation)
	}
	ticket := &inputPreparation{job: job, attempts: job.Attempts, operationAt: job.LastOperationAt}
	m.inputPreparing[id] = ticket
	job.Status, job.Stage = "working", "working"
	job.Prompt = submittedInputPrompt(stage, values, job.CurrentPhone)
	job.UpdatedAt = time.Now().UTC()
	m.persistLocked()
	m.mu.Unlock()

	prepare()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inputPreparing[id] != ticket {
		return false
	}
	delete(m.inputPreparing, id)
	current, ok := m.jobs[id]
	if !ok || current != job || current.Attempts != ticket.attempts || !current.LastOperationAt.Equal(ticket.operationAt) ||
		expected != nil && !expected.matchesRecord(current) || current.Status != "working" || current.Stage != "working" {
		return false
	}
	if !m.inputLocked(id, "", values) {
		return false
	}
	if stage == "phone" || stage == "phone_otp" {
		current.PhoneError = ""
		m.persistLocked()
	}
	return true
}

func (m *Manager) inputLocked(id, stage string, values map[string]any) (accepted bool) {
	if hasWorkflowControlInput(values, false) {
		return false
	}
	if m.closing || m.rootCtx.Err() != nil {
		return false
	}
	job, ok := m.jobs[id]
	if !ok {
		return false
	}
	if _, err := AuthorizationMethodForValues(job.AuthorizationMethod, values); err != nil {
		return false
	}
	if IsRemovedAuthenticationOperation(job.Operation) {
		return false
	}
	if job.Status == StatusSucceeded || (stage != "" && job.Status != stage) {
		return false
	}
	if m.deleting[emailKey(job.Email)] || m.importing[emailKey(job.Email)] {
		return false
	}
	_, active := m.active[id]
	if m.active[id].canceled() {
		return false
	}
	if attempt := m.active[id]; attempt != nil && attempt.finalizing {
		return false
	}
	// A compatibility input can start a new operation on an inactive account
	// and retain its existing authorization-selection behavior. Once admitted,
	// the same field cannot change the current operation's identity.
	if (active || containsPending(m.pending, id)) && hasWorkflowControlInput(values, true) {
		return false
	}
	if m.totpBlockedLocked(job.Email) || m.unresolvedTOTPJournalLocked(job.Email) {
		activationInput := active && totpOperation(job.Operation) && stage == "totp_setup_otp"
		if !activationInput || len(values) != 1 {
			return false
		}
		if _, ok := values[stage].(string); !ok {
			return false
		}
	}
	freshOperation := !active && !containsPending(m.pending, id)
	if freshOperation && (m.admissionPaused || job.unsupportedOutput) {
		return false
	}
	if !active {
		releaseEdit, err := m.acquireCredentialEditLeaseLocked(job.Email, values)
		if err != nil {
			return false
		}
		if releaseEdit != nil {
			defer func() {
				var result *Job
				if accepted {
					result = job
				}
				m.finishCredentialEditLocked(releaseEdit, result)
			}()
		}
		if hasCredentialDelta(values) {
			if err := m.checkTOTPActionLocked(job.Email, &Job{Operation: job.Operation}); err != nil {
				return false
			}
		}
	}
	var before *Job
	if freshOperation {
		before = cloneJob(job)
	} else {
		delete(m.inputPreparing, id)
	}
	if job.Input == nil {
		job.Input = map[string]any{}
	}
	// The compatibility input endpoint can explicitly restart an inactive
	// task. Its previous one-time inputs belong to the ended operation, while
	// additional inputs for an already queued/live operation remain valid.
	if freshOperation {
		clearAuthenticationInputCandidates(job)
		beginOperationState(job)
		// A compatibility input on an inactive account explicitly starts a
		// new operation, including a local resume that reuses its grant ID.
		// It must not borrow an ended automatic child's guard or receipt.
		job.LastOperationType, job.LastOperationAt = job.Operation, time.Now().UTC()
	}
	for k, v := range values {
		// Input is process-local and excluded from JSON persistence. Keep all
		// values here so password/TOTP and OAuth prompts can resume correctly.
		job.Input[k] = cloneValue(v)
	}
	if phone, ok := values["phone"].(string); ok && phone != "" {
		if phone != job.CurrentPhone {
			job.PhoneRetryRequired = false
		}
		job.CurrentPhone = phone
		job.PhoneError = ""
	}
	if value, ok := values["phone_otp"].(string); ok && value == "p" {
		job.CurrentPhone = ""
		job.PhoneRetryRequired = false
	}
	if v, ok := values["password"].(string); ok && v != "" && !active {
		job.HasPassword = true
		job.LoginMode = "password"
	}
	if v, ok := values["totpSecret"].(string); ok && v != "" {
		job.HasTOTPKey = true
	}
	if _, active := m.active[id]; !active {
		job.RecoveryPaused, job.AutoRepairSyncPaused = false, false
		job.Status = StatusQueued
		job.OperationStatus = "queued"
		job.QueuedAt = time.Now().UTC()
	} else if stage != "" {
		job.Status, job.Stage = "working", "working"
		job.OperationStatus = "running"
		job.Prompt = submittedInputPrompt(stage, values, job.CurrentPhone)
		if stage == "phone" || stage == "phone_otp" {
			job.PhoneError = ""
		}
	}
	job.UpdatedAt = time.Now().UTC()
	if freshOperation {
		if err := m.commitAdmissionLocked(job, before, JobEvent{JobID: id, Status: StatusQueued, Stage: "queued", Prompt: job.Prompt, At: job.UpdatedAt}); err != nil {
			return false
		}
		m.saveSecretsLocked(job, values)
		return true
	}
	if _, active := m.active[id]; !active && !containsPending(m.pending, id) {
		m.pending = append(m.pending, job)
	}
	m.persistLocked()
	// Interactive passwords are candidates. Only the protocol's verified
	// password hook may promote one to the protected credential store. An
	// explicit import/edit retains its independent save-only contract.
	credentialValues := values
	if active {
		credentialValues = cloneMap(values)
		delete(credentialValues, "password")
	}
	m.saveSecretsLocked(job, credentialValues)
	select {
	case m.wake <- struct{}{}:
	default:
	}
	return true
}

func submittedInputPrompt(stage string, values map[string]any, phone string) string {
	value, _ := values[stage].(string)
	switch stage {
	case "password":
		return "正在验证账号密码"
	case "mfa_otp":
		return "正在验证 2FA 验证码"
	case "totp_setup_otp":
		return "正在激活新的 2FA"
	case "email_otp":
		if value == "r" {
			return "正在重新发送邮箱验证码"
		}
		return "正在验证邮箱验证码"
	case "phone":
		return "正在向 " + value + " 发送手机验证码"
	case "phone_otp":
		switch value {
		case "r":
			if phone != "" {
				return "正在向 " + phone + " 重新发送验证码"
			}
			return "正在重新发送手机验证码"
		case "p":
			return "正在返回手机号输入"
		default:
			return "正在验证手机验证码"
		}
	}
	return "正在处理输入"
}

func (m *Manager) Requeue(id, operation string) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.admissionPaused {
		return nil, ErrAdmissionPaused
	}
	if m.closing || m.rootCtx.Err() != nil {
		return nil, errors.New("job manager is shutting down")
	}
	j, ok := m.jobs[id]
	if !ok {
		return nil, osErrNotFound(id)
	}
	if IsRemovedAuthenticationOperation(operation) {
		return nil, errors.New("旧的远端恢复操作已移除")
	}
	if totpOperation(operation) || j.AuthorizationMethod == AuthorizationMethodUnsupported || j.unsupportedOutput {
		return m.queueOperationLocked(id, operation, nil)
	}
	if _, err := NormalizeAuthorizationMethod(j.AuthorizationMethod); err != nil {
		return nil, err
	}
	if err := m.checkTOTPActionLocked(j.Email, &Job{ID: j.ID, Operation: operation}); err != nil {
		return nil, err
	}
	if m.deleting[emailKey(j.Email)] || m.importing[emailKey(j.Email)] {
		return nil, errors.New("account is being deleted or restored")
	}
	if _, running := m.active[id]; running {
		return nil, fmt.Errorf("job %s is still running", id)
	}
	before := cloneJob(j)
	clearAuthenticationInputCandidates(j)
	j.Operation = operation
	beginOperationState(j)
	j.ResetTOTP = resetOperation(operation)
	initializeTOTPWorkflow(j, nil)
	j.LastOperationType = operation
	j.LastOperationAt = time.Now().UTC()
	if operation == "relogin" {
		clearManualRepairState(j)
		j.CurrentPhone, j.PhoneError = "", ""
		j.PhoneRetryRequired = false
		j.TOTPSetupSecret, j.TOTPSetupURI, j.TOTPSetupError = "", "", ""
	}
	j.Status = StatusQueued
	j.QueuedAt = time.Now().UTC()
	j.Error, j.LastError = "", ""
	j.FinishedAt = nil
	j.UpdatedAt = time.Now().UTC()
	if err := m.commitAdmissionLocked(j, before, JobEvent{JobID: id, Status: StatusQueued, Stage: "queued", Prompt: j.Prompt, At: j.UpdatedAt}); err != nil {
		return nil, err
	}
	return cloneJob(j), nil
}

func clearManualRepairState(job *Job) {
	job.RecoveryPaused, job.AutoRepairSyncPaused = false, false
	job.AutoRepairBlocked = false
	job.AutoRepairBlockedReason = ""
	job.AutoRepairPendingAccountIDs = nil
	job.AutoRepairBackend = ""
	job.AutoRepairLastError = ""
	job.AutoRepairSkippedReason, job.AutoRepairQueuedPlanType = "", ""
	job.AutoRepairQueuedRemotePlanTypes = nil
	job.SecurityCheckRequired = false
	job.PhoneError = ""
}

// QueueOperation atomically updates process-local inputs and schedules a
// follow-up operation. It prevents monitor repair from waking the scheduler
// between Input and Requeue.
func (m *Manager) QueueOperation(id, operation string, values map[string]any) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.queueOperationLocked(id, operation, values)
}

func (m *Manager) queueOperationLocked(id, operation string, values map[string]any) (queued *Job, err error) {
	return m.queueOperationAutomaticLocked(id, operation, values, nil)
}

func (m *Manager) queueOperationAutomaticLocked(id, operation string, values map[string]any, automation *AutomationRef) (queued *Job, err error) {
	if m.admissionPaused {
		return nil, ErrAdmissionPaused
	}
	if m.closing || m.rootCtx.Err() != nil {
		return nil, errors.New("job manager is shutting down")
	}
	j, ok := m.jobs[id]
	if !ok {
		return nil, osErrNotFound(id)
	}
	if operation == "complete-2fa" {
		if err := validateTOTPCompletionValues(values); err != nil {
			return nil, err
		}
	}
	if operation == "reset-2fa" || operation == "complete-2fa" {
		if replay, ok, err := m.replayTOTPIntentLocked(j, values); err != nil || ok {
			return replay, err
		}
	}
	if operation == "complete-2fa" {
		return m.queueTOTPCompletionLocked(id, values)
	}
	if IsRemovedAuthenticationOperation(operation) {
		return nil, errors.New("旧的远端恢复操作已移除")
	}
	method, err := j.authorizationForOperation(operation, values, automation == nil)
	if err != nil {
		return nil, err
	}
	if err := validateUploadTargetForOperation(values); err != nil {
		return nil, err
	}
	if err := m.checkTOTPActionLocked(j.Email, &Job{ID: j.ID, Operation: operation}); err != nil {
		return nil, err
	}
	if resetOperation(operation) {
		if err := m.checkOtherTOTPResultsLocked(j.Email, j.ID); err != nil {
			return nil, err
		}
		for _, related := range m.jobs {
			if emailKey(related.Email) == emailKey(j.Email) && related.ID != id && (containsPending(m.pending, related.ID) || m.active[related.ID] != nil) {
				return nil, errors.New("同账号已有任务排队或运行，请结束后再重置 2FA")
			}
		}
	}
	if m.deleting[emailKey(j.Email)] || m.importing[emailKey(j.Email)] {
		return nil, errors.New("account is being deleted or restored")
	}
	if _, running := m.active[id]; running {
		return nil, fmt.Errorf("job %s is still running", id)
	}
	wasImported := j.Status == StatusImported
	editIntent := values
	if wasImported {
		editIntent = map[string]any{"password": nil}
	}
	releaseEdit, err := m.acquireCredentialEditLeaseLocked(j.Email, editIntent)
	if err != nil {
		return nil, err
	}
	if releaseEdit != nil {
		defer func() { m.finishCredentialEditLocked(releaseEdit, queued) }()
	}
	writeCandidate := &Job{ID: j.ID, Operation: operation}
	if hasCredentialDelta(editIntent) {
		writeCandidate.ID = ""
	}
	if err := m.checkTOTPActionLocked(j.Email, writeCandidate); err != nil {
		return nil, err
	}
	if wasImported {
		var err error
		values, err = m.prepareImportedActionLocked(j, values)
		if err != nil {
			return nil, err
		}
	}
	if automation != nil && automation.Purpose == AutomaticPurposeReplenishAccount {
		values = deferredAutomaticLoginValues(values)
	}
	archiveCommitted := false
	if operation == "reset-2fa" {
		rollback, release, archiveErr := m.archiveCompletedTOTPResetLocked(j, values, releaseEdit != nil)
		if archiveErr != nil {
			return nil, archiveErr
		}
		if release != nil {
			defer func() {
				if !archiveCommitted && rollback != nil {
					undoErr := rollback()
					if undoErr != nil {
						quarantineTOTP(j)
						j.TOTPResetCommitted = false
					}
					err = errors.Join(err, undoErr)
				}
				_ = release()
			}()
		}
	}
	before := cloneJob(j)
	if j.Input == nil {
		j.Input = map[string]any{}
	}
	if automation != nil && automation.Purpose == AutomaticPurposeReplenishAccount {
		j.Input = deferredAutomaticLoginValues(j.Input)
	}
	if _, err := NormalizeAuthorizationMethod(j.AuthorizationMethod); err != nil {
		j.unsupportedOutput = true
		j.ResultSaved = false
	}
	j.AuthorizationMethod = method
	clearAuthenticationInputCandidates(j)
	for k, v := range values {
		if k == "totpIntentId" {
			continue
		}
		j.Input[k] = cloneValue(v)
	}
	if v, ok := values["proxyUrl"].(string); ok {
		j.ProxyConfigured = v != ""
	}
	if v, ok := values["password"].(string); ok {
		j.HasPassword = v != ""
	}
	if v, ok := values["totpSecret"].(string); ok {
		j.HasTOTPKey = v != ""
	}
	if v, ok := values["mailApiUrl"].(string); ok {
		j.MailAPIURL = v
	}
	j.Operation = operation
	beginOperationState(j)
	j.LastOperationType = operation
	j.SecurityActionReturnStatus = ""
	j.ResetTOTP = resetOperation(operation)
	initializeTOTPWorkflow(j, values)
	if isSuboperation(operation) {
		j.LogoutAllDevicesAfterTOTP, _ = values["logoutAllDevicesAfterTotp"].(bool)
		j.LogoutAllDevicesStatus, j.LogoutAllDevicesError = "not_requested", ""
		if j.LogoutAllDevicesAfterTOTP {
			j.LogoutAllDevicesStatus = "pending"
		}
		if j.ResetTOTP {
			j.TOTPResetStatus, j.TOTPResetPhase, j.TOTPResetError = "pending", "initial", ""
			j.TOTPResetOperationID = ""
			j.TOTPResetCommitted, j.TOTPActivationVerified = false, false
			j.TOTPIntentID, _ = values["totpIntentId"].(string)
			recordTOTPIntent(j, values)
		}
	}
	if wasImported && isSuboperation(operation) {
		j.SecurityActionReturnStatus = StatusImported
	} else if j.Attempts == 0 && (operation == "relogin" || operation == "full") {
		j.LastOperationType = "initial_authorization"
	}
	j.LastOperationAt = time.Now().UTC()
	if operation == "relogin" {
		clearManualRepairState(j)
		j.CurrentPhone, j.PhoneError = "", ""
		j.PhoneRetryRequired = false
		j.TOTPSetupSecret, j.TOTPSetupURI, j.TOTPSetupError = "", "", ""
	}
	j.Status = StatusQueued
	j.QueuedAt = time.Now().UTC()
	j.Error, j.LastError = "", ""
	j.FinishedAt = nil
	j.UpdatedAt = time.Now().UTC()
	if err := m.commitAdmissionLocked(j, before, JobEvent{JobID: id, Status: StatusQueued, Stage: "queued", Prompt: j.Prompt, At: j.UpdatedAt}, automation); err != nil {
		return nil, err
	}
	archiveCommitted = true
	m.saveSecretsLocked(j, values)
	return cloneJob(j), nil
}

func containsPending(items []*Job, id string) bool {
	for _, j := range items {
		if j.ID == id {
			return true
		}
	}
	return false
}
func safeID(id string) bool {
	if len(id) < 1 || len(id) > 128 || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func emailKey(email string) string { return strings.ToLower(strings.TrimSpace(email)) }
func (m *Manager) Subscribe(buffer int) (<-chan JobEvent, func()) {
	if buffer < 1 {
		buffer = 16
	}
	ch := make(chan JobEvent, buffer)
	m.mu.Lock()
	m.events[ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		if _, ok := m.events[ch]; ok {
			delete(m.events, ch)
			close(ch)
		}
		m.mu.Unlock()
	}
}
func (m *Manager) Emit(e JobEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	e = m.applyEventLocked(e)
	m.persistLocked()
	if m.lastPersistError == nil {
		m.publishEventLocked(e)
	}
}
func (m *Manager) emitLocked(e JobEvent) {
	m.publishEventLocked(m.applyEventLocked(e))
}

// applyEventLocked updates the account without notifying subscribers, allowing
// operation admission to persist the staged state before publishing it.
func (m *Manager) applyEventLocked(e JobEvent) JobEvent {
	job := m.jobs[e.JobID]
	e = sanitizeJobEvent(e, jobKnownSecrets(job))
	if job != nil {
		wasWaiting := operationStatusForEvent(job.Status) == "waiting"
		preserveSubmittedPrompt := job.Stage == "working" && e.Status == StatusRunning
		if d, ok := e.Data[resetlog.DataKey].(*resetlog.Detail); ok {
			// Display events must not cancel an input wait, change the terminal
			// result, or authorize a recovery. Ignore accompanying free-form data.
			e.Stage, e.Status, e.Prompt = "totp_reset_diagnostic", "", d.Message()
			e.Data = map[string]any{resetlog.DataKey: d}
			m.appendOperationLogLocked(job, e)
			return e
		}
		if m.active[e.JobID] != nil && job.FinishedAt == nil && (e.Status == "succeeded" || e.Status == StatusSucceeded) {
			// Protocol completion precedes secure credential saving and may be
			// followed by workflow steps. Only run's terminal event can complete.
			e.Stage, e.Status, e.Prompt = "finalizing", StatusRunning, "正在保存授权结果"
		}
		// Only explicitly public metadata crosses the structured event boundary.
		// Credentials and one-time values are never copied from event Data.
		if status, ok := e.Data["mailStatus"].(string); ok {
			job.MailStatus = status
		}
		if message, ok := e.Data["mailApiError"].(string); ok {
			job.MailAPIError = message
		}
		if phone, ok := e.Data["currentPhone"].(string); ok {
			job.CurrentPhone = phone
		}
		if message, ok := e.Data["phoneError"].(string); ok {
			job.PhoneError = message
		}
		if required, ok := e.Data["securityCheckRequired"].(bool); ok {
			job.SecurityCheckRequired = required
		}
		if required, ok := e.Data["phoneRetryRequired"].(bool); ok {
			job.PhoneRetryRequired = required
			if required {
				// A deferred write is uncertain. Previously queued automatic
				// input must not survive into the fresh manual prompt.
				clearPhoneInputCandidates(job)
			}
		}
		if e.Stage == "phone_rejected" {
			// A configured phone can be used by the runner before ConsumeInput.
			// Rejection must not consume its old process-local copy again.
			clearPhoneInputCandidates(job)
		}
		if e.Stage == "phone_verified" {
			job.SMSStatus = "verified"
			job.PhoneError = ""
			job.SecurityCheckRequired = false
			job.PhoneRetryRequired = false
		}
		if e.Stage != "" {
			job.Stage = e.Stage
		}
		if e.Status != "" {
			delete(m.inputPreparing, e.JobID)
			next := publicStatus(e.Stage, e.Status)
			if next != job.Status && operationStatusForEvent(next) == "waiting" {
				job.promptRevision++
			}
			job.Status = next
			// run already classified a terminal outcome. A completed account
			// state must not overwrite a failed/canceled security action.
			if job.FinishedAt == nil || job.OperationStatus == "" {
				if status := operationStatusForEvent(e.Status); status != "" {
					job.OperationStatus = status
				}
			}
		}
		// During a fresh login the method denotes the active transaction.
		// If it ends without issuing a new grant, expose the previous export's
		// restriction again, including cancellation before worker startup.
		if job.unsupportedOutput && job.FinishedAt != nil && automaticTerminalStatus(job.OperationStatus) &&
			(m.store == nil || !savedOAuthGrantAvailable(m.store.Root, job.ID, job.Email, job.OAuthResultID)) {
			job.AuthorizationMethod = AuthorizationMethodUnsupported
		}
		if e.Prompt != "" {
			job.Prompt = e.Prompt
		} else if e.Status != "" && job.FinishedAt == nil && (wasWaiting || !preserveSubmittedPrompt) {
			job.Prompt = ""
		}
		// Keep a bounded, structured summary for the logs endpoint. Never copy
		// event data because it may contain OTPs or tokens.
		m.appendOperationLogLocked(job, e)
		job.UpdatedAt = e.At
	}
	return e
}

func (m *Manager) publishEventLocked(e JobEvent) {
	for ch := range m.events {
		select {
		case ch <- e:
		default:
		}
	}
}

func clearPhoneInputCandidates(job *Job) {
	for _, key := range []string{"phone", "phone_otp", "sms_otp", "code", "value"} {
		delete(job.Input, key)
	}
}

func isTransientStatus(status string) bool {
	switch status {
	case "interrupted", "awaiting_input", StatusRunning, StatusWaitingInput, "starting", "email_otp", "password", "mfa_otp", "totp", "phone", "phone_otp", "sms_otp", "totp_setup_otp", "password_add", "password_add_starting", "totp_starting", "refreshing", "finalizing", "working":
		return true
	}
	return false
}

// publicStatus keeps the legacy console state machine visible while allowing
// protocol flows to emit generic running/awaiting_input event statuses.
func publicStatus(stage, status string) string {
	switch status {
	case "awaiting_input", "waiting_input":
		switch stage {
		case "totp", "mfa_otp":
			return "mfa_otp"
		case "sms_otp", "phone_otp":
			return "phone_otp"
		case "email_otp":
			return "email_otp"
		case "phone":
			return "phone"
		case "password":
			return "password"
		case "totp_setup", "totp_setup_otp":
			return "totp_setup_otp"
		}
		return StatusWaitingInput
	case "succeeded":
		return StatusSucceeded
	case "failed", "canceled", "completed", "queued":
		return status
	case "running":
		switch stage {
		case "start", "starting":
			return "starting"
		case "totp_starting":
			return "totp_starting"
		case "password_add", "password_add_starting":
			return "password_add_starting"
		case "resume_available", "reauth_required", "refreshing", "finalizing":
			return stage
		}
		return "working"
	default:
		return status
	}
}

func (m *Manager) Shutdown(ctx context.Context) error {
	// A writer admitted before shutdown may still own mu. Capture failures
	// across cancellation and lock acquisition, before our own checkpoint
	// can replace the diagnostic. A later close starts a fresh interval.
	atStart := m.lastPersistFailure.Load()
	m.cancel()
	m.mu.Lock()
	beforeCommit := m.lastPersistFailure.Load()
	m.closing = true
	m.accountScratch = nil
	m.directoryOwners = nil
	for _, attempt := range m.active {
		attempt.cancel()
	}
	persistErr := m.persistLocked()
	atCommit := m.lastPersistFailure.Load()
	if errors.Is(persistErr, errRecoveryPending) && atCommit != nil {
		// Closing is not a new application write. Include the earlier recovery
		// failure as well as this refusal to overwrite the source.
		persistErr = errors.Join(persistErr, atCommit)
	}
	if beforeCommit != atStart && !errors.Is(persistErr, beforeCommit) {
		persistErr = errors.Join(persistErr, beforeCommit)
	}
	if m.drained == nil {
		m.drained = make(chan struct{})
		go func() { m.wg.Wait(); m.queryWG.Wait(); close(m.drained) }()
	}
	done := m.drained
	m.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
	// The diagnostic is immutable. At a deadline another committer can
	// still hold mu inside Sync. Read the last failure without waiting for
	// that lock. A later success cannot erase a failure during this drain.
	if failure := m.lastPersistFailure.Load(); failure != atCommit {
		persistErr = errors.Join(persistErr, failure)
	}
	return errors.Join(persistErr, ctx.Err())
}
func (m *Manager) removePendingLocked(id string) {
	for i, j := range m.pending {
		if j.ID == id {
			m.pending = append(m.pending[:i], m.pending[i+1:]...)
			return
		}
	}
}
func cloneJob(j *Job) *Job {
	c := *j
	c.Logs = append([]string(nil), j.Logs...)
	c.LogEntries = append([]LogEntry(nil), j.LogEntries...)
	c.AccountRequestObservations = append([]AccountRequestObservation(nil), j.AccountRequestObservations...)
	c.Input = cloneMap(j.Input)
	c.AutoRepairPendingAccountIDs = append([]int(nil), j.AutoRepairPendingAccountIDs...)
	c.AutoRepairQueuedRemotePlanTypes = append([]string(nil), j.AutoRepairQueuedRemotePlanTypes...)
	if j.TOTPIntentReceipts != nil {
		c.TOTPIntentReceipts = make(map[string]TOTPIntentReceipt, len(j.TOTPIntentReceipts))
		for k, v := range j.TOTPIntentReceipts {
			c.TOTPIntentReceipts[k] = v
		}
	}
	if j.LastAuthRequirements != nil {
		c.LastAuthRequirements = make(map[string]bool, len(j.LastAuthRequirements))
	}
	for k, v := range j.LastAuthRequirements {
		c.LastAuthRequirements[k] = v
	}
	copyTime := func(t *time.Time) *time.Time {
		if t == nil {
			return nil
		}
		x := *t
		return &x
	}
	c.StartedAt, c.FinishedAt, c.PasswordAddedAt = copyTime(j.StartedAt), copyTime(j.FinishedAt), copyTime(j.PasswordAddedAt)
	c.SubscriptionPlanCheckedAt = copyTime(j.SubscriptionPlanCheckedAt)
	c.AutoRepairLastAttemptAt, c.AutoRepairLastSuccessAt, c.LastAuthAutomatedAt = copyTime(j.AutoRepairLastAttemptAt), copyTime(j.AutoRepairLastSuccessAt), copyTime(j.LastAuthAutomatedAt)
	return &c
}
func cloneMap(x map[string]any) map[string]any {
	if x == nil {
		return nil
	}
	out := make(map[string]any, len(x))
	for k, v := range x {
		out[k] = cloneValue(v)
	}
	return out
}
func cloneValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMap(x)
	case map[string]string:
		out := make(map[string]string, len(x))
		for k, v := range x {
			out[k] = v
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = cloneValue(v)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	case []int:
		return append([]int(nil), x...)
	default:
		return v
	}
}
func (m *Manager) RecordAuthorization(id string, automated bool, reason string, requirements map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		j.LastAuthAutomated = automated
		j.AutoRepairBlocked = false
		j.AutoRepairBlockedReason = ""
		j.LastAuthAutomationReason = reason
		now := time.Now().UTC()
		j.LastAuthAutomatedAt = &now
		j.LastAuthRequirements = make(map[string]bool, len(requirements))
		for k, v := range requirements {
			j.LastAuthRequirements[k] = v
		}
		m.persistLocked()
	}
}
func newID() string {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("job-%d", time.Now().UnixNano())
	}
	return "job-" + hex.EncodeToString(b)
}
func safeError(err error) string { return SafeJobError(err) }

func osErrNotFound(id string) error { return fmt.Errorf("job %s not found", id) }

// One-time codes belong to the live operation that requested them. Starting a
// new action retains account credentials but cannot replay an old prompt input.
func clearAuthenticationInputCandidates(job *Job) {
	// Discard the obsolete UI toggle from older process-local inputs. Login
	// now selects the password method from the current credentials itself.
	delete(job.Input, "requirePasswordLogin")
	for _, key := range []string{"code", "value", "email_otp", "emailOtp", "mfa_otp", "totp", "totpCode", "totp_setup", "totp_setup_otp", "sms_otp", "phone_otp"} {
		delete(job.Input, key)
	}
}
