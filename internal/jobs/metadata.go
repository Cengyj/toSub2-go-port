package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/store"
)

// MetadataJSONLimit includes active account history and retained trash. The
// general settings limit is too small for 1,000 accounts with 200 log lines.
// Keep both restoration and synchronous commit bounded by the same budget;
// excess data fails before replacement without trimming business evidence.
const MetadataJSONLimit int64 = 256 << 20

// Only a fixed stage is safe for display. Preserve both the classification
// and the filesystem cause for errors.Is without printing paths or payloads.
type jobStageError struct {
	stage error
	cause error
}

func (e *jobStageError) Error() string { return e.stage.Error() }
func (e *jobStageError) Unwrap() []error {
	if e.cause == nil {
		return []error{e.stage}
	}
	return []error{e.stage, e.cause}
}

var (
	errRecoveryPending     = errors.New("job metadata recovery incomplete, write refused")
	errMetadataRejected    = errors.New("job metadata was not replaced")
	errMetadataUnconfirmed = errors.New("job metadata replaced, directory sync unconfirmed")
)

func metadataReplaced(err error) bool {
	return errors.Is(err, store.ErrDurabilityUncertain) || errors.Is(err, privatefile.ErrDurabilityUncertain)
}

// Return the receipt of this synchronous attempt. The diagnostic fields must
// never determine whether a different attempt reached replacement.
func (m *Manager) persistLocked() error {
	if m.restorePending {
		if m.lastPersistError == nil {
			m.lastPersistError = errRecoveryPending
		}
		return errRecoveryPending
	}
	if m.store == nil {
		m.lastPersistError = nil
		return nil
	}
	err := m.recordMetadataResultLocked(m.commitMetadataLocked(context.Background(), nil))
	if err == nil {
		m.finishAutomaticChildrenLocked()
	}
	return err
}

func (m *Manager) recordMetadataResultLocked(cause error) error {
	if cause == nil {
		m.discoveryUnconfirmed = false
		m.cancelAllSavePending = false
		m.lastPersistError = nil
		return nil
	}
	// A candidate may be rolled back by the owner. Discard its projection
	// before it can retain an account that never became visible.
	m.metadataProjection = metadataProjectionCache{}
	stage := errMetadataRejected
	if metadataReplaced(cause) {
		stage = errMetadataUnconfirmed
	}
	failure := &jobStageError{stage: stage, cause: cause}
	m.lastPersistError = failure
	m.lastPersistFailure.Store(failure)
	if m.logger != nil {
		m.logger.Error("job metadata save failed", "stage", stage.Error())
	}
	return failure
}

// The manager lock spans projection, replacement and directory sync. Neither
// a cache hit nor a canceled reader can acknowledge a pending write.
func (m *Manager) commitMetadataLocked(ctx context.Context, source *store.JSONUpdate) error {
	projection := m.metadataProjection.begin(len(m.jobs) + len(m.trash))
	rows := make([]metadataBlock, 0, len(m.jobs))
	for _, j := range m.jobs {
		row, err := projection.encodedJob(j)
		if err != nil {
			m.metadataProjection = metadataProjectionCache{}
			return err
		}
		rows = append(rows, row)
	}
	trash := make([]map[string]any, 0, len(m.trash))
	for _, entry := range m.trash {
		trash = append(trash, projection.trash(entry))
	}
	projection.previous = nil
	if m.closing {
		// A close can be retried, but must not retain a second copy of the
		// jobs and redaction inputs after the last accepted write drains.
		m.metadataProjection = metadataProjectionCache{}
	} else {
		m.metadataProjection = projection
	}
	data, err := encodeMetadata(rows, trash, time.Now().UTC(), MetadataJSONLimit)
	if err != nil {
		m.metadataProjection = metadataProjectionCache{}
		return err
	}
	if m.metadataWriter != nil {
		return m.metadataWriter(ctx, "job-meta.json", json.RawMessage(data))
	}
	if source != nil {
		return source.Commit(ctx, data)
	}
	return m.store.WriteBytes(ctx, "job-meta.json", data)
}

