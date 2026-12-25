package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/resetlog"
)

// Recovery rewrites the entire document. Refuse ambiguous input before
// encoding/json can silently replace an earlier jobs list or nested receipt.
type recoveryDocument map[string]json.RawMessage

var (
	documentFields      = recoveryNames("version", "jobs", "trash", "updated_at")
	automationFields    = recoveryNames("cycleId", "childId", "purpose", "policyRevision", "target", "configRevision")
	intentReceiptFields = recoveryNames("resetIntentId", "operationId", "completed")
)

func (d *recoveryDocument) UnmarshalJSON(data []byte) error {
	if authmaterial.ValidateUniqueJSONFields(data) != nil {
		return errors.New("invalid or ambiguous job metadata")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if fields == nil {
		return errors.New("missing job metadata document")
	}
	if !documentFields.valid(fields, "id", "email") {
		return errors.New("invalid job metadata fields")
	}
	if string(fields["version"]) != "2" || !bytes.HasPrefix(fields["jobs"], []byte("[")) || !bytes.HasPrefix(fields["trash"], []byte("[")) {
		return errors.New("unsupported or incomplete job metadata, expected v2 jobs and trash")
	}
	*d = fields
	return nil
}

// Only exact storage keys are read. Unknown extensions may coexist with
// them, but cannot disguise a known field by changing case or underscores.
type recoveryKeys map[string]string

func recoveryNames(names ...string) recoveryKeys {
	keys := make(recoveryKeys, len(names))
	for _, name := range names {
		keys[name] = strings.ReplaceAll(name, "_", "")
	}
	return keys
}

func (keys recoveryKeys) valid(fields map[string]json.RawMessage, forbidden ...string) bool {
	for name := range fields {
		if _, known := keys[name]; known {
			continue
		}
		// Lowercasing also catches dotted capital I. EqualFold catches
		// additional aliases accepted by encoding/json, such as long s.
		compact := strings.ToLower(strings.ReplaceAll(name, "_", ""))
		for _, reserved := range forbidden {
			if strings.EqualFold(compact, reserved) {
				return false
			}
		}
		for _, reserved := range keys {
			if strings.EqualFold(compact, reserved) {
				return false
			}
		}
	}
	return true
}

// Check nested ownership fields before encoding/json can match a differently
// cased key or turn an explicit null into a valid zero value.
func (keys recoveryKeys) decodeObject(b json.RawMessage, dst any, required ...string) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(b, &fields) != nil || fields == nil || !keys.valid(fields) {
		return false
	}
	for name := range keys {
		if string(fields[name]) == "null" || fields[name] == nil && slices.Contains(required, name) {
			return false
		}
	}
	return json.Unmarshal(b, dst) == nil
}

// jobMetadataWithLogProjection writes snake_case for public Job tags,
// with three storage-specific names.
func jobStorageKey(tag string) string {
	switch tag {
	case "attempts":
		return "attempt"
	case "error":
		return "last_error"
	case "lastError":
		return "credential_warning"
	}
	var key strings.Builder
	for _, c := range tag {
		if 'A' <= c && c <= 'Z' {
			key.WriteByte('_')
			c += 'a' - 'A'
		}
		key.WriteRune(c)
	}
	return key.String()
}

// Only the Job schema is shared, never any values from a recovery batch.
type recoveryField struct {
	index int
	key   string
}

var recoveryFields, jobFields = func() ([]recoveryField, recoveryKeys) {
	t := reflect.TypeFor[Job]()
	fields := make([]recoveryField, 0, t.NumField())
	names := []string{"totp_intent_receipts", "totp_reset_operation_id", "oauth_result_id",
		"replenish_export_binding", "subscription_plan_binding", "log_archive_origin", "display_update"}
	for i := range t.NumField() {
		tag, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if tag != "" && tag != "-" {
			key := jobStorageKey(tag)
			fields = append(fields, recoveryField{i, key})
			names = append(names, key)
		}
	}
	return fields, recoveryNames(names...)
}()

func decodeJobRecord(b []byte) (*Job, bool) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(b, &raw) != nil || !jobFields.valid(raw, "attempts", "error") {
		return nil, false
	}
	var j Job
	value := reflect.ValueOf(&j).Elem()
	for _, field := range recoveryFields {
		b := raw[field.key]
		if len(b) == 0 {
			continue
		}
		switch field.key {
		case "automation":
			// Policy revision zero is valid, but the writer always includes it.
			if !automationFields.decodeObject(b, &j.Automation, "policyRevision") || !j.Automation.valid() {
				return nil, false
			}
		case "account_request_observations":
			// Optional display metadata cannot make an otherwise valid job vanish.
			var entries []json.RawMessage
			if json.Unmarshal(b, &entries) == nil {
				for _, entry := range entries {
					var observation AccountRequestObservation
					if json.Unmarshal(entry, &observation) == nil {
						j.AccountRequestObservations = append(j.AccountRequestObservations, observation)
					}
				}
			}
			j.AccountRequestObservations = sanitizeAccountRequestObservations(j.AccountRequestObservations)
		case "plan_degraded":
			// A missing or unusable optional label must not invalidate the account.
			j.PlanDegraded = string(b) == "true"
		case "rotation_at", "manual_expires_at", "subscription_expires_at":
			// An unusable optional display value does not invalidate the job.
			var text string
			if json.Unmarshal(b, &text) == nil {
				text, _ = NormalizeExpiry(text)
				value.Field(field.index).SetString(text)
			}
		default:
			if err := json.Unmarshal(b, value.Field(field.index).Addr().Interface()); err != nil {
				return nil, false
			}
		}
	}
	// The same decoder also restores retained and paused histories. Never
	// advertise a superseded grant just because those rows skip startup work.
	if _, err := NormalizeAuthorizationMethod(j.AuthorizationMethod); err != nil {
		j.AuthorizationMethod, j.ResultSaved = AuthorizationMethodUnsupported, false
	}
	if j.UploadTarget != UploadTargetSub2API && j.UploadTarget != UploadTargetCPA {
		j.UploadTarget = ""
	}
	if b := raw["totp_intent_receipts"]; b != nil && string(b) != "null" {
		var receipts map[string]json.RawMessage
		if json.Unmarshal(b, &receipts) != nil {
			return nil, false
		}
		j.TOTPIntentReceipts = make(map[string]TOTPIntentReceipt, len(receipts))
		for id, data := range receipts {
			var receipt TOTPIntentReceipt
			if !intentReceiptFields.decodeObject(data, &receipt) || receipt.ResetIntentID == "" {
				return nil, false
			}
			j.TOTPIntentReceipts[id] = receipt
		}
	}
	if b := raw["totp_reset_operation_id"]; b != nil && json.Unmarshal(b, &j.TOTPResetOperationID) != nil {
		return nil, false
	}
	if b := raw["oauth_result_id"]; b != nil && json.Unmarshal(b, &j.OAuthResultID) != nil {
		return nil, false
	}
	if j.Automation.Purpose == AutomaticPurposeReplenishAccount && j.AutomationResultSaved {
		var binding string
		if json.Unmarshal(raw["replenish_export_binding"], &binding) == nil && subscriptionDigestValid(binding) {
			j.replenishExportBinding = binding
		}
	}
	restoreSubscriptionBinding(raw["subscription_plan_binding"], &j)
	// Discovery can supply a creation timestamp after the original archive
	// was bound to a zero timestamp.
	if b := raw["log_archive_origin"]; b != nil {
		if json.Unmarshal(b, &j.logArchiveOrigin) != nil || j.logArchiveOrigin == nil ||
			!j.logArchiveOrigin.IsZero() && !j.logArchiveOrigin.Equal(j.CreatedAt) {
			return nil, false
		}
	}
	// A display-only edit can preserve the query version for this update.
	if b := raw["display_update"]; b != nil {
		var edit struct{ At, QueryAt *time.Time }
		if json.Unmarshal(b, &edit) == nil && edit.At != nil && edit.QueryAt != nil && edit.At.Equal(j.UpdatedAt) {
			j.displayUpdate = &displayUpdate{At: *edit.At, QueryAt: *edit.QueryAt}
		}
	}
	// Submit can persist an explicitly empty email for a local job. Missing
	// and null identities are not equivalent to that round-trip.
	if j.Email == "" && string(raw["email"]) != `""` {
		return nil, false
	}
	return &j, true
}

