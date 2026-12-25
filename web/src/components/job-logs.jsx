import React, { useEffect, useMemo, useRef, useState } from "react";
import {
  Check,
  ChevronRight,
  CircleAlert,
  Copy,
  Download,
  FileText,
  LoaderCircle,
  RefreshCw,
} from "lucide-react";
import { describeSub2UploadRecovery, jobOperation } from "../lib/jobPresentation.js";
import { verificationScriptFailureMessage } from "../lib/authorizationFailure.js";
import { useJobLogPages } from "../hooks/jobLogs.js";
import { OPERATION_STAGES } from "../lib/operationStage.js";
import { LOG_FILTER_LABELS, presentLogDiagnostic, readableLogLine, selectLogEntries } from "../lib/logDiagnostic.js";
import "./job-logs.css";

const STAGES = {
  ...Object.fromEntries(Object.entries(OPERATION_STAGES).map(([stage, detail]) => [stage, detail.message])),
  start: "开始执行任务",
  starting: "正在启动任务",
  ready: "执行环境已就绪",
  queued: "任务已加入队列",
  login: "正在登录账号",
  legacy_session_start: "正在建立登录会话",
  legacy_bound_transport: "连接会话已就绪，开始账号登录",
  legacy_challenge: "正在处理网站验证",
  security_check: "正在进行网站安全验证",
  password: "验证账号密码",
  password_login_select: "确认可用的密码登录方式",
  password_login_switch: "已切换密码登录",
  password_login_unavailable: "当前会话只提供邮箱验证，正在继续",
  password_add: "正在添加密码",
  password_add_starting: "准备添加密码",
  password_recovered: "已确认并恢复保存的密码",
  email_otp: "验证邮箱验证码",
  email_otp_requested: "登录服务要求邮箱验证",
  email_otp_rejected: "邮箱验证码未通过，请输入新验证码或重新发送",
  email_verified: "邮箱验证已完成",
  totp: "验证 2FA 验证码",
  mfa_otp: "验证 2FA 验证码",
  mfa_code_rejected: "2FA 验证码未通过，请输入新验证码",
  totp_reset_identity: "网页登录流程已完成，正在核对当前账号身份",
  totp_login_complete: "账号登录成功",
  totp_starting: "准备设置 2FA",
  totp_setup: "激活新的 2FA",
  totp_setup_otp: "激活新的 2FA",
  totp_status_pending: "2FA 已激活，启用状态仍待确认",
  totp_reset_read: "登录已完成，正在读取账号身份和 2FA 设置",
  totp_reset_state: "已读取 2FA 状态，正在判断下一步",
  totp_reset_initial_enroll: "正在尝试设置新的 2FA",
  totp_reset_enroll_conflict: "官方确认已存在 2FA，正在重新读取旧验证器",
  totp_reset_disable: "正在移除旧 2FA",
  totp_reset_disabled: "旧 2FA 已移除",
  totp_reset_verify_disabled: "旧 2FA 移除结果尚未确认，正在只读核实状态",
  totp_reset_status_pending: "正在等待 2FA 状态同步",
  totp_reset_enroll: "正在创建新的 2FA 密钥",
  totp_reset_activate: "正在激活新的 2FA",
  totp_reset_verify_enabled: "正在核实新的 2FA 因子",
  totp_reset_factor_confirmed: "本次复查返回的因子与新验证器一致",
  totp_reset_complete: "正在确认本地提交结果",
  totp_logout_pending: "准备退出所有设备",
  totp_logout_running: "正在退出所有设备",
  totp_logout_succeeded: "服务器已接受退出所有设备请求；实际会话失效仍需核实",
  totp_logout_failed: "退出所有设备失败",
  totp_logout_unknown: "退出设备的结果尚未确认",
  totp_workflow_totp: "开始 2FA 设置流程",
  totp_workflow_logout: "开始退出所有设备",
  totp_workflow_relogin: "开始重新登录并授权",
  totp_workflow_upload: "开始推送新授权",
  relogin_upload: "重新授权后的同步",
  oauth: "正在获取授权",
  oauth_continue: "完成本地授权保存",
  callback_ready: "授权回调已就绪",
  tokens_received: "已取得授权数据",
  refreshing: "正在更新授权数据",
  finalizing: "正在保存授权文件",
  phone: "验证手机号",
  phone_sent: "手机验证码已发送",
  sms_otp: "验证手机验证码",
  phone_otp: "验证手机验证码",
  phone_verified: "手机验证已完成",
  phone_changed: "已更换手机号",
  sms_resent: "手机验证码已重新发送",
  sms_otp_rejected: "手机验证码未通过，请输入新验证码",
  phone_rejected: "手机号未通过验证，请更换号码",
  phone_send_deferred: "发送验证码暂未完成，可重新发送或更换号码",
  phone_send_retry_required: "发送验证码需要手动重试",
  sms_send_deferred: "发送验证码暂未完成，可稍后重试",
  sms_resend_deferred: "重发验证码暂未完成，可稍后重试",
  sms_otp_deferred: "验证码验证暂未完成，可稍后重试",
  resume_available: "授权已取得，可完成本地保存",
  reauth_required: "需要重新登录并授权",
  cancel: "任务已取消",
  canceled: "任务已取消",
  completed: "当前执行阶段已完成",
  succeeded: "操作已完成",
  failed: "操作执行失败",
};

