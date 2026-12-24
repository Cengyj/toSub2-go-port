import { uploadTargetLabel } from "./uploadTarget.js";
import { verificationScriptFailureMessage } from "./authorizationFailure.js";
import { OPERATION_STAGES } from "./operationStage.js";

// Job.status also describes whether an received OAuth grant can be saved locally.
// Keep that account capability separate from the outcome of the latest action.
const TERMINAL_STATUSES = new Set(["imported", "completed", "failed", "canceled", "reauth_required", "resume_available", "interrupted"]);
const INPUT_STATUSES = new Set(["password", "email_otp", "mfa_otp", "totp_setup_otp", "phone", "phone_otp", "sms_otp", "waiting_input", "awaiting_input"]);
const PHONE_STATUSES = new Set(["phone", "phone_otp", "sms_otp"]);
const WORKFLOW_TERMINAL = new Set(["succeeded", "failed", "interrupted"]);
const OPERATION_TERMINAL = new Set(["succeeded", "failed", "canceled", "interrupted", "skipped"]);
const OPERATION_ACTIVE = new Set(["queued", "running", "waiting"]);

const OPERATION_LABELS = {
  account_import: "导入账号", initial_authorization: "首次授权", reauthorize: "重新授权",
  relogin: "重登授权", automatic_relogin: "自动重登授权", resume: "保存授权结果",
  setup_2fa: "设置 2FA", reset_2fa: "重置 2FA", complete_2fa: "完成本地保存", add_password: "添加密码",
  account_update: "更新账号资料", proxy_update: "更新代理 IP",
};

function text(value) { return typeof value === "string" ? value.trim() : ""; }

function message(value) {
  const raw = text(value);
  const http = raw.match(/\bHTTP(?:\s+status)?\s*[:=]?\s*(\d{3})\b/i)?.[1];
  function readable(detail, code, responseStatus = http) {
    const parts = [];
    if (responseStatus && !new RegExp(`\\bHTTP(?:\\s+status)?\\s*[:=]?\\s*${responseStatus}\\b`, "i").test(detail)) parts.push(`HTTP ${responseStatus}`);
    if (code && !detail.toLowerCase().includes(code.toLowerCase())) parts.push(code);
    parts.push(detail);
    return parts.filter(Boolean).join(" · ");
  }
  const jsonAt = raw.indexOf("{");
  if (jsonAt >= 0) {
    try {
      const payload = JSON.parse(raw.slice(jsonAt));
      const detail = payload?.error?.message || payload?.message;
      const code = text(payload?.error?.code) || text(payload?.code) || (typeof payload?.error === "string" ? text(payload.error) : "");
      const payloadStatus = Number(payload?.status_code || payload?.status || payload?.error?.status);
      const responseStatus = http || (Number.isInteger(payloadStatus) && payloadStatus >= 100 && payloadStatus < 600 ? String(payloadStatus) : "");
      if (typeof detail === "string" && detail.trim()) return readable(detail.trim(), code, responseStatus);
    } catch {}
  }
  const match = raw.match(/"message"\s*:\s*"((?:\\.|[^"\\])*)"/i);
  if (match) {
    try {
      const codeMatch = raw.match(/"code"\s*:\s*"((?:\\.|[^"\\])*)"/i);
      const code = codeMatch ? JSON.parse(`"${codeMatch[1]}"`).trim() : "";
      return readable(JSON.parse(`"${match[1]}"`).trim(), code);
    } catch {}
  }
  return raw;
}

export function jobOperation(job = {}) {
  let type = text(job.lastOperationType) || text(job.operation);
  type = ({
    "setup-2fa": "setup_2fa", "setup-totp": "setup_2fa", totp_setup: "setup_2fa",
    "reset-2fa": "reset_2fa", "complete-2fa": "complete_2fa", "add-password": "add_password", password_add: "add_password",
    regenerate: "reauthorize", refresh: "reauthorize", full: Number(job.attempt || job.attempts) > 1 ? "reauthorize" : "initial_authorization",
  })[type] || type;
  if (!type) type = job.status === "imported" ? "account_import" : "initial_authorization";
  return { type, label: OPERATION_LABELS[type] || "账号操作" };
}

export function describeStatus(status) {
  const values = {
    imported: ["待授权", "neutral", "ListPlus"], queued: ["排队中", "neutral", "LoaderCircle"],
    starting: ["启动中", "active", "LoaderCircle", true], running: ["处理中", "active", "LoaderCircle", true],
    working: ["处理中", "active", "LoaderCircle", true], refreshing: ["刷新授权", "active", "RefreshCw", true],
    finalizing: ["保存授权", "active", "LoaderCircle", true],
    password: ["等待密码", "warning", "KeyRound"], email_otp: ["等待邮箱码", "warning", "Mail"],
    mfa_otp: ["等待 2FA", "warning", "ShieldCheck"], totp_setup_otp: ["等待激活 2FA", "warning", "ShieldCheck"],
    phone: ["等待手机号", "warning", "Smartphone"], phone_otp: ["等待手机码", "warning", "Smartphone"],
    sms_otp: ["等待手机码", "warning", "Smartphone"], waiting_input: ["等待输入", "warning", "CircleAlert"],
    awaiting_input: ["等待输入", "warning", "CircleAlert"],
    totp_starting: ["准备 2FA", "active", "LoaderCircle", true],
    password_add: ["添加密码中", "active", "LoaderCircle", true],
    password_add_starting: ["准备密码", "active", "LoaderCircle", true],
    completed: ["已完成", "success", "CheckCircle2"], failed: ["执行失败", "danger", "CircleAlert"],
    canceled: ["已取消", "neutral", "Ban"], reauth_required: ["待重登授权", "warning", "LogIn"],
    resume_available: ["可保存授权结果", "warning", "RotateCcw"], interrupted: ["已中断", "warning", "CircleAlert"],
  };
  const [label, tone, icon, spinning = false] = values[status] || ["状态待确认", "warning", "CircleAlert"];
  return { code: status || "unknown", label, tone, icon, spinning };
}

function workflowApplies(job, operation, totpView) {
  if (totpView.stale) return false;
  if (OPERATION_ACTIVE.has(job.operationStatus) && WORKFLOW_TERMINAL.has(job.totpWorkflowStatus) && !totpView.finishing) return false;
  return ["setup_2fa", "reset_2fa"].includes(operation.type) && Boolean(job.totpWorkflowStatus && job.totpWorkflowStatus !== "not_requested");
}

function queueSummary(job, operation) {
  const position = Number(job.queuePosition);
  return Number.isFinite(position) && position > 0 ? `排队中，前方还有 ${Math.max(0, Math.floor(position) - 1)} 条任务` : `已加入队列，等待${operation.label}`;
}