func jobMetadata(j *Job) map[string]any {
	return jobMetadataWithLogProjection(j, nil)
}

func jobMetadataWithLogProjection(j *Job, projectLog func(string) string) map[string]any {
	if j == nil {
		return map[string]any{}
	}
	subscriptionDigest, subscriptionAccountID := j.subscriptionPlanDigest, j.subscriptionPlanAccountID
	exportBinding := j.replenishExportBinding
	receipts, operationID, oauthResultID := j.TOTPIntentReceipts, j.TOTPResetOperationID, j.OAuthResultID
	j = sanitizeJobForPublic(j, projectLog)

	m := map[string]any{"id": j.ID, "operation": j.Operation, "last_operation_type": j.Operation, "queued_at": j.QueuedAt, "logs": j.Logs, "mail_api_error": j.MailAPIError, "totp_setup_error": j.TOTPSetupError, "password_add_error": j.PasswordAddError, "last_auth_automated": j.LastAuthAutomated, "last_auth_automation_reason": j.LastAuthAutomationReason, "last_auth_automated_at": j.LastAuthAutomatedAt, "last_auth_requirements": j.LastAuthRequirements, "email": j.Email, "status": j.Status, "stage": j.Stage, "prompt": j.Prompt, "last_error": j.Error, "result_saved": j.ResultSaved, "created_at": j.CreatedAt, "updated_at": j.UpdatedAt, "attempt": j.Attempts, "login_mode": j.LoginMode, "mail_status": j.MailStatus, "proxy_configured": j.ProxyConfigured, "has_password": j.HasPassword, "has_totp_key": j.HasTOTPKey, "totp_known_enabled": j.TOTPKnownEnabled, "current_phone": j.CurrentPhone, "phone_error": j.PhoneError, "phone_retry_required": j.PhoneRetryRequired, "sms_provider_id": j.SMSProviderID, "sms_provider_name": j.SMSProviderName, "sms_service_label": j.SMSServiceLabel, "sms_status": j.SMSStatus, "sms_error": j.SMSError, "security_check_required": j.SecurityCheckRequired, "auto_repair_blocked": j.AutoRepairBlocked, "auto_repair_blocked_reason": j.AutoRepairBlockedReason, "auto_repair_pending_account_ids": j.AutoRepairPendingAccountIDs, "auto_repair_backend": j.AutoRepairBackend, "auto_repair_last_error": j.AutoRepairLastError}
	m["totp_intent_receipts"] = receipts
	if j.Automation.ChildID != "" {
		m["automation"] = j.Automation
		m["automation_result_saved"] = j.AutomationResultSaved
		if j.Automation.Purpose == AutomaticPurposeReplenishAccount && j.AutomationResultSaved && exportBinding != "" {
			m["replenish_export_binding"] = exportBinding
		}
	}
	m["password_add_outcome"] = j.PasswordAddOutcome
	m["account_request_observations"] = j.AccountRequestObservations
	m["totp_reset_operation_id"] = operationID
	m["oauth_result_id"] = oauthResultID
	m["totp_intent_id"] = j.TOTPIntentID
	m["totp_reset_committed"] = j.TOTPResetCommitted
	m["totp_activation_verified"] = j.TOTPActivationVerified
	m["plan_type"] = j.PlanType
	if j.RotationAt != "" {
		m["rotation_at"] = j.RotationAt
	}
	if j.PlanDegraded {
		m["plan_degraded"] = true
	}
	if !j.queryUpdatedAt().Equal(j.UpdatedAt) {
		m["display_update"] = j.displayUpdate
	}
	if j.logArchiveOrigin != nil {
		m["log_archive_origin"] = j.logArchiveOrigin
	}
	if j.SubscriptionPlanCheckedAt != nil {
		m["subscription_plan_checked_at"] = j.SubscriptionPlanCheckedAt
	}
	if j.SubscriptionPlanSource != "" {
		m["subscription_plan_source"] = j.SubscriptionPlanSource
	}
	m["subscription_plan_stale"] = j.SubscriptionPlanStale
	if subscriptionDigestValid(subscriptionDigest) && subscriptionAccountID != "" {
		m["subscription_plan_binding"] = map[string]string{"authorizationDigest": subscriptionDigest, "accountId": subscriptionAccountID}
	}
	m["auto_repair_sync_paused"], m["recovery_paused"] = j.AutoRepairSyncPaused, j.RecoveryPaused
	m["auto_repair_skipped_reason"] = j.AutoRepairSkippedReason
	m["auto_repair_queued_plan_type"] = j.AutoRepairQueuedPlanType
	m["auto_repair_queued_remote_plan_types"] = j.AutoRepairQueuedRemotePlanTypes
	if j.ManualExpiresAt != "" {
		m["manual_expires_at"] = j.ManualExpiresAt
	}
	if j.SubscriptionExpiresAt != "" {
		m["subscription_expires_at"] = j.SubscriptionExpiresAt
	}
	m["authorization_method"] = j.AuthorizationMethod
	// A queued or failed login must not rebrand an old export after restart.
	// An issued grant for the fresh operation has its own identity and path.
	if j.unsupportedOutput {
		m["authorization_method"] = AuthorizationMethodUnsupported
	}
	m["operation_status"], m["operation_error"], m["log_entries"], m["credential_warning"] = j.OperationStatus, j.OperationError, j.LogEntries, j.LastError
	if !j.LastOperationAt.IsZero() {
		m["last_operation_at"] = j.LastOperationAt
	}
	if j.QueuedAt.IsZero() {
		m["queued_at"] = nil
	}
	if j.SecurityActionReturnStatus != "" {
		m["security_action_return_status"] = j.SecurityActionReturnStatus
	}
	for key, value := range map[string]any{
		"reset_totp": j.ResetTOTP, "totp_reset_status": j.TOTPResetStatus, "totp_reset_phase": j.TOTPResetPhase,
		"totp_reset_error": j.TOTPResetError, "totp_recovery_pending": j.TOTPRecoveryPending,
		"totp_credential_invalidated":   j.TOTPCredentialInvalidated,
		"logout_all_devices_after_totp": j.LogoutAllDevicesAfterTOTP, "logout_all_devices_status": j.LogoutAllDevicesStatus,
		"logout_all_devices_error": j.LogoutAllDevicesError,
		"relogin_after_totp":       j.ReloginAfterTOTP, "upload_after_totp": j.UploadAfterTOTP,
		"totp_workflow_status": j.TOTPWorkflowStatus, "totp_workflow_step": j.TOTPWorkflowStep,
		"totp_workflow_error": j.TOTPWorkflowError, "totp_relogin_status": j.TOTPReloginStatus,
		"totp_upload_status":   j.TOTPUploadStatus,
		"upload_target":        j.UploadTarget,
		"upload_after_relogin": j.UploadAfterRelogin, "relogin_authorization_saved": j.ReloginAuthorizationSaved,
		"relogin_upload_status": j.ReloginUploadStatus, "relogin_upload_error": j.ReloginUploadError,
	} {
		m[key] = value
	}
	if j.StartedAt != nil {
		m["started_at"] = j.StartedAt
	}
	if j.FinishedAt != nil {
		m["finished_at"] = j.FinishedAt
	}
	if j.PasswordAddedAt != nil {
		m["password_added_at"] = j.PasswordAddedAt
	}
	if j.LastOperationType != "" {
		m["last_operation_type"] = j.LastOperationType
	}
	if j.AutoRepairLastAttemptAt != nil {
		m["auto_repair_last_attempt_at"] = j.AutoRepairLastAttemptAt
	}
	if j.AutoRepairLastSuccessAt != nil {
		m["auto_repair_last_success_at"] = j.AutoRepairLastSuccessAt
	}
	return m
}
