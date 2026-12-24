package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/logging"
	"tosub2-go-port/internal/protocol"
)

var ErrTOTPRecoveryPending = errors.New("2FA 修改结果尚未可靠完成，已暂停登录、重置和资料导出；仅有效激活证据允许本地保存，其他情况须人工处理")
var ErrTOTPRecoveryRequired = ErrTOTPRecoveryPending

func resetOperation(operation string) bool {
	return operation == "reset-2fa" || operation == "complete-2fa"
}

// IsTOTPChangeOperation identifies operations that may enroll or replace a
// factor. Completing a confirmed result locally does not start another change.
func IsTOTPChangeOperation(operation string) bool {
	switch strings.ToLower(strings.TrimSpace(operation)) {
	case "setup-2fa", "setup_2fa", "setup-totp", "totp_setup", "reset-2fa":
		return true
	}
	return false
}

func (m *Manager) jobBlocksTOTPLocked(j *Job) bool {
	return j.TOTPRecoveryPending || j.TOTPCredentialInvalidated || m.totpResetCompletionPendingLocked(j)
}

func (m *Manager) totpBlockedLocked(email string) bool {
	key := emailKey(email)
	for _, j := range m.jobs {
		if emailKey(j.Email) == key && m.jobBlocksTOTPLocked(j) {
			return true
		}
	}
	return false
}

func (m *Manager) checkTOTPActionLocked(email string, localCandidates ...*Job) error {
	if m.totpBlockedLocked(email) {
		return ErrTOTPRecoveryRequired
	}
	for _, j := range m.jobs {
		if emailKey(j.Email) == emailKey(email) && resetOperation(j.Operation) && (containsPending(m.pending, j.ID) || m.active[j.ID] != nil) {
			return ErrTOTPRecoveryRequired
		}
	}
	// Saving an already accepted grant does not authenticate or use a TOTP
	// seed. Keep this local recovery independent of a locked credential vault.
	changingTOTP := false
	for _, j := range localCandidates {
		if j != nil && IsTOTPChangeOperation(j.Operation) {
			changingTOTP = true
		}
		if j == nil || m.store == nil || !safeID(j.ID) {
			continue
		}
		if !changingTOTP && m.pendingRefreshOperation(j) != "" {
			return nil
		}
		switch j.Operation {
		case "resume", "complete-oauth-grant":
			// These operations can only validate and save an issued token result.
			// Missing or invalid results fail locally in the runner.
			return nil
		}
	}
	return m.checkTOTPQuarantineLocked(email, changingTOTP)
}

func (m *Manager) checkTOTPQuarantineLocked(email string, changingTOTP bool) error {
	if m.totpBlockedLocked(email) || m.unresolvedTOTPJournalLocked(email) {
		return ErrTOTPRecoveryPending
	}
	if m.vault != nil {
		c, err := credentials.LoadContext(m.rootCtx, m.vault, email)
		if err == nil && c.TOTPResetPending {
			return ErrTOTPRecoveryPending
		}
		// A shared vault can contain a setup candidate whose journal belongs
		// to another output root. Never replace it with a new enrollment.
		if err == nil && changingTOTP && (c.PendingTOTPSecret != "" || c.PendingTOTPURI != "" || c.PendingTOTPFactorID != "") {
			return ErrTOTPSetupVerificationPending
		}
	}
	return nil
}

// A previous run's journal may be the only copy of a verified new factor.
// A strictly recognized pre-mutation journal carries no changed credential;
// other private evidence must block another factor replacement.
func (m *Manager) checkOtherTOTPResultsLocked(email, currentID string) error {
	return m.checkOtherTOTPResultsForJobsLocked(email, currentID, m.totpRelatedJobsLocked(email))
}