// Presentation only. These safety flags remain in force while a normal 2FA
// operation runs; they do not by themselves mean a person must intervene.
// All action eligibility continues to come from the server's can* fields.
export function describeTotpPresentation(job = {}) {
  const operation = jobOperation(job);
  const securityOperation = ["setup_2fa", "reset_2fa", "complete_2fa"].includes(operation.type);
  const localCompletion = Boolean(job.totpCompletionPending || job.canCompleteTotp);
  const recovery = Boolean(job.totpRecoveryPending || job.totpCredentialInvalidated);
  const uncertain = job.totpResetStatus === "unknown" || job.stage === "totp_setup_seed_unverified";
  const saved = job.totpResetCommitted === true && job.totpActivationVerified === true
    && !localCompletion && !recovery && !uncertain;
  const blocked = Boolean(recovery || localCompletion || job.totpExportBlocked);
  const hasOwnerVersion = Object.prototype.hasOwnProperty.call(job, "totpActiveOperationAt");
  const ownerTime = Date.parse(job.totpActiveOperationAt);
  const verifiedOwner = hasOwnerVersion && typeof job.totpActiveOperationAt === "string"
    && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(job.totpActiveOperationAt)
    && job.totpActiveOperationAt === job.lastOperationAt && Number.isFinite(ownerTime)
    && ownerTime !== Date.parse("0001-01-01T00:00:00Z");
  const active = securityOperation && OPERATION_ACTIVE.has(text(job.operationStatus))
    && job.totpOperationInFlight !== false && (!hasOwnerVersion || verifiedOwner);
  const stale = securityOperation && hasOwnerVersion && OPERATION_ACTIVE.has(text(job.operationStatus)) && !active;
  const finishing = active && verifiedOwner && operation.type !== "complete_2fa"
    && job.operationStatus !== "queued" && WORKFLOW_TERMINAL.has(job.totpWorkflowStatus);
  // An email-wide owner can still be this stopped operation while its runner
  // releases resources. The shared flag does not identify a different task.
  const settling = !active && job.totpOperationInFlight === true;
  const acceptsInput = !settling && (!securityOperation || !hasOwnerVersion || active && !finishing);
  const base = { active, stale, settling, finishing, verifiedOwner, acceptsInput, localCompletion, recovery, uncertain, saved, blocked, tone: "neutral", spinning: false };
  if (active) {
    const current = job.totpWorkflowStatus === "running" ? job.totpWorkflowStep || "totp" : "totp";
    if (job.operationStatus === "queued") return { ...base, phase: "queued", label: operation.type === "complete_2fa" ? "2FA 等待保存" : "2FA 排队中", actionLabel: operation.type === "complete_2fa" ? "等待保存" : operation.type === "reset_2fa" ? "等待重置" : "等待设置", hint: queueSummary(job, operation), status: describeStatus("queued") };
    if (finishing) return { ...base, phase: "finishing", label: saved ? "2FA 已保存" : "2FA 流程收尾", actionLabel: "收尾中", hint: "本次 2FA 流程已返回结果，正在完成任务收尾；当前结果请查看本次操作", tone: "neutral", status: describeStatus(job.totpWorkflowStatus === "succeeded" ? "completed" : job.totpWorkflowStatus === "interrupted" ? "interrupted" : "failed") };
    const warnings = {
      totp_logout_unknown: { label: "退出结果待核实", message: "退出设备的结果未确认，后续步骤已停止；不会重发退出请求" },
      totp_logout_failed: { label: "退出设备失败", message: "退出设备失败，后续步骤已停止" },
    };
    const warning = (Object.prototype.hasOwnProperty.call(warnings, job.stage) ? warnings[job.stage] : null)
      || (OPERATION_STAGES[job.stage]?.tone === "warning" ? OPERATION_STAGES[job.stage] : null);
    if (warning) return { ...base, phase: "warning", label: warning.label, actionLabel: "结果待核实", tone: "warning", hint: text(job.prompt) || warning.message, status: { code: job.stage, label: warning.label, tone: "warning", icon: "CircleAlert", spinning: false } };
    if (job.operationStatus === "waiting" || INPUT_STATUSES.has(job.status)) {
      const status = describeStatus(INPUT_STATUSES.has(job.status) ? job.status : "waiting_input");
      return { ...base, phase: "waiting", label: `2FA · ${status.label}`, actionLabel: status.label, tone: "warning", hint: text(job.prompt) || "请完成当前验证；本次 2FA 任务尚未结束", status };
    }
    if (job.totpResetStatus === "unknown" && !localCompletion) return { ...base, phase: "unknown", label: "2FA 结果待核实", actionLabel: "结果待核实", tone: "warning", hint: "本次 2FA 修改结果未确认，当前任务尚未结束；保留已有证据，不应重复修改", status: { code: "totp_result_unknown", label: "2FA 结果待核实", tone: "warning", icon: "CircleAlert", spinning: false } };
    if (localCompletion && (operation.type === "complete_2fa" || current === "totp")) return { ...base, phase: "saving", label: "2FA 正在保存", actionLabel: "保存中", tone: "active", spinning: true, hint: "新 2FA 已确认激活，正在完成本地密钥保存及提交；尚未确认保存完成，不重复远端修改", status: { code: "totp_local_saving", label: "本地保存中", tone: "active", icon: "LoaderCircle", spinning: true } };
    const step = ({ logout: "退出所有设备", relogin: "重新登录并生成新授权", upload: `同步新授权到 ${uploadTargetLabel(job.uploadTarget)}` })[current];
    const verb = operation.type === "reset_2fa" ? "重置" : operation.type === "setup_2fa" ? "设置" : "保存";
    const stage = OPERATION_STAGES[job.stage];
    return { ...base, phase: "running", label: step && saved ? "2FA 已保存" : `2FA ${verb}中`, actionLabel: step ? "后续处理中" : `${verb}中`, tone: "active", spinning: true,
      hint: text(job.prompt) || (step ? `正在${step}` : `正在${operation.label}；安全保护仍生效，请等待本次任务结束`),
      status: stage ? { code: job.stage, label: stage.label, tone: stage.tone, icon: "LoaderCircle", spinning: true } : { code: "workflow_running", label: step ? `${({ logout: "退出设备", relogin: "重登授权", upload: "同步授权" })[current]}中` : `${operation.label}中`, tone: "active", icon: "LoaderCircle", spinning: true } };
  }
  if (settling) return { ...base, phase: "settling", label: "同账号 2FA 未结束", actionLabel: "2FA处理中", tone: "active", spinning: true, hint: `同账号 2FA 流程尚未收尾，暂不能重复修改${recovery ? "；已有修改证据仍受保护，待流程结束后核实" : ""}` };
  if (stale) return { ...base, phase: "syncing", label: "2FA 状态同步中", actionLabel: "状态同步中", hint: "本次任务归属已变化，正在等待最新结果；原有安全保护仍生效，暂不能重复修改" };
  if (localCompletion) return { ...base, phase: "pending", label: "2FA 已确认 · 待保存", actionLabel: "完成本地保存", tone: "warning", hint: job.canCompleteTotp ? text(job.totpCompletionHint) || "新 2FA 已确认，仍需完成本地保存；不连接远端" : text(job.totpCompletionUnavailableReason) || "新 2FA 已确认，本地保存尚未完成，请查看当前保护状态" };
  if (recovery) return { ...base, phase: "recovery", label: "2FA 需人工处理", actionLabel: "需人工处理", tone: "warning", hint: "2FA 修改结果未确认，需人工处理；不能再次修改或恢复远端会话" };
  if (job.totpExportBlocked) return { ...base, phase: "protected", label: "2FA 安全保护", actionLabel: "安全保护", tone: "warning", hint: text(job.totpResetUnavailableReason) || "2FA 安全保护仍生效，请查看操作日志及恢复记录；暂不能再次修改" };
  return { ...base, phase: "ready", label: job.hasTotpKey || job.totpKnownEnabled ? "2FA" : "", actionLabel: "重置 2FA", hint: job.canResetTotp ? "更换 2FA 密钥，可选择退出所有设备、重登授权和推送新授权" : text(job.totpResetUnavailableReason) || "当前账号暂不能重置 2FA" };
}