// Keep the step visible even when the server supplies a more specific message.
// Connection setup and account authentication are separate milestones.
const PHASES = {
  ...Object.fromEntries(Object.entries(OPERATION_STAGES).map(([stage, detail]) => [stage, detail.phase])),
  legacy_session_start: "建立连接", legacy_bound_transport: "建立连接",
  login: "账号登录", password: "账号登录", email_otp: "账号登录", email_otp_requested: "账号登录",
  password_login_select: "账号登录", password_login_switch: "账号登录", password_login_unavailable: "账号登录",
  email_otp_rejected: "账号登录", totp: "登录验证", mfa_otp: "登录验证", mfa_code_rejected: "登录验证",
  totp_reset_identity: "核对账号身份", totp_login_complete: "登录成功", totp_reset_read: "读取 2FA",
  totp_reset_state: "判断 2FA 状态", totp_reset_initial_enroll: "尝试设置 2FA",
  totp_reset_enroll_conflict: "已存在 2FA", totp_reset_disable: "移除旧 2FA",
  totp_reset_disabled: "已移除旧 2FA", totp_reset_verify_disabled: "核实移除结果",
  totp_reset_status_pending: "等待状态同步", totp_reset_enroll: "设置新 2FA",
  totp_setup: "激活新 2FA", totp_setup_otp: "激活新 2FA", totp_reset_activate: "激活新 2FA",
  totp_reset_verify_enabled: "核实启用结果", totp_reset_factor_confirmed: "当前因子匹配", totp_reset_complete: "提交本地结果",
};

const WAITING = new Set(["awaiting_input", "waiting_input", "waiting", "password", "email_otp", "mfa_otp", "phone", "phone_otp", "sms_otp", "totp_setup_otp"]);
const WAITING_STAGES = {
  password: "等待输入账号密码", email_otp: "等待输入邮箱验证码", mfa_otp: "等待输入 2FA 验证码",
  totp: "等待输入 2FA 验证码", totp_setup_otp: "等待输入新 2FA 的激活验证码",
  phone: "等待输入手机号", phone_otp: "等待输入手机验证码", sms_otp: "等待输入手机验证码",
};
const WORKFLOW_STEP_STAGES = new Set(["relogin_upload", "totp_workflow_relogin", "totp_workflow_upload"]);
const own = (value, key) => Object.prototype.hasOwnProperty.call(value, key);
const WARNINGS = new Set([
  ...Object.entries(OPERATION_STAGES).filter(([, detail]) => detail.tone === "warning").map(([stage]) => stage),
  "email_otp_rejected", "mfa_code_rejected", "sms_otp_rejected", "phone_rejected",
  "phone_send_deferred", "phone_send_retry_required", "sms_send_deferred", "sms_resend_deferred", "sms_otp_deferred",
  "totp_status_pending", "totp_reset_status_pending", "totp_reset_enroll_conflict", "totp_logout_unknown", "resume_available", "reauth_required",
]);
const LOG_KINDS = {
  error: { label: "失败", abnormal: true },
  warning: { label: "注意", abnormal: true },
  waiting: { label: "待输入", abnormal: false },
  success: { label: "完成", abnormal: false },
  progress: { label: "进度", abnormal: false },
  info: { label: "记录", abnormal: false },
};

function textField(value) {
  return typeof value === "string" ? value.trim() : "";
}

