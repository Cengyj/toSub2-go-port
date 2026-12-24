package jobs

import (
	"context"
	"errors"
	"strings"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/protocol"
)

// A failed worker alone can mean a local preflight error, an unavailable
// provider, or a lost response. Only an explicit login rejection can release
// the automatic cleanup hold. Never inspect free-form logs or error text.
func rejectedSub2RepairRevision(j *Job, err error) string {
	if !isSub2RepairChild(j) || !validSub2RepairBinding(j.Input, j.AutoRepairPendingAccountIDs) {
		return ""
	}
	// The workflow joins operation and finalization errors. A second
	// cause (e.g. uncertain persistence) invalidates the whole proof.
	for err != nil {
		switch cause := err.(type) {
		case *protocol.HTTPError:
			if cause != nil && cause.LoginRejected {
				return j.Input["sub2RepairRevision"].(string)
			}
			return ""
		case interface{ Unwrap() []error }:
			causes := cause.Unwrap()
			if len(causes) != 1 {
				return ""
			}
			err = causes[0]
		default:
			err = errors.Unwrap(err)
		}
	}
	return ""
}

// A v3 repair owns exactly one pre-existing remote account. Neither a manual
// relogin nor a legacy pending transfer carries this parent/child binding.
func isSub2RepairChild(j *Job) bool {
	return j != nil && j.Automation.Purpose == AutomaticPurposeRepair401 && j.Automation.Target == UploadTargetSub2API
}

func canceledSub2RepairGrant(j *Job) bool {
	return isSub2RepairChild(j) && j.Automation.valid() && isAutomaticRepair(j) &&
		j.Status == StatusCanceled && j.OperationStatus == StatusCanceled && j.FinishedAt != nil &&
		j.UploadAfterRelogin && j.UploadTarget == UploadTargetSub2API && j.AutoRepairSyncPaused && !j.RecoveryPaused &&
		j.ResultSaved && j.ReloginAuthorizationSaved && j.AutomationResultSaved && j.OAuthResultID != "" &&
		len(j.AutoRepairPendingAccountIDs) == 1 && j.AutoRepairPendingAccountIDs[0] > 0
}

func validSub2RepairBinding(values map[string]any, ids []int) bool {
	if len(ids) != 1 || ids[0] <= 0 || int64(ids[0]) >= 1<<53 || values["sub2RepairID"] != ids[0] {
		return false
	}
	for _, key := range []string{"sub2RepairIdentity", "sub2RepairRevision"} {
		value, ok := values[key].(string)
		if !ok || len(value) != 64 || strings.Trim(value, "0123456789abcdef") != "" {
			return false
		}
	}
	return true
}

func freezeSub2RepairValues(req AutomaticChildRequest) (map[string]any, error) {
	values := req.Values
	cfg, _ := values["sub2apiConfig"].(map[string]any)
	if req.Backend == "" || len(cfg) == 0 || values["uploadTarget"] != UploadTargetSub2API || values["uploadAfterRelogin"] != true ||
		!validSub2RepairBinding(values, req.RemoteAccountIDs) {
		return nil, ErrAutomaticChildInvalid
	}
	return map[string]any{
		"uploadAfterRelogin": true, "uploadTarget": UploadTargetSub2API, "sub2apiConfig": cfg,
		"sub2RepairID": req.RemoteAccountIDs[0], "sub2RepairIdentity": values["sub2RepairIdentity"], "sub2RepairRevision": values["sub2RepairRevision"],
	}, nil
}

