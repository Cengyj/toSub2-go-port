package console

import (
	"fmt"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/sub2api"
)

func (s *Server) publicJob(j *jobs.Job) map[string]any {
	if j == nil {
		return nil
	}
	password, _ := j.Input["password"].(string)
	totp, _ := j.Input["totpSecret"].(string)
	snapshot := jobs.AccountSnapshot{Job: jobs.SanitizeJobForPublic(j),
		PasswordAvailable: password != "", TOTPAvailable: totp != "", AutoEmailOTP: j.MailAPIURL != "", QueuePosition: s.jobs.QueuePosition(j.ID)}
	state := s.jobs.TOTPListStates([]string{j.ID})[j.ID]
	return s.publicAccount(snapshot, s.accountPresentation(snapshot.Job, state))
}

// AccountSnapshot already owns a safe, log-free clone. Keep expensive private
// sanitization out of the list's presentation pass and capture queue/input
// availability with the same manager snapshot as the displayed operation.
func (s *Server) publicAccount(snapshot jobs.AccountSnapshot, presentation accountPresentation) map[string]any {
	j := snapshot.Job
	autoEmailOTP := snapshot.AutoEmailOTP
	autoRepairEligible, autoRepairReason := repairEligibility(j, snapshot.PasswordAvailable, autoEmailOTP, snapshot.TOTPAvailable)
	planExcluded := false
	if j.UploadTarget == jobs.UploadTargetCPA {
		s.cpaMu.Lock()
		planExcluded = accountplan.Excluded(j.PlanType, s.cpa.ExcludedPlanTypes)
		s.cpaMu.Unlock()
	} else if s.monitor != nil {
		planExcluded = sub2api.PlanExcluded(j.PlanType, s.monitor.Configuration().ExcludedPlanTypes)
	}
	if planExcluded {
		autoRepairEligible, autoRepairReason = false, "当前套餐已列入自动重登排除范围；仍可手动重新授权或同步"
	}
	if j.AutoRepairSyncPaused || j.RecoveryPaused {
		autoRepairEligible, autoRepairReason = false, "上次自动上传或授权恢复尚待核实，自动重登已暂停"
	}
	position, prompt := snapshot.QueuePosition, j.Prompt
	if j.Status == jobs.StatusQueued {
		position = max(position, 1)
		prompt = fmt.Sprintf("排队中，前方还有 %d 条任务", position-1)
	}
	a := &presentation.selection
	p := map[string]any{
		"autoRepairEligible": autoRepairEligible, "autoRepairEligibilityReason": autoRepairReason,
		"queuePosition": position, "completedAt": j.FinishedAt, "restartRequired": j.Status == "reauth_required",
		"id": a.ID, "accountVersion": a.AccountVersion, "accountRecordVersion": j.AccountRecordVersion(),
		"email": a.Email, "status": a.Status, "prompt": prompt, "createdAt": a.CreatedAt, "updatedAt": j.UpdatedAt,
		"lastOperationAt": a.LastOperationAt, "lastOperationType": publicOperationType(j), "lastError": firstNonEmpty(j.LastError, j.Error),
		"canDownload": a.CanDownload, "planType": j.PlanType, "loginMode": a.LoginMode, "hasTotpKey": j.HasTOTPKey,
		"autoEmailOtp": autoEmailOTP, "mailStatus": j.MailStatus, "mailApiError": j.MailAPIError,
		"currentPhone": j.CurrentPhone, "phoneError": j.PhoneError, "phoneRetryRequired": j.PhoneRetryRequired,
		"totpSetupError": j.TOTPSetupError, "passwordAddError": j.PasswordAddError, "passwordAddedAt": j.PasswordAddedAt,
		"smsProviderId": j.SMSProviderID, "smsProviderName": j.SMSProviderName, "smsServiceLabel": j.SMSServiceLabel,
		"smsStatus": j.SMSStatus, "smsError": j.SMSError, "securityCheckRequired": j.SecurityCheckRequired,
		"canRetry": a.CanRetry, "canResume": a.CanResume, "canRegenerate": a.CanRegenerate,
		"canForceRelogin": a.CanForceRelogin, "canAddPassword": a.CanAddPassword,
		"proxyConfigured": j.ProxyConfigured, "autoRepairBlocked": j.AutoRepairBlocked, "autoRepairBlockedReason": j.AutoRepairBlockedReason,
		"autoRepairPendingAccountIds": j.AutoRepairPendingAccountIDs, "autoRepairLastAttemptAt": j.AutoRepairLastAttemptAt,
		"autoRepairLastSuccessAt": j.AutoRepairLastSuccessAt, "autoRepairLastError": j.AutoRepairLastError, "attempt": a.Attempt,
		"stage": j.Stage, "startedAt": j.StartedAt, "operationStatus": a.OperationStatus, "authorizationMethod": a.AuthorizationMethod,
		"accountRequestObservations": j.AccountRequestObservations, "autoRepairSkippedReason": j.AutoRepairSkippedReason,
		"autoRepairSyncPaused": j.AutoRepairSyncPaused, "recoveryPaused": j.RecoveryPaused,
		"autoRepairQueuedPlanType": j.AutoRepairQueuedPlanType, "autoRepairQueuedRemotePlanTypes": j.AutoRepairQueuedRemotePlanTypes,
		"operationError": firstNonEmpty(j.OperationError, j.Error), "credentialWarning": j.LastError,
		"manualExpiresAt": j.ManualExpiresAt, "subscriptionExpiresAt": j.SubscriptionExpiresAt,
	}
	if version := j.RestartVersion(); version != "" {
		p["restartVersion"] = version
	}
	if version := j.PromptVersion(); version != "" {
		p["promptVersion"] = version
	}
	presentation.addTOTPDetails(j, p)
	s.addSubscriptionRefreshState(p, j)
	p["expiresAt"], p["expiresAtSource"] = jobs.EffectiveExpiry(j)
	return publicReloginUpload(j, p)
}
func publicOperationType(j *jobs.Job) string {
	op := j.Operation
	if j.LastOperationType != "" {
		op = j.LastOperationType
	}
	switch op {
	case "regenerate", "refresh", "reauthorize":
		return "reauthorize"
	case "reset-2fa", "reset_2fa":
		return "reset_2fa"
	case "complete-2fa", "complete_2fa":
		return "complete_2fa"
	case "setup-2fa", "setup_2fa", "setup-totp", "totp_setup":
		return "setup_2fa"
	case "add-password", "add_password", "password_add":
		return "add_password"
	case "relogin":
		if len(j.AutoRepairPendingAccountIDs) > 0 {
			return "automatic_relogin"
		}
		return "relogin"
	case "", "full":
		if j.Attempts > 1 {
			return "reauthorize"
		}
		return "initial_authorization"
	default:
		return op
	}
}

func (s *Server) publicSelectionJob(j *jobs.Job) map[string]any {
	return selectionDetails(s.publicJob(j))
}

func selectionDetails(p map[string]any) map[string]any {
	for _, k := range []string{"prompt", "updatedAt", "lastError", "logs"} {
		delete(p, k)
	}
	return p
}
func (s *Server) canSecurityOperation(j *jobs.Job) bool {
	if totpRecoveryBlocked(j) {
		return false
	}
	if j.Status == jobs.StatusImported {
		return true
	}
	if j.Status == jobs.StatusSucceeded && j.ResultSaved {
		return true
	}
	if j.Status == jobs.StatusQueued {
		return false
	}
	switch j.Status {
	case "phone", "phone_otp", "sms_otp", "resume_available", "reauth_required", jobs.StatusFailed, jobs.StatusCanceled:
		// Ordinary failed logins can begin a new security operation without a
		// historical session file. Incomplete security workflows retain their
		// separate evidence and admission gates.
		if j.ResetTOTP || j.TOTPWorkflowStatus != "" {
			return false
		}
		switch j.Operation {
		case "", "login", "full", "relogin":
			return true
		}
		return false
	}
	return false
}