function operationStamp(value) {
  if (!value || String(value).startsWith("0001-")) return "";
  const date = new Date(value);
  // Both API fields use the same RFC3339 encoding. Preserve nanoseconds so
  // two operations started in one millisecond remain distinct.
  return Number.isNaN(date.getTime()) ? "" : String(value);
}

// Support exports always name the observation timezone, independent of the
// operator's browser. Retain the original RFC3339 value in the raw record.
function beijingStamp(date) {
  return new Date(date.getTime() + 8 * 3600000).toISOString().replace("Z", "+08:00");
}

function beijingDisplay(value) {
  return beijingStamp(new Date(value)).slice(0, 19).replace("T", " ");
}

function parseRecord(raw) {
  let record;
  try {
    const decoded = JSON.parse(raw);
    if (decoded && typeof decoded === "object" && !Array.isArray(decoded)) record = decoded;
  } catch { /* Older operation logs are stage/status lines. */ }
  const timestamped = !record && /^(\d{4}-\d{2}-\d{2}T\S+)\s+\[(\w+)\]\s+([\s\S]*)$/.exec(raw.trim());
  if (timestamped) {
    record = { at: timestamped[1], level: timestamped[2], message: timestamped[3] };
    const stageLine = /^([a-z0-9_-]+)\s+·\s+([a-z0-9_-]+)$/.exec(timestamped[3]);
    if (stageLine) { record.stage = stageLine[1]; record.status = stageLine[2]; }
  }
  const legacy = !record && /^(\S+)(?:\s+(\S+))?$/.exec(raw.trim());
  const stage = textField(record?.stage) || (legacy ? legacy[1] : "");
  const eventStatus = textField(record?.status) || (legacy ? legacy[2] : "");
  const operationStatus = textField(record?.operationStatus);
  const status = operationStatus || eventStatus;
  const level = textField(record?.level).toLowerCase();
  const diagnostic = presentLogDiagnostic(record);
  // A separate step may report an outcome while the operation continues or
  // keeps its saved authorization. On other stages status can be account state.
  const stepOutcome = WORKFLOW_STEP_STAGES.has(stage) ? eventStatus : "";
  const suppliedMessage = textField(record?.message) || textField(record?.prompt) || textField(record?.msg);
  // Keep a server-supplied Chinese explanation, with the original record
  // available for long technical messages in other languages.
  const humanMessage = suppliedMessage && /[\u3400-\u9fff]/.test(suppliedMessage);
  const recovery = stage === "relogin_upload" && describeSub2UploadRecovery(stepOutcome, humanMessage ? suppliedMessage : "");
  const stamp = record?.time || record?.at || record?.timestamp;
  const date = stamp ? new Date(stamp) : null;
  const validDate = date && !Number.isNaN(date.getTime()) && !String(stamp).startsWith("0001-");
  const bj = validDate ? beijingStamp(date) : "";
  let kind = "info";
  if (["failed", "error"].includes(status)) kind = "error";
  else if (["canceled", "interrupted", "unknown"].includes(status)) kind = "warning";
  else if (stepOutcome === "failed" || ["failed", "totp_logout_failed", "totp_logout_save_failed"].includes(stage)) kind = "error";
  else if (recovery || ["unknown", "skipped", "not_attempted"].includes(stepOutcome) || stage === "mail_status" && ["error", "timeout"].includes(eventStatus)) kind = "warning";
  else if (["error", "fatal"].includes(level)) kind = "error";
  else if (["warn", "warning"].includes(level) || WARNINGS.has(stage) || ["cancel", "canceled"].includes(stage)) kind = "warning";
  else if (WAITING.has(status)) kind = "waiting";
  else if (stepOutcome === "succeeded") kind = "success";
  else if (level === "success" || ["succeeded", "completed"].includes(status) || ["totp_login_complete", "totp_reset_disabled", "totp_logout_succeeded", "totp_reset_complete", "phone_verified", "email_verified"].includes(stage)) kind = "success";
  else if (["running", "working", "starting", "queued"].includes(status)) kind = "progress";
  if (diagnostic.requestObservation && kind === "success") kind = "info";

  const knownStage = own(STAGES, stage) ? STAGES[stage] : "";
  const requestTimedOut = /context deadline exceeded|(?:request|proxy connection) timed out/i.test(suppliedMessage);
  let message = humanMessage ? suppliedMessage : knownStage || suppliedMessage || raw;
  if (stage === "totp_reset_complete" && !record?.reset_diagnostic && kind === "success") {
    // This stage precedes the Manager commit. Do not promote an old record
    // (or a current progress message) to evidence of durable completion.
    kind = "info";
    if (!humanMessage) message = "记录到达重置收尾阶段，未记录最终提交证据";
  }
  let translatedMessage = "";
  const verificationFailure = verificationScriptFailureMessage(suppliedMessage, {
    authorization: ["initial_authorization", "full", "relogin", "automatic_relogin", "reauthorize", "refresh"].includes(textField(record?.operation)) || ["relogin_upload", "totp_workflow_relogin"].includes(stage),
    uploadSkipped: stage === "relogin_upload" && textField(record?.status) === "skipped",
  });
  if (!humanMessage && /TOTP_RESET_NOT_STARTED:\s*Exactly one unambiguous active, non-recovery TOTP (?:factor|\[REDACTED\]) is required; no factor was removed\./.test(suppliedMessage)) {
    translatedMessage = "登录已完成，但无法明确识别当前有效的 2FA 验证器；本次已停止，未发送移除或设置请求";
  } else if (!humanMessage && verificationFailure) translatedMessage = verificationFailure;
  else if (!humanMessage && own(OPERATION_STAGES, stage)) translatedMessage = OPERATION_STAGES[stage].message;
  else if (!humanMessage && ["totp_logout_failed", "totp_logout_unknown"].includes(stage)) {
    // Logout can invalidate sessions even when its response never arrives.
    // Keep the response status visible and never suggest replaying this stage.
    const http = suppliedMessage.match(/\bHTTP(?:\s+status)?\s*[:=]?\s*(\d{3})\b/i)?.[1];
    const reason = requestTimedOut ? "请求超时" : /context canceled/i.test(suppliedMessage) ? "请求已取消" : "";
    translatedMessage = [knownStage, http && `HTTP ${http}`, reason].filter(Boolean).join(" · ") + "；后续步骤已停止，不会自动重试";
    if (stage === "totp_logout_unknown") translatedMessage += "，请先核实设备状态";
  } else if (!humanMessage && requestTimedOut) translatedMessage = "请求超时，请根据本次操作结果判断下一步";
  else if (!humanMessage && /context canceled/i.test(suppliedMessage)) translatedMessage = "执行已取消";
  else if (!humanMessage && /token_revoked/i.test(suppliedMessage)) translatedMessage = "当前授权已被服务器撤销；即使网页会话接口仍返回成功，也需要重新登录";
  else if (!humanMessage && /incorrect_code/i.test(suppliedMessage)) translatedMessage = "验证码未通过；请确认验证码与所选验证器匹配，不能仅据此判断密钥已失效";
  if (translatedMessage) message = translatedMessage;
  if (!humanMessage && !translatedMessage && kind === "waiting") message = own(WAITING_STAGES, stage) ? WAITING_STAGES[stage] : "等待输入";
  if (!humanMessage && !translatedMessage && kind === "error" && knownStage && !["failed", "totp_logout_failed"].includes(stage)) message = `${knownStage}：执行失败`;
  if (!humanMessage && !translatedMessage && ["canceled", "interrupted"].includes(status) && !["cancel", "canceled"].includes(stage)) message = `${knownStage || "操作"}：${status === "canceled" ? "已取消" : "已中断"}`;
  if (!humanMessage && !translatedMessage && stepOutcome && !["canceled", "interrupted", "failed"].includes(operationStatus)) {
    const step = stage === "totp_workflow_relogin" ? "重新登录授权" : "新授权同步";
    if (stepOutcome === "succeeded" && kind === "success") message = stage === "totp_workflow_relogin" ? "新授权已保存" : "新授权同步步骤已完成";
    if (stepOutcome === "failed") message = `${step}失败`;
    if (stepOutcome === "unknown") message = `${step}结果待核实`;
    if (["skipped", "not_attempted"].includes(stepOutcome)) message = `${step}未执行`;
  }
  if (recovery) message = humanMessage ? recovery.notice : recovery.summary + "。" + recovery.notice;
  if (diagnostic.message) message = diagnostic.message;
  return {
    raw,
    operation: record?.operation === "full" ? "initial_authorization" : textField(record?.operation),
    operationAt: operationStamp(record?.operationAt),
    time: bj ? bj.slice(5, 19).replace("T", " ") : "—",
    fullTime: bj || "此记录未提供时间",
    kind,
    message,
    phaseLabel: diagnostic.phaseLabel || (own(PHASES, stage) ? PHASES[stage] : ""),
    routineNetwork: diagnostic.routineNetwork === true && !LOG_KINDS[kind].abnormal,
    ...LOG_KINDS[kind],
    ...(diagnostic.requestObservation && !LOG_KINDS[kind].abnormal ? { label: "网络" } : {}),
    ...(stepOutcome === "succeeded" && kind === "success" ? { label: "步骤完成" } : {}),
  };
}