// Startup can restore a warning, but not the previous process's credential
// draft. Keep failure and uncertainty distinct without claiming that a lost
// in-memory value still exists, including when discovering a CLI record.
func restoreCredentialPresentation(j *Job) {
	j.LastError = restoredCredentialWarning(j.LastError)
	code, _, _ := strings.Cut(j.Prompt, ": ")
	if code == "ACCOUNT_CREDENTIAL_EDIT_INCOMPLETE" {
		j.Prompt = code + ": 上次进程的凭据编辑未确认完成；未保存草稿不会跨进程恢复，请核对系统凭据及保存告警后再操作；未自动恢复登录或重启任务"
	}
}

func restoredCredentialWarning(warning string) string {
	lines := credentialWarningLines(warning)
	for i, line := range lines {
		code, _, _ := strings.Cut(line, ": ")
		switch line {
		case "系统凭据保存失败，登录资料仅保留于内存":
			code = "ACCOUNT_CREDENTIAL_SAVE_FAILED"
		case "系统凭据保存结果待核实，当前登录资料已保留，请核对后再操作":
			code = "ACCOUNT_CREDENTIAL_SAVE_UNCERTAIN"
		case "系统凭据保存后读回未确认，请保留当前资料并核实；未重复保存":
			code = "ACCOUNT_CREDENTIAL_READBACK_UNCONFIRMED"
		}
		if message := restoredCredentialWriteMessage(code); message != "" {
			lines[i] = code + ": " + message
		} else if code == "ACCOUNT_CREDENTIAL_EDIT_PENDING" {
			_, detail, _ := strings.Cut(line, ": ")
			cause, _, _ := strings.Cut(detail, ": ")
			message := "上次进程的资料编辑未确认完成；未保存草稿不会跨进程恢复，请核对已保存凭据后重新编辑"
			if classified := restoredCredentialWriteMessage(cause); classified != "" {
				// Deferred cleanup retains the protected write's exact failure
				// category. Unknown writes must not become permission to retry.
				message = cause + ": " + classified
			} else {
				reason, _, _ := strings.Cut(detail, "；")
				switch {
				case reason == "凭据已经保存，但账号锁释放未确认" || cause == "ACCOUNT_CREDENTIAL_LOCK_RELEASE":
					message = "ACCOUNT_CREDENTIAL_LOCK_RELEASE: 上次凭据已经保存，但账号锁释放未确认；上次进程的草稿不会跨进程恢复，请核实，不要重复提交"
				case reason == "凭据已经保存，但当前记录读取失败" || cause == "ACCOUNT_CREDENTIAL_MIRROR_READ_FAILED":
					message = "ACCOUNT_CREDENTIAL_MIRROR_READ_FAILED: 上次凭据已经保存，但随后读取当前记录失败；上次进程的草稿不会跨进程恢复，请核对系统凭据，不要重复提交"
				}
			}
			lines[i] = code + ": " + message + "；未自动恢复登录或重启任务"
		}
	}
	return strings.Join(lines, "\n")
}

func restoredCredentialWriteMessage(code string) string {
	switch code {
	case "ACCOUNT_CREDENTIAL_LOAD_FAILED":
		return "上次读取系统凭据失败，未覆盖原凭据；重启不会恢复上次进程中的资料草稿，请先核对安全存储"
	case "ACCOUNT_CREDENTIAL_SAVE_FAILED":
		return "上次凭据保存失败；上次进程中的未保存资料无法恢复，请核对已保存凭据并重新输入"
	case "ACCOUNT_CREDENTIAL_SAVE_UNCERTAIN":
		return "上次凭据保存结果仍待核实；重启不会恢复上次进程中的资料草稿，请核对系统凭据，勿自动重试"
	case "ACCOUNT_CREDENTIAL_READBACK_UNCONFIRMED":
		return "上次凭据保存后读回未确认；重启不会恢复上次进程中的资料草稿，请核对系统凭据，勿自动重试"
	case "ACCOUNT_CREDENTIAL_CLEAR_UNCONFIRMED":
		return "上次凭据清除后读回未确认；重启不会恢复上次进程中的资料草稿，请核对系统凭据，勿自动重试"
	}
	return ""
}