// The worker already holds the shared pipeline lease. Recheck its current
// target and policy after slow preflight work, immediately before each write.
func (m *Manager) checkSub2RepairLocked(j *Job, localPlan, remotePlan string) error {
	if !isSub2RepairChild(j) || !j.Automation.valid() || !isAutomaticRepair(j) || j.UploadTarget != UploadTargetSub2API ||
		!j.UploadAfterRelogin || !j.ReloginAuthorizationSaved || !j.AutomationResultSaved || !j.ResultSaved ||
		!validSub2RepairBinding(j.Input, j.AutoRepairPendingAccountIDs) {
		return ErrAutoRepairSuperseded
	}
	active := m.active[j.ID]
	if active == nil || active.finalizing || active.canceled() || j.AutoRepairSkippedReason != "" {
		return ErrAutoRepairSuperseded
	}
	if m.findByEmailLocked(j.Email) != j {
		return m.pauseAutoRepairUploadLocked(j, automaticUploadOwnerChanged)
	}
	if m.autoRepairPolicy == nil || m.autoRepairSkipReasonLocked(j) != "" || j.AutoRepairBlocked || j.RecoveryPaused ||
		j.SecurityCheckRequired || j.TOTPRecoveryPending || j.TOTPCredentialInvalidated || m.deleting[emailKey(j.Email)] {
		return m.pauseAutoRepairUploadLocked(j, "Sub2API 自动重登策略、连接或账号状态已变化，已保留新授权")
	}
	excluded := m.autoRepairPolicy.ExcludedPlanTypes
	if localPlan != "" && accountplan.AutomaticRepairExcluded(localPlan, j.AutoRepairQueuedRemotePlanTypes, excluded) ||
		remotePlan != "" && (accountplan.AutomaticRepairExcluded(j.PlanType, []string{remotePlan}, excluded) ||
			localPlan != "" && accountplan.AutomaticRepairExcluded(localPlan, []string{remotePlan}, excluded)) {
		return m.pauseAutoRepairUploadLocked(j, "Sub2API 新授权或当前远端套餐已列入排除范围，已保留新授权")
	}
	return nil
}

// A worker snapshot predates authentication. Match provenance and the
// original target under the same lock used to check or pause this operation.
func (m *Manager) currentSub2RepairLocked(expected *Job) *Job {
	if !isSub2RepairChild(expected) || !isAutomaticRepair(expected) || !expected.Automation.valid() ||
		!expected.UploadAfterRelogin || expected.UploadTarget != UploadTargetSub2API ||
		!validSub2RepairBinding(expected.Input, expected.AutoRepairPendingAccountIDs) {
		return nil
	}
	j, active := m.jobs[expected.ID], m.active[expected.ID]
	if j == nil || active == nil || active.finalizing || j.ReloginUploadStatus != "running" || !j.AutoRepairSyncPaused ||
		j.Automation != expected.Automation || j.Email != expected.Email || !j.LastOperationAt.Equal(expected.LastOperationAt) ||
		j.OAuthResultID != expected.OAuthResultID || j.AutoRepairBackend != expected.AutoRepairBackend ||
		len(j.AutoRepairPendingAccountIDs) != 1 || j.AutoRepairPendingAccountIDs[0] != expected.AutoRepairPendingAccountIDs[0] ||
		j.Input["sub2RepairID"] != expected.Input["sub2RepairID"] ||
		j.Input["sub2RepairIdentity"] != expected.Input["sub2RepairIdentity"] || j.Input["sub2RepairRevision"] != expected.Input["sub2RepairRevision"] {
		return nil
	}
	return j
}

func (m *Manager) CheckSub2AutoRepairUpload(expected *Job, localPlan, remotePlan string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checkSub2RepairLocked(m.currentSub2RepairLocked(expected), localPlan, remotePlan)
}

func (m *Manager) PauseSub2AutoRepairUpload(expected *Job, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.currentSub2RepairLocked(expected)
	if j == nil {
		return ErrAutoRepairSuperseded
	}
	return m.pauseAutoRepairUploadLocked(j, safeError(errors.New(reason)))
}

// A confirmed update or a failed login with no new grant can release the
// target. Keep the original ID on every other path, including a failed local
// commit after a known remote result. The parent must never repeat that send.
func (m *Manager) finishSub2RepairLocked(j *Job, uploadErr error, uncertain bool) error {
	ids, backend, success := j.AutoRepairPendingAccountIDs, j.AutoRepairBackend, j.AutoRepairLastSuccessAt
	j.AutoRepairLastError = j.ReloginUploadError
	j.AutoRepairSyncPaused = true
	noGrant := !j.ReloginAuthorizationSaved && !j.AutomationResultSaved && !m.automaticGrantRecoveryPending(j) &&
		!j.RecoveryPaused && m.pendingRefreshOperation(j) == ""
	if !uncertain && (uploadErr == nil || noGrant && !m.active[j.ID].canceled() && !errors.Is(uploadErr, context.Canceled) && !errors.Is(uploadErr, context.DeadlineExceeded)) {
		j.AutoRepairSyncPaused = false
		clearAutoRepairTargets(j)
		if uploadErr == nil {
			at := j.UpdatedAt
			j.AutoRepairLastSuccessAt, j.AutoRepairSkippedReason = &at, ""
		}
	}
	if err := m.persistLocked(); err != nil {
		j.AutoRepairPendingAccountIDs, j.AutoRepairBackend, j.AutoRepairLastSuccessAt = ids, backend, success
		j.AutoRepairSyncPaused = true
		return err
	}
	return nil
}