func (m *Manager) checkOtherTOTPResultsForJobsLocked(email, currentID string, relatedJobs []*Job) error {
	if m.store == nil {
		return nil
	}
	for _, j := range relatedJobs {
		if j.ID == currentID || emailKey(j.Email) != emailKey(email) {
			continue
		}
		if m.totpResetHistoricallyCommittedLocked(j) {
			continue
		}
		path := filepath.Join(m.store.Root, j.ID, "totp-setup-result.json")
		_, err := os.Lstat(path)
		if err == nil && protocol.ValidateTOTPResetStart(path, email) == nil {
			continue
		}
		if err == nil || !errors.Is(err, os.ErrNotExist) {
			return ErrTOTPRecoveryRequired
		}
	}
	return nil
}

func quarantineTOTP(j *Job) {
	j.TOTPRecoveryPending, j.TOTPCredentialInvalidated = true, true
	j.HasTOTPKey, j.TOTPKnownEnabled = false, false
	j.TOTPSetupSecret, j.TOTPSetupURI = "", ""
	delete(j.Input, "totpSecret")
	delete(j.Input, "totp")
	delete(j.Input, "totpCode")
}

// BeginTOTPReset is the durable acknowledgement required before the protocol
// sends any factor removal or initial enrollment. A failed acknowledgement must
// abort that request.
func (m *Manager) BeginTOTPReset(ctx context.Context, id, operationID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return osErrNotFound(id)
	}
	if j.Operation != "reset-2fa" || m.closing || ctx.Err() != nil {
		return errors.New("2FA reset operation is no longer active")
	}
	operationID = strings.TrimSpace(operationID)
	if operationID == "" {
		return errors.New("2FA 重置操作标识无效")
	}
	if m.store == nil || m.vault == nil {
		return errors.New("2FA 重置需要可靠的元数据和安全凭据存储")
	}
	if _, memoryOnly := m.vault.(*credentials.MemoryStore); memoryOnly {
		return errors.New("2FA 重置需要持久安全凭据存储，当前仅支持内存保存")
	}
	if m.totpBlockedLocked(j.Email) {
		return ErrTOTPRecoveryPending
	}
	if err := m.checkOtherTOTPResultsLocked(j.Email, j.ID); err != nil {
		return err
	}
	journal, proofErr := protocol.ReadTOTPResetIdentity(filepath.Join(m.store.Root, id, "totp-setup-result.json"), j.Email)
	if proofErr != nil || resultString(journal, "operation_id") != operationID ||
		journal["operation_scope"] != "current_session" || journal["reset_totp_phase"] != "quarantine_intent" ||
		journal["disable_dispatch"] != "not_sent" || journal["enroll_attempted"] != false || journal["activation_attempted"] != false ||
		journal["old_factor_invalidated"] != false || journal["initial_enroll_attempted"] == true {
		return errors.New("2FA 操作记录不属于本次尚未发送的重置，已停止修改")
	}
	c, err := credentials.LoadContext(ctx, m.vault, j.Email)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("无法读取系统凭据，已停止 2FA 重置")
	}
	if c.TOTPResetPending {
		return ErrTOTPRecoveryPending
	}
	if c.PendingTOTPSecret != "" || c.PendingTOTPURI != "" || c.PendingTOTPFactorID != "" {
		return ErrTOTPSetupVerificationPending
	}
	c.TOTPResetPending, c.TOTPResetOperationID = true, operationID
	if err := credentials.SaveContext(ctx, m.vault, j.Email, c); err != nil {
		return &protocol.ResetStorageFailure{Stage: "preflight", Reason: "STORAGE_WRITE_FAILED", Message: "无法安全保存 2FA 重置意图，已停止后续请求"}
	}
	// Mark memory immediately after a write, including on uncertain readback.
	// This prevents a concurrent retry from using the previous secret.
	for _, related := range m.jobs {
		if emailKey(related.Email) != emailKey(j.Email) || related.ID != id && m.totpResetHistoricallyCommittedLocked(related) {
			continue
		}
		quarantineTOTP(related)
		related.TOTPResetOperationID = c.TOTPResetOperationID
		if related.ID != id && related.Status == StatusQueued {
			m.removePendingLocked(related.ID)
			related.Status, related.Error = StatusFailed, ErrTOTPRecoveryPending.Error()
		}
	}
	j.ResetTOTP, j.TOTPResetStatus, j.TOTPResetPhase = true, "disabling", "disable_intent"
	if journal["reset_totp_strategy"] == "enroll_first" {
		j.TOTPResetStatus, j.TOTPResetPhase = "preparing", "quarantine_committed"
	}
	j.UpdatedAt = time.Now().UTC()
	m.persistLocked()
	if m.lastPersistError != nil {
		return errors.New("无法可靠保存 2FA 重置阶段，已停止后续请求")
	}
	readback, err := credentials.LoadContext(ctx, m.vault, j.Email)
	if err != nil || !credentials.EqualReadback(readback, c) {
		return &protocol.ResetStorageFailure{Stage: "preflight", Reason: "STORAGE_READBACK_FAILED", Message: "2FA 重置凭据读回不一致，已停止后续请求"}
	}
	return ctx.Err()
}

