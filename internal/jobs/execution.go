package jobs

import (
	"context"
	"errors"
	"time"
	"tosub2-go-port/internal/resetlog"
	"tosub2-go-port/internal/store"
)

// executionAttempt owns a single runner context until the runner has returned.
// Cancellation invalidates input immediately but does not release the email
// lease; resource cleanup still belongs to that runner.
type executionAttempt struct {
	ctx             context.Context
	cancel          context.CancelFunc
	credentialEdits map[string]any
	finalizing      bool
	replenishBefore *replenishMaterial
}

func (a *executionAttempt) canceled() bool {
	return a != nil && a.ctx != nil && a.ctx.Err() != nil
}

var ErrRunnerPanic = errors.New("TASK_RUNNER_PANIC: 操作异常中断；已保留授权和恢复证据，请核对本次结果后再操作")

// A panic is an interrupted attempt, never proof that a remote request was not
// sent. Preserve the normal result/recovery finalization and never log the
// panic value: it may contain a provider response or credentials.
func invokeRunner(runner Runner, ctx context.Context, job *Job, emit func(JobEvent)) (err error) {
	returned := false
	defer func() {
		if !returned {
			_ = recover()
			err = ErrRunnerPanic
		}
	}()
	err = runner(ctx, job, emit)
	returned = true
	return err
}

func (m *Manager) Start() {
	m.startOnce.Do(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.closing || m.rootCtx.Err() != nil {
			return
		}
		// Shutdown takes the same lock before starting Wait: no Add can arrive
		// after the shutdown barrier has observed an empty scheduler.
		m.wg.Add(1)
		go m.schedule()
	})
}
func (m *Manager) schedule() {
	defer m.wg.Done()
	for {
		m.mu.Lock()
		for !m.closing && m.rootCtx.Err() == nil && len(m.active) < m.max {
			index := m.nextRunnableLocked()
			if index < 0 {
				break
			}
			job := m.pending[index]
			m.pending = append(m.pending[:index], m.pending[index+1:]...)
			if reason := m.autoRepairSkipReasonLocked(job); reason != "" {
				m.skipAutoRepairLocked(job, reason)
				continue
			}
			before := cloneJob(job)
			now := time.Now().UTC()
			job.Status = StatusRunning
			job.StartedAt = &now
			job.UpdatedAt = now
			if job.SecurityActionReturnStatus != StatusImported || !isSuboperation(job.Operation) {
				job.Attempts++
			}
			event := m.applyEventLocked(JobEvent{JobID: job.ID, Status: job.Status, Stage: "start", At: now})
			m.persistLocked()
			if m.lastPersistError != nil {
				// This attempt never reached the runner. Keep its prior grant
				// and private recovery evidence and require explicit admission
				// after storage repair, even if the start record was replaced.
				*job = *before
				job.Status, job.OperationStatus, job.Stage = StatusFailed, "interrupted", "start_blocked"
				job.Error = "TASK_START_PERSISTENCE: 执行前状态保存失败，任务未开始；请检查存储后重试"
				if errors.Is(m.lastPersistError, store.ErrDurabilityUncertain) {
					job.Error = "TASK_START_UNCERTAIN: 执行前状态已替换但持久性未确认，任务未开始；请核对存储后重试"
				}
				job.OperationError, job.Prompt = job.Error, job.Error
				job.RecoveryPaused, job.UpdatedAt, job.FinishedAt = true, now, &now
				continue
			}
			ctx, cancel := context.WithCancel(m.rootCtx)
			m.active[job.ID] = &executionAttempt{ctx: ctx, cancel: cancel}
			if job.Email != "" {
				m.emailUse[emailKey(job.Email)] = job.ID
			}
			m.publishEventLocked(event)
			m.wg.Add(1)
			go m.run(ctx, cancel, cloneJob(job))
		}
		m.mu.Unlock()
		select {
		case <-m.rootCtx.Done():
			return
		case <-m.wake:
		}
	}
}
func (m *Manager) nextRunnableLocked() int {
	for i, job := range m.pending {
		if m.autoRepairPauses > 0 && (isAutomaticRepair(job) || job.Automation.ChildID != "") {
			continue
		}
		if lease := m.accountQueries[emailKey(job.Email)]; lease != nil {
			lease.cancelQuery()
			continue
		}
		if m.deleting[emailKey(job.Email)] || m.importing[emailKey(job.Email)] {
			continue
		}
		if job.Email == "" || m.emailUse[emailKey(job.Email)] == "" {
			return i
		}
	}
	return -1
}