export function parseJobLogs(logs, structuredEntries) {
  let rawLogs = Array.isArray(logs) ? logs.map((line) => typeof line === "string" ? line : JSON.stringify(line)).join("\n") : String(logs || "");
  rawLogs = rawLogs.replace(/\r\n/g, "\n");
  let lines;
  if (Array.isArray(structuredEntries) && structuredEntries.length) {
    // Remove the complete text counterpart of each structured event before
    // splitting legacy records. Event messages may span several physical lines.
    for (const entry of structuredEntries) {
      if (typeof entry?.message !== "string" || entry.legacyText !== true && (!entry.at || !entry.level)) continue;
      const at = String(entry.at).replace(/\.\d+(?=Z$|[+-]\d{2}:\d{2}$)/, "");
      // Only the API's explicit legacy wrapper represents the exact Text line.
      // Remove one counterpart per entry; identical real events remain distinct.
      const counterpart = (entry.legacyText === true ? entry.message : `${at} [${entry.level}] ${entry.message}`).replace(/\r\n/g, "\n");
      if (!counterpart) continue;
      let start = rawLogs.indexOf(counterpart);
      while (start !== -1) {
        const end = start + counterpart.length;
        if ((start === 0 || rawLogs[start - 1] === "\n") && (end === rawLogs.length || rawLogs[end] === "\n")) {
          rawLogs = rawLogs.slice(0, start) + rawLogs.slice(end);
          break;
        }
        start = rawLogs.indexOf(counterpart, start + 1);
      }
    }
    // Preserve records absent from the structured history, including older
    // timestamped records whose operation cannot be determined.
    lines = [...rawLogs.split("\n").filter((line) => line.trim()), ...structuredEntries.map((entry) => entry?.legacyText === true && typeof entry.message === "string" ? entry.message.replace(/\r\n/g, "\n") : JSON.stringify(entry))];
  } else lines = rawLogs.split("\n");
  const occurrences = new Map();
  return lines.filter((line) => line.trim()).map((raw) => {
    const occurrence = (occurrences.get(raw) || 0) + 1;
    occurrences.set(raw, occurrence);
    return { ...parseRecord(raw), key: `${raw}:${occurrence}` };
  });
}