// CommitTOTPReset acknowledges only the new, verified credential that the
// runner has already saved. It does not perform remote account operations.
func (m *Manager) CommitTOTPReset(ctx context.Context, id string, expected credentials.Credentials) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return osErrNotFound(id)
	}
	if !j.ResetTOTP || expected.TOTPResetPending || expected.TOTPSecret == "" || m.vault == nil || m.store == nil {
		return errors.New("2FA 新密钥尚未可靠保存")
	}
	result, proofErr := protocol.ReadTOTPResetCompletion(filepath.Join(m.store.Root, id, "totp-setup-result.json"), j.Email)
	if proofErr != nil || !totpCompletionMatchesVault(result, expected) {
		return errors.New("新密钥没有匹配的激活证据，未提交元数据")
	}
	if j.TOTPResetOperationID == "" || j.TOTPResetOperationID != expected.TOTPResetOperationID {
		return errors.New("新密钥不属于本次重置操作，未提交元数据")
	}
	readback, err := credentials.LoadContext(ctx, m.vault, j.Email)
	if err != nil || !credentials.EqualReadback(readback, expected) {
		return &protocol.ResetStorageFailure{Stage: "local_commit", Reason: "STORAGE_READBACK_FAILED", Message: "2FA 新密钥安全存储读回不一致"}
	}
	for _, related := range m.jobs {
		if emailKey(related.Email) == emailKey(j.Email) && related.TOTPResetOperationID == expected.TOTPResetOperationID {
			quarantineTOTP(related)
		}
	}
	j.TOTPActivationVerified = true
	j.TOTPResetOperationID = expected.TOTPResetOperationID
	j.TOTPResetStatus, j.TOTPResetPhase, j.TOTPResetError = "activated", "credential_persisted", ""
	m.persistLocked()
	if m.lastPersistError != nil {
		for _, related := range m.jobs {
			if emailKey(related.Email) == emailKey(j.Email) && related.TOTPResetOperationID == expected.TOTPResetOperationID {
				quarantineTOTP(related)
			}
		}
		return &protocol.ResetStorageFailure{Stage: "local_commit", Reason: "STORAGE_COMMIT_FAILED", Message: "新密钥已保存，但重置元数据保存失败，恢复资料已保留"}
	}
	return ctx.Err()
}

func resultBool(result map[string]any, key string) bool     { v, _ := result[key].(bool); return v }
func resultString(result map[string]any, key string) string { v, _ := result[key].(string); return v }