// SetAutoRepairGuard installs an additional admission veto. The lease spans
// the runner and its final local commit, even if cancellation arrives early.
func (m *Manager) SetAutoRepairGuard(guard func(context.Context, string) (func(), error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.autoRepairGuard = guard
}

func (m *Manager) run(ctx context.Context, cancel context.CancelFunc, job *Job) {
	defer m.wg.Done()
	attemptID := job.ID
	var rejectedRevision string
	restartAfterCleanup := false
	// Keep the execution and email reservation through guard/context cleanup.
	// A terminal status alone cannot prove that this attempt has released all
	// authority, or permit a second operation to reuse the account yet.
	defer func() { m.finishExecutionAttempt(attemptID, restartAfterCleanup, rejectedRevision) }()
	// Each attempt owns its context even when it finishes normally. Release
	// descendants and AfterFunc callbacks after final status classification,
	// so cleanup cannot turn a successful or failed action into a cancellation.
	defer cancel()
	var guardErr error
	if job.Automation.ChildID != "" {
		var release func()
		release, guardErr = m.acquireAutomaticChildGuard(ctx, job.Automation)
		if release != nil {
			defer release()
		}
	} else if isAutomaticRepair(job) {
		var release func()
		release, guardErr = m.acquireAutomaticRepairGuard(ctx, job)
		if release != nil {
			defer release()
		}
	}
	m.mu.Lock()
	runner := m.runner
	// A newer record may arrive during the external guard. Recheck only
	// automatic work, preserving manual operations on explicit job IDs.
	if current := m.jobs[job.ID]; current != nil && ctx.Err() == nil && (current.Automation.ChildID != "" || isAutomaticRepair(current)) {
		var reason string
		switch {
		case current.Automation.ChildID != "" && guardErr != nil:
			reason = "统一号池任务的策略或执行阶段已失效，未开始登录"
		case m.findByEmailLocked(current.Email) != current:
			reason = "同邮箱已有更新的账号记录，已跳过旧记录的自动任务"
		case isAutomaticRepair(current):
			reason = m.autoRepairSkipReasonLocked(current)
			if reason == "" && guardErr != nil {
				reason = "自动任务冲突或配置未能确认，已阻止排队任务启动"
			}
		}
		if reason != "" {
			m.active[current.ID].finalizing = true
			if current.Attempts > 0 {
				current.Attempts--
			}
			m.skipAutoRepairLocked(current, reason)
			m.mu.Unlock()
			m.wakeScheduler()
			return
		}
	}
	m.mu.Unlock()
	if runner == nil {
		runner = func(ctx context.Context, _ *Job, emit func(JobEvent)) error {
			emit(JobEvent{Stage: "ready", Status: StatusRunning})
			return nil
		}
	}
	// A runner may hand the callback to asynchronous work. Its authority ends
	// at cancellation or return, before a later operation can reuse this job ID.
	// Guard the lifetime with the same mutex as terminal state and admission.
	attemptDone := false
	err := ctx.Err()
	if err == nil || !isAutomaticRepair(job) && job.Automation.ChildID == "" {
		err = invokeRunner(runner, ctx, job, func(e JobEvent) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if attemptDone {
				return
			}
			observationOnly := false
			if ctx.Err() != nil {
				// The runner still owns this attempt until it returns. Keep its
				// final *display-only* evidence, never a late input or state event.
				if observed, ok := finalProfileObservation(e, m.jobs[attemptID]); ok {
					e, observationOnly = observed, true
				} else {
					d, ok := e.Data[resetlog.DataKey].(*resetlog.Detail)
					if !job.ResetTOTP || !ok || d == nil || !d.Terminal || d.Safe() == nil {
						return
					}
				}
			}
			e.JobID = attemptID
			if e.At.IsZero() {
				e.At = time.Now().UTC()
			}
			if observationOnly {
				m.appendOperationLogLocked(m.jobs[attemptID], e)
			} else {
				e = m.applyEventLocked(e)
			}
			m.persistLocked()
			if m.lastPersistError == nil {
				m.publishEventLocked(e)
			}
		})
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	attemptDone = true
	// Only this attempt still has the frozen remote revision. Never infer
	// rejection from a restored status or a display error after a crash.
	rejectedRevision = rejectedSub2RepairRevision(job, err)
	job = m.jobs[job.ID]
	m.active[job.ID].finalizing = true
	credentialEditErr := m.applyDeferredCredentialEditsLocked(job, m.active[job.ID])
	now := time.Now().UTC()
	job.UpdatedAt = now
	job.FinishedAt = &now
	// A v3 repair may spend the entire cooldown in the queue, in login or
	// waiting for the upload check. Keep the admission timestamp in
	// LastOperationAt and commit the cooldown with the runner's outcome.
	if isAutomaticRepair(job) && job.Automation.Purpose == AutomaticPurposeRepair401 &&
		(job.AutoRepairLastAttemptAt == nil || now.After(*job.AutoRepairLastAttemptAt)) {
		job.AutoRepairLastAttemptAt = &now
	}
	restartAfterCleanup = m.restart[job.ID] && !errors.Is(err, ErrRunnerPanic) && credentialEditErr == nil && !m.closing && m.rootCtx.Err() == nil
	// An automatic child's outcome must become independently durable before
	// a credential edit replaces this Job with a new manual operation. Delay
	// that replacement until the old policy lease has also been released.
	if !restartAfterCleanup {
		delete(m.restart, job.ID)
	}
	if job.TOTPRecoveryPending || job.TOTPCredentialInvalidated {
		job.Status, job.Error = StatusFailed, totpRecoveryDiagnostic(job, err)
		job.Prompt = "2FA 重置未完成，需要手动核实；不会自动重试移除或退出"
		if job.TOTPResetStatus == "disabling" || job.TOTPResetStatus == "disabled" {
			job.TOTPResetStatus = "unknown"
		}
	} else if (job.TOTPWorkflowStatus == "failed" || job.TOTPWorkflowStatus == "interrupted") && (job.ReloginAfterTOTP || job.UploadAfterTOTP) && totpOperation(job.Operation) && err != nil {
		job.Status, job.Error = StatusFailed, safeError(err)
	} else if job.ResetTOTP && err != nil {
		job.Status, job.Error = StatusFailed, safeError(err)
	} else if m.closing || m.rootCtx.Err() != nil {
		job.Status = "interrupted"
		job.Error = "服务关闭，任务已中断，请重新选择要执行的操作"
	} else if ctx.Err() != nil {
		// Only cancellation of this job's context is a task cancellation.
		// Browser/provider subcontexts have their own deadlines and cleanup;
		// preserve those operation failures instead of replacing them with
		// "canceled" and losing the actionable challenge/transport diagnostic.
		if !restoreCanceledSuboperation(job) {
			job.Status = StatusCanceled
			job.Error = "canceled"
			job.Prompt = "操作已取消"
		}
	} else if totpOperation(job.Operation) && err == nil && job.TOTPWorkflowStatus == "succeeded" && job.ReloginAfterTOTP {
		job.Status, job.Stage, job.Prompt = StatusSucceeded, "complete", "2FA 与重新授权流程已完成"
		if job.UploadAfterTOTP {
			job.Prompt = "2FA、重新授权和 " + uploadTargetLabel(job) + " 同步已完成"
		}
	} else if job.ResetTOTP && job.TOTPResetPhase == "credential_persisted" {
		completed := "2FA 已重置，新密钥已安全保存"
		if job.Operation == "complete-2fa" {
			completed = "2FA 本地保存已完成"
		}
		job.Status, job.Stage, job.Prompt = StatusSucceeded, "complete", completed
		if !job.ResultSaved {
			job.Status = "reauth_required"
			job.Prompt = completed + "；本地未保留可用授权文件，需要另行获取授权"
		}
		if job.SecurityActionReturnStatus == StatusImported {
			job.Status, job.Stage, job.QueuedAt = StatusImported, StatusImported, time.Time{}
			job.Prompt = completed + "，请选择要执行的功能"
		}
	} else if isSuboperation(job.Operation) {
		job.Status = StatusSucceeded
		if !job.ResultSaved {
			job.Status = "reauth_required"
		}
		if job.SecurityActionReturnStatus == StatusImported {
			job.Status, job.Stage, job.Prompt = StatusImported, StatusImported, "操作已结束，请选择要执行的功能"
			job.QueuedAt = time.Time{}
		}
		if err != nil {
			job.Error = safeError(err)
		}
	} else if err != nil {
		job.Status = StatusFailed
		job.Error = safeError(err)
	} else {
		job.Status = StatusSucceeded
		job.Stage = "complete"
	}
	// Keep the action outcome separate from retained authorization results.
	job.OperationStatus, job.OperationError = "succeeded", ""
	switch {
	case job.TOTPRecoveryPending || job.TOTPCredentialInvalidated:
		job.OperationStatus, job.OperationError = "failed", job.Error
	case m.closing || m.rootCtx.Err() != nil:
		job.OperationStatus, job.OperationError = "interrupted", job.Error
	case ctx.Err() != nil:
		job.OperationStatus = "canceled"
	case err != nil:
		job.OperationStatus, job.OperationError = "failed", safeError(err)
		if totpOperation(job.Operation) && job.TOTPWorkflowError != "" {
			job.OperationError = job.TOTPWorkflowError
			job.Error = job.TOTPWorkflowError
		}
	}
	if restartAfterCleanup && job.Automation.ChildID != "" {
		job.OperationStatus = "superseded"
	}
	if job.OperationStatus == "succeeded" {
		job.Error = ""
		job.Prompt = operationCompletionPrompt(job)
	} else if job.OperationStatus == "failed" || job.OperationStatus == "interrupted" {
		job.Prompt = job.OperationError
	}
	if isAutomaticRepair(job) && !m.deleting[emailKey(job.Email)] && (job.OperationStatus == "canceled" || job.OperationStatus == "interrupted") {
		if isSub2RepairChild(job) || isCPAAutomaticRepair(job) {
			// Cancellation during the worker's policy guard can prevent the
			// runner (including its normal upload finalizer) from starting.
			// A pending upload was skipped. An in-flight upload stays unknown.
			interruptReloginUpload(job, "自动重登已中断，未确认的上传不会自动重试")
		}
		clearAutoRepairTargets(job)
	}
	if pendingRefresh := m.pendingRefreshOperation(job); pendingRefresh != "" && err != nil {
		job.Operation, job.Stage = pendingRefresh, refreshRecoveryStage
		job.Prompt = "刷新授权已保存在私有恢复文件中，可以重试完成本地保存"
	}
	if credentialEditErr != nil {
		// The ended runner owns its business outcome. A later draft save may
		// block follow-up work, but cannot turn success/cancellation into a
		// different result or replace a security recovery diagnostic.
		job.RecoveryPaused, job.QueuedAt = true, time.Time{}
		job.Status = StatusFailed
		if job.OperationStatus == "succeeded" {
			job.Prompt = credentialEditErr.Error()
		}
	}
	event := m.applyEventLocked(JobEvent{JobID: job.ID, Status: job.Status, Stage: job.Stage, Prompt: job.Prompt, At: now, Data: map[string]any{"error": firstOperationErrorForLog(job)}})
	if job.LastError != "" {
		m.appendOperationLogLocked(job, JobEvent{JobID: job.ID, Stage: "credential_warning", At: now, Data: map[string]any{"mailApiError": job.LastError}})
	}
	m.persistLocked()
	if m.lastPersistError == nil {
		m.publishEventLocked(event)
	} else {
		// The observed operation result remains true. A failed local commit
		// must neither announce a durable completion nor replay remote work.
		rejectedRevision = ""
		appendCredentialWarning(job, "TASK_RESULT_PERSISTENCE: 本次操作结果已在内存保留，但元数据持久保存尚未确认；请修复存储，不要重复远端操作")
		if restartAfterCleanup {
			restartAfterCleanup = false
			delete(m.restart, job.ID)
			job.Status, job.Stage = StatusFailed, "restart_blocked"
			job.RecoveryPaused, job.QueuedAt, job.FinishedAt = true, time.Time{}, &now
			job.Error, job.OperationError, job.Prompt = job.LastError, job.LastError, job.LastError
			if job.Automation.ChildID == "" {
				job.OperationStatus = "interrupted"
			}
		}
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// finishExecutionAttempt runs after runner/guard cleanup and context
// cancellation. Only this boundary may publish the independent child receipt
// and admit a requested replacement operation.
func (m *Manager) finishExecutionAttempt(id string, restartAfterCleanup bool, rejectedRevision string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.wakeScheduler()
	delete(m.active, id)
	restartAfterCleanup = restartAfterCleanup && m.restart[id]
	delete(m.restart, id)
	job := m.jobs[id]
	if job == nil {
		return
	}
	job.restartRevision = 0
	delete(m.emailUse, emailKey(job.Email))
	if err := m.archiveChildOutcomeLocked(job, rejectedRevision); err != nil {
		if restartAfterCleanup {
			appendCredentialWarning(job, "AUTOMATIC_CHILD_RECEIPT: 原自动任务回执尚未可靠保存，已保留本次结果；请确认后重新发起登录")
		}
		return
	}
	if !restartAfterCleanup || m.closing || m.rootCtx.Err() != nil || m.deleting[emailKey(job.Email)] {
		return
	}
	if job.Automation.ChildID != "" && !m.projectAutomaticChildLocked(job).Settled {
		// Saving a new password is not authority to replace an unfinished
		// grant or forget an unknown upload. Keep its original operation ID
		// and recovery markers available to the explicit completion route.
		appendCredentialWarning(job, "AUTOMATIC_CHILD_RECOVERY: 新资料已保存，但原自动任务仍有待核实结果；已保留恢复证据，未自动开始新登录")
		return
	}
	before := cloneJob(job)
	now := time.Now().UTC()
	clearAuthenticationInputCandidates(job)
	job.Status, job.Operation = StatusQueued, "full"
	initializeTOTPWorkflow(job, nil)
	beginOperationState(job)
	job.LastOperationType, job.LastOperationAt = "reauthorize", now
	job.QueuedAt, job.UpdatedAt = now, now
	job.Prompt = "账号资料已更新，正在重新建立登录会话"
	if err := m.commitAdmissionLocked(job, before, JobEvent{JobID: id, Status: StatusQueued, Stage: "queued", Prompt: job.Prompt, At: now}); err != nil {
		appendCredentialWarning(job, "TASK_RESTART_PERSISTENCE: 新登录未可靠入队，已保留原自动任务结果；请检查存储后重新发起")
	}
}

// Cancellation cannot erase the observed outcome of a profile mutation that
// already ran. This closed display projection grants no input/state authority
// and is accepted only while the original runner still owns its callback.
func finalProfileObservation(e JobEvent, job *Job) (JobEvent, bool) {
	e = sanitizeJobEvent(e, jobKnownSecrets(job))
	profile, ok := e.Data["profileCompletion"].(map[string]any)
	if !ok {
		return JobEvent{}, false
	}
	switch profile["outcome"] {
	case "not_sent", "rejected", "unknown":
		e.Stage = "profile_" + profile["outcome"].(string)
	case "succeeded":
		e.Stage = "profile_completed"
	default:
		return JobEvent{}, false
	}
	e.Status = ""
	e.Data = map[string]any{"profileCompletion": profile}
	return e, true
}
