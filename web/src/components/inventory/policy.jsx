import React, { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Check, ChevronDown, CircleHelp, FileText, RefreshCw, Send, Settings2, SlidersHorizontal, Trash2 } from "lucide-react";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { useConfirmation } from "../ui.jsx";
import { actionNames, canReviewAccountWait, cpaCleanupModeText, hasPendingAccountTransfer, interruptedAccountTransfer, inventoryRequest, inventoryTime, isAccountWaitEnd, isLegacyWaitAction, matchesRun, operationId, readInventoryReceipt, reasonText, runFinished, runInProgress, sameAccountWait, sourceScopes, targetName, timeText, validAccountWaitReference, validSub2AccountId } from "../../lib/inventory.js";
import { pendingReplenishmentReason } from "../../lib/replenishmentReceipt.js";
import { amount, cleanupActions, cleanupPreview, inconsistentCleanup, outcome, quotaUnsupported, replenishPreview, replenishmentNotice, reviewProgressText, reviewSettingText, stockShortfallText } from "../../lib/inventoryRunPresentation.js";
import { CleanupResults, CopyButton, Notice, Pager } from "./common.jsx";
import { Observation, QuotaFormula } from "./observation.jsx";
import { CandidatePlan } from "./candidatePlan.jsx";
import { advancePolicyError, PolicyFields, reviewPolicyError } from "./policyFields.jsx";
import { inventoryPolicyError, policyBody, matchesPolicy } from "../../lib/inventoryPolicy.js";
import "./policy.css";
import "./policySummary.css";

const numberFmt = new Intl.NumberFormat("zh-CN", {maximumFractionDigits: 4});