export function describeWorkflow(job = {}, totpView = describeTotpPresentation(job)) {
  const operation = jobOperation(job);
  if (!workflowApplies(job, operation, totpView)) return null;
  const status = job.totpWorkflowStatus;
  const current = job.totpWorkflowStep || "totp";
  const finished = WORKFLOW_TERMINAL.has(status);
  const recovery = Boolean(job.totpRecoveryPending || job.totpCredentialInvalidated);
  let totp = "pending";
  if (totpView.saved) totp = "succeeded";
  else if (totpView.localCompletion) totp = totpView.phase === "saving" ? "saving" : "confirmed";
  else if (totpView.uncertain) totp = "unknown";
  else if (totpView.active && current === "totp") totp = totpView.phase === "queued" ? "pending" : totpView.phase === "waiting" ? "waiting" : "running";
  else if (recovery) totp = "unknown";
  else if (operation.type === "reset_2fa" && (job.totpResetCommitted === true || job.totpActivationVerified === true)) totp = "unknown";
  else if (job.totpResetPhase === "credential_persisted" || status === "succeeded" || current !== "totp") totp = "succeeded";
  else if (status === "failed") totp = "failed";
  else if (status === "interrupted") totp = "unknown";
  else if (status === "running") totp = "running";
  const observedLogout = totpView.active && current === "logout"
    ? job.stage === "totp_logout_unknown" ? "unknown" : job.stage === "totp_logout_failed" ? "failed" : "" : "";
  const steps = [
    { key: "totp", label: operation.type === "reset_2fa" ? "重置 2FA" : "设置 2FA", state: totp },
    ...(job.logoutAllDevicesAfterTotp ? [{ key: "logout", label: "退出设备", state: observedLogout || job.logoutAllDevicesStatus || "pending" }] : []),
    ...(job.reloginAfterTotp ? [{ key: "relogin", label: "重登授权", state: job.totpReloginStatus || "pending" }] : []),
    ...(job.uploadAfterTotp ? [{ key: "upload", label: job.uploadTarget === "cpa" ? "上传 CPA" : "上传 Sub2", state: job.totpUploadStatus || "pending" }] : []),
  ];
  const currentIndex = steps.findIndex((step) => step.key === current);
  for (const [index, step] of steps.entries()) {
    let state = step.state;
    if (state === "not_requested") state = "pending";
    if (step.key === current && ["pending", "running"].includes(state)) {
      if (status === "interrupted") state = "unknown";
      else if (status === "failed") state = "failed";
      else if (status === "running") state = "running";
    } else if (state === "pending" && finished) state = "skipped";
    // A stopped run must never leave future stages looking active.
    if (finished && index > currentIndex && state === "running") state = "skipped";
    step.state = state;
    step.stateLabel = ({ pending: "等待", running: "进行中", waiting: "等待输入", saving: "正在本地保存", confirmed: "已激活 · 待本地保存", succeeded: "已完成", failed: "失败", skipped: "未执行", not_attempted: "未执行", unknown: "待核实" })[state] || "待核实";
  }
  const currentStep = steps.find((step) => step.key === current) || steps[0];
  const uncertain = steps.some((step) => step.state === "unknown");
  return {
    status, current, finished, steps, uncertain,
    label: ({ pending: "排队中", running: "执行中", succeeded: "已完成", failed: uncertain ? "结果待核实" : "已停止", interrupted: "已中断" })[status] || "待核实",
    tone: status === "succeeded" ? "success" : status === "failed" && !uncertain ? "danger" : finished ? "warning" : "active",
    error: message(job.totpWorkflowError || (current === "totp" ? job.totpResetError || job.totpSetupError : current === "logout" ? job.logoutAllDevicesError : "")),
    currentStep,
  };
}

export function describeSMS(job = {}) {
  const provider = text(job.smsProviderName) || "接码平台";
  const labels = {
    requesting: "正在获取手机号", number_acquired: "已取号，正在发送验证码",
    waiting_sms: "等待短信验证码", submitting: "已收码，正在自动提交",
    submitted: "已提交验证码，等待验证结果", manual_submitted: "自动收码已停止，正在验证手动输入",
    verified: "手机验证已通过", completed: "手机验证已通过，订单已完成",
    error: "接码失败", canceled: "接码订单已取消", expired: "接码订单已过期",
  };
  if (!job.smsStatus || ["idle", "unavailable"].includes(job.smsStatus)) return null;
  const detail = message(job.smsError);
  return {
    key: "sms", title: provider, text: detail || labels[job.smsStatus] || "接码状态待确认",
    tone: detail || ["error", "expired"].includes(job.smsStatus) ? "warning" : ["verified", "completed"].includes(job.smsStatus) ? "success" : "info",
    icon: detail ? "CircleAlert" : "PhoneIncoming", state: job.smsStatus,
  };
}

function selectedOperationError(job, operation, workflow) {
  if (job.operationStatus === "succeeded") return "";
  const distinct = Object.prototype.hasOwnProperty.call(job, "operationError") || Object.prototype.hasOwnProperty.call(job, "error");
  if (distinct) return message(job.operationError || job.error);
  if (workflow?.error) return workflow.error;
  if (["setup_2fa", "reset_2fa"].includes(operation.type)) return message(job.totpResetError || job.totpSetupError || job.logoutAllDevicesError);
  if (operation.type === "add_password") return message(job.passwordAddError);
  // The legacy field merges operation errors with credential warnings. A
  // successful action with only this field is a reminder, not proven failure.
  return ["failed", "canceled", "interrupted"].includes(job.status) ? message(job.lastError) : "";
}

function workflowSummary(job, workflow, operation) {
  const targetName = uploadTargetLabel(job.uploadTarget);
  if (!workflow) return "";
  if (workflow.status === "pending") return queueSummary(job, operation);
  if (workflow.status === "running") {
    if (INPUT_STATUSES.has(job.status)) return text(job.prompt) || "请完成当前验证，流程将自动继续";
    return ({ totp: `正在${operation.label}`, logout: "正在退出所有设备", relogin: "正在重新登录并生成新授权", upload: `正在同步新授权到 ${targetName}` })[workflow.current] || "正在执行 2FA 流程";
  }
  if (workflow.status === "succeeded") {
    if (job.status === "reauth_required") return "2FA 已完成，请重新登录生成授权文件";
    if (!job.canDownload && !job.resultSaved) return "2FA 已完成，尚未生成授权文件";
    return job.uploadAfterTotp ? `2FA、新授权与 ${targetName} 同步已完成` : job.reloginAfterTotp ? "2FA 与重新授权已完成，授权文件已保存" : `${operation.label}已完成，授权文件可下载`;
  }
  const canceled = job.operationStatus === "canceled";
  const interrupted = job.operationStatus === "interrupted" || workflow.status === "interrupted";
  const totpSaved = workflow.steps[0]?.state === "succeeded";
  if (totpSaved) {
    const saved = operation.type === "reset_2fa" ? "新 2FA 已保存" : "2FA 已保存";
    const outcome = canceled ? "已取消" : interrupted ? "已中断" : workflow.uncertain ? "结果待核实" : ["skipped", "not_attempted"].includes(workflow.currentStep.state) ? "未执行" : "失败";
    const step = ({ logout: "退出设备", relogin: "重登授权", upload: `${targetName} 同步` })[workflow.current];
    const authorizationSaved = workflow.current === "upload" && job.totpReloginStatus === "succeeded" && Boolean(job.canDownload || job.resultSaved);
    const result = step ? `${authorizationSaved ? "新授权已保存" : saved} · ${step}${outcome}` : `${saved} · 后续操作${canceled ? "已取消" : interrupted ? "已中断" : "未完成"}`;
    return `${result}${interrupted ? "；后续步骤不会自动执行" : ""}`;
  }
  if (workflow.status === "interrupted") return "流程已中断，请核实已执行步骤；后续步骤不会自动执行";
  return `${operation.label}未完成，后续步骤未执行`;
}