async function copyText(value) {
  if (navigator.clipboard?.writeText) {
    await navigator.clipboard.writeText(value);
    return;
  }
  const area = document.createElement("textarea");
  area.value = value;
  area.setAttribute("readonly", "");
  area.style.cssText = "position:fixed;left:-9999px;top:0";
  document.body.append(area);
  area.select();
  const copied = document.execCommand("copy");
  area.remove();
  if (!copied) throw new Error("浏览器未允许复制，请展开原始记录后手动复制");
}

export function JobLogs({ token, jobId, job, archiveId = "", active = true }) {
  const current = useJobLogPages({ token, jobId, archiveId, job, active });
  const [filter, setFilter] = useState("progress");
  const [scope, setScope] = useState(archiveId ? "history" : "current");
  const [followLatest, setFollowLatest] = useState(true);
  const [copyStatus, setCopyStatus] = useState("");
  const viewportRef = useRef(null);
  const copyTimerRef = useRef(null);
  const mountedRef = useRef(false);
  const generationRef = useRef(0);
  const entries = useMemo(() => parseJobLogs(current.logs, current.entries), [current.logs, current.entries]);
  const latestOperation = operationStamp(job?.lastOperationAt);
  const canScope = Boolean(latestOperation && entries.some((entry) => entry.operationAt));
  const scoped = canScope && scope === "current" ? entries.filter((entry) => entry.operationAt === latestOperation) : entries;
  const abnormalCount = scoped.filter((entry) => entry.abnormal).length;
  const visible = selectLogEntries(scoped, filter);
  const routineCount = scoped.filter(entry => entry.routineNetwork).length;
  const incomplete = Boolean(current.warning || current.error);
  const allPagesRead = current.hasMore === false && !incomplete;

  useEffect(() => {
    mountedRef.current = true; generationRef.current += 1;
    setFilter("progress"); setScope(archiveId ? "history" : "current"); setFollowLatest(true); setCopyStatus("");
    return () => { mountedRef.current = false; generationRef.current += 1; window.clearTimeout(copyTimerRef.current); };
  }, [current.key]);

  useEffect(() => {
    if (followLatest && viewportRef.current) viewportRef.current.scrollTop = viewportRef.current.scrollHeight;
  }, [current.logs, current.entries, latestOperation, filter, scope, followLatest]);

  useEffect(() => {
    setScope(archiveId ? "history" : "current");
    setFollowLatest(true);
  }, [latestOperation, archiveId]);

  function onScroll() {
    const viewport = viewportRef.current;
    if (viewport && viewport.scrollHeight - viewport.scrollTop - viewport.clientHeight > 36) setFollowLatest(false);
  }

  async function copy(readable = false) {
    if (!mountedRef.current || !current.ownsPage()) return;
    const generation = generationRef.current;
    try {
      const range = canScope && scope === "current" ? "本次" : "已加载历史";
      const pages = current.hasMore === true ? "尚有更早页" : allPagesRead ? "已读所有保留页" : "分页完整性未知";
      const note = current.warning || current.error ? "；读取或归档有警告" : "";
      const omitted = filter === "progress" ? `；已收起 ${routineCount} 条正常网络读取` : "";
      const format = readable ? `；可读摘要；当前范围 ${scoped.length} 条，筛选未显示 ${scoped.length - visible.length} 条` : "";
      const header = `复制范围：${range}；筛选：${LOG_FILTER_LABELS[filter]}；${visible.length} 条；${pages}${note}${omitted}${format}；界面和请求详情为北京时间（UTC+08:00），原始 at 的 Z 表示 UTC。未显示不等于未发生。`;
      await copyText([header, ...visible.map(entry => readable ? readableLogLine(entry) : entry.raw)].join("\n"));
      if (!mountedRef.current || generation !== generationRef.current || !current.ownsPage()) return;
      setCopyStatus(readable ? "已复制可读日志" : "已复制当前显示日志");
    } catch (error) {
      if (!mountedRef.current || generation !== generationRef.current || !current.ownsPage()) return;
      setCopyStatus(error.message || "复制失败");
    }
    window.clearTimeout(copyTimerRef.current);
    copyTimerRef.current = window.setTimeout(() => setCopyStatus(""), 3_000);
  }

  return (
    <section className="job-log-panel" aria-label="操作日志">
      <div className="job-log-header">
        <div className="job-log-heading"><FileText size={15} /><strong>操作日志</strong><span className="job-log-count">{scoped.length} 条</span></div>
        <div className="job-log-tools">
          {canScope && <div className="job-log-filters job-log-scopes" role="group" aria-label="日志执行范围">
            <button type="button" aria-pressed={scope === "current"} onClick={() => setScope("current")}>本次</button>
            <button type="button" aria-pressed={scope === "history"} onClick={() => setScope("history")}>已加载历史</button>
          </div>}
          <div className="job-log-filters" role="group" aria-label="筛选操作日志">
            <button type="button" aria-pressed={filter === "progress"} onClick={() => setFilter("progress")}>关键进展</button>
            <button type="button" aria-pressed={filter === "all"} onClick={() => setFilter("all")}>全部</button>
            <button type="button" aria-pressed={filter === "abnormal"} onClick={() => setFilter("abnormal")}>异常{abnormalCount > 0 && <span>{abnormalCount}</span>}</button>
          </div>
          <button type="button" className="job-log-tool" onClick={() => { setFollowLatest(true); current.refresh(); }} disabled={current.loading || current.loadingEarlier} aria-label="刷新操作日志" title={current.historyLoaded ? "重新读取最新日志，已加载的历史页将收起" : "刷新日志"}>{current.loading ? <LoaderCircle size={14} className="spin" /> : <RefreshCw size={14} />}</button>
          <button type="button" className="job-log-tool job-log-copy-readable" onClick={() => copy(true)} disabled={!visible.length} aria-label="复制可读日志" title="复制当前显示的时间、阶段和可读说明"><Copy size={14} /><span>可读日志</span></button>
          <button type="button" className="job-log-tool" onClick={() => copy()} disabled={!visible.length} aria-label="复制当前显示的日志" title="复制当前显示的原始日志，保留 JSON 字段">{copyStatus === "已复制当前显示日志" ? <Check size={14} /> : <Copy size={14} />}</button>
        </div>
      </div>
      {current.error && <div className="job-log-read-error" role="status"><CircleAlert size={14} /><span>{current.loaded ? "日志更新暂时失败，保留上次读取内容。" : "日志暂时无法读取。"}<small>{current.error}</small></span></div>}
      {current.warning && <div className="job-log-read-error" role="status"><CircleAlert size={14} /><span>{current.warning}</span></div>}
      {current.loaded && <div className="job-log-view-note" role="status"><span>显示 {visible.length} / {scoped.length} 条{filter === "progress" ? `；已收起 ${routineCount} 条正常网络读取，HTTP 回包不代表业务成功。` : filter === "abnormal" ? `；另有 ${scoped.length - visible.length} 条记录未显示。` : "；原始记录均可展开查看。"}</span>{filter !== "all" && scoped.length > visible.length && <button type="button" onClick={() => setFilter("all")}>显示全部</button>}</div>}
      {(current.hasMore === true || current.historyLoaded || current.pollingPaused || current.hasMore === false) && <div className="job-log-pagination">
        {current.hasMore === true && <button type="button" className="job-log-tool" onClick={() => { setScope("history"); setFollowLatest(false); void current.loadEarlier(); }} disabled={current.loading || current.loadingEarlier}>{current.loadingEarlier && <LoaderCircle size={14} className="spin" />}加载更早日志</button>}
        {allPagesRead && <span>已读所有保留日志</span>}
        {current.pollingPaused ? <small>自动更新已暂停；已读取的日志仍保留，刷新将返回最新日志。</small> : current.historyLoaded && <small>正在查看历史；刷新将返回最新日志。</small>}
      </div>}
      <div className="job-log-column-head" aria-hidden="true"><span>北京时间 +08:00</span><span>类别</span><span>执行内容</span></div>
      <div className="job-log-viewport" ref={viewportRef} onScroll={onScroll} tabIndex={0} aria-label="操作日志记录">
        {visible.length > 0 ? visible.map((entry, index) => (
          <React.Fragment key={entry.key}>
          {canScope && scope === "history" && (!index || entry.operationAt !== visible[index - 1].operationAt) && <div className="job-log-operation-group"><strong>{entry.operationAt ? entry.operation ? jobOperation({ operation: entry.operation }).label : "账号操作" : "早期日志"}</strong><span>{entry.operationAt ? beijingDisplay(entry.operationAt) : "未记录执行时间"}</span>{entry.operationAt === latestOperation && <b>{archiveId ? "最后一次" : "本次"}</b>}</div>}
          <div className={`job-log-entry kind-${entry.kind}`}>
            <time className="job-log-time" title={entry.fullTime}>{entry.time}</time>
            <span className="job-log-kind">{entry.label}</span>
            <details className="job-log-message" onToggle={(event) => { if (event.currentTarget.open) setFollowLatest(false); }}>
              <summary><ChevronRight size={12} /><span>{entry.phaseLabel && <b className="job-log-phase">{entry.phaseLabel}</b>}{entry.message}</span></summary>
              <pre aria-label="原始日志记录">{entry.raw}</pre>
            </details>
          </div>
          </React.Fragment>
        )) : <div className="job-log-empty">{!current.loaded && current.loading ? <><LoaderCircle size={16} className="spin" />正在读取日志</> : !current.loaded || incomplete ? "当前可读范围内没有可显示的记录" : filter === "abnormal" ? "已加载的当前范围内没有异常记录" : filter === "progress" && routineCount > 0 ? "当前仅有正常网络读取，可显示全部记录" : canScope && scope === "current" && entries.length ? "本次执行暂无已加载日志，可查看历史" : "暂无操作日志"}</div>}
      </div>
      <div className="job-log-footer">
        <span className="job-log-update" role="status">{copyStatus || (current.updatedAt ? `读取于 ${beijingDisplay(current.updatedAt)}` : archiveId ? "回收站历史日志" : "打开时自动更新")}</span>
        <button type="button" className={`job-log-follow${followLatest ? " active" : ""}`} aria-pressed={followLatest} onClick={() => setFollowLatest((old) => !old)} title={followLatest ? "查看历史时会自动暂停跟随" : "点击跟随最新日志"}><Download size={13} />{followLatest ? "跟随最新" : "继续跟随"}</button>
      </div>
    </section>
  );
}