func applyTOTPResetResult(j *Job, result map[string]any, operationErr error) {
	// Redact while private input still identifies nested integration secrets.
	// Retaining a raw error here would expose it once workflow completion
	// removes the temporary upload configuration.
	known := append(jobKnownSecrets(j), resultString(result, "secret"), resultString(result, "otpauth_uri"))
	committed := j.TOTPResetCommitted
	if operation := resultString(result, "operation_id"); operation != "" && j.TOTPResetOperationID == "" {
		j.TOTPResetOperationID = operation
	}
	if resultBool(result, "activation_succeeded") && resultBool(result, "activation_verified") {
		j.TOTPActivationVerified = true
	}
	if resultBool(result, "reset_totp_requested") {
		j.ResetTOTP = true
	}
	if j.ResetTOTP && !committed {
		if status := resultString(result, "reset_totp_status"); status != "" {
			switch status {
			case "pending", "disabling", "disabled", "activated", "failed", "unknown":
				j.TOTPResetStatus = status
			}
		}
		if phase := resultString(result, "reset_totp_phase"); eventIdentifier.MatchString(phase) {
			j.TOTPResetPhase = phase
		}
		if resultBool(result, "old_factor_invalidated") || resultString(result, "reset_totp_attempted_at") != "" {
			quarantineTOTP(j)
		}
		if j.TOTPRecoveryPending || j.TOTPCredentialInvalidated {
			if j.TOTPResetStatus == "pending" || j.TOTPResetStatus == "disabling" || j.TOTPResetStatus == "disabled" || j.TOTPResetStatus == "" {
				j.TOTPResetStatus = "unknown"
			}
			if j.TOTPResetError == "" {
				j.TOTPResetError = "2FA 修改结果尚未完整确认，请保留材料并人工处理"
			}
		} else if operationErr != nil {
			j.TOTPResetStatus = "failed"
		}
		if text := resultString(result, "reset_totp_error"); text != "" {
			j.TOTPResetError = logging.RedactKnown(text, known...)
		} else if operationErr != nil {
			j.TOTPResetError = logging.RedactKnown(safeError(operationErr), known...)
		}
	}
	if j.Operation == "complete-2fa" {
		// Historical reset preferences never authorize follow-ups during recovery.
		j.LogoutAllDevicesAfterTOTP, j.ReloginAfterTOTP, j.UploadAfterTOTP = false, false, false
		status := resultString(result, "logout_all_devices_status")
		terminal := j.LogoutAllDevicesStatus == "succeeded" || j.LogoutAllDevicesStatus == "failed" || j.LogoutAllDevicesStatus == "unknown"
		switch status {
		case "pending", "skipped", "not_requested", "not_attempted":
			// An unstarted recovery preference cannot erase evidence that the
			// original operation already submitted logout or obtained a result.
			if terminal {
				return
			}
			if resultString(result, "logout_all_devices_attempted_at") != "" {
				status = "unknown"
			} else if status == "pending" {
				status = "skipped"
			}
		case "succeeded", "failed", "unknown":
		default:
			return
		}
		j.LogoutAllDevicesStatus = status
		j.LogoutAllDevicesError = logging.RedactKnown(resultString(result, "logout_all_devices_error"), known...)
		return
	}
	if resultBool(result, "logout_all_devices_requested") {
		j.LogoutAllDevicesAfterTOTP = true
	}
	if status := resultString(result, "logout_all_devices_status"); status != "" {
		switch status {
		case "not_requested", "pending", "succeeded", "failed", "unknown", "not_attempted", "skipped":
			j.LogoutAllDevicesStatus = status
		}
	}
	if j.LogoutAllDevicesAfterTOTP && j.LogoutAllDevicesStatus == "pending" {
		j.LogoutAllDevicesStatus = "not_attempted"
		if strings.TrimSpace(resultString(result, "logout_all_devices_attempted_at")) != "" {
			j.LogoutAllDevicesStatus = "unknown"
		}
	}
	j.LogoutAllDevicesError = logging.RedactKnown(resultString(result, "logout_all_devices_error"), known...)
}

// UpdateTOTPResetResult records public outcome fields only. Secret-bearing
// recovery evidence remains in the private result file until commit succeeds.
func (m *Manager) UpdateTOTPResetResult(id string, result map[string]any, operationErr error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return osErrNotFound(id)
	}
	applyTOTPResetResult(j, result, operationErr)
	j.UpdatedAt = time.Now().UTC()
	m.persistLocked()
	return m.lastPersistError
}

// applyRestoredTOTPResetResult projects private facts without committing a new
// credential or releasing quarantine during startup.
func applyRestoredTOTPResetResult(j *Job, result map[string]any) {
	if j.TOTPResetCommitted && !resetOperation(j.Operation) {
		// Historical proof must not restore old workflow preferences.
		return
	}
	applyTOTPResetResult(j, result, nil)
}