export function isJobTerminal(job = {}) {
  const operationStatus = text(job.operationStatus);
  return OPERATION_TERMINAL.has(operationStatus) ? true : OPERATION_ACTIVE.has(operationStatus) ? false : TERMINAL_STATUSES.has(job.status);
}

export function describeJob(job = {}) {
  const targetName = uploadTargetLabel(job.uploadTarget);
  const operation = jobOperation(job);
  const totpView = describeTotpPresentation(job);
  const workflow = describeWorkflow(job, totpView);
  const operationStatus = text(job.operationStatus);
  const terminal = isJobTerminal(job);
  const recovery = Boolean(job.totpRecoveryPending || job.totpCredentialInvalidated);
  const totpAction = ["setup_2fa", "reset_2fa", "complete_2fa"].includes(operation.type);
  const passwordAction = operation.type === "add_password";
  const operationError = selectedOperationError(job, operation, workflow);
  const credentialWarning = message(job.credentialWarning);
  const hasDistinctError = Object.prototype.hasOwnProperty.call(job, "operationError") || Object.prototype.hasOwnProperty.call(job, "credentialWarning");
  const legacyReminder = !hasDistinctError && !operationError && !credentialWarning ? message(job.lastError) : "";
  const phoneActive = !terminal && (PHONE_STATUSES.has(job.status) || /(?:phone|sms)/.test(text(job.stage)));
  let status = describeStatus(job.status);
  let summary = text(job.prompt);
  const localCompletion = Boolean(job.totpCompletionPending || job.canCompleteTotp);
  const unownedActive = totpView.stale;
  const blocked = recovery || localCompletion || unownedActive || totpView.active && totpView.uncertain;
  if (totpView.active) {
    status = totpView.status;
    summary = totpView.finishing && workflow ? workflowSummary(job, workflow, operation) : totpView.hint;
  } else if (unownedActive) {
    status = totpView.settling ? { code: "totp_owner_in_flight", label: "同账号 2FA 未结束", tone: "active", icon: "LoaderCircle", spinning: true }
      : { code: "totp_state_syncing", label: "2FA 状态同步中", tone: "neutral", icon: "RefreshCw", spinning: false };
    summary = totpView.hint;
  } else if (localCompletion && !totpView.settling) {
    status = { code: "totp_completion_pending", label: "2FA 已确认 · 待保存", tone: "warning", icon: "ShieldCheck", spinning: false };
    summary = "新 2FA 已确认成功，待完成本地密钥保存及收尾；不连接远端、不重新登录、不修改 2FA";
  } else if (recovery && !totpView.settling) {
    status = { code: "totp_manual_required", label: "2FA 需人工处理", tone: "warning", icon: "ShieldCheck", spinning: false };
    summary = "2FA 修改结果未确认，需人工处理；不能再次修改或恢复远端会话";
  } else if (["failed", "canceled", "interrupted"].includes(operationStatus)) {
    const canceled = operationStatus === "canceled";
    const interrupted = operationStatus === "interrupted";
    const uncertain = Boolean(workflow?.uncertain);
    status = { code: `operation_${operationStatus}`, label: canceled ? "本次已取消" : interrupted ? "本次已中断" : uncertain ? "结果待核实" : "本次操作失败", tone: canceled ? "neutral" : interrupted || uncertain ? "warning" : "danger", icon: canceled ? "Ban" : "CircleAlert", spinning: false };
    summary = workflow && workflow.status !== "succeeded" ? workflowSummary(job, workflow, operation) : `${operation.label}${canceled ? "已取消" : interrupted ? "已中断" : "未完成"}${job.canDownload ? "，已有授权文件仍可下载" : job.canResume ? "，已取得授权可本地补保存" : ""}`;
  } else if (workflow?.finished && workflow.status !== "succeeded") {
    status = { code: workflow.status === "interrupted" ? "workflow_interrupted" : "workflow_failed", label: workflow.uncertain ? "结果待核实" : workflow.status === "interrupted" ? "流程已中断" : "流程未完成", tone: workflow.tone, icon: "CircleAlert", spinning: false };
    summary = workflowSummary(job, workflow, operation);
  } else if (operationError && terminal && job.status !== "canceled") {
    const canceled = /(?:用户取消|操作已取消|本次.*取消)/.test(operationError);
    status = { code: canceled ? "operation_canceled" : "operation_failed", label: canceled ? "本次已取消" : "本次操作失败", tone: canceled ? "neutral" : "danger", icon: canceled ? "Ban" : "CircleAlert", spinning: false };
    summary = `${operation.label}${canceled ? "已取消" : "未完成"}${job.canDownload ? "，已有授权文件仍可下载" : job.canResume ? "，已取得授权可本地补保存" : ""}`;
  } else if (workflow) {
    summary = workflowSummary(job, workflow, operation);
    if (workflow.status === "running" && !INPUT_STATUSES.has(job.status)) {
      status = { code: "workflow_running", label: workflow.currentStep.label + "中", tone: "active", icon: "LoaderCircle", spinning: true };
    }
  } else if (job.status === "completed") {
    summary = totpAction || passwordAction ? `${operation.label}已完成${job.canDownload ? "，授权文件可下载" : ""}` : job.canDownload || job.resultSaved ? "授权文件已保存，可下载或选择目标推送" : "本次操作已完成，尚无可下载的授权文件";
    if (legacyReminder) status = { code: "completed_warning", label: "完成 · 有提醒", tone: "warning", icon: "CircleAlert", spinning: false };
  } else if (job.status === "failed") {
    summary = `${operation.label}未完成${job.canDownload ? "，已有授权文件仍可下载" : "，请查看错误后重试"}`;
  } else if (job.status === "canceled") {
    summary = `本次任务已取消${job.canDownload ? "，已有授权文件仍可下载" : ""}`;
  } else if (job.status === "imported") {
    summary = "账号资料已导入，选择功能开始执行";
  } else if (!summary) {
    summary = ({ queued: "已加入队列，等待执行", reauth_required: "需要重新登录生成授权文件", resume_available: "已取得授权，可完成本地保存", interrupted: "服务重启中断了任务，请手动继续或重试" })[job.status] || `正在${operation.label}`;
  }

  if (!blocked && operationStatus === "succeeded" && (!workflow || workflow.status === "succeeded")) {
    status = { code: "operation_succeeded", label: workflow ? "流程已完成" : "本次已完成", tone: "success", icon: "CheckCircle2", spinning: false };
    if (!workflow) summary = `${operation.label}已完成${job.canDownload ? "，授权文件可下载" : job.status === "reauth_required" ? "，请重新登录获取授权" : job.canResume ? "，已取得授权可本地补保存" : "，尚未生成授权文件"}`;
  } else if (!blocked && operationStatus === "queued") {
    status = describeStatus("queued");
    summary = queueSummary(job, operation);
  } else if (!blocked && operationStatus === "running") {
    if (!totpView.finishing && (TERMINAL_STATUSES.has(job.status) || workflow?.finished)) {
      status = describeStatus("running");
      summary = `正在${operation.label}`;
    }
  } else if (!blocked && operationStatus === "waiting") {
    if (!INPUT_STATUSES.has(job.status)) {
      status = describeStatus("waiting_input");
      summary = "请完成当前验证，流程将自动继续";
    }
  }

  const progressStage = OPERATION_STAGES[text(job.stage)];
  if (!terminal && !blocked && !totpView.finishing && operationStatus !== "queued" && progressStage) {
    status = { code: job.stage, label: progressStage.label, tone: progressStage.tone, icon: progressStage.tone === "active" ? "LoaderCircle" : "CircleAlert", spinning: progressStage.tone === "active" };
    summary = text(job.prompt) || progressStage.message;
  }
  if (!blocked && passwordAction && terminal && operationStatus === "succeeded" && job.passwordAddOutcome === "already_exists") {
    status = { code: "password_already_exists", label: "已有密码 · 已跳过", tone: "neutral", icon: "KeyRound", spinning: false };
    summary = OPERATION_STAGES.password_already_exists.message;
  }

  // A later step failure must not describe the safely saved 2FA as failed.
  // Cancellation and interruption keep their own outcome instead of becoming
  // ordinary partial success or suggesting that the workflow will continue.
  if (!blocked && workflow?.finished && workflow.status !== "succeeded" && workflow.steps[0]?.state === "succeeded"
    && !["canceled", "interrupted"].includes(operationStatus) && workflow.status !== "interrupted") {
    status = { code: "workflow_partial", label: workflow.uncertain ? "结果待核实" : "部分完成", tone: "warning", icon: "CircleAlert", spinning: false };
  }

  const cpaAutomaticRelogin = operation.type === "automatic_relogin" && job.uploadTarget === "cpa";
  const cpaAutomaticGrantSaved = cpaAutomaticRelogin && job.reloginAuthorizationSaved && Boolean(job.canDownload || job.resultSaved);
  const manualRelogin = ["initial_authorization", "relogin"].includes(operation.type);
  const reloginUpload = (manualRelogin || cpaAutomaticGrantSaved) && job.uploadAfterRelogin ? text(job.reloginUploadStatus) : "";
  if (!blocked && reloginUpload === "running" && !terminal) {
    status = { code: "relogin_upload_running", label: `同步 ${targetName}`, tone: "active", icon: "LoaderCircle", spinning: true };
    summary = job.uploadTarget === "cpa" ? "新授权已保存，正在推送 CPA 授权文件" : "新授权已保存，正在更新 Sub2API 账号";
  } else if (!blocked && operationStatus === "succeeded" && reloginUpload) {
    if (reloginUpload === "succeeded") {
      status = { code: "relogin_upload_succeeded", label: "授权并同步成功", tone: "success", icon: "CheckCircle2", spinning: false };
      summary = `新授权已保存并同步至 ${targetName}`;
    } else if (reloginUpload === "recovery_unconfirmed") {
      status = { code: "relogin_upload_recovery_unconfirmed", label: "凭证已更新 · 状态待核实", tone: "warning", icon: "CircleAlert", spinning: false };
      summary = "Sub2API 已更新凭证，账号状态恢复待核实。新授权文件可下载";
    } else if (["failed", "unknown", "skipped"].includes(reloginUpload)) {
      status = { code: `relogin_upload_${reloginUpload}`, label: reloginUpload === "unknown" ? "授权成功 · 同步待核实" : reloginUpload === "skipped" ? "授权成功 · 同步未执行" : "授权成功 · 同步失败", tone: "warning", icon: "CircleAlert", spinning: false };
      summary = `重登授权已完成，${targetName} ${reloginUpload === "unknown" ? "同步结果待核实" : reloginUpload === "skipped" ? "同步未执行" : "同步未完成"}；新授权文件可下载`;
    }
  }
  // Cancellation and interruption retain their outcome while keeping the
  // separately saved authorization and optional CPA upload result visible.
  if (!blocked && cpaAutomaticGrantSaved && terminal && ["failed", "canceled", "interrupted"].includes(operationStatus)) {
    const outcome = operationStatus === "canceled" ? "流程已取消" : operationStatus === "interrupted" ? "流程已中断" : "流程未完成";
    const upload = reloginUpload === "succeeded" ? "已同步至 CPA" : reloginUpload === "skipped" || reloginUpload === "pending" ? "CPA 同步未执行" : reloginUpload === "failed" ? "CPA 同步未完成" : "CPA 同步结果待核实";
    summary = `${outcome}；新授权已保存，${upload}；授权文件可下载`;
  }

  const autoRepairSkippedReason = message(job.autoRepairSkippedReason);
  const cpaAutomaticUploadPaused = cpaAutomaticGrantSaved && job.autoRepairSyncPaused && terminal;
  const automaticReloginSkipped = operation.type === "automatic_relogin" && operationStatus === "skipped";
  const automaticUploadPaused = operation.type === "automatic_relogin" && job.uploadTarget !== "cpa" && operationStatus === "succeeded" && Boolean(autoRepairSkippedReason)
    && Array.isArray(job.autoRepairPendingAccountIds) && job.autoRepairPendingAccountIds.length > 0;
  if (!blocked && automaticReloginSkipped) {
    status = { code: "automatic_relogin_skipped", label: "自动重登已跳过", tone: "neutral", icon: "Ban", spinning: false };
    summary = `自动重登未执行${autoRepairSkippedReason ? `：${autoRepairSkippedReason}` : ""}${job.canDownload || job.resultSaved ? "；已有授权文件仍可下载或手动同步" : "；可核实原因后手动授权"}`;
  } else if (!blocked && automaticUploadPaused) {
    status = { code: "automatic_upload_paused", label: "授权已保存 · 自动回传暂停", tone: "warning", icon: "CircleAlert", spinning: false };
    summary = "新授权已保存，历史回传暂停，待处理记录保留。请在目标控制台核实，或在账号列表手动同步";
  } else if (!blocked && cpaAutomaticUploadPaused && operationStatus === "succeeded" && !["succeeded", "failed", "unknown", "skipped"].includes(reloginUpload)) {
    status = { code: "automatic_upload_paused", label: "授权已保存 · CPA 回传暂停", tone: "warning", icon: "CircleAlert", spinning: false };
    summary = "新授权已保存；CPA 自动修复暂停，请核实远端授权后手动上传";
  }

  const notices = [];
  const historyNotices = [];
  const seen = new Set();
  function add(key, title, detail, tone = "warning", scope = "current", icon = "CircleAlert", details = "") {
    const value = message(detail);
    if (!value) return;
    const normalized = value.replace(/\s+/g, " ").toLowerCase();
    if (seen.has(normalized)) return;
    seen.add(normalized);
    const notice = { key, title, text: value, tone, scope, icon, details };
    (scope === "history" ? historyNotices : notices).push(notice);
  }
  const stoppedWorkflow = workflow?.finished && workflow.status !== "succeeded" && operationStatus !== "succeeded";
  const workflowErrors = stoppedWorkflow ? [
    workflow.current === "logout" ? job.logoutAllDevicesError : workflow.current === "totp" ? job.totpResetError || job.totpSetupError : "",
    operationError, workflow.error,
  ].map(message).filter(Boolean).filter((value, index, values) => values.findIndex((other) => other.replace(/\s+/g, " ").toLowerCase() === value.replace(/\s+/g, " ").toLowerCase()) === index) : [];
  const workflowDetails = workflowErrors.join("\n\n");
  if (recovery && terminal && !localCompletion && !totpView.settling) add("totp-manual", "需人工处理", "2FA 修改结果未确认，自动登录和再次修改仍暂停。", "warning", "account", "ShieldCheck");
  if (totpView.settling) add("totp-active-owner", "同账号 2FA 流程", totpView.hint, "info", "account", "ShieldCheck");
  if (localCompletion && job.totpResetStatus === "unknown") add("totp-confirmed-recovery", "本地记录待收尾", "已有本地保存的激活确认材料；旧修改状态尚未收尾，仅按当前证据完成本地保存，不重复远端修改。", "warning", "account", "ShieldCheck");
  else if (totpView.active && job.totpResetStatus === "unknown") add("totp-uncertain", "2FA 结果待核实", "本次修改结果尚未确认，保护仍生效；保留已有证据，不重复修改。", "warning", "current", "ShieldCheck");
  if (workflowDetails) {
    const http = workflowDetails.match(/\bHTTP(?:\s+status)?\s*[:=]?\s*(\d{3})\b/i)?.[1];
    const verificationFailure = verificationScriptFailureMessage(workflowDetails, { authorization: workflow.current === "relogin", uploadSkipped: workflow.current === "relogin" && job.uploadAfterTotp && job.totpUploadStatus === "skipped" });
    add("workflow", workflow.currentStep.label, verificationFailure || (http ? `HTTP ${http} · 查看原因` : "查看原因"), status.tone === "neutral" ? "info" : status.tone === "warning" ? "warning" : "danger", "current", "CircleAlert", workflowDetails);
  } else if (operationError && operationError !== "canceled") {
    const verificationFailure = verificationScriptFailureMessage(operationError, {
      authorization: ["initial_authorization", "relogin", "automatic_relogin", "reauthorize"].includes(operation.type),
      uploadSkipped: job.uploadAfterRelogin && job.reloginUploadStatus === "skipped" && !job.reloginAuthorizationSaved,
    });
    add("operation", "本次操作", verificationFailure || operationError, operationStatus === "skipped" ? "warning" : status.tone === "neutral" ? "info" : status.tone === "warning" ? "warning" : "danger", "current", "CircleAlert", verificationFailure ? operationError : "");
    // The same authorization failure also explains why optional upload was
    // skipped. Keep one expandable cause instead of repeating the raw error.
    if (verificationFailure) seen.add(operationError.replace(/\s+/g, " ").toLowerCase());
  }
  add("credential", "凭据保存", credentialWarning, "warning", "account", "KeyRound");
  if (legacyReminder) add("legacy-reminder", terminal ? "操作提醒" : "当前提醒", legacyReminder);
  if (reloginUpload === "recovery_unconfirmed") add("relogin-upload", "Sub2API 账号状态", job.reloginUploadError || "请在 Sub2API 核实账号状态，无需重新上传凭证。", "warning", "current", "Send");
  if (["failed", "unknown", "skipped"].includes(reloginUpload)) add("relogin-upload", reloginUpload === "unknown" ? "同步待核实" : `${targetName} 同步`, message(job.reloginUploadError) || (reloginUpload === "skipped" ? job.reloginAuthorizationSaved ? "新授权已保存，自动上传未执行，可手动上传新授权。" : "本次授权未完成，未执行上传。请先完成重新授权。" : job.uploadTarget === "cpa" ? "请查看日志并核实 CPA 授权文件，避免重复推送。" : "请查看日志并手动确认 Sub2API 中的账号授权。"), "warning", "current", "Send");
  if (cpaAutomaticUploadPaused) add("cpa-auto-upload-paused", "CPA 自动修复暂停", "新授权已保留，自动重登和回传已暂停；请先核实 CPA 授权文件，再手动上传。", "warning", "monitor", "Send");
  if (totpAction && operationStatus !== "succeeded" && !workflowDetails) {
    add("totp-setup", "2FA", job.totpSetupError);
    add("totp-reset", "重置 2FA", job.totpResetError);
    if (operation.type !== "complete_2fa") add("logout", "退出设备", job.logoutAllDevicesError);
  }
  if (passwordAction && operationStatus !== "succeeded") add("password", "添加密码", job.passwordAddError);
  const waitingForEmail = !terminal && job.status === "email_otp" && status.code === "email_otp";
  if (!blocked && !workflow && terminal && status.code === "operation_failed" && operationError.startsWith("PASSWORD_LOGIN_UNAVAILABLE:")) {
    summary = "未进入密码登录，已停止" + (job.canDownload ? "，已有授权文件仍可下载" : "");
  }
  const stoppedAtEmail = !blocked && !workflow && job.stage === "email_otp"
    && ["operation_canceled", "operation_interrupted"].includes(status.code);
  if (waitingForEmail && (!text(job.prompt) || text(job.prompt) === "Email OTP (r=resend, q=quit)")) {
    summary = "登录服务要求邮箱验证码";
  }
  if (stoppedAtEmail) summary += "，停在邮箱验证步骤";
  if (waitingForEmail || stoppedAtEmail) {
    add("email-verification", "邮箱验证", "为什么需要邮箱验证码？", "info", "current", "Mail",
      "账号管理会新建登录会话，不沿用浏览器的登录状态。即使已保存密码和 2FA，登录服务仍可能要求验证邮箱。邮箱验证码来自邮件，不能用验证器的动态码代替。");
  }
  if (!terminal && job.status === "email_otp") add("mail", "自动收码", job.mailApiError, "warning", "current", "Mail");
  if (phoneActive) {
    add("phone", "手机验证", job.phoneError);
    if (job.phoneRetryRequired) add("phone-retry", "需要确认", "上次验证码请求结果未确认，请手动重新发送或更换手机号。", "warning", "current", "Smartphone");
  }
  const sms = describeSMS(job);
  if (sms && phoneActive) add(sms.key, sms.title, sms.text, sms.tone, "current", sms.icon);
  if (job.securityCheckRequired && (!terminal || job.status === "failed" || operationStatus === "failed")) add("security", terminal ? "人工核验" : "自动重登暂停", terminal ? "账号需要人工核验，自动重登已暂停。" : "账号保留网站验证提醒，自动重登仍暂停；本次任务请按当前步骤处理。", "warning", "account", "ShieldCheck");
  if (job.autoRepairBlocked) add("monitor-blocked", "号池监控", message(job.autoRepairBlockedReason) || "账号已被监控永久跳过，请人工核实。", "warning", "monitor", "ShieldCheck");
  if (autoRepairSkippedReason && !automaticReloginSkipped) add("monitor-plan-skip", automaticUploadPaused || cpaAutomaticUploadPaused ? "自动回传暂停" : "此前自动修复", autoRepairSkippedReason, automaticUploadPaused || cpaAutomaticUploadPaused ? "warning" : "info", automaticUploadPaused || cpaAutomaticUploadPaused ? "monitor" : "history", automaticUploadPaused || cpaAutomaticUploadPaused ? "CircleAlert" : "Ban");
  if (job.autoRepairLastError) add("monitor-error", automaticReloginSkipped || automaticUploadPaused ? "此前自动修复" : "自动修复", job.autoRepairLastError, "warning", automaticReloginSkipped || automaticUploadPaused ? "history" : "monitor", "RefreshCw");

  // Old diagnostics remain inspectable without repainting the current action
  // as failed or leaving an old SMS spinner visible after authentication.
  if (!totpAction || operationStatus === "succeeded") {
    add("old-totp-setup", "此前 2FA 设置", job.totpSetupError, "warning", "history");
    add("old-totp-reset", "此前 2FA 重置", job.totpResetError, "warning", "history");
    add("old-workflow", "此前 2FA 流程", job.totpWorkflowError, "warning", "history");
  }
  if (!totpAction || operationStatus === "succeeded" || operation.type === "complete_2fa") add("old-logout", "此前退出设备", job.logoutAllDevicesError, "warning", "history");
  if (!passwordAction || operationStatus === "succeeded") add("old-password", "此前添加密码", job.passwordAddError, "warning", "history");
  if (!phoneActive) {
    add("old-phone", "此前手机验证", job.phoneError, "warning", "history");
    if (sms) add("old-sms", `此前${sms.title}`, sms.text, sms.tone, "history", sms.icon);
  }
  if (terminal || job.status !== "email_otp") add("old-mail", "此前自动收码", job.mailApiError, "warning", "history", "Mail");

  return {
    status, operation, summary, notices, historyNotices, workflow, terminal, totp: totpView,
    phone: { visible: phoneActive && Boolean(job.currentPhone), number: job.currentPhone || "", retryRequired: phoneActive && Boolean(job.phoneRetryRequired) },
    sms: phoneActive ? sms : null,
    authorization: { available: !job.totpExportBlocked && Boolean(job.canDownload || job.resultSaved), resumable: Boolean(job.canResume), reauthRequired: job.status === "reauth_required" },
  };
}