function InspectionCountdown({due}) {
  const [now, setNow] = useState(Date.now);
  const seconds = Math.max(0, Math.ceil((Date.parse(due) - now) / 1000));
  const counting = seconds > 0;
  useEffect(() => {
    if (!counting) return;
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [counting]);
  return <><time dateTime={due}>{timeText(due)}</time> · {counting
    ? `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒后到期` : "已到期，等待调度"}</>;
}

function activeStage(run) {
  if (interruptedAccountTransfer(run)) return "账号上传的本地交接待核实";
  if (run.code === "waiting_account") return "等待账号准备与上传结案";
  if (run.reviewProgress) return reviewProgressText(run.reviewProgress);
  if (run.uploadReadback) return run.uploadReadback.checkedAt ? "正在保存本轮结果" : "正在核对本条上传结果";
  if (runInProgress(run.cleanupStage)) return "正在清理";
  if (runInProgress(run.replenishStage) || run.action === "execute" && runInProgress(run)) return "正在检查补充条件与库存";
  if ([run.cleanupStage, run.replenishStage].some(phase => phase?.code === "not_attempted")) return "正在准备巡检";
  return runInProgress(run) && run.action !== "auto-maintain" ? "进行中" : "正在保存本轮结果";
}

function InspectionProgress({status, onViewRun}) {
  const {activeInspection:run, scheduleRecoveryOperationId:waiting, nextInspectionAt:due} = status;
  if (!run && !waiting) {
    if (!Number.isFinite(Date.parse(due))) return null;
    return <div aria-label="自动巡检进度"><dt>下次巡检</dt><dd><InspectionCountdown key={due} due={due}/></dd></div>;
  }
  const inspection = !run?.action || run.action === "auto-maintain";
  const label = inspection ? "本轮巡检" : run.action === "execute" ? "按策略执行" : Object.hasOwn(actionNames, run.action) ? actionNames[run.action] : "当前操作";
  const link = (id, text) => id && <button type="button" className="selection-text-button" onClick={() => onViewRun(id)}>{text}</button>;
  return <>
    {run && (!waiting || run.operationId !== waiting) && <div aria-label={inspection ? "自动巡检进度" : "当前操作进度"}>
      <dt>{label}</dt><dd>{activeStage(run)} {link(run.operationId, inspection ? "查看本轮记录" : "查看操作记录")}</dd>
    </div>}
    {waiting && <div aria-label="自动巡检进度">
      <dt>上次巡检</dt><dd>巡检已中断，回执待核对 {link(waiting, "查看本轮记录")}</dd>
    </div>}
  </>;
}

function runFeedbackArea(action) {
  if (action === "preview") return "preview";
  return cleanupActions.has(action) ? "removal" : "run";
}

// The POST and original-ID read use the same evidence as history. A finish
// time cannot settle a conflicting total or a still unconfirmed delivery.
function policyResult(run) {
  if (!run) return {finished:false};
  const notice = replenishmentNotice(run);
  const unresolved = pendingReplenishmentReason(run);
  const cleanup = cleanupActions.has(run.action);
  const finished = runFinished(run) && !notice?.conflict && !unresolved && (!cleanup || !inconsistentCleanup(run));
  const detail = notice?.detail || (unresolved ? reasonText(unresolved,run.target) : "");
  const warning = Boolean(notice) || run.code === "account_wait_ended_review" ||
    (run.action === "delete-account" ? run.code !== "delete_confirmed" : cleanup && !["cleanup_complete","cleanup_limit","cleanup_plan_ready"].includes(run.code));
  return {finished,detail,warning};
}

function storedPendingRun(run, target) {
  if (run?.kind === "run" && run.target === target && typeof run.id === "string" && /^[A-Za-z0-9_-]{8,96}$/.test(run.id) &&
      Object.hasOwn(actionNames, run.action) && Number.isSafeInteger(run.policyRevision) && run.policyRevision >= 0 && typeof run.configRevision === "string") {
    // A newer check can revoke the option stored by an older client.
    const {missing, interrupted, ...pending} = run;
    const canEnd = run.canEnd === undefined ? missing === true || interrupted === true : run.canEnd === true;
    return {...pending,canEnd};
  }
  return null;
}

function readPendingRun(target) {
  try { return storedPendingRun(JSON.parse(sessionStorage.getItem("tosub2.inventory.policy-run." + target)),target); } catch { return null; }
}

function readPendingRuns(target) {
  const runs = Object.create(null);
  try {
    const saved = JSON.parse(sessionStorage.getItem("tosub2.inventory.policy-runs." + target));
    if (Array.isArray(saved)) for (const value of saved) {
      const run = storedPendingRun(value,target);
      if (run) runs[run.id] = run;
    }
  } catch {}
  return runs;
}

function pendingAccountWait(run, target, allowLegacyWait = false) {
  if (run?.target !== target || !validAccountWaitReference(run,allowLegacyWait)) return null;
  return {kind:"run", id:run.operationId, target, action:run.action, policyRevision:run.policyRevision, configRevision:run.configRevision};
}

function waitingAccountRun(run, expected, allowLegacyWait = false) {
  return expected?.kind === "run" && canReviewAccountWait(run,allowLegacyWait) && matchesRun(run, expected);
}

function SavedRule({title, value, unit, enabled}) {
  return <div className="policy-rule" data-enabled={enabled}>
    <dt>{title}</dt>
    <dd>{enabled ? "低于" : "未启用 · 已设"} <span className="policy-rule-limit"><strong>{numberFmt.format(value)}</strong> {unit}</span></dd>
  </div>;
}

function SavedAdvanceRule({policy}) {
  const limit = Math.floor(policy.targetCount * (policy.advancePercent ?? 50) / 100);
  return <div className="policy-rule" data-enabled={policy.advanceEnabled === true}>
    <dt>按上传时间提前补充</dt>
    <dd>{policy.advanceEnabled
      ? <>每批最多 <span className="policy-rule-limit"><strong>{numberFmt.format(limit)}</strong> 条</span></>
      : "未启用"}</dd>
    {policy.advanceEnabled && <dd>预计存活 {policy.lifetimeMinutes} 分钟 · 提前 {policy.leadMinutes} 分钟 · 比例 {policy.advancePercent}%</dd>}
  </div>;
}

function previewVersionWarning(run, targetStatus, unified) {
  const {policy, connection} = targetStatus || {};
  const monitor = unified?.currentTargetPolicy;
  if (!policy || !connection || unified && !monitor) return "当前策略和连接待核实。";
  // Either GET can see a change first. The target policy retains its binding
  // at save time. Only the monitor projects the live connection onto it.
  if (run.policyRevision !== policy.revision || run.configRevision !== connection.revision ||
      monitor && (run.policyRevision !== monitor.revision || run.configRevision !== monitor.configRevision)) {
    return "策略或连接已更新，请重新预览。";
  }
  return "";
}

function PreviewResult({run, children}) {
  const {title, reason} = replenishPreview(run);
  return <div className="policy-preview-result" role="status" aria-label="本次补充预览">
    <strong>{title}</strong>
    {reason && (reason !== "verification_pending" || !run.pending) && <span>{stockShortfallText(run) || reasonText(reason,run.target)}</span>}
    {run.pending > 0 && <span>待核实操作 {amount(run.pending,"条")}</span>}
    {run.policySnapshot?.preUploadReview && <span>上传前复核 · {reviewSettingText(run.policySnapshot.preUploadReview)}</span>}
    {children}
    <CandidatePlan run={run} inline/>
  </div>;
}

const accountPageSize = 100;
function removableAccounts(observation) {
  if (observation?.complete !== true || observation.reason === "observation_stale" ||
      !Array.isArray(observation.records) || !inventoryTime(observation.at)) return [];
  return observation.records.filter(row => row?.inScope === true && validSub2AccountId(row.remoteId));
}

function Sub2AccountRemoval({observation, address, disabled, onRemove, onInvalidated}) {
  const [query,setQuery] = useState("");
  const [page,setPage] = useState(1);
  const [choice,setChoice] = useState(null);
  const confirm = useConfirmation();
  const selectionCurrent = useRef(null);
  const rows = useMemo(() => removableAccounts(observation), [observation]);
  const paged = rows.length > accountPageSize;
  const matches = useMemo(() => {
    const term = query.trim().toLowerCase();
    if (!paged || !term) return rows;
    if (/^#\d+$/.test(term)) {
      const id = term.slice(1);
      return rows.filter(row => row.remoteId === id);
    }
    return rows.filter(row => row.remoteId.includes(term) || (row.account?.name || "未命名账号").toLowerCase().includes(term));
  }, [paged,rows,query]);
  const currentPage = Math.min(page, Math.max(1, Math.ceil(matches.length / accountPageSize)));
  const visible = matches.slice((currentPage-1) * accountPageSize, currentPage * accountPageSize);
  // Match the account settings and binding checked by deleteSelectedAccount.
  // A background poll can replace a row without changing its ID or display name.
  const selected = choice && visible.find(row => row.remoteId === choice.remoteId && (row === choice ||
    row.binding === choice.binding && JSON.stringify(row.account) === JSON.stringify(choice.account)));
  const ambiguous = useMemo(() => selected && observation.records.some(row => row && row !== selected && row.remoteId === selected.remoteId),
    [observation,selected]);
  const available = Boolean(selected && !disabled && !ambiguous);
  useLayoutEffect(() => {
    if (available) selectionCurrent.current = {};
    else if (choice && !ambiguous) setChoice(null);
    return () => { selectionCurrent.current = null; };
  }, [choice,available,ambiguous,address]);
  function changePage(next) {
    setChoice(null);
    setPage(next);
  }
  async function remove() {
    const ticket = selectionCurrent.current;
    if (!ticket || !available) return;
    const id = selected.remoteId;
    const name = selected.account?.name || "未命名账号";
    const accepted = await confirm(`从 ${address} 删除「${name}」(#${id})？此操作会移除该账号在所有号池中的记录。`,
      {title:"删除远端账号", confirmLabel:"确认删除", danger:true});
    // A suspended read can become current again while the old prompt is open.
    if (!accepted) return;
    if (selectionCurrent.current !== ticket) { onInvalidated(); return; }
    setChoice(null);
    onRemove(id, observation.at);
  }
  return <div className="policy-operation-row">
    <div><p>也可手动选择一个账号删除，不受自动清理错误码条件限制。</p>
      <p>管理密钥需要所选账号的 accounts.delete 权限。</p>
      <p>{rows.length ? "删除作用于该账号所属的所有号池。" : "请先刷新远端观察，读取当前范围内可选择的账号。"}</p></div>
    <div className="policy-op-buttons policy-delete-controls">
      {paged && <div className="policy-account-search">
        <input type="search" aria-label="搜索远端账号" placeholder="账号名称、编号或 #完整编号" value={query} disabled={disabled}
          onChange={event => { setQuery(event.target.value); changePage(1); }}/>
        <span role="status">{matches.length ? "共 " + matches.length + " 条" : "未找到匹配账号"}</span>
        {matches.length > accountPageSize && <Pager page={currentPage} pageSize={accountPageSize} total={matches.length} onPage={changePage} disabled={disabled}/>}
      </div>}
      <select aria-label="要删除的远端账号" value={selected?.remoteId || ""} disabled={disabled || !matches.length}
        onChange={event => setChoice(visible.find(row => row.remoteId === event.target.value) || null)}>
        <option value="">选择账号</option>{visible.map((row,index) => <option key={row.remoteId + "/" + index} value={row.remoteId}>#{row.remoteId} · {row.account?.name || "未命名账号"}</option>)}
      </select>
      <button type="button" className="secondary-button policy-cleanup-btn" disabled={!available} onClick={remove}>
        <Trash2 size={15} aria-hidden="true"/>删除所选账号
      </button>
      <Notice warning>{ambiguous && "远端编号重复，无法确认要删除的账号。请刷新远端观察。"}</Notice>
    </div>
  </div>;
}

function PolicyGuide({target}) {
  return <details className="policy-guide">
    <summary><CircleHelp size={15} aria-hidden="true"/>补充如何运行<ChevronDown size={14} aria-hidden="true"/></summary>
    <p>按已保存的来源优先级检查账号或纯凭证。新导入的凭证默认加入自动补充，由兼容的目标共用。数量、额度或提前补充任一已启用条件成立即可触发。逐条上传后重新观察，单条不可用时记录原因并继续下一个候选。</p>
    <p>上传前复核次数是初判后的额外次数，每条上传独立等待并重新读取号池。仅额度不足时逐条补充；上传已保存但仍为发送前的额度快照时，本轮结束并等待新读数。历史操作保留原编号核对。</p>
    <p>{target === "sub2api"
      ? "数量按号池内可用的 OAuth 账号计算；异常、停用或关闭调度的账号不计入。授权健康单独核实，额度条件需要独立账号的有效额度窗口。"
      : "数量和额度分别核实。额度未知时仍可按已核实的数量判断，远端列表不完整时暂停修改。"}</p>
    <p>“仅当前项目上传”按本地数据目录的上传绑定统计。实例级查重和远端总量上限覆盖完整可见记录。</p>
    <p>提前补充按已确认的上传时间估算，同批原账号共享按比例计算的上限。原账号全部实际失效或确认移除后，新账号进入下一批。移动号池或切换统计来源不会释放已用名额，预计到期不会直接扣减可用数量或删除账号。</p>
    <p>本目标运行期间，页面每 1 秒读取本地状态；空闲时每 10 秒读取。远端观察由主动检查、执行或自动巡检更新。</p>
  </details>;
}

export function InventoryPolicy({token,target,automaticTarget,automaticRevision,pauseMessage,canSelectTarget,targetSelectRef,onBrowseTarget,onApplyTarget,
  draft,setDraft,otherDraft,onActivity,onConfigure,onViewStock,onViewRun,recovery,unified,reviewRun,runtime,active = true}) {
  const path = "targets/" + target;
  const confirm = useConfirmation();
  const targetConfirmation = useRef(null);
  const operationScope = useMemo(() => ({token,target}), [token,target]);
  const waitingView = useRef(null);
  const finishWaitingConfirmation = useRef(null);
  const [waitingReceipt,setWaitingReceipt] = useState(null);
  useLayoutEffect(() => {
    waitingView.current = active ? operationScope : null;
    return () => { waitingView.current = null; finishWaitingConfirmation.current = null; };
  }, [operationScope,active]);
  const status = useInventoryRead(token, active ? path : null);
  const connection = status.data?.connection;
  const saved = unified ? unified.currentTargetPolicy : status.data?.policy;
  // Either GET can observe a connection change first. Pause new writes, but
  // keep receipt checks available under the original operation's own binding.
  const repairOnly = unified?.repairOnly;
  const connectionMismatch = Boolean(unified && status.fresh && saved && (typeof connection?.configured !== "boolean" ||
    (connection.revision ?? "") !== saved.configRevision || repairOnly && connection.configured));
  // Wait for a known automatic target to be rechecked. If that API is unavailable,
  // the separately selected management target still supports manual operations.
  const fresh = status.fresh && (unified ? unified.ready && !unified.loading && !unified.readError : canSelectTarget || automaticTarget === null);
  const connectionVerified = fresh && !connectionMismatch;
  const unifiedBlocked = Boolean(unified && (connectionMismatch || !unified.ready || unified.saving || unified.uncertain || unified.conflict || unified.readError || unified.saveBlocked));
  const action = useInventoryAction(operationScope, onActivity);
  // A policy run can wait for several observations. Keep target selection and
  // draft editing available while its numbered request remains in flight.
  // Leaving this view never aborts it; only the explicit cancel control does.
  const execution = useInventoryAction(operationScope);
  // Numbered executions outlive mode/target browsing. Keep their explicit
  // cancellation handle in the page session, never in browser storage.
  const executions = recovery.executions ||= {};
  const executionBusy = execution.busy || Boolean(executions[target]);
  const [cancelRequested, setCancelRequested] = useState(false);
  const cancelling = cancelRequested || executions[target]?.cancelRequested === true;
  const receiptRead = useRef(null);
  // A request can settle between its click and a status refresh. An old
  // button must not submit again using its captured, pre-receipt state.
  const currentAction = useRef(null);
  useLayoutEffect(() => {
    currentAction.current = active ? run : null;
    return () => { currentAction.current = null; };
  }, [active,run]);
  // A completed check stays cleared in this view even when the browser
  // refuses to delete the older session entry.
  function pendingFor(name) {
    return Object.hasOwn(recovery.runs,name) ? recovery.runs[name] : readPendingRun(name);
  }
  function pendingRunMap(name) {
    const targets = recovery.pendingRuns ||= {};
    if (!Object.hasOwn(targets,name)) {
      const entries = readPendingRuns(name);
      const previous = pendingFor(name);
      if (previous?.kind === "run") entries[previous.id] = previous;
      targets[name] = entries;
    }
    return targets[name];
  }
  const [pending,updatePending] = useState(() => pendingFor(target));
  const [editing,setEditing] = useState(Boolean(unified || draft || pending?.kind === "policy"));
  const editorHeading = useRef(null);
  const previewPanel = useRef(null);
  const focusPreview = useRef(false);
  const [message,setMessage] = useState("");
  const [feedbackArea,setFeedbackArea] = useState(pending?.kind === "run" ? runFeedbackArea(pending.action) : "policy");
  const [problem,setProblem] = useState(false);
  function rememberPending(value, settledId) {
    const entries = pendingRunMap(target);
    const selected = pendingFor(target);
    if (settledId) {
      delete entries[settledId];
      recovery.waitEvidence?.delete(target + "/" + settledId);
    }
    if (value?.kind === "run") entries[value.id] = value;
    // Clearing one original operation must not clear a different selection.
    const next = value === null && settledId && selected?.kind === "run" && selected.id !== settledId ? selected : value;
    recovery.runs[target] = next;
    try { sessionStorage.setItem("tosub2.inventory.policy-runs." + target, JSON.stringify(Object.values(entries))); } catch {}
    try {
      const key = "tosub2.inventory.policy-run." + target;
      if (next?.kind === "run") {
        // Revoke an earlier empty-page permission without growing the
        // stored record. Absent flags are read back as false.
        const {canEnd,missing,interrupted,...stored} = next;
        if (canEnd === true) stored.canEnd = true;
        sessionStorage.setItem(key, JSON.stringify(stored));
      } else sessionStorage.removeItem(key);
    } catch {}
    return next;
  }
  function setPending(value, settledId) {
    updatePending(rememberPending(value,settledId));
  }
  const [feedbackRun,setFeedbackRun] = useState(null);
  const record = feedbackRun?.receipt;
  const noQuotaReadings = target === "sub2api" && quotaUnsupported(status.data?.observation);
  const showCountdown = !pauseMessage && connection?.configured && automaticTarget !== null && (!automaticTarget || automaticTarget === target) &&
    (saved?.enabled || saved?.cleanupEnabled);
  const policyChanged = Boolean(draft && saved && draft.revision !== saved.revision);
  const connectionChanged = unified ? saved?.editorConnection !== undefined : Boolean(draft && saved && draft.editorConnection !== connection?.revision);
  const conflict = policyChanged || connectionChanged;
  const dirty = Boolean(draft);
  const configurationDirty = dirty || Boolean(unified?.configurationDirty);
  const policy = draft || saved;
  const otherTarget = target === "cpa" ? "sub2api" : "cpa";
  const otherPending = pendingFor(otherTarget);
  const targetReceipts = useMemo(() => [status.data?.activeInspection,status.data?.lastRun].filter(run => run && run.operationId === pending?.id),
    [status.data?.activeInspection,status.data?.lastRun,pending?.id]);
  const targetRunVersion = useMemo(() => JSON.stringify(targetReceipts), [targetReceipts]);
  const allowLegacyWait = unified?.migrationRequired === true && !unified.readError && !unified.uncertain;
  const waitingRun = waitingReceipt?.scope === operationScope && waitingAccountRun(waitingReceipt.receipt, pending, allowLegacyWait) ? waitingReceipt.receipt : null;
  const transferWait = interruptedAccountTransfer(waitingRun);
  // Only the exact history read grants permission. Local target summaries can
  // contradict its tuple or completion state, but never grant that permission.
  const canFinishWaiting = Boolean(active && fresh && waitingRun &&
    targetReceipts.every(run => run.code === waitingRun.code && sameAccountWait(waitingRun,run)) &&
    !action.busy && !executionBusy && status.data?.running === false && !unified?.saving && !unified?.uncertain);
  // Original versions identify the old operation. Current configuration only
  // invalidates an open prompt; it never replaces those original versions.
  useLayoutEffect(() => () => { finishWaitingConfirmation.current = null; },
    [operationScope,active,canFinishWaiting,waitingReceipt,pending,targetRunVersion,saved?.revision,connection?.revision,automaticRevision]);
  const statusWait = fresh && [status.data?.activeInspection,status.data?.lastRun].find(run => run?.target === target && canReviewAccountWait(run));
  const recoverableWait = pending?.kind !== "policy" && statusWait && statusWait.operationId !== pending?.id && pendingAccountWait(statusWait,target);
  const preservedRuns = Object.values(pendingRunMap(target)).filter(run => run.id !== pending?.id);
  // A confirmation can outlive a poll, route, or service change. Never apply
  // a selection that the operator did not see when opening the dialog.
  const canApplyTarget = fresh && canSelectTarget && automaticTarget !== target && !dirty && !pending && !preservedRuns.length && !action.busy && !executionBusy &&
    Number.isSafeInteger(saved?.revision) && saved.revision >= 0 && typeof connection?.configured === "boolean";
  useLayoutEffect(() => () => { targetConfirmation.current = null; },
    [canApplyTarget,automaticRevision,automaticTarget,pauseMessage,saved?.revision,connection?.revision]);
  async function confirmTarget(event) {
    if (!canApplyTarget || action.isBusy() || execution.isBusy() || targetConfirmation.current) return;
    const trigger = event.currentTarget;
    targetConfirmation.current = trigger;
    const accepted = await confirm("将 " + targetName(target) + " 设为自动巡检目标并沿用已保存的开关和规则。另一服务的自动巡检将暂停，进行中的检查可能中止。手动上传目标保持不变。", {
      title:"确认更改自动巡检目标", confirmLabel:"保存并应用",
    });
    const current = targetConfirmation.current === trigger;
    targetConfirmation.current = null;
    if (!accepted || !trigger.isConnected) return;
    if (!current || trigger.disabled || action.isBusy() || execution.isBusy()) {
      setProblem(true); setFeedbackArea("policy"); setMessage("确认期间状态已变化，未切换自动巡检目标。请核对后重新确认。");
      return;
    }
    onApplyTarget(trigger);
  }
  useLayoutEffect(() => {
    if (editing && !unified) editorHeading.current?.focus();
  }, [editing, Boolean(unified)]);
  useLayoutEffect(() => {
    if (focusPreview.current && previewPanel.current && !previewPanel.current.hidden) {
      focusPreview.current = false;
      previewPanel.current.focus({preventScroll:true});
      previewPanel.current.scrollIntoView({block:"nearest"});
    }
  }, [feedbackArea,action.busy]);
  function edit(name, value) {
    if (!fresh || action.isBusy() || pending || unifiedBlocked) return;
    // Keep the connection actually seen when editing began. The policy's
    // configRevision can belong to a much earlier, successfully saved edit.
    setDraft(current => ({...(current || {...saved, editorConnection:connection?.revision}), [name]:value}));
    setMessage("");
  }
  function error(problem, candidate, area) {
    setFeedbackArea(area);
    setProblem(true); setMessage(problem.message);
    if (problem.uncertain) setPending(candidate);
    status.reload();
  }
  function save(event) {
    event?.preventDefault();
    if ((!dirty && !unified?.selectionDirty) || conflict || pending || preservedRuns.length || !fresh || needsConnection || unifiedBlocked || unified?.runtimeSaveBlocked || action.isBusy() || execution.isBusy() || executions[target]) return;
    setFeedbackArea("policy");
    const raw = draft || saved;
    const fieldError = inventoryPolicyError(raw, target);
    if (fieldError) { setProblem(true); setMessage(fieldError); return; }
    const body = policyBody(target, raw, unified ? saved.configRevision : draft ? draft.editorConnection || "" : connection?.revision || "");
    if (body.enabled && !body.countEnabled && !body.quotaEnabled && !body.advanceEnabled) {
      setProblem(true); setMessage("请至少启用一个补充条件。"); return;
    }
    const policyError = advancePolicyError(body) || reviewPolicyError(body);
    if (policyError) { setProblem(true); setMessage(policyError); return; }
    setMessage("");
    if (unified) {
      // The monitor verifies the complete transaction, including any later
      // readback. A matching inventory fragment cannot confirm the master
      // switch or the relogin rules. Reload only the target's local view here.
      void action.perform(() => unified.savePolicy(body), status.reload, problem => {
        if (problem.uncertain === undefined) error(problem,null,"policy");
        else status.reload();
      });
      return;
    }
    void action.perform(() => inventoryRequest(token,path + "/policy",{method:"PUT",body}), () => {
      setPending({kind:"policy",body}); setProblem(false); status.reload();
    }, e => error(e,{kind:"policy",body},"policy"));
  }
  useLayoutEffect(() => {
    if (!unified && pending?.kind === "policy" && status.fresh && matchesPolicy(saved,pending.body)) {
      setDraft(null); setPending(null); setMessage("策略已保存并读回确认。"); setProblem(false);
    }
  },[saved,pending,status.fresh,Boolean(unified)]);
  function run(kind, selected) {
    const originalRun = kind === "observe" && pending?.kind === "run" ? pending : null;
    if (!fresh || unifiedBlocked || unified?.runtimeSaveBlocked || configurationDirty || pending && !originalRun || preservedRuns.length && kind !== "observe" || action.isBusy() || execution.isBusy() || executions[target] || status.data?.running || !connection?.configured) return;
    const id = operationId();
    const request = {operationId:id, policyRevision:saved.revision, configRevision:connection.revision, ...selected};
    const expected = {kind:"run", id, target, action:kind, policyRevision:saved.revision, configRevision:connection.revision, ...selected};
    const area = runFeedbackArea(originalRun?.action || kind);
    if (kind === "preview") {
      focusPreview.current = true;
      setProblem(false);
    }
    setFeedbackArea(area); setMessage(kind === "preview" ? "正在预览补充计划…" : ""); setFeedbackRun(null); setWaitingReceipt(null);
    const controller = kind === "execute" ? new AbortController() : null;
    void (controller ? execution : action).perform(async () => {
      if (!originalRun) rememberPending(expected);
      if (controller) { executions[target] = {controller, cancelRequested:false}; setCancelRequested(false); }
      try {
        return await inventoryRequest(token,path + "/" + kind,{method:"POST",body:request,signal:controller?.signal});
      } finally {
        if (controller && executions[target]?.controller === controller) delete executions[target];
      }
    }, value => {
      if (!matchesRun(value,expected)) {
        setPending(originalRun || expected);
        setProblem(true); setMessage(cleanupActions.has(kind) ? "清理回执与原操作或逐项结果不符，请按原操作编号核对本地回执。" : "回执与本次操作的编号或版本不符，请读取本地回执。");
        status.reload(); return;
      }
      const {finished,detail,warning} = policyResult(value);
      const waiting = !originalRun && value.code === "waiting_account" && waitingAccountRun(value,expected);
      // Only an original account wait needs its unfinished receipt for the
      // recovery control. Other unverified results must not imply completion.
      setFeedbackRun(originalRun ? {id:originalRun.id} : finished || waiting ? {id,receipt:value} : {id});
      if (waiting) setWaitingReceipt({scope:operationScope,receipt:value});
      if (!finished) {
        const running = runInProgress(value) && (value.code !== "waiting_account" || waiting);
        setPending(originalRun || expected); setProblem(!running);
        setMessage(interruptedAccountTransfer(value) ? "账号上传的本地交接未完成，请按原操作编号核对本地回执。" :
          !running ? detail || "未能核实操作完成状态，请读取本地回执。" :
          originalRun ? "已提交远端观察。原操作仍可按编号核对。" : value.code === "waiting_account" ? reasonText(value.code,target) : "已提交操作，正在等候对应的最终回执。");
      } else if (originalRun) {
        const observed = value.observation?.complete === true && value.code === value.observation.reason;
        setMessage(observed ? "已刷新远端观察。请按原操作编号核对本地回执。" : "观察未完成。" + reasonText(value.code,target));
        setProblem(!observed);
      } else {
        setPending(null,expected.id);
        setProblem(warning);
        setMessage(cleanupActions.has(kind) ? reasonText(value.code,target) + (value.inspectionCode ? "刷新远端观察失败，可稍后重新读取。" : "") : detail || stockShortfallText(value) || outcome(value).label + "。");
      }
      status.reload();
    }, e => {
      if (controller?.signal.aborted) {
        e.uncertain = true;
        e.message = "已请求取消本轮。请按原操作编号核对收尾结果，已发送的请求会保留原回执。";
      }
      if (!originalRun && !e.uncertain) setPending(null,expected.id);
      error(e,originalRun || expected,area);
    });
  }
  function stopReceiptRead() {
    // Only the original receipt GET is cancellable here. Observing a target
    // while an older operation is pending can itself change local evidence.
    if (!action.owns(receiptRead.current) || !action.stopWaiting()) return;
    setProblem(true);
    setMessage("已停止读取本地回执。原操作仍待核实，可按原编号再次读取。");
  }
  function verifyPending(original = pending) {
    if (original?.kind !== "run") { status.reload(); return; }
    const area = runFeedbackArea(original.action);
    if (area === "preview") focusPreview.current = true;
    setFeedbackArea(area);
    const id = original.id;
    const checking = {...original,canEnd:false};
    void action.perform(signal => {
      // An older empty page no longer authorizes ending the check if this
      // read is interrupted or finds a conflicting receipt.
      setPending(checking);
      setWaitingReceipt(null);
      setFeedbackRun({id}); setProblem(false); setMessage("正在核对原操作回执…");
      receiptRead.current = signal;
      return readInventoryReceipt(token,checking,signal);
    }, result => {
      const verified = matchesRun(result,checking) ? result : null;
      const {finished,detail,warning} = policyResult(verified);
      const submitted = recovery.waitEvidence?.get(target + "/" + id);
      if (submitted && (isAccountWaitEnd(verified?.code) || verified?.finishedAt && hasPendingAccountTransfer(submitted)) &&
          !sameAccountWait(submitted,verified)) {
        setProblem(true); setMessage("结束等待的回执与原账号任务或上传证据不符，请按原操作编号重新核对。");
      } else if (finished) {
        setPending(null,id); setFeedbackRun({id,receipt:verified});
        setMessage("已核对本次操作回执。" + (cleanupActions.has(verified.action) || isAccountWaitEnd(verified.code) ? reasonText(verified.code,target) : detail));
        setProblem(warning);
      } else if (verified) {
        const waiting = waitingAccountRun(verified,checking,allowLegacyWait);
        setFeedbackRun(waiting ? {id,receipt:verified} : {id});
        if (waiting) setWaitingReceipt({scope:operationScope,receipt:verified});
        const interrupted = verified.code === "interrupted_check_receipts";
        const running = runInProgress(verified) && (verified.code !== "waiting_account" || waiting);
        // A legacy deletion can have a confirmed counter but no completion
        // timestamp. Let the operator finish checking, never retry the write.
        const undated = verified.action === "delete-account" && verified.code === "delete_confirmed" && verified.finishedAt === undefined;
        const transfer = interruptedAccountTransfer(verified);
        const incompleteTransfer = interrupted && hasPendingAccountTransfer(verified) && !transfer;
        const unavailable = isLegacyWaitAction(checking.action) && (verified.code === "waiting_account" || transfer) && !waiting;
        setPending({...checking,canEnd:interrupted && !waiting && !incompleteTransfer || undated || unavailable}); setProblem(!running || unavailable);
        setMessage(unavailable ? "无法核实这是可单独结束的旧版等待，请核对原巡检记录。结束核对只会关闭本页提示。" :
          incompleteTransfer ? "账号上传的原发送结果或本地交接证据尚未核实。请稍后按原操作编号读取，勿重复发送。" :
          transfer ? "账号上传的本地交接未完成。结束本轮等待后，原上传结果和本地交接仍需核实，不会重新发送。" :
          undated ? "旧回执缺少完成时间。请核对原记录和远端账号，确认后可结束核对，勿重复删除。" :
          interrupted ? "运行中断。请在本次记录中核对逐项结果。" :
          running ? verified.code === "waiting_account" ? reasonText(verified.code,target) : "操作已受理，等待最终回执。" : detail || "未能核实操作完成状态，请读取本地回执。");
      } else {
        setPending({...checking,canEnd:result === null}); setProblem(true);
        setMessage(result ? "本地回执与原操作的编号或版本不符，结果待核实。" : "尚未找到原操作编号。可稍后再读本地回执，或选择“结束核对”。");
      }
      status.reload();
    }, e => error(e,checking,area));
  }
  const reviewOriginal = useMemo(() => {
    if (!Number.isSafeInteger(reviewRun?.reviewRequest) || reviewRun.reviewRequest < 1) return null;
    return pendingAccountWait(reviewRun,target,allowLegacyWait);
  }, [reviewRun,target,allowLegacyWait]);
  useEffect(() => {
    if (!active || !token || !reviewOriginal || pending?.kind === "policy" || action.isBusy() || executionBusy || unified?.saving) return;
    const consumed = recovery.reviewRequests ||= {};
    if ((consumed[target] || 0) >= reviewRun.reviewRequest) return;
    // Navigation asks for one original-ID read. Revisiting this page does not
    // repeat the request or replace the operation selected since that read.
    consumed[target] = reviewRun.reviewRequest;
    verifyPending(reviewOriginal);
  }, [active,token,reviewOriginal,reviewRun?.reviewRequest,pending?.kind,action.busy,executionBusy,unified?.saving,recovery,target]);
  async function finishWaiting(event) {
    if (!canFinishWaiting || action.isBusy() || execution.isBusy() || executions[target] || finishWaitingConfirmation.current) return;
    const trigger = event.currentTarget;
    const original = {...pending,canEnd:false};
    const ticket = {scope:operationScope};
    finishWaitingConfirmation.current = ticket;
    const transferWarning = transferWait ? "账号上传的本地交接仍待核实，结束等待不会重新发送。" : "";
    const accepted = await confirm(`结束 ${targetName(target)} 本轮补号等待（${original.id}）？${transferWarning}这会保留原回执与已使用名额，不会取消登录或上传，也不代表补号成功。仍有排队、运行或等待输入的账号任务时，服务端会拒绝结束。`,
      {title:"结束本轮补号等待", confirmLabel:"确认结束等待", danger:true});
    const current = finishWaitingConfirmation.current === ticket && waitingView.current === operationScope;
    if (finishWaitingConfirmation.current === ticket) finishWaitingConfirmation.current = null;
    if (!accepted || waitingView.current !== operationScope) return;
    if (!current || !trigger.isConnected || trigger.disabled || action.isBusy() || execution.isBusy() || executions[target]) {
      setWaitingReceipt(null); setFeedbackArea("run"); setProblem(true);
      setMessage("确认期间状态已变化，未提交结束等待。请重新核对原操作回执。");
      return;
    }
    // Consume the read permission before POST. A failed or unknown response
    // can only be recovered by a fresh original-ID GET, never an automatic POST.
    // Keep only the original child references in memory. Do not retain the
    // entire observation or put any account evidence in session storage.
    const {operationId,action:runAction,policyRevision,configRevision,at,code,accountAttempts,cleanupStage,replenishStage} = waitingRun;
    (recovery.waitEvidence ||= new Map()).set(target + "/" + original.id,
      {operationId,target,action:runAction,policyRevision,configRevision,at,code,accountAttempts,cleanupStage,replenishStage});
    setWaitingReceipt(null); setPending(original); setFeedbackArea("run"); setProblem(false);
    setMessage("正在核对并结束本轮补号等待…");
    const body = {operationId:original.id,policyRevision:original.policyRevision,configRevision:original.configRevision};
    if (isLegacyWaitAction(original.action)) body.expectedAction = original.action;
    void action.perform(() => inventoryRequest(token,path + "/finish-waiting",{method:"POST",body}), value => {
      if (waitingView.current !== operationScope) return;
      if (!matchesRun(value,original) || !isAccountWaitEnd(value.code) || !sameAccountWait(waitingRun,value)) {
        setPending(original); setProblem(true);
        setMessage("结束等待的结果尚未核实。请按原操作编号读取本地回执，勿重复提交。");
      } else {
        setPending(null,original.id); setFeedbackRun({id:original.id,receipt:value});
        setProblem(value.code === "account_wait_ended_review"); setMessage(reasonText(value.code,target));
      }
      status.reload();
    }, e => {
      if (waitingView.current !== operationScope) return;
      setPending(original); setProblem(true);
      setMessage((e.uncertain ? "结束等待的提交结果待核实。" : "本次未能结束补号等待。" + e.message) + "请按原操作编号重新读取本地回执。");
      status.reload();
    });
  }
  const feedbackRunId = pending?.kind === "run" ? pending.id : feedbackRun?.id;
  const recordLink = feedbackRunId && <button type="button" className="selection-text-button policy-record-link" disabled={action.busy}
    onClick={() => onViewRun(feedbackRunId)}>查看本次记录</button>;
  const finishedPreview = record?.action === "preview" && !pending && runFinished(record);
  const previewWarning = finishedPreview && previewVersionWarning(record,status.data,unified);
  const blocked = action.busy || executionBusy || unifiedBlocked || unified?.runtimeSaveBlocked || !fresh || !connection?.configured || configurationDirty || status.data?.running;
  const noConditions = policy?.enabled && !policy.countEnabled && !policy.quotaEnabled && !policy.advanceEnabled;
  const invalidPolicy = inventoryPolicyError(policy, target) || advancePolicyError(policy) || reviewPolicyError(policy);
  // A disabled master keeps both independent switches dormant. A memory-only
  // CPA connection can run the monitor but never authorizes inventory work.
  const needsConnection = !connection?.configured && unified?.draftEnabled !== false &&
    (policy?.enabled || policy?.cleanupEnabled || unified?.draftEnabled && !repairOnly);
  const canSave = (dirty || unified?.selectionDirty) && fresh && !conflict && !unifiedBlocked && !unified?.runtimeSaveBlocked && !action.busy && !executionBusy && !pending && !preservedRuns.length && !noConditions && !invalidPolicy && !needsConnection;
  const stoppingRead = action.busy && action.owns(receiptRead.current);
  const verifyButton = <button type="button" className="secondary-button" disabled={action.busy && !stoppingRead || (pending?.kind === "policy" && status.loading)}
    onClick={stoppingRead ? stopReceiptRead : () => verifyPending()}>
    <FileText size={15} aria-hidden="true"/>{stoppingRead ? "结束等待" : "核对本地回执"}</button>;
  const pendingReceipt = pending?.kind === "run" && <div className="policy-pending-id"><span>待核实操作编号</span><code>{pending.id}</code>
    <div className="inventory-actions"><CopyButton value={pending.id}/>{verifyButton}
      {waitingRun && <button type="button" className="secondary-button" disabled={!canFinishWaiting} onClick={finishWaiting}>结束本轮补号等待</button>}
      {pending.canEnd && <button type="button" className="selection-text-button" disabled={action.busy} onClick={() => {
        setPending(null,pending.id); setFeedbackRun({id:pending.id}); setProblem(false); setFeedbackArea(runFeedbackArea(pending.action));
        setMessage("已结束核对。需要时可在巡检记录中查询原编号 " + pending.id + "。");
      }}>结束核对</button>}
    </div></div>;
  const preservedReceipts = preservedRuns.length > 0 && <details className="policy-preserved-runs">
    <summary>其他待核实操作（{preservedRuns.length}）</summary>
    {preservedRuns.map(run => <div className="policy-pending-id" key={run.id}>
      <span>{actionNames[run.action]} · 原操作编号</span><code>{run.id}</code>
      <div className="inventory-actions"><CopyButton value={run.id}/>
        <button type="button" className="secondary-button" disabled={action.busy || executionBusy || pending?.kind === "policy" || unified?.saving}
          onClick={() => verifyPending(run)}>核对此操作回执</button>
      </div>
    </div>)}
  </details>;
  const stockLink = ["inventory_empty", "inventory_limited"].includes(record?.code) &&
    <button type="button" className="selection-text-button" onClick={onViewStock}>查看库存</button>;
  const groups = connection?.sub2apiUpload?.groupIds || [];
  const readFailed = status.error && !status.loading;
  const checkingPolicy = !unified && pending?.kind === "policy";
  const policyNotice = feedbackArea === "policy" && <Notice warning={problem || (checkingPolicy && !status.loading)}>
    {message || (checkingPolicy && (status.loading ? "正在读回策略，保存结果待核对。" :
      readFailed ? "策略回读失败，请重新核对本地回执。" : "当前保存版本与提交内容不符，请核对设置。"))}
  </Notice>;
  const connectionState = readFailed ? "读取失败" : unified?.readError ? "策略待核实" : connectionMismatch ? "连接待核实"
    : !fresh ? "正在读取…" : connection?.configured ? "连接已配置" : repairOnly ? "仅观察与账号修复" : "未配置";

  function actionButton(kind, Icon, style = "secondary-button") {
    const locked = blocked || (pending && (kind !== "observe" || pending.kind !== "run")) ||
      (preservedRuns.length > 0 && kind !== "observe") ||
      (kind === "cleanup" && !saved?.cleanupEnabled);
    const hint = kind === "execute" ? "按已保存策略补充。启用上传质量探测时可能消耗额度。"
      : kind === "observe" ? actionNames.observe : undefined;
    return <button type="button" className={style} title={hint} aria-controls={kind === "preview" ? "policy-preview-feedback" : undefined} disabled={!!locked} onClick={() => {
      if (locked || currentAction.current !== run) return;
      currentAction.current = null;
      run(kind);
    }}>
      <Icon size={15} aria-hidden="true"/>{actionNames[kind]}
    </button>;
  }

  const observing = status.data?.running || executionBusy || (action.busy && feedbackArea !== "policy");
  const automationState = !fresh ? "状态待更新" : observing ? "本目标操作运行中"
    : pauseMessage ? "新自动任务已暂停"
    : automaticTarget === null ? "自动巡检目标待核实" : automaticTarget && automaticTarget !== target ? "本目标自动巡检已暂停"
    : !connection?.configured ? "等待配置连接"
    : unified ? unified.appliedEnabled ? "本目标自动巡检已开启" : "自动巡检总开关已关闭"
    : saved?.enabled ? "自动补充已开启" : "自动补充已关闭";
  const automationTone = !fresh || pauseMessage || !connection?.configured || automaticTarget === null ? "attention" :
    (unified ? unified.appliedEnabled : saved?.enabled) && (!automaticTarget || automaticTarget === target) ? "enabled" : "off";
  const operationBlock = unified?.readError || unified?.uncertain ? "请先重新读取并核实监控状态。"
    : readFailed ? "请重新读取本地状态，核对后再操作。"
    : !fresh ? "正在更新本地状态，读取完成后可操作。" : connectionMismatch ? "连接变更待核实，仍可核对原操作回执。" : !connection?.configured
    ? repairOnly ? "仅内存连接支持巡检观察与账号修复。补充和清理需要持久保存 CPA 连接。" : connection?.issue ? reasonText(connection.issue) : "先在服务配置中保存目标地址与管理密钥。"
    : configurationDirty ? "有未保存的修改。保存或放弃草稿后，即可执行远端操作。"
    : pending || preservedRuns.length ? "有待核实的操作，请先核对原始回执。"
    : unified?.runtimeSaveBlocked ? "自动巡检尚未结案，请查看巡检状态。"
    : observing ? "本目标已有操作运行或等待核实，请先查看当前执行状态。" : "";
  const editorState = unified?.readError || readFailed ? "当前设置待核实"
    : unified?.uncertain ? "操作结果待核实"
    : unified?.conflict || unified?.targetConflict ? "策略已变更，请核对草稿"
    : unified?.repairRequired ? "需要核实已保存的策略"
    : unified && unified.appliedTarget !== target ? "保存后切换至 " + targetName(target)
    : configurationDirty ? "有未保存的修改"
    : unified?.migrationRequired ? "" : "与已保存策略一致";
  const upgradeHint = unified?.migrationRequired && !unified?.readError && !unified?.uncertain && !readFailed;
  const previewFeedback = <section id="policy-preview-feedback" className="policy-preview-panel" aria-label="补充计划预览" ref={previewPanel} tabIndex={-1}
    hidden={!(feedbackArea === "preview" && message || pending?.action === "preview")}>
    <h4>补充计划预览</h4>
    {feedbackArea === "preview" && (finishedPreview && !previewWarning
      ? <PreviewResult run={record}>{stockLink}{recordLink}</PreviewResult>
      : message && <Notice warning={problem}>{previewWarning || message}{recordLink}</Notice>)}
    {pending?.action === "preview" && pendingReceipt}
  </section>;

  const manualOperations = <section className="policy-operations" aria-label="手动操作">
    <div className="policy-operation-row">
      <div>
        <h2>手动补充</h2>
        <p>{unified ? "按已保存策略执行，巡检目标和总开关保持不变。启用质量探测时可能消耗额度。" : "按已保存的阈值、冷却和上限执行。启用质量探测时可能消耗额度。"}</p>
      </div>
      <div className="policy-op-buttons">
        {unified && actionButton("preview", FileText)}
        {actionButton("execute", Send, "primary-button")}
        {executionBusy && <button type="button" className="secondary-button" disabled={cancelling}
          onClick={() => {
            const running = executions[target];
            if (!running || running.cancelRequested) return;
            running.cancelRequested = true; setCancelRequested(true);
            setFeedbackArea("run"); setProblem(true);
            setMessage("已请求取消本轮。请按原操作编号核对收尾结果，已发送的请求会保留原回执。");
            running.controller.abort();
          }}>
          {cancelling ? "正在取消并收尾…" : "取消本轮执行"}
        </button>}
      </div>
    </div>
    <Notice>{operationBlock}</Notice>
    {unified && previewFeedback}
    {recoverableWait && <button type="button" className="secondary-button" disabled={action.busy || executionBusy || unified?.saving}
      onClick={() => verifyPending(recoverableWait)}>核对未完成补号</button>}
    {feedbackArea === "run" && message && <Notice warning={problem}>{message}{stockLink}{recordLink}</Notice>}
    {!cleanupActions.has(pending?.action) && pending?.action !== "preview" && pendingReceipt}
    {preservedReceipts}
  </section>;

  return (
    <div className="policy-command inventory-policy-card" data-target={target}>
      <div className="policy-context">
        {runtime}
        <div className="policy-sheet">
          <header className="policy-target-bar" aria-label="目标连接">
            <div className="policy-target-line">
              <h2>{unified ? targetName(target) : "补充策略"}</h2>
              {!unified && <label className="policy-target-picker"><span className="sr-only">管理目标</span>
                <select ref={targetSelectRef} value={target} disabled={action.busy || !canSelectTarget} aria-label="管理目标" aria-describedby="policy-target-hint"
                  onChange={event => { if (!action.isBusy() && canSelectTarget) onBrowseTarget(event.target.value); }}>
                  <option value="cpa">CPA</option><option value="sub2api">Sub2API</option>
                </select>
              </label>}
            </div>
            <div className="policy-connection inventory-connection">
              <span className="policy-connection-status" data-configured={connectionVerified && !!connection?.configured}>{connectionState}</span>
              {connection?.baseUrl && <bdi className="policy-target-url" dir="ltr">{connection.baseUrl}</bdi>}
              <span className="policy-target-scope">{target === "cpa" ? "实例内 Codex OAuth" :
                <span aria-label="服务配置号池">{!connectionVerified ? "号池待核实" : !connection?.configured ? "待配置号池" : groups.length ? "号池 " + groups.map(id => "#" + id).join("、") : "未分组 OAuth"}</span>}</span>
            </div>
            <div className="policy-target-actions">
              <button type="button" className="secondary-button" aria-label="服务配置" title="服务配置" disabled={action.busy} onClick={() => onConfigure(target)}><Settings2 size={14} aria-hidden="true"/><span>服务配置</span></button>
              <button type="button" className="icon-button" title="读取本地状态" aria-label="读取本地状态" onClick={status.reload} disabled={status.loading}><RefreshCw size={15} aria-hidden="true"/></button>
            </div>
          </header>
          {unified ? otherPending?.kind === "run" && <p id="policy-target-hint" className="policy-target-hint">
            <button type="button" className="selection-text-button" disabled={action.busy || unified?.saving} onClick={() => onViewRun(otherPending.id,otherTarget)}>查看 {targetName(otherTarget)} 待核实回执</button>
          </p> : <p id="policy-target-hint" className="policy-target-hint">{automaticTarget === null || !canSelectTarget ? "当前查看 " + targetName(target) + " 策略，自动巡检目标尚未读回。" : automaticTarget
            ? "当前自动巡检目标为 " + targetName(automaticTarget) + "。切换查看不会更改自动巡检目标。"
            : "尚未指定自动巡检目标，当前沿用各目标已启用的策略。切换查看不会更改自动巡检目标。"}
            {automaticTarget !== null && automaticTarget !== target && <button type="button" className="selection-text-button" disabled={!canApplyTarget}
              onClick={confirmTarget}>将 {targetName(target)} 设为自动巡检目标</button>}
            {otherDraft && <span className="policy-draft-badge">已保留 {targetName(otherTarget)} 草稿</span>}
            {otherPending?.kind === "run" && <button type="button" className="selection-text-button" disabled={action.busy}
              onClick={() => onViewRun(otherPending.id,otherTarget)}>查看 {targetName(otherTarget)} 待核实回执</button>}
          </p>}
          <Notice warning>{status.error && (status.error + (saved ? " 当前显示上次读取的策略和观察。" : ""))}</Notice>
          {!unified && <Notice warning>{pauseMessage}</Notice>}
          {!saved && !status.error && !unified?.readError && <p className="policy-loading" role="status">正在读取目标策略与本地观察…</p>}
          {!saved && <>
            {pendingReceipt}
            {preservedReceipts}
            <Notice warning={problem}>{message && <>{message}{recordLink}</>}</Notice>
          </>}
          {saved && unified && <section className="policy-current-section" aria-label="当前执行状态">
            <div className="policy-snapshot-title"><h3>{unified.readError || unified.uncertain ? "上次读取的策略" : "已保存的策略"}</h3><span>版本 {saved.revision}</span></div>
            <div className="policy-current-heading">
              <dl className="policy-current-details">
                <div className="policy-saved-rule"><dt>自动补充</dt><dd data-enabled={saved.enabled}>{saved.enabled ? "开启" : "关闭"}</dd></div>
                <div className="policy-saved-rule"><dt>远端清理</dt><dd data-enabled={saved.cleanupEnabled}>{saved.cleanupEnabled ? "开启" : "关闭"}</dd></div>
                {!fresh && <div><dt>本地状态</dt><dd>状态待更新</dd></div>}
                {fresh && observing && !status.data?.activeInspection && !status.data?.scheduleRecoveryOperationId &&
                  <div aria-label="当前操作进度"><dt>当前操作</dt><dd>本目标操作运行中</dd></div>}
                {fresh && (status.data?.activeInspection || status.data?.scheduleRecoveryOperationId) &&
                  <InspectionProgress status={status.data} onViewRun={onViewRun}/>}
              </dl>
            </div>
          </section>}
          {saved && !unified && <section className="policy-saved-section" aria-label="已保存的补充策略">
            <div className="policy-saved-heading">
              <div className="policy-saved-title">
                <h3>{targetName(target)} 的策略设置</h3>
                <span className="policy-automation-state" data-tone={automationTone}>{automationState}</span>
              </div>
              <div className="policy-edit-actions">
                {dirty && <span className="policy-draft-badge" role="status">有未保存的修改</span>}
                {actionButton("preview", FileText)}
                <button type="button" className="secondary-button" aria-expanded={editing} aria-controls="policy-editor-section" onClick={() => setEditing(v => !v)}>
                  <SlidersHorizontal size={14} aria-hidden="true"/>{editing ? "收起编辑" : "编辑策略"}
                </button>
              </div>
            </div>
            {previewFeedback}
            <div className="policy-saved-grid">
              <section className="policy-saved-group">
                <h4>补充触发条件</h4>
                <dl className="policy-rule-list">
                  <SavedRule title={target === "sub2api" ? "可用 OAuth 账号数" : "正常凭证数量"} value={saved.targetCount} unit="条" enabled={saved.countEnabled}/>
                  <SavedRule title="合计剩余额度" value={saved.thresholdPercent} unit="%" enabled={saved.quotaEnabled}/>
                  <SavedAdvanceRule policy={saved}/>
                </dl>
                {saved.quotaEnabled && noQuotaReadings
                  ? <p className="policy-condition-note">当前账号接口未提供额度，单凭额度条件无法触发补充。</p>
                  : saved.countEnabled && saved.quotaEnabled && <p className="policy-condition-note">满足其中一项即触发补充。</p>}
                {saved.advanceEnabled && <p className="policy-condition-note">按目标数量 × 比例向下取整。同批账号已标记后不重复触发；数量与额度条件独立执行。</p>}
                {!saved.countEnabled && !saved.quotaEnabled && !saved.advanceEnabled && <p className="policy-condition-note">当前未启用补充条件。</p>}
              </section>
              <section className="policy-saved-group">
                <h4>巡检与上限</h4>
                <dl className="policy-saved-details">
                  <div><dt>巡检间隔</dt><dd>{saved.intervalMinutes} 分钟</dd></div>
                  {fresh && (status.data.activeInspection || status.data.scheduleRecoveryOperationId || showCountdown) &&
                    <InspectionProgress status={status.data} onViewRun={onViewRun}/>}
                  <div><dt>两轮补充间隔</dt><dd>{saved.cooldownMinutes === 0 ? "无冷却" : saved.cooldownMinutes + " 分钟"}</dd></div>
                  <div><dt>上传前复核</dt><dd>{reviewSettingText(saved.preUploadReview)}</dd></div>
                  <div><dt>单轮补充上限</dt><dd>{saved.roundLimit} 条</dd></div>
                  <div><dt>远端记录总量上限</dt><dd>{numberFmt.format(saved.totalLimit)} 条</dd></div>
                </dl>
              </section>
              <section className="policy-saved-group">
                <h4>统计与维护</h4>
                <dl className="policy-saved-details">
                  <div><dt>统计来源</dt><dd>{sourceScopes[saved.sourceScope || "all"]}</dd></div>
                  <div><dt>库存授权刷新</dt><dd>{saved.refreshEnabled ? "允许" : "关闭"}</dd></div>
                  <div><dt>自动清理</dt><dd>{saved.cleanupEnabled ? "已开启" : "关闭"}</dd></div>
                  {target === "cpa" && <div><dt>CPA 清理条件</dt><dd>{cpaCleanupModeText(saved.cpaCleanupMode)}</dd></div>}
                  <div><dt>策略版本</dt><dd>{saved.revision}</dd></div>
                </dl>
              </section>
            </div>
            {!editing && policyNotice}
          </section>}
        </div>
        {saved && unified && manualOperations}
      </div>
      {saved && <>
        <section id="policy-editor-section" className="policy-editor-section" data-target={target} data-fresh={fresh} hidden={!unified && !editing} aria-label={unified ? "统一监控策略" : "补充规则"}>
          <div className={unified ? "sr-only" : "policy-section-heading"}><h2 ref={editorHeading} tabIndex={-1}>{unified ? "策略配置" : "编辑补充规则"}</h2>{!unified && <span>{targetName(target)} · 基于版本 {policy.revision}</span>}</div>
          <form onSubmit={save} className="policy-editor-form">
            <PolicyFields target={target} policy={policy} noQuotaReadings={noQuotaReadings} automation={unified?.controls}
              disabled={!fresh || action.busy || !!pending || unifiedBlocked || unified?.loading} onChange={edit}/>
            <Notice warning>{policyChanged && !checkingPolicy && "已保存策略发生变化。草稿已保留，请放弃草稿后读取最新版本。"}</Notice>
            <Notice warning>{connectionMismatch && "监控与目标连接的读取结果不一致。请重新读取状态，核实连接后再保存或执行。"}</Notice>
            <Notice warning>{connectionChanged && !connectionMismatch && status.fresh && connection && !policyChanged && !checkingPolicy && <>
              编辑期间服务连接已变更。草稿已保留，请核对当前目标和连接。确认只更新本页草稿。
              <button type="button" className="selection-text-button" disabled={!fresh || action.busy || !!pending || typeof connection?.revision !== "string"}
                onClick={() => unified?.acknowledgeConnection ? unified.acknowledgeConnection(connection.revision)
                  : setDraft(current => current && {...current,editorConnection:connection.revision})}>已核对当前连接</button>
            </>}</Notice>
            <Notice warning>{connectionVerified && needsConnection && "请先在服务配置中保存目标地址和管理密钥。"}</Notice>
            <Notice warning>{noConditions && "请至少启用一个补充条件。"}</Notice>
            <Notice warning>{invalidPolicy}</Notice>
            {executionBusy && <Notice>本轮按策略执行中。可先编辑草稿；取消本轮并核对原回执后可保存新策略。</Notice>}
            {unified?.runtimeSaveBlocked && <Notice>自动巡检尚未完成或仍待核实。可以编辑草稿，完成核对后再保存并应用。</Notice>}
            {policyNotice}
            {checkingPolicy && <div className="inventory-actions">{verifyButton}
              {status.fresh && !matchesPolicy(saved,pending.body) && <button type="button" className="secondary-button" disabled={action.busy}
                onClick={() => {
                  setPending(null); setDraft(null); setProblem(false); setMessage("已采用服务端当前保存的策略版本，请核对设置。");
                }}>采用当前保存版本 {saved?.revision}</button>}
            </div>}
            <div className="policy-editor-footer">
              <span className={configurationDirty || unified && unified.appliedTarget !== target ? "is-dirty" : ""}>
                {editorState}{upgradeHint && (editorState ? " · " : "")}{upgradeHint && "首次保存将升级策略格式"}
              </span>
              <div className="inventory-actions">{(configurationDirty || unified?.targetConflict) && !pending && <button type="button" className="secondary-button" disabled={action.busy || unified?.saving || unified?.loading || unified?.uncertain}
                onClick={() => { if (unified?.discardCurrent) unified.discardCurrent(); else setDraft(null); setMessage(""); }}>放弃草稿</button>}
                <button className="primary-button" disabled={!canSave}><Check size={15} aria-hidden="true"/>{unified ? unified.applying ? "正在保存并应用…" : "保存并应用" : "保存策略"}</button>
              </div>
            </div>
          </form>
        </section>

        <div className="policy-workspace">
          <Observation policy={saved} fresh={fresh} observation={status.data?.observation} target={target} configured={Boolean(connection?.configured)}
            refreshButton={actionButton("observe", RefreshCw)}/>
          {!unified && manualOperations}
          <details className="policy-cleanup-section" aria-label="远端清理" open={feedbackArea === "removal" || saved.cleanupEnabled}>
            <summary><span>远端清理</span><small>{saved.cleanupEnabled ? "自动清理已开启" : "自动清理已关闭"}</small><ChevronDown size={15} aria-hidden="true"/></summary>
            <div className="policy-operation-row">
              <div><p>{target === "sub2api"
                ? "手动执行清理会按已保存的号池和来源范围删除确认出现 HTTP 401、402、403 或 429 的账号。429 仅清理已确认账号额度耗尽的记录，保留普通限流。手动清理不等待自动重登。"
                : saved.cpaCleanupMode === "upstream_status"
                  ? "仅处理本库存上传且绑定一致的 CPA 文件。巡检和删除前复查须确认同一代凭证返回相同的上游 HTTP 401、402、403 或 429。429 还须两次确认账号额度耗尽，临时限流不删除。"
                  : "仅处理本库存上传且绑定一致的 CPA 文件。当前上游须返回 401，且 CPA 须在最近 10 分钟内确认该代凭证续期永久失败。"}</p>
                {target === "sub2api" && <p>无需逐条选择。管理密钥须有 accounts.delete 权限；删除影响该账号所属的所有号池，本地材料保留。</p>}
                {target === "cpa" && <p>预览只读取目标状态。开启自动清理后可执行删除，本地库存材料保留。</p>}
                <p>清理单独启停，与补充共用巡检间隔，每轮最多 {saved.cleanupLimit} 条。</p></div>
              <div className="policy-op-buttons">{actionButton("cleanup-preview", FileText)}{actionButton("cleanup", Trash2, "secondary-button policy-cleanup-btn")}</div>
            </div>
            {feedbackArea === "removal" && message && <Notice warning={problem}>{message}{recordLink}</Notice>}
            {feedbackArea === "removal" && record?.action === "cleanup-preview" && <Notice>{cleanupPreview(record).title}。本次预览未执行删除。</Notice>}
            {feedbackArea === "removal" && record?.cleanupResults?.length > 0 && runFinished(record) && <CleanupResults run={record}/>}
            {cleanupActions.has(pending?.action) && pendingReceipt}
            {/* Remount on a new observation or scope, even when every visible account field is unchanged. */}
            {target === "sub2api" && <Sub2AccountRemoval key={JSON.stringify([connection?.revision,connection?.baseUrl,groups,
              saved.revision,saved.sourceScope,status.data?.observation?.sourceScope,status.data?.observation?.at])}
              observation={status.data?.observation} address={connection?.baseUrl} disabled={blocked || !!pending}
              onInvalidated={() => {
                setFeedbackArea("removal"); setFeedbackRun(null); setProblem(true);
                setMessage("确认期间状态已变化，未提交删除。请重新核对并选择账号。");
              }}
              onRemove={(remoteId,observedAt) => run("delete-account",{remoteId,observedAt})}/>}
          </details>
          <div className="policy-help"><QuotaFormula/><PolicyGuide target={target}/></div>
        </div>
      </>}
    </div>
  );
}