// Validate every active row before any credential recovery. A missing file
// is normal at first startup. An existing file must be a complete v2 document.
func (d recoveryDocument) activeJobs(ctx context.Context, trashedIDs, trashedEmails map[string]bool) (map[string]*Job, error) {
	var rows []json.RawMessage
	if d != nil {
		if err := json.Unmarshal(d["jobs"], &rows); err != nil {
			return nil, fmt.Errorf("restore jobs: %w", err)
		}
	}
	records := make(map[string]*Job, len(rows))
	for n, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		j, valid := decodeJobRecord(row)
		if !valid || !safeAccountID(j.ID) || trashedIDs[j.ID] || trashedEmails[emailKey(j.Email)] || records[j.ID] != nil {
			return nil, fmt.Errorf("invalid or conflicting job metadata at row %d", n+1)
		}
		records[j.ID] = j
	}
	return records, nil
}

func (m *Manager) Restore(ctx context.Context) error {
	if m.store == nil {
		return nil
	}
	// An empty manager is not a valid replacement for a failed recovery.
	// Keep the write barrier through errors (including deferred Shutdown)
	// until a complete retry reaches its synchronous commit under m.mu.
	m.mu.Lock()
	if m.closing || len(m.active) > 0 || len(m.importing) > 0 || len(m.jobs) > 0 || len(m.trash) > 0 {
		m.mu.Unlock()
		return errors.New("restore requires an empty, idle manager")
	}
	m.restorePending = true
	m.mu.Unlock()
	var raw recoveryDocument
	source, err := m.store.ReadJSONForUpdate(ctx, "job-meta.json", &raw, MetadataJSONLimit)
	if err != nil {
		return fmt.Errorf("restore job metadata: %w", err)
	}
	trash, trashedIDs, trashedEmails, err := decodeTrash(raw["trash"])
	if err != nil {
		return fmt.Errorf("restore trash: %w", err)
	}
	for _, entry := range trash {
		for _, job := range entry.Jobs {
			restoreCredentialPresentation(job)
		}
	}
	records, err := raw.activeJobs(ctx, trashedIDs, trashedEmails)
	if err != nil {
		return err
	}
	recordedAlias, err := m.recordedDirectories(records, trashedIDs)
	if err != nil {
		return errors.New("conflicting account directory names in saved records")
	}
	entries, err := os.ReadDir(m.store.Root)
	if err != nil {
		return err
	}
	for _, ent := range entries {
		if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !safeAccountID(ent.Name()) {
			continue
		}
		id := ent.Name()
		if trashedIDs[id] || recordedAlias(id) || records[id] != nil {
			continue
		}
		j := discoverDirectoryJob(ctx, m.store.Root, id, true)
		if j != nil && !trashedEmails[emailKey(j.Email)] {
			records[id] = j
		}
	}
	// Validate the entire set before any per-job recovery. Check each
	// directory again immediately before use in case another process
	// replaced it after this pass.
	checkDirectory := func(id string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := m.accountDirectoryInfo(id); err != nil {
			return errors.New("restore job directory unavailable or unsafe")
		}
		return nil
	}
	// Retained histories have no startup work. decodeTrash checks the
	// namespace and selectTrashLocked checks current disk ownership when
	// that group is restored or purged, without blocking unrelated groups.
	for id := range records {
		if err := checkDirectory(id); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing || len(m.active) > 0 || len(m.importing) > 0 || len(m.jobs) > 0 || len(m.trash) > 0 {
		return errors.New("restore requires an empty, idle manager")
	}
	// Recovery can stop after any credential or artifact read. Keep the
	// complete batch private under the lock until metadata is committed, so
	// cancellation or a disk failure cannot expose a partial restored batch
	// or prevent a caller from retrying initialization on this manager.
	previousJobs, previousPending, previousTrash := m.jobs, m.pending, m.trash
	m.pending = nil
	m.trash = trash
	committed := false
	defer func() {
		if !committed {
			m.jobs, m.pending, m.trash = previousJobs, previousPending, previousTrash
		}
	}()
	byAccount := make(map[string][]*Job, len(records))
	for id, j := range records {
		if err := checkDirectory(id); err != nil {
			return err
		}
		restoreCredentialPresentation(j)
		if j.Email != "" {
			if err := m.prepareRestoredJob(ctx, id, j, m.vault, m.accountOperationLease); err != nil {
				return err
			}
		} else {
			// No identity exists to bind credentials or recovery artifacts.
			j.Input = nil
		}
		if j.Status == StatusQueued || j.Email == "" && isTransientStatus(j.Status) {
			// Startup restores account facts, never execution authority. Even
			// an old queued intent needs an explicit new action after restart.
			j.Status, j.OperationStatus = StatusFailed, "interrupted"
			j.Prompt = "服务重启中断了上次操作，请重新选择要执行的功能"
			j.OperationError = j.Prompt
		}
		if j.Automation.ChildID != "" && automaticTerminalStatus(j.OperationStatus) && j.FinishedAt == nil {
			// Startup has no old worker or executable queue. Record when that
			// interruption was confirmed, without inventing an upload result or
			// clearing any protected result that still needs local recovery.
			now := time.Now().UTC()
			j.FinishedAt = &now
		}
		key := emailKey(j.Email)
		byAccount[key] = append(byAccount[key], j)
	}
	// Group only the membership of this private batch. Journal checks and
	// the exception for a proven historical commit stay live for every row.
	m.jobs = records
	for _, j := range m.jobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if slices.ContainsFunc(byAccount[emailKey(j.Email)], m.jobBlocksTOTPLocked) && !m.totpResetHistoricallyCommittedLocked(j) {
			quarantineTOTP(j)
			j.Status, j.Error = StatusFailed, totpRecoveryDiagnostic(j, nil)
			j.OperationStatus, j.OperationError = "failed", j.Error
			m.removePendingLocked(j.ID)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.recordMetadataResultLocked(m.commitMetadataLocked(ctx, source)); err != nil {
		return err
	}
	m.restorePending = false
	committed = true
	m.finishAutomaticChildrenLocked()
	for _, j := range m.jobs {
		if err := m.cleanupRestoredResults(j); err != nil {
			return err
		}
	}
	return nil
}

// cleanupRestoredResults runs only after the public recovery outcome commits.
// A successful credential write remains valid if a later step fails; its
// private result must remain available until the full local recovery can retry.
func (m *Manager) cleanupRestoredResults(j *Job) error {
	return m.cleanupPrivateResultEvidence(j)
}

// prepareRestoredJob reads private artifacts and credentials without requiring
// the manager lock. Callers reserve the account before a live import and pass
// the account lease callback captured while holding the manager lock.
func (m *Manager) prepareRestoredJob(ctx context.Context, id string, j *Job, vault credentials.Store, acquire func(string) (func() error, error)) error {
	// Restoring from trash resumes visibility, not an interrupted workflow.
	// Keep that contract across later service restarts: the next explicit
	// admitted operation may use the retained artifacts and protected inputs.
	if j.RecoveryPaused {
		return ctx.Err()
	}
	// Imports and completed exports can exist without a pending OAuth result.
	if j.OAuthResultID != "" && !safeID(j.OAuthResultID) {
		clearAuthenticationInputCandidates(j)
		j.Status, j.OperationStatus, j.Stage = StatusFailed, "failed", "invalid_oauth_result"
		j.Error, j.OperationError, j.Prompt = "本地授权结果标识无效，请重新发起独立操作", "本地授权结果标识无效，请重新发起独立操作", "未读取旧授权结果或连接远端"
		return ctx.Err()
	}
	j.RotationAt, _ = NormalizeExpiry(j.RotationAt)
	j.ManualExpiresAt, _ = NormalizeExpiry(j.ManualExpiresAt)
	j.SubscriptionExpiresAt, _ = NormalizeExpiry(j.SubscriptionExpiresAt)
	savedStatus, savedOperationStatus := j.Status, j.OperationStatus
	savedPrompt, savedFinishedAt := j.Prompt, j.FinishedAt
	preserveTerminalTOTP := savedStatus == StatusFailed && (j.TOTPRecoveryPending || j.TOTPCredentialInvalidated)
	wasAutomaticRepair := isAutomaticRepair(j)
	if resetOperation(j.Operation) {
		j.ResetTOTP = true
	}
	owner, incompatible, _ := inspectRecoveryExport(m.store.Root, id, j.Email)
	output := owner != ""
	grantAvailable := savedOAuthGrantAvailable(m.store.Root, id, j.Email, j.OAuthResultID)
	_, methodErr := NormalizeAuthorizationMethod(j.AuthorizationMethod)
	j.unsupportedOutput = methodErr != nil || incompatible
	j.AuthorizationMethod = AuthorizationMethodChatGPT
	if j.unsupportedOutput {
		output = false
		// A separately issued, validated grant may still need local saving.
		if !grantAvailable {
			j.AuthorizationMethod = AuthorizationMethodUnsupported
		}
	}
	if j.Input == nil {
		j.Input = map[string]any{}
	}
	clearAuthenticationInputCandidates(j)
	// The intent file can outlive a failed metadata acknowledgement or a
	// locked vault. Read its public safety markers before any recovery branch.
	if b, readErr := readRegularJSON(filepath.Join(m.store.Root, id, "totp-setup-result.json")); readErr == nil {
		var result map[string]any
		if json.Unmarshal(b, &result) == nil && result["version"] == float64(1) && resultBool(result, "reset_totp_requested") && strings.EqualFold(resultString(result, "email"), j.Email) {
			applyRestoredTOTPResetResult(j, result)
			if resetOperation(j.Operation) && !j.TOTPResetCommitted && (savedOperationStatus == "running" || savedOperationStatus == "waiting") && j.TOTPResetOperationID == resultString(result, "operation_id") {
				if d := protocol.InterruptedResetLog(result, j.Email, 1); d != nil {
					terminal := false
					for _, e := range j.LogEntries {
						if prev := e.Diagnostic; prev != nil && prev.OpRef == d.OpRef {
							d.Seq = max(d.Seq, prev.Seq+1)
							terminal = terminal || prev.Terminal
						}
					}
					if !terminal {
						m.appendOperationLogLocked(j, JobEvent{JobID: j.ID, Stage: "totp_reset_diagnostic", Prompt: d.Message(), Data: map[string]any{resetlog.DataKey: d}})
					}
				}
			}
			preserveTerminalTOTP = preserveTerminalTOTP || savedStatus == StatusFailed && (j.TOTPRecoveryPending || j.TOTPCredentialInvalidated)
		}
	}
	artifactTime := time.Now().UTC()
	if !output && j.SubscriptionPlanCheckedAt != nil {
		j.SubscriptionPlanStale = true
	}
	if output {
		applySavedSubscriptionMetadata(m.store.Root, j)
		if stat, err := os.Stat(filepath.Join(m.store.Root, id, "sub2api-import-oauth.json")); err == nil {
			artifactTime = stat.ModTime().UTC()
		}
		if j.FinishedAt == nil {
			finished := artifactTime
			j.FinishedAt = &finished
		}
	} else if grantAvailable {
		if stat, err := os.Stat(OAuthGrantPath(m.store.Root, j)); err == nil {
			artifactTime = stat.ModTime().UTC()
		}
		j.FinishedAt = nil
	}

	if j.PhoneRetryRequired {
		clearPhoneInputCandidates(j)
	}
	if j.CreatedAt.IsZero() {
		j.CreatedAt = artifactTime
	}
	if j.UpdatedAt.IsZero() {
		j.UpdatedAt = j.CreatedAt
	}
	if j.LastOperationAt.IsZero() {
		j.LastOperationAt = j.CreatedAt
	}
	if j.QueuedAt.IsZero() && j.Status != StatusImported {
		j.QueuedAt = j.CreatedAt
	}
	j.ResultSaved = output
	finalizeGrant := grantAvailable
	pendingRefresh := pendingRefreshOperation(m.store.Root, id, j.Operation)
	var recovered privateResultRecovery
	var saved credentials.Credentials
	var loadErr error = os.ErrNotExist
	if vault != nil && ((!finalizeGrant && pendingRefresh == "") || j.ResetTOTP) {
		saved, loadErr = credentials.LoadContext(ctx, vault, j.Email)
		if err := ctx.Err(); err != nil {
			return err
		}
		if loadErr == nil || errors.Is(loadErr, os.ErrNotExist) {
			var e error
			recovered, e = recoverPrivateResult(ctx, m.store.Root, j, vault, acquire)
			if e != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
				if m.logger != nil {
					m.logger.Error("private result recovery failed", "jobId", id, "error", safeError(e))
				}
			}
			saved, loadErr = credentials.LoadContext(ctx, vault, j.Email)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if loadErr == nil {
		if saved.TOTPResetPending && !m.totpResetHistoricallyCommittedLocked(j) {
			quarantineTOTP(j)
		}
		j.MailAPIURL = saved.MailAPIURL
		if saved.Password != "" && !recovered.passwordError {
			j.LoginMode = "password"
			j.HasPassword = true
		}
		if saved.TOTPSecret != "" && !saved.TOTPResetPending && !j.TOTPRecoveryPending && !j.TOTPCredentialInvalidated && !recovered.totpError {
			j.TOTPKnownEnabled = true
			j.HasTOTPKey = true
		}
		if saved.ProxyURL != "" {
			j.ProxyConfigured = true
		}
	}
	if pendingRefresh != "" {
		j.Status, j.Operation, j.Stage = StatusFailed, pendingRefresh, refreshRecoveryStage
		j.Prompt = "刷新授权已保存在私有恢复文件中，可以重试完成本地保存"
	} else if finalizeGrant {
		// The authorization code has already been consumed. Finishing this
		// result writes the durable grant locally and needs no login secret.
		// Grant recovery cannot resolve a separate account-edit warning.
		j.Status, j.Operation = "resume_available", "resume"
		j.Error = ""
		j.Prompt = "OAuth 令牌已取得，可以继续保存授权文件"
	} else {
		restoreOperationState(j, output, recovered)
	}
	// Do not silently switch password/proxy identity after restart when secrets
	// could not be recovered. Explicit input/retry can resume this record.
	interruptedWithoutResult := !finalizeGrant && pendingRefresh == "" && !j.ResetTOTP && !j.TOTPRecoveryPending && !j.TOTPCredentialInvalidated &&
		!output && !recovered.password && !recovered.totp && !recovered.passwordError && !recovered.totpError &&
		(savedStatus == StatusQueued || isTransientStatus(savedStatus) || savedStatus == "interrupted") && j.Status == StatusFailed
	if interruptedWithoutResult && ((j.HasPassword && saved.Password == "") || (j.HasTOTPKey && saved.TOTPSecret == "") || (j.ProxyConfigured && saved.ProxyURL == "")) {
		j.Status = "reauth_required"
		j.Prompt = "恢复所需凭据不可用，请重新提供登录资料"
	}
	if j.TOTPRecoveryPending || j.TOTPCredentialInvalidated {
		j.Status, j.Error = StatusFailed, totpRecoveryDiagnostic(j, nil)
	}
	if j.TOTPWorkflowStatus == "pending" || j.TOTPWorkflowStatus == "running" {
		interruptTOTPWorkflow(j, "服务重启中断了流程，请核实已完成步骤；不会自动重放操作")
		j.Status, j.Error, j.Prompt = StatusFailed, j.TOTPWorkflowError, j.TOTPWorkflowError
	}
	if j.UploadAfterRelogin && (j.ReloginUploadStatus == "pending" || j.ReloginUploadStatus == "running") {
		interruptReloginUpload(j, "服务重启中断了自动上传，请核实同步结果；不会自动重放操作")
		if j.Status == StatusQueued {
			j.Status, j.Error, j.Prompt = StatusFailed, "服务重启中断了重新授权及自动上传，请重新选择操作", "服务重启中断了重新授权及自动上传，请重新选择操作"
		}
	}
	if j.TOTPWorkflowStatus != "" && j.ReloginAfterTOTP && j.TOTPReloginStatus != "succeeded" {
		j.ResultSaved = false
	}
	if j.TOTPWorkflowStatus != "" && j.LogoutAllDevicesAfterTOTP && j.TOTPReloginStatus != "succeeded" && (j.TOTPWorkflowStep == "logout" || j.TOTPWorkflowStep == "relogin" || j.LogoutAllDevicesStatus == "succeeded" || j.LogoutAllDevicesStatus == "unknown") {
		j.ResultSaved = false
	}
	restoreOperationOutcome(j, savedStatus, savedOperationStatus, recovered)
	if wasAutomaticRepair && !(isSub2RepairChild(j) && j.AutoRepairSyncPaused) {
		unfinished := savedStatus == StatusQueued || isTransientStatus(savedStatus) || savedStatus == "interrupted" || savedOperationStatus == "queued" || savedOperationStatus == "running" || savedOperationStatus == "waiting"
		// The in-worker upload receipt can commit before the worker's final
		// status. Preserve that result when its new grant is still available.
		savedRelogin := (j.UploadTarget == UploadTargetCPA || isSub2RepairChild(j)) && j.ReloginAuthorizationSaved && output
		if savedOperationStatus == "skipped" || savedOperationStatus == "canceled" || savedStatus == StatusCanceled {
			clearAutoRepairTargets(j)
		} else if unfinished && !grantAvailable && pendingRefresh == "" && !savedRelogin {
			// A queued automatic intent may predate the current monitor policy,
			// including a skip whose metadata write failed before replacement.
			// Only a fresh monitor eligibility pass may admit another login when
			// no private result exists. Saved one-time
			// grants retain their targets and existing manual finalization route;
			// they must never be replaced by a newly started authorization.
			clearAutoRepairTargets(j)
			if !j.TOTPRecoveryPending && !j.TOTPCredentialInvalidated {
				setAutoRepairSkipped(j, "服务已重启，旧自动重登任务未继续；后续由巡检重新检查资格", time.Now().UTC())
			}
		}
	}
	if j.AuthorizationMethod == AuthorizationMethodUnsupported && !j.TOTPRecoveryPending && !j.TOTPCredentialInvalidated && !recovered.passwordError && !recovered.totpError {
		j.Status, j.Prompt = "reauth_required", errUnknownAuthorizationClient.Error()
	}
	if preserveTerminalTOTP && !recovered.totp {
		j.FinishedAt = savedFinishedAt
		if savedPrompt != "" {
			j.Prompt = savedPrompt
		}
	}
	if IsRemovedAuthenticationOperation(j.Operation) {
		j.Status, j.OperationStatus, j.Stage = StatusFailed, "failed", "manual_review_required"
		j.Error, j.OperationError, j.Prompt = "旧的独立 2FA 核实或恢复操作已移除，需要人工处理", "旧的独立 2FA 核实或恢复操作已移除，需要人工处理", "不会恢复旧会话或自动发送远端请求"
		if strings.EqualFold(strings.TrimSpace(j.Operation), "recover-2fa") && !m.totpResetHistoricallyCommittedLocked(j) {
			quarantineTOTP(j)
		}
	}
	return ctx.Err()
}

func readRegularJSON(path string) ([]byte, error) {
	if filepath.Base(path) == "totp-setup-result.json" {
		return protocol.ReadTOTPResetJournalJSON(path)
	}
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > 32<<20 {
		return nil, errors.New("invalid private data file")
	}
	return os.ReadFile(path)
}

// Ownership checks only need identity fields. Decode optional member fields
// separately so a malformed extension cannot hide a known owner.
type outputOwnerFields struct {
	Email     string          `json:"email"`
	UserID    json.RawMessage `json:"chatgpt_user_id"`
	Workspace json.RawMessage `json:"chatgpt_account_id"`
	AccountID json.RawMessage `json:"account_id"`
}

type outputAccountIdentity struct {
	Name        string            `json:"name"`
	Credentials outputOwnerFields `json:"credentials"`
	Extra       outputOwnerFields `json:"extra"`
}

type outputIdentity struct {
	Type     string                  `json:"type"`
	Accounts []outputAccountIdentity `json:"accounts"`
}

func (a outputAccountIdentity) email() string {
	if email := strings.TrimSpace(a.Credentials.Email); email != "" {
		return email
	}
	if email := strings.TrimSpace(a.Extra.Email); email != "" {
		return email
	}
	return strings.TrimPrefix(strings.TrimSpace(a.Name), "oauth---")
}

// Neither a missing file nor a symlink is a recovery source. Propagate real
// read errors, including failures opening protected recovery journals.
func optionalRecoveryJSON(path string) ([]byte, error) {
	raw, err := readRegularJSON(path)
	if err == nil {
		return raw, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if info, statErr := os.Lstat(path); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, nil
	}
	return nil, err
}

// A standalone final export can establish an account without an in-flight
// operation. Discovery and purge need its owner even for unsupported clients.
func inspectRecoveryExport(root, id, expectedEmail string) (email string, incompatible bool, readErr error) {
	b, readErr := optionalRecoveryJSON(filepath.Join(root, id, "sub2api-import-oauth.json"))
	if b != nil {
		var doc struct {
			Type     string `json:"type"`
			Accounts []struct {
				Name        string         `json:"name"`
				Credentials map[string]any `json:"credentials"`
				Extra       map[string]any `json:"extra"`
			} `json:"accounts"`
		}
		if json.Unmarshal(b, &doc) == nil && doc.Type == "sub2api-data" && len(doc.Accounts) > 0 {
			account := doc.Accounts[0]
			var identity outputAccountIdentity
			identity.Name = account.Name
			identity.Credentials.Email, _ = account.Credentials["email"].(string)
			identity.Extra.Email, _ = account.Extra["email"].(string)
			if owner := identity.email(); owner != "" && (expectedEmail == "" || strings.EqualFold(owner, expectedEmail)) {
				email = owner
				_, err := protocol.InspectCodexExport(account.Credentials, account.Extra, email)
				incompatible = err != nil
			}
		}
	}
	return
}

type privateResultRecovery struct{ password, totp, passwordError, passwordUnconfirmed, totpError, totpReadOnly bool }

func restoreOperationState(j *Job, output bool, recovered privateResultRecovery) {
	if j.TOTPRecoveryPending || j.TOTPCredentialInvalidated {
		j.Status, j.Error = StatusFailed, totpRecoveryDiagnostic(j, nil)
		j.Prompt = "2FA 重置未完成，已保留恢复资料；不会自动重放账号修改"
		return
	}
	if recovered.passwordUnconfirmed {
		j.Status, j.Error = StatusFailed, j.PasswordAddError
		j.Prompt = "添加密码的远端结果尚未确认，候选密码和操作证据已保留；不会重发修改请求"
		return
	}
	if recovered.passwordError || recovered.totpError {
		j.Status = StatusFailed
		j.Error = j.TOTPSetupError
		if j.Error == "" {
			j.Error = j.PasswordAddError
		}
		j.Prompt = "设置结果需要重试安全保存，私有结果已保留；不会重新执行账号修改"
		if output {
			j.Status, j.Error = StatusSucceeded, ""
			j.Prompt = "原授权文件仍可下载，设置结果需要重试安全保存"
		}
		return
	}
	if totpOperation(j.Operation) && j.Error == "" && j.TOTPWorkflowStatus == "succeeded" && j.ReloginAfterTOTP && j.TOTPReloginStatus == "succeeded" && output {
		j.Status, j.Stage, j.Error, j.Prompt = StatusSucceeded, "complete", "", "2FA 与重新授权流程已完成"
		if j.UploadAfterTOTP {
			j.Prompt = "2FA、重新授权和 " + uploadTargetLabel(j) + " 同步已完成"
		}
		return
	}
	if j.ResetTOTP && recovered.totp {
		j.Status, j.Error, j.Prompt = StatusSucceeded, "", "已恢复并安全保存新的 2FA 密钥，未重新执行账号修改或退出"
		if !output {
			j.Status = "reauth_required"
			j.Prompt = "已恢复并安全保存新的 2FA 密钥；本地未保留可用授权文件，需要另行获取授权"
		}
		if j.SecurityActionReturnStatus == StatusImported {
			j.Status = StatusImported
			j.Prompt = "已恢复并安全保存新的 2FA 密钥，请选择要执行的功能"
		}
		return
	}
	if j.ResetTOTP && j.TOTPResetPhase != "credential_persisted" {
		j.Status, j.Prompt = StatusFailed, "服务重启中断了 2FA 重置，请核实状态后重新选择操作；不会自动续跑"
		if j.TOTPResetStatus == "" || j.TOTPResetStatus == "pending" {
			j.TOTPResetStatus = "failed"
		}
		return
	}
	savedStatus := j.Status
	if savedStatus == StatusImported {
		j.QueuedAt = time.Time{}
		return
	}
	if j.SecurityActionReturnStatus == StatusImported && isSuboperation(j.Operation) {
		j.Status, j.QueuedAt = StatusFailed, time.Time{}
		j.Prompt = "服务重启中断了所选操作，请重新选择要执行的功能"
		if recovered.password || recovered.totp {
			j.Status, j.Prompt = StatusImported, "已恢复设置结果，请选择要执行的功能"
		}
		return
	}
	// A resumable result must have been confirmed on disk before this branch.
	terminal := savedStatus == StatusSucceeded || savedStatus == StatusFailed || savedStatus == StatusCanceled || savedStatus == "reauth_required"
	interrupted := savedStatus != "" && !terminal
	passwordOperation := strings.HasPrefix(savedStatus, "password_add") || j.Operation == "password_add" || j.Operation == "add_password" || j.Operation == "add-password"
	if output {
		// These branches classify the security operation and retained grant.
		// They do not confirm every field in an independent credential edit.
		switch {
		case recovered.password || recovered.totp:
			j.Status, j.Error = StatusSucceeded, ""
			j.TOTPSetupError, j.PasswordAddError = "", ""
			j.Prompt = "已恢复并安全保存设置结果，原授权文件仍可下载"
		case passwordOperation && interrupted:
			j.Status, j.Error = StatusSucceeded, ""
			j.PasswordAddError = "服务重启中断了添加密码，请重新发起"
			j.Prompt = "原授权文件仍可下载，添加密码尚未完成"
		case savedStatus == "":
			j.Status = StatusSucceeded
		case interrupted:
			j.Status = StatusFailed
			j.Prompt = "上次操作因服务重启中断，旧授权文件仍可下载"
			if j.Error == "" {
				j.Error = "上次操作未完成，请手动重试"
			}
			if strings.HasPrefix(savedStatus, "totp_") || isSuboperation(j.Operation) {
				j.TOTPSetupError = "服务重启时 2FA 设置未完成"
			}
		}
		return
	}

	// An old queue/preflight record is not a new authorization to execute.
	// Retain its account data for an explicit action, including after a write
	// whose durability was uncertain to the submitting process.
	switch {
	case savedStatus == StatusSucceeded && !isSuboperation(j.Operation):
		j.Status = "reauth_required"
	case interrupted || savedStatus == "":
		j.Status = StatusFailed
		j.Prompt = "上次流程因服务重启中断，可以重新授权"
		if j.Error == "" {
			j.Error = "上次流程未完成，请重新发起独立登录"
		}
	}
}

func recoverPrivateResult(ctx context.Context, root string, j *Job, vault credentials.Store, acquire func(string) (func() error, error)) (recovered privateResultRecovery, err error) {
	if root == "" || j == nil || vault == nil {
		return recovered, nil
	}
	// Startup restores facts only. A recorded activation is eligible for an
	// explicit local completion, never for automatic login or remote replay.
	if j.TOTPRecoveryPending || j.TOTPCredentialInvalidated {
		recovered.totpReadOnly = true
		quarantineTOTP(j)
	}
	totpPath := filepath.Join(root, j.ID, "totp-setup-result.json")
	passwordPath := filepath.Join(root, j.ID, "password-add-result.json")
	passwordEvidence, passwordReadErr := readPasswordRecoveryEvidence(passwordPath, j.Email)
	if passwordReadErr != nil {
		recovered.passwordError = true
		recovered.passwordUnconfirmed = errors.Is(passwordReadErr, protocol.ErrPasswordAddUnconfirmed)
		j.PasswordAddError = passwordReadErr.Error()
		return recovered, passwordReadErr
	}
	passwordObserved := passwordEvidence.observed()
	var lockedTOTP []byte
	totpObserved := false
	if before, readErr := readRegularJSON(totpPath); readErr == nil {
		totpObserved = true
		// A sibling password result also writes the whole credential value.
		// Reserve the ordinary account lease before reading or changing it.
		if acquire == nil {
			acquire = func(email string) (func() error, error) { return accountlock.Acquire("https://chatgpt.com", email) }
		}
		release, lockErr := acquire(j.Email)
		if lockErr != nil {
			if release != nil {
				_ = release()
			}
			quarantineTOTP(j)
			recovered.totpReadOnly = true
			return recovered, lockErr
		}
		if release == nil {
			quarantineTOTP(j)
			recovered.totpReadOnly = true
			return recovered, errors.New("本地恢复没有取得有效的普通账号操作锁")
		}
		defer release()
		latest, readErr := readRegularJSON(totpPath)
		if readErr != nil || string(latest) != string(before) {
			quarantineTOTP(j)
			recovered.totpReadOnly, recovered.totpError = true, true
			return recovered, errors.New("2FA 操作记录已变化，未覆盖凭据，请人工核实")
		}
		lockedTOTP = latest
	} else if !errors.Is(readErr, os.ErrNotExist) {
		quarantineTOTP(j)
		recovered.totpReadOnly, recovered.totpError = true, true
		return recovered, errors.New("2FA 私有操作记录无法读取，未修改凭据，资料已保留")
	} else if passwordObserved {
		// Password-only completion writes the entire credential record too.
		// Use the same ordinary lease even when there is no sibling 2FA file.
		if acquire == nil {
			acquire = func(email string) (func() error, error) { return accountlock.Acquire("https://chatgpt.com", email) }
		}
		release, lockErr := acquire(j.Email)
		if lockErr != nil || release == nil {
			if release != nil {
				_ = release()
			}
			recovered.passwordError = true
			j.PasswordAddError = "未取得账号操作锁，新密码恢复尚未执行，私有结果已保留"
			if lockErr == nil {
				lockErr = errors.New("本地恢复没有取得有效的普通账号操作锁")
			}
			return recovered, lockErr
		}
		defer release()
		// A preceding operation may have published a reset journal between the
		// first inspection and lock acquisition. Do not write past new evidence.
		if _, readErr := readRegularJSON(totpPath); !errors.Is(readErr, os.ErrNotExist) {
			quarantineTOTP(j)
			recovered.totpReadOnly, recovered.totpError = true, true
			return recovered, errors.New("2FA 操作记录已变化，未覆盖凭据，请人工核实")
		}
	}
	current, err := credentials.LoadContext(ctx, vault, j.Email)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return recovered, err
	}
	if current.TOTPResetPending {
		recovered.totpReadOnly = true
	}
	if totpObserved {
		latest, readErr := readRegularJSON(totpPath)
		if readErr != nil || string(latest) != string(lockedTOTP) {
			quarantineTOTP(j)
			recovered.totpReadOnly, recovered.totpError = true, true
			return recovered, errors.New("2FA 操作记录读取失败或已变化，未修改凭据")
		}
	}
	if passwordObserved {
		if err := passwordEvidence.verify(j.Email); err != nil {
			recovered.passwordError = true
			j.PasswordAddError = "密码操作记录无法读取或已变化，未覆盖凭据，私有结果已保留"
			return recovered, errors.New(j.PasswordAddError)
		}
	}
	var result map[string]any
	if totpObserved {
		if json.Unmarshal(lockedTOTP, &result) != nil {
			quarantineTOTP(j)
			recovered.totpReadOnly, recovered.totpError = true, true
			return recovered, errors.New("2FA 操作记录无法解析，未修改凭据")
		}
		if resultBool(result, "reset_totp_requested") {
			recovered.totpReadOnly = true
			if result["version"] != float64(1) || !strings.EqualFold(resultString(result, "email"), j.Email) {
				quarantineTOTP(j)
				return recovered, errors.New("2FA 操作记录与账号不匹配，已保留私有资料")
			}
			applyRestoredTOTPResetResult(j, result)
			if protocol.ValidateTOTPResetStart(totpPath, j.Email) == nil && !current.TOTPResetPending && !j.TOTPRecoveryPending && !j.TOTPCredentialInvalidated {
				return recovered, ctx.Err()
			}
			completion, proofErr := protocol.ReadTOTPResetCompletion(totpPath, j.Email)
			bound := proofErr == nil && totpCompletionMatchesVault(completion, current) &&
				j.TOTPResetOperationID != "" && j.TOTPResetOperationID == resultString(completion, "operation_id")
			if proofErr == nil && j.TOTPResetCommitted && j.TOTPResetOperationID == resultString(completion, "operation_id") &&
				!j.TOTPRecoveryPending && !j.TOTPCredentialInvalidated {
				j.TOTPActivationVerified = true
				j.TOTPResetStatus, j.TOTPResetPhase = "activated", "credential_persisted"
				j.HasTOTPKey, j.TOTPKnownEnabled = true, true
				return recovered, ctx.Err()
			}
			j.TOTPResetCommitted = false
			quarantineTOTP(j)
			if bound {
				j.TOTPActivationVerified = true
				j.TOTPResetError = "新 2FA 已确认；需要显式完成本地保存，不会重新登录或修改远端"
				return recovered, ctx.Err()
			}
			recovered.totpError = true
			return recovered, errors.New("2FA 激活证据或凭据绑定不完整，未修改凭据，需要人工处理")
		}
	}
	if recovered.totpReadOnly || j.ResetTOTP && j.TOTPResetCommitted {
		// Neither missing evidence nor old success metadata can release quarantine.
		j.TOTPResetCommitted = false
		quarantineTOTP(j)
		recovered.totpReadOnly, recovered.totpError = true, true
		return recovered, errors.New("2FA 私有操作证据缺失或不匹配，未修改凭据")
	}
	if passwordObserved {
		x := passwordEvidence.completion
		if x != nil {
			if current.PendingPassword != x.Password && current.Password != x.Password {
				recovered.passwordError = true
				j.PasswordAddError = "密码恢复证据与当前受保护候选不匹配，未覆盖其他客户端保存的凭据"
				return recovered, errors.New(j.PasswordAddError)
			}
			current.Password = x.Password
			current.PendingPassword = ""
			if err = saveRecoveredCredentials(ctx, vault, j.Email, current); err != nil {
				recovered.passwordError = true
				j.HasPassword = false
				j.PasswordAddError = "新密码恢复到系统凭据存储失败或读回不一致，私有结果已保留"
				return recovered, err
			}
			if err = ctx.Err(); err != nil {
				return recovered, err
			}
			recovered.password = true
			j.HasPassword = true
			if addedAt, err := time.Parse(time.RFC3339Nano, x.AddedAt); err == nil {
				j.PasswordAddedAt = &addedAt
			}
			j.PasswordAddOutcome, j.LoginMode = PasswordOutcomeAdded, "password"
			j.passwordCleanup = true
			if j.recoveryCleanup == nil {
				j.recoveryCleanup = &privateResultCleanup{}
			}
			j.recoveryCleanup.password = &passwordEvidence
		}
	}
	if totpObserved {
		if current.TOTPResetPending || j.TOTPRecoveryPending || j.TOTPCredentialInvalidated {
			// An older setup result must never replace a quarantined reset seed.
			return recovered, nil
		}
		if strings.EqualFold(resultString(result, "email"), j.Email) && resultBool(result, "activation_succeeded") {
			if current.TOTPResetOperationID != "" && current.TOTPSecret != resultString(result, "secret") {
				recovered.totpError = true
				j.TOTPSetupError = "历史 2FA 设置结果与当前已重置密钥不同，未覆盖凭据，私有结果已保留"
				return recovered, errors.New(j.TOTPSetupError)
			}
			updated, bindingErr := recoverSetupTOTPCredentials(current, result)
			if bindingErr != nil {
				recovered.totpError = true
				j.TOTPSetupError = bindingErr.Error()
				if errors.Is(bindingErr, ErrTOTPSetupVerificationPending) {
					j.HasTOTPKey, j.TOTPKnownEnabled = false, true
					delete(j.Input, "totpSecret")
				}
				return recovered, bindingErr
			}
			current = updated
			if err = saveRecoveredCredentials(ctx, vault, j.Email, current); err != nil {
				recovered.totpError = true
				j.HasTOTPKey = false
				j.TOTPSetupError = "2FA密钥恢复到系统凭据存储失败或读回不一致，私有结果已保留"
				return recovered, err
			}
			if err = ctx.Err(); err != nil {
				return recovered, err
			}
			recovered.totp = true
			j.HasTOTPKey = true
			j.TOTPKnownEnabled = true
			j.totpSetupCleanup = true
			if j.recoveryCleanup == nil {
				j.recoveryCleanup = &privateResultCleanup{}
			}
			j.recoveryCleanup.totp = append([]byte(nil), lockedTOTP...)
			j.recoveryCleanup.totpSecret, j.recoveryCleanup.totpFactorID = current.TOTPSecret, current.TOTPFactorID
		}
	}
	return recovered, ctx.Err()
}

// A store acknowledgement alone does not authorize removing the only private
// result. Read back the complete value, including unrelated protected fields.
func saveRecoveredCredentials(ctx context.Context, vault credentials.Store, email string, expected credentials.Credentials) error {
	if err := credentials.SaveContext(ctx, vault, email, expected); err != nil {
		return err
	}
	actual, err := credentials.LoadContext(ctx, vault, email)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !credentials.EqualReadback(actual, expected) {
		return errors.New("恢复凭据读回与完整保存内容不一致")
	}
	return nil
}