export function uploadBlockedJob(job = {}) {
  return !isJobTerminal(job) || Boolean(job.totpExportBlocked || job.totpRecoveryPending || job.totpCredentialInvalidated
    || job.totpCompletionPending)
    || ["pending", "running"].includes(job.totpWorkflowStatus);
}

// A completed inspection can skip every account. Only completed credential
// updates are a success; queued re-logins still have work left to do.
export function describeMonitorResult(result = null, error = "") {
  const data = result && typeof result === "object" ? result : null;
  const failure = message(error) || message(data?.error);
  const count = (key) => {
    const value = Number(data?.[key] || 0);
    return Number.isFinite(value) && value > 0 ? Math.floor(value) : 0;
  };
  const checked = count("checked");
  const started = count("started");
  const updated = count("updated");
  const excluded = count("excludedPlan");
  const autoUploadPaused = count("autoUploadPaused");
  const attention = ["blocked", "ineligible", "missingTask", "missingEmail"].some((key) => count(key) > 0);
  const deferred = count("busy") + count("cooldown");
  const skipped = excluded + deferred + count("outsideGroups");
  const parts = data ? [`检查 ${checked} 条异常记录`] : [];
  for (const [key, label] of [
    ["started", "已排队自动重登"], ["updated", "已更新账号"],
    ["excludedPlan", "按套餐跳过"], ["autoUploadPaused", "自动回传暂停"], ["blocked", "永久跳过"],
    ["ineligible", "不符合自动重登条件"], ["missingTask", "本地无任务"],
    ["missingEmail", "缺少邮箱"], ["busy", "正在处理"],
    ["cooldown", "冷却中"], ["outsideGroups", "不在监控分组"],
  ]) {
    if (count(key)) parts.push(`${label} ${count(key)} 条`);
  }
  if (excluded && !started && !updated && !autoUploadPaused) parts.push("未启动自动重登");
  if (autoUploadPaused) parts.push("新授权与待处理记录已保留，请在目标控制台核实，或在账号列表手动同步");
  if (started) parts.push("授权和上传结果请在账号列表查看");
  if (message(data?.repairLimitation)) parts.push(message(data.repairLimitation));
  if (failure) parts.push(failure);
  const outcome = (code, label, tone, icon) => ({
    code, label, tone, icon, spinning: false, text: parts.join("，") || label,
  });
  if (failure) return outcome("error", "巡检未完成", "warning", "CircleAlert");
  if (!data) return outcome("empty", "尚未执行号池巡检", "neutral", "History");
  if (autoUploadPaused) return outcome("upload_paused", attention ? "自动回传暂停 · 有记录需关注" : started || updated ? "部分处理 · 自动回传暂停" : "自动回传暂停", "warning", "CircleAlert");
  if (attention) return outcome("attention", "有记录需关注", "warning", "CircleAlert");
  if (started) return outcome("queued", skipped ? "已排队 · 部分跳过或暂缓" : "已排队自动重登", "info", "LogIn");
  if (updated) return outcome(skipped ? "partial" : "updated", skipped ? "部分已更新 · 部分跳过或暂缓" : "账号已更新", skipped ? "info" : "success", skipped ? "FileText" : "CheckCircle2");
  if (excluded) return outcome("excluded", "已按套餐跳过", "neutral", "Filter");
  if (deferred) return outcome("deferred", "暂缓处理", "neutral", "Clock3");
  if (skipped) return outcome("skipped", "已按分组跳过", "neutral", "Filter");
  return outcome(checked ? "no_action" : "clear", checked ? "本次未执行自动重登" : "暂无待处理异常", "neutral", "FileText");
}

