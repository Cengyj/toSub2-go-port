package jobs

import (
	"context"
	"errors"
	"time"
)

func initializeReloginUpload(j *Job, values map[string]any) {
	j.UploadAfterRelogin, j.ReloginAuthorizationSaved = false, false
	j.ReloginUploadStatus, j.ReloginUploadError = "", ""
	if j.Operation != "relogin" {
		return
	}
	j.UploadAfterRelogin, _ = values["uploadAfterRelogin"].(bool)
	if j.UploadAfterRelogin {
		j.ReloginUploadStatus = "pending"
	}
}

func interruptReloginUpload(j *Job, message string) {
	if !j.UploadAfterRelogin {
		return
	}
	switch j.ReloginUploadStatus {
	case "pending":
		j.ReloginUploadStatus, j.ReloginUploadError = "skipped", message
	case "running":
		j.ReloginUploadStatus, j.ReloginUploadError = "unknown", message
	default:
		return
	}
	if (isCPAAutomaticRepair(j) || isSub2RepairChild(j)) && (j.ReloginAuthorizationSaved || j.ReloginUploadStatus == "unknown") {
		j.AutoRepairSyncPaused = true
	}
	clearUploadConfiguration(j)
}

// StartReloginUpload acknowledges the new grant before starting a remote
// mutation. A previously saved grant alone is insufficient for this step.
func (m *Manager) StartReloginUpload(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	j, ok := m.jobs[id]
	if !ok {
		return osErrNotFound(id)
	}
	if j.Operation != "relogin" || !j.UploadAfterRelogin || j.ReloginUploadStatus != "pending" || !j.ReloginAuthorizationSaved || !j.ResultSaved || j.TOTPRecoveryPending || j.TOTPCredentialInvalidated {
		return errors.New("自动上传需要本次重新授权成功并保存新授权文件")
	}
	if reason := m.cpaAutoRepairPolicyReasonLocked(j, "", true); reason != "" {
		return m.pauseAutoRepairUploadLocked(j, reason)
	}
	if isSub2RepairChild(j) {
		if err := m.checkSub2RepairLocked(j, "", ""); err != nil {
			return err
		}
	}
	j.ReloginUploadStatus, j.ReloginUploadError = "running", ""
	if isCPAAutomaticRepair(j) || isSub2RepairChild(j) {
		j.AutoRepairSyncPaused = true
	}
	j.UpdatedAt = time.Now().UTC()
	event := m.applyEventLocked(JobEvent{JobID: id, Stage: "relogin_upload", Status: StatusRunning, Prompt: "新授权已保存，正在同步到 " + uploadTargetLabel(j), At: j.UpdatedAt})
	if err := m.persistLocked(); err != nil || m.store == nil {
		if isSub2RepairChild(j) {
			j.AutoRepairSkippedReason = "自动上传阶段无法可靠保存，已停止上传"
		}
		return errors.New("自动上传阶段无法可靠保存，已停止上传")
	}
	m.publishEventLocked(event)
	return nil
}

// FinishReloginUpload keeps the authorization result separate from its optional
// sync outcome and removes the process-local integration key at the boundary.
func (m *Manager) FinishReloginUpload(id string, uploadErr error, uncertain bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return osErrNotFound(id)
	}
	if isSub2RepairChild(j) {
		// A canceled worker still owns its final receipt until cleanup.
		// A queued or already released child never owns this transition.
		if active := m.active[id]; active == nil || active.finalizing {
			return ErrAutoRepairSuperseded
		}
		if uploadErr == nil && (uncertain || !j.AutoRepairSyncPaused || j.AutoRepairSkippedReason != "" ||
			!validSub2RepairBinding(j.Input, j.AutoRepairPendingAccountIDs)) {
			return ErrAutoRepairSuperseded
		}
	}
	if !j.UploadAfterRelogin || (j.ReloginUploadStatus != "pending" && j.ReloginUploadStatus != "running") {
		return errors.New("重新授权后的上传流程已结束")
	}
	if uploadErr == nil && j.ReloginUploadStatus != "running" {
		return errors.New("自动上传尚未执行")
	}
	status, prompt := "succeeded", "新授权已同步到 "+uploadTargetLabel(j)
	if uploadErr != nil {
		j.ReloginUploadError = safeError(uploadErr)
		j.ReloginUploadError = SanitizeJobForPublic(j).ReloginUploadError
		status, prompt = "failed", "新授权已保存，"+uploadTargetLabel(j)+" 同步失败"
		var recovery interface{ UploadRecoveryUnconfirmed() bool }
		var scheduling interface{ UploadSchedulingFailed() bool }
		if j.ReloginUploadStatus == "pending" || errors.Is(uploadErr, ErrAutoRepairUploadPaused) {
			status, prompt = "skipped", uploadTargetLabel(j)+" 同步未执行"
		} else if j.UploadTarget != UploadTargetCPA && !isSub2RepairChild(j) && errors.As(uploadErr, &scheduling) && scheduling.UploadSchedulingFailed() {
			status, prompt = "scheduling_failed", "Sub2API 已更新凭证，调度开启失败"
		} else if j.UploadTarget != UploadTargetCPA && errors.As(uploadErr, &recovery) && recovery.UploadRecoveryUnconfirmed() {
			status, prompt = "recovery_unconfirmed", "Sub2API 已更新凭证，账号状态恢复待核实"
		} else if uncertain {
			status, prompt = "unknown", "新授权已保存，"+uploadTargetLabel(j)+" 同步结果待核实"
		}
	}
	j.ReloginUploadStatus = status
	j.UpdatedAt = time.Now().UTC()
	if isCPAAutomaticRepair(j) {
		j.AutoRepairLastError = j.ReloginUploadError
		if uploadErr != nil && j.ReloginAuthorizationSaved {
			// Cancellation can land after the grant is saved but before the
			// upload-start fence. A monitor must not replace that new grant.
			j.AutoRepairSyncPaused = true
		}
		if uploadErr == nil {
			succeededAt := j.UpdatedAt
			j.AutoRepairLastSuccessAt = &succeededAt
			j.AutoRepairBackend, j.AutoRepairSkippedReason = "", ""
			j.AutoRepairSyncPaused = false
		}
	}
	data := map[string]any{}
	if j.ReloginUploadError != "" {
		data["mailApiError"] = j.ReloginUploadError
	}
	m.appendOperationLogLocked(j, JobEvent{JobID: id, Stage: "relogin_upload", Status: status, Prompt: prompt, Data: data, At: j.UpdatedAt})
	clearUploadConfiguration(j)
	if isSub2RepairChild(j) {
		return m.finishSub2RepairLocked(j, uploadErr, uncertain)
	}
	m.persistLocked()
	return m.lastPersistError
}