export function describeMonitor(state = {}) {
  const running = Boolean(state.running);
  const enabled = Boolean(state.enabled);
  const configured = Boolean(state.configured);
  const error = message(state.lastError) || message(state.lastResult?.error);
  return {
    status: running ? { code: "running", label: "正在巡检", tone: "active", icon: "LoaderCircle", spinning: true }
      : !configured ? { code: "unconfigured", label: "未配置", tone: "neutral", icon: "Settings2", spinning: false }
      : !enabled ? { code: "disabled", label: "未启用", tone: "neutral", icon: "Pause", spinning: false }
      : error ? { code: "error", label: "上次巡检异常", tone: "warning", icon: "CircleAlert", spinning: false }
      : { code: "enabled", label: "已启用", tone: "success", icon: "ShieldCheck", spinning: false },
    error, errorTitle: running ? "上次巡检提醒" : "巡检提醒",
    result: state.lastResult || null,
    resultPresentation: describeMonitorResult(state.lastResult, error),
    resultTitle: running ? "上次巡检结果" : "最近巡检结果",
  };
}

export function describeBatchSubmission(result = {}, operation = "账号操作") {
  const count = (value) => Number.isFinite(Number(value)) ? Math.max(0, Math.floor(Number(value))) : 0;
  const queued = count(result.queued ?? result.started), failed = count(result.failed), skipped = count(result.skipped);
  const unknown = count(result.unknown);
  const uncertain = unknown > 0 || result.uncertain === true || result.outcome === "unknown";
  const parts = [operation, `已排队 ${queued} 个`];
  if (failed) parts.push(`提交失败 ${failed} 个`);
  if (unknown) parts.push(`提交结果待核实 ${unknown} 个`);
  if (skipped) parts.push(`按条件跳过 ${skipped} 个`);
  const reasons = [...new Set((Array.isArray(result.failures) ? result.failures : []).map((item) => message(item?.error)).filter(Boolean))];
  if (reasons.length) parts.push(`${uncertain ? "提交提醒" : "失败原因"}：${reasons.join("；")}`);
  else if (result.error) parts.push(message(result.error));
  if (queued) parts.push("已排队仅表示已接受，执行进度和结果请查看账号行");
  if (failed) parts.push("确定提交失败的账号仍保留选择，可在处理失败原因后重试");
  if (uncertain) parts.push("结果未知的账号仍保留选择，请先刷新并核实账号与任务状态，避免重复提交");
  const label = uncertain ? (queued ? "部分任务已排队 · 结果待核实" : "提交结果待核实") : failed ? (queued ? "部分任务未能排队" : "任务未能排队") : skipped ? (queued ? "部分任务已排队 · 有跳过" : "已跳过 · 未提交任务") : "任务已排队";
  return {label, tone: uncertain || failed ? "warning" : queued ? "info" : "neutral", text: parts.join("，")};
}

export function describeUpload(result = {}, { running = false, error = "", target = "sub2api" } = {}) {
  const targetName = uploadTargetLabel(target);
  if (running) return { label: `正在同步 ${targetName}`, tone: "active", icon: "LoaderCircle", spinning: true, text: target === "cpa" ? "正在推送 CPA 授权文件" : "正在检查已有账号并同步授权" };
  const counts = result.result || result;
  const count = (value) => Number.isFinite(Number(value)) ? Math.max(0, Math.floor(Number(value))) : 0;
  const created = count(counts.created), updated = count(counts.updated);
  // CPA also returns per-account receipts. In its aggregate, skipped counts
  // accounts that never reached the upload adapter, including a local refusal.
  // Prefer complete, recognized receipts to avoid counting a refusal twice.
  const receipts = target === "cpa" && Array.isArray(result.results) && result.results.length > 0
    && result.results.length === result.selected
    && result.results.every(item => ["succeeded", "failed", "unknown", "skipped"].includes(item?.outcome))
    ? result.results : null;
  const receiptCount = (outcome) => receipts.filter(item => item.outcome === outcome).length;
  const failed = receipts ? receiptCount("failed") : count(counts.failed);
  const unknown = receipts ? receiptCount("unknown") : count(counts.unknown);
  const notAttempted = receipts ? receiptCount("skipped") : count(counts.not_attempted);
  const skipped = receipts ? 0 : count(result.skipped) + (counts !== result ? count(counts.skipped) : 0);
  const uncertain = unknown > 0 || result.uncertain === true || result.outcome === "unknown";
  const failure = message(error || result.error);
  if (result.qualityBlocked === true && result.outcome === "blocked" && result.uncertain === false
    && result.uploaded === 0 && counts.success === 0 && counts.created === 0 && counts.updated === 0 && !uncertain && !failed) {
    return { label: "上传已阻止", tone: "warning", icon: "CircleAlert", spinning: false,
      text: [failure, "本批次均未上传，已保存授权保留，可核对推理探针列后重新选择账号"].filter(Boolean).join("；") };
  }
  // Updating credentials is progress; error-state recovery may still fail.
  // Older responses omit success, so retain their completed-count convention.
  const hasSuccessCount = Object.prototype.hasOwnProperty.call(counts, "success");
  const completed = receipts ? receiptCount("succeeded") : hasSuccessCount ? count(counts.success) : created + updated;
  const restored = target === "cpa" ? 0 : count(counts.restored);
  const unconfirmed = target === "cpa" ? 0 : count(counts.recovery_unconfirmed);
  const hasRecoveryCount = target !== "cpa" && Object.prototype.hasOwnProperty.call(counts, "recovery_unconfirmed");
  const recoveryIncomplete = hasRecoveryCount ? unconfirmed > 0 : target !== "cpa" && hasSuccessCount && updated > 0 && completed < created + updated;
  const parts = target === "cpa" ? [`确认推送 ${completed} 条`] : [`新增 ${created} 条`, `更新 ${updated} 条`];
  if (restored) parts.push(`已清除 ${restored} 个账号的错误`);
  let schedulingWarning = false;
  if (target !== "cpa" && Object.hasOwn(counts, "scheduling_off")) {
    const off = count(counts.scheduling_off), on = count(counts.scheduling_on);
    const missing = Math.max(0, updated - unconfirmed - on - off);
    if (off) parts.push(`${off} 个账号的调度开关关闭`);
    if (on && (restored || off || missing)) parts.push(`${on} 个账号的调度开关开启`);
    if (missing) parts.push(`${missing} 个账号的调度开关状态未核实`);
    schedulingWarning = off > 0 || (restored > 0 && missing > 0);
  } else if (restored) {
    parts.push("调度开关状态未核实");
    schedulingWarning = true;
  }
  if (target !== "cpa" && !unconfirmed && (hasSuccessCount && completed !== created + updated || completed && !created && !updated)) parts.push(`确认完成 ${completed} 条`);
  if (unconfirmed) parts.push(`${unconfirmed} 个账号的状态待核实`);
  else if (recoveryIncomplete) parts.push("授权已更新，状态恢复未完成");
  if (skipped) parts.push(`跳过 ${skipped} 条`);
  if (failed) parts.push(`失败 ${failed} 条`);
  if (unknown) parts.push(`结果未知 ${unknown} 条`);
  if (notAttempted) parts.push(`未执行 ${notAttempted} 条`);
  if (failure) parts.push(failure);
  if (result.inventoryNotice) parts.push(message(result.inventoryNotice));
  if (unconfirmed) parts.push("无需重新上传这些凭证");
  else if (uncertain) parts.push(target === "cpa" ? "请先核实 CPA 授权文件，避免重复推送" : "请先核实远端账号状态，避免重复创建");
  const incomplete = Boolean(failed || notAttempted || failure || result.ok === false || recoveryIncomplete);
  const label = unconfirmed ? (completed ? "部分同步 · 状态恢复待核实" : "凭证已更新 · 状态待核实")
    : uncertain ? (completed ? "部分同步 · 结果待核实" : recoveryIncomplete ? "授权已更新 · 状态恢复待核实" : "同步结果待核实")
    : incomplete ? (completed ? "部分同步未完成" : recoveryIncomplete ? "授权已更新 · 状态恢复未完成" : "同步未完成")
    : completed ? (skipped ? "同步完成 · 有跳过" : "同步已完成")
    : skipped ? "已跳过 · 未执行同步" : "同步结果待确认";
  const tone = uncertain || incomplete || result.inventoryNotice || schedulingWarning || !completed && !skipped ? "warning" : skipped ? (completed ? "warning" : "neutral") : "success";
  return { label, tone, icon: tone === "success" ? "CheckCircle2" : "CircleAlert", spinning: false, text: parts.join("，") };
}
