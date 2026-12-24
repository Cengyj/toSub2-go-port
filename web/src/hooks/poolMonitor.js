import { useEffect, useRef, useState } from "react";
import { ACCOUNT_PLAN_OPTIONS, apiFetch, normalizeExcludedPlanTypes } from "../lib/console.js";
import { inventoryTime } from "../lib/inventory.js";
import { fields as inventoryFields, matchesPolicy, policyBody, validUnifiedInventoryPolicy } from "../lib/inventoryPolicy.js";
import { createPollingTask } from "../lib/polling.js";
import { monitorPauseMessage, validMonitorSelection } from "../lib/monitorSafety.js";
import { canResolvePipeline, closedPipelineWaiting, closedWaitingNote, pipelineReasonText, validPipelineID, validResolutionTime } from "../lib/poolPipeline.js";
import { assertSettingsReceipt, settingsFailure } from "../lib/settingsOutcome.js";

const targets = ["sub2api", "cpa"];
const busyCodes = ["busy", "monitor_busy", "pipeline_busy"];
const refusalCodes = [...busyCodes, "conflict", "policy_invalid", "connection_unavailable", "save_failed", "save_unknown", "resolution_unconfirmed"];
const validVersion = value => Number.isSafeInteger(value) && value >= 0;
const samePolicy = (left, right) => JSON.stringify(left) === JSON.stringify(right);
const sameInventoryRules = (left, right) => samePolicy(left,{...right,configRevision:left.configRevision});
const offline = () => globalThis.navigator?.onLine === false;
function policyDraft(status, target) {
  const policy = status?.automationPolicies[target];
  return {target, enabled:status?.enabled ?? false, autoReloginEnabled:policy?.autoReloginEnabled ?? false,
    excludedPlanTypes:policy?.excludedPlanTypes ?? [], cooldownMinutes:String(policy?.cooldownMinutes ?? 5)};
}
const states = ["idle", "queued", "running", "waiting_input", "finalizing", "settled", "attention"];
const phases = ["", "observe", "repair", "maintain", "settled"];

function readSafety({safety:value, version, inventoryTarget, inventoryTargetRevision, target:appliedTarget}) {
  if (value === undefined) return null;
  const selection = value?.inventory?.selection;
  // A legacy installation can start with one effective inventory target and
  // no independent selection file. Unified storage permits that initial epoch
  // when it agrees with the selection in the same authoritative document.
  const initialSelection = version >= 2 && inventoryTargetRevision === 0 && selection?.revision === 0 &&
    targets.includes(inventoryTarget) && inventoryTarget === selection.target && (version !== 3 || appliedTarget === inventoryTarget);
  const invalid = {warning:"自动任务状态无法核实，请重新读取。", targets:{}, saveBlocked:true};
  const warning = monitorPauseMessage(value?.reason);
  if (!value || warning === null || value.saveBlocked !== undefined && typeof value.saveBlocked !== "boolean" ||
    selection != null && !initialSelection && !validMonitorSelection(selection)) return invalid;
  const result = {warning:value.saveBlocked ? "本地监控配置已变化或无法核实。为防止覆盖，已阻止保存和新的自动任务。" : warning,
    targets:{}, saveBlocked:value.saveBlocked === true, selection:selection && {target:selection.target, revision:selection.revision}};
  for (const target of targets) {
    const policy = value.inventory?.targets?.[target];
    if (!policy || typeof policy.busy !== "boolean" || typeof policy.readable !== "boolean") return invalid;
    const {enabled, cleanupEnabled, refreshEnabled, intervalMinutes, revision, busy, readable, saved} = policy;
    if (readable && (![enabled,cleanupEnabled,refreshEnabled,saved].every(item => typeof item === "boolean") ||
      !saved && (revision !== 0 || enabled || cleanupEnabled || refreshEnabled) || !validVersion(revision) ||
      !Number.isInteger(intervalMinutes) || intervalMinutes < 1 || intervalMinutes > 10080)) return invalid;
    result.targets[target] = readable ? {readable,busy,enabled,cleanupEnabled,refreshEnabled,intervalMinutes,revision,saved} : {readable,busy};
  }
  return result;
}

function readAutomation(value) {
  if (!value || typeof value.autoReloginEnabled !== "boolean" || typeof value.reloginFirst !== "boolean" ||
    !Number.isInteger(value.cooldownMinutes) || value.cooldownMinutes < 0 || value.cooldownMinutes > 1440 ||
    !Array.isArray(value.excludedPlanTypes) || value.excludedPlanTypes.some(plan => !ACCOUNT_PLAN_OPTIONS.some(option => option.value === plan))) {
    throw new Error("自动重登策略响应不完整，请重新读取核实。");
  }
  return {autoReloginEnabled:value.autoReloginEnabled, reloginFirst:value.reloginFirst,
    excludedPlanTypes:normalizeExcludedPlanTypes(value.excludedPlanTypes), cooldownMinutes:value.cooldownMinutes};
}

function readInventory(value, target) {
  if (!validUnifiedInventoryPolicy(value,target)) throw new Error("目标补充策略不完整或无效，请重新读取核实。");
  // Whitelist the same fields in both directions. Go omits an empty
  // configRevision on an unconfigured target, including in the save receipt.
  return policyBody(target,value,value.configRevision ?? "");
}

// Numeric controls return text. Compare against the complete, validated
// original before policyBody can turn a blank into zero or fill defaults.
function sameInput(input, value) {
  return input === value || typeof value === "number" && typeof input === "string" && /^\d+$/.test(input) && Number(input) === value;
}
function restoredInventory(draft, original, latest) {
  if (!original || original !== latest && !samePolicy(original,latest) ||
    draft.editorConnection !== undefined && draft.editorConnection !== original.configRevision) return false;
  return Object.entries(original).every(([key,value]) => {
    if (key === "preUploadReview") return Object.entries(value).every(([field,expected]) => sameInput(draft[key]?.[field],expected));
    return Object.hasOwn(inventoryFields,key) ? sameInput(draft[key],value) : draft[key] === value;
  });
}

function readPipeline(value) {
  if (value == null) return null;
  if (typeof value !== "object" || ![value.available, value.active, value.saveBlocked].every(v => typeof v === "boolean") ||
    value.needsReview !== undefined && typeof value.needsReview !== "boolean" ||
    !states.includes(value.state) || !phases.includes(value.phase || "") || value.target && !targets.includes(value.target) ||
    value.children != null && !Array.isArray(value.children)) throw new Error("自动巡检运行阶段无法核实，请重新读取。");
  if (!validVersion(value.revision)) throw new Error("自动巡检结案版本无法核实，请重新读取。");
  // Finalization and explicit resolution also use the live "settled" phase.
  // Only the settled state asserts durable completion of every child.
  const settled = value.state === "settled";
  const requiresBlock = ["queued","running","waiting_input","finalizing"].includes(value.state) ||
    value.available && value.state === "attention" && !value.resolvedAt || value.reason === "recovery_unconfirmed";
  if (settled && (value.phase !== "settled" || value.needsReview || value.resolvedAt) ||
    requiresBlock && !value.saveBlocked) {
    throw new Error("自动巡检阶段与结案状态不一致，请重新读取。");
  }
  const result = {available:value.available, active:value.active, saveBlocked:!value.available || value.saveBlocked, revision:value.revision, phase:value.phase || "",
    state:value.state, needsReview:value.needsReview === true, children:[]};
  for (const key of ["cycleId", "target", "startedAt", "finishedAt", "resolvedAt", "nextInspectionAt", "repairCapability", "maintenanceOperationId", "maintenanceCode", "reason"]) {
    if (value[key] != null && typeof value[key] !== "string") throw new Error("自动巡检运行信息无法核实，请重新读取。");
    result[key] = value[key] || "";
  }
  if (result.resolvedAt && !validResolutionTime(value,inventoryTime)) throw new Error("本轮结束等待的时间无法核实，请重新读取。");
  if (value.closedWaiting === true) result.closedWaiting = true;
  if (value.repairSummary != null) {
    const counts = {};
    for (const key of ["checked", "started", "missing", "excludedPlan", "busy", "cooldown", "ineligible", "failed"]) {
      if (!validVersion(value.repairSummary[key])) throw new Error("自动重登筛选统计无法核实，请重新读取。");
      counts[key] = value.repairSummary[key];
    }
    result.repairSummary = counts;
  }
  for (const child of value.children || []) {
    if (!child || !states.includes(child.state) || ![child.settled, child.persistenceConfirmed].every(v => typeof v === "boolean") ||
      child.needsReview !== undefined && typeof child.needsReview !== "boolean" ||
      settled && (child.needsReview || child.state !== "settled" || !child.settled || !child.persistenceConfirmed)) {
      throw new Error("自动重登结案状态无法核实，请重新读取。");
    }
    const entry = {state:child.state, settled:child.settled, persistenceConfirmed:child.persistenceConfirmed, needsReview:child.needsReview === true};
    if (child.loginFailed === true) entry.loginFailed = true;
    if (child.syncFailed === true) entry.syncFailed = true;
    for (const key of ["childId", "jobId", "purpose", "code"]) entry[key] = typeof child[key] === "string" ? child[key] : "";
    result.children.push(entry);
  }
  return result;
}

// Policy edits, connection changes and completed cycles advance different
// revisions. A manual check must describe the exact view the user saw.
function checkSnapshot(status) {
  if (status?.version !== 3 || !status.pipeline?.available || !status.enabled || !status.configured) return null;
  const {target, revision} = status;
  const configRevision = status.inventoryPolicies[target].configRevision;
  if (!configRevision && (!status.targets[target].repairOnly || !validVersion(status.cpaRevision))) return null;
  return {revision,target,configRevision,pipelineRevision:status.pipeline.revision,
    ...(!configRevision ? {cpaRevision:status.cpaRevision} : {})};
}

function sameCheckRules(status, previous, target) {
  return status === previous || samePolicy(status.automationPolicies[target],previous.automationPolicies[target]) &&
    samePolicy(status.inventoryPolicies[target],previous.inventoryPolicies[target]);
}

function checkAccepted(status, submitted, previous) {
  const current = checkSnapshot(status);
  const {pipeline} = status;
  return current && !status.uncertain && !status.safety?.saveBlocked && pipeline.state !== "idle" && pipeline.phase &&
    validPipelineID(pipeline.cycleId) && pipeline.cycleId !== previous.pipeline.cycleId && pipeline.target === submitted.target &&
    current.pipelineRevision > submitted.pipelineRevision &&
    sameCheckRules(status,previous,submitted.target) &&
    samePolicy(current,{...submitted,pipelineRevision:current.pipelineRevision});
}

function targetSnapshot(data, target) {
  const value = data.targets[target];
  // A memory-only CPA key allows observation and repair. It has a CPA
  // settings revision, but no connection revision for inventory writes.
  const result = {configured:value.configured,
    repairOnly:target === "cpa" && value.configured && !data.inventoryPolicies.cpa.configRevision};
  if (typeof value?.repairCapability === "string") result.repairCapability = value.repairCapability;
  if (typeof value?.running !== "boolean" || typeof value.hasError !== "boolean") return result;
  const {lastCheckAt, lastResult, running, hasError} = value;
  if (lastCheckAt != null && (typeof lastCheckAt !== "string" || !Number.isFinite(Date.parse(lastCheckAt)))) return result;
  const counts = {};
  const keys = target === "cpa" ? ["checked", "started", "excludedPlan", "busy", "cooldown", "ineligible", "missing", "failed"] :
    ["checked", "ineligible", "outsideGroups", "autoUploadPaused"];
  if (lastResult != null) {
    for (const key of keys) {
      if (!validVersion(lastResult[key])) return result;
      counts[key] = lastResult[key];
    }
  }
  return {...result, running, lastCheckAt:lastCheckAt || "", lastResult:lastResult ? counts : null, lastError:hasError ? "上次巡检需核实" : ""};
}

export function validatePoolMonitor(data, {submission = false} = {}) {
  if (!data || data.editorVersion !== 3) throw new Error("当前服务尚未提供统一号池策略，请升级服务后重新读取。");
  // A status read can legitimately report an unconfirmed policy on disk.
  // Ending a wait has its own outcome and does not repair that policy.
  const {ok, error, outcome, code} = data;
  if (refusalCodes.includes(code)) throw new Error("监控回执未确认，请重新读取核对。");
  assertSettingsReceipt(submission ? data : {ok,error,code,outcome:outcome === "waiting_ended" ? undefined : outcome});
  const target = data.target;
  if (!["enabled", "configured", "running"].every(key => typeof data[key] === "boolean") || !targets.includes(target) ||
    data.cpaRevision !== undefined && !validVersion(data.cpaRevision) || data.uncertain !== undefined && typeof data.uncertain !== "boolean" ||
    !validVersion(data.revision) || ![1,2,3].includes(data.version) || targets.some(value => typeof data.targets?.[value]?.configured !== "boolean")) {
    throw new Error("监控状态响应不完整，请重新读取核实。");
  }
  // The legacy runtime can use a different connection from its projected
  // v3 editor. After migration the applied target has a single authority.
  if (data.version === 3 && data.configured !== data.targets[target].configured) {
    throw new Error("巡检连接与已应用目标的状态不一致，请重新读取核实。");
  }
  const automationPolicies = {}, inventoryPolicies = {}, repairCapabilities = {};
  for (const name of targets) {
    automationPolicies[name] = readAutomation(data.automationPolicies?.[name]);
    inventoryPolicies[name] = readInventory(data.inventoryPolicies?.[name], name);
    const capability = data.repairCapabilities?.[name];
    if (capability != null) {
      if (typeof capability.supported !== "boolean" || typeof capability.code !== "string") throw new Error("自动重登服务能力无法核实。");
      repairCapabilities[name] = {supported:capability.supported,code:capability.code,
        reason:typeof capability.reason === "string" ? capability.reason : ""};
    }
  }
  const pipeline = readPipeline(data.pipeline);
  // An idle configuration fault can be repaired by saving a policy. Only
  // unreadable journal state or an open cycle blocks that repair.
  const configurationError = (typeof data.configurationError === "string" && data.configurationError) ||
    (pipeline?.reason === "configuration_unconfirmed" ? pipelineReasonText(pipeline.reason) : "");
  // Only public configuration enters drafts; integration keys and legacy file
  // archives never enter browser state or a later save body.
  return {target, version:data.version, editorVersion:3, unified:true, migrationRequired:data.version !== 3,
    enabled:data.enabled, configured:data.configured, running:data.running, revision:data.revision,
    automationPolicies, inventoryPolicies, repairCapabilities, uncertain:data.uncertain === true,
    targets:Object.fromEntries(targets.map(value => [value,targetSnapshot(data,value)])), safety:readSafety(data),
    pipeline, repairCapability:typeof data.repairCapability === "string" ? data.repairCapability : "",
    cpaRevision:data.cpaRevision,
    lastCheckAt:typeof data.lastCheckAt === "string" ? data.lastCheckAt : "", nextCheckAt:typeof data.nextCheckAt === "string" ? data.nextCheckAt : "",
    lastError:typeof data.lastError === "string" ? data.lastError : "", configurationError,
    credentialPersistence:data.credentialPersistence, groupIds:Array.isArray(data.groupIds) ? data.groupIds.map(String) : []};
}

export function usePoolMonitor({token, enabled, active}) {
  const identity = useRef(null), mounted = useRef(true);
  if (!identity.current || identity.current.token !== token) identity.current = {token, status:null, saved:null, target:null,
    drafts:{}, inventoryDrafts:{}, draftBases:{}, targetConflicts:{}, busy:false, writing:false, inventoryBusy:false,
    uncertain:false, conflict:false, generation:0, scope:0, edit:0};
  const session = identity.current;
  const [, setView] = useState({});
  const view = session.view || {};
  const target = session.target || session.saved?.target || "sub2api";
  const {scope, edit, saved:displayed} = session;
  const alive = () => mounted.current && identity.current === session;
  const currentScope = () => alive() && session.scope === scope && currentTarget() === target;
  const currentTarget = () => session.target || session.saved?.target || "sub2api";
  const automationDirty = name => Boolean(session.drafts[name] && !samePolicy(session.drafts[name], policyDraft(session.saved,name)));
  const configurationDirty = name => automationDirty(name) || Boolean(session.inventoryDrafts[name]);
  const selectionDirty = name => Boolean(session.saved && (name !== session.saved.target || automationDirty(name)));
  const activeDirty = () => selectionDirty(currentTarget()) || Boolean(session.inventoryDrafts[currentTarget()] || session.targetConflicts[currentTarget()]);
  const dirty = () => Boolean(session.saved && currentTarget() !== session.saved.target || targets.some(configurationDirty) || Object.values(session.targetConflicts).some(Boolean));
  const conflict = name => session.conflict || Boolean(session.targetConflicts[name]);
  const unverified = () => session.uncertain || session.view?.readError || offline();
  const path = "/api/pool-monitor";
  function publish(values = {}) {
    session.view = {...session.view,...values};
    if (alive()) setView({...session.view,session});
  }
  function snapshotBase(status, name) {
    return {enabled:status.enabled, automationPolicy:status.automationPolicies[name], inventoryPolicy:status.inventoryPolicies[name],
      cpaRevision:name === "cpa" ? status.cpaRevision : undefined};
  }
  // The form supplies its rendered inventory fields, while the parent owns
  // the switches. Never combine different edits, even after A -> B -> A.
  // An unrelated connection change or a timer tick leaves the form valid.
  function currentEditor() {
    return edit === session.edit && (displayed === session.saved || displayed?.revision === session.saved?.revision &&
      displayed.target === session.saved.target && displayed.version === session.saved.version &&
      samePolicy(snapshotBase(displayed,target),snapshotBase(session.saved,target)));
  }
  function captureBase(name) {
    if (session.saved && !session.draftBases[name]) session.draftBases[name] = snapshotBase(session.saved,name);
  }
  function clearDraft(name) {
    session.edit++;
    delete session.drafts[name]; delete session.inventoryDrafts[name];
    delete session.draftBases[name]; delete session.targetConflicts[name];
  }
  function retainOtherDraft(status, name) {
    const base = session.draftBases[name];
    if (!base || session.targetConflicts[name]) return;
    if (!samePolicy({...base,enabled:status.enabled},snapshotBase(status,name))) {
      session.targetConflicts[name] = true;
      return;
    }
    // Only a deliberate master edit belongs to this target's draft. A change
    // to relogin settings alone must not resurrect the old global switch.
    const draft = session.drafts[name];
    if (draft && draft.enabled === base.enabled) session.drafts[name] = {...draft,enabled:status.enabled};
    if (!automationDirty(name)) delete session.drafts[name];
    if (configurationDirty(name)) session.draftBases[name] = {...base,enabled:status.enabled};
    else delete session.draftBases[name];
  }
  function selectionMatches(status, submitted, allowPaused = false) {
    // Saving one target must leave both policies on the other target intact.
    // Its connection fingerprint has an independent revision and may drift.
    const other = submitted.target === "cpa" ? "sub2api" : "cpa";
    return status.revision === submitted.revision + 1 && status.version === 3 && (!status.uncertain || allowPaused) &&
      !status.safety?.saveBlocked && status.target === submitted.target && status.enabled === submitted.enabled &&
      (submitted.cpaRevision === undefined || status.cpaRevision === submitted.cpaRevision) &&
      samePolicy(status.automationPolicies[other],session.saved.automationPolicies[other]) &&
      sameInventoryRules(status.inventoryPolicies[other],session.saved.inventoryPolicies[other]) &&
      samePolicy(status.automationPolicies[submitted.target],submitted.automationPolicy) &&
      matchesPolicy(status.inventoryPolicies[submitted.target],submitted.inventoryPolicy);
  }
  function adopt(status, {explicit = false, discard = null, submitted = null} = {}) {
    if (session.status && status.revision < session.status.revision) throw new Error("监控配置响应已过期，请重新读取。");
    if (session.status?.cpaRevision !== undefined && status.cpaRevision === undefined) throw new Error("监控响应缺少已知的 CPA 连接版本，请重新读取。");
    if (session.hasSafety && !status.safety) throw new Error("监控响应缺少已知的保护状态，请重新读取。");
    if (session.hasPipeline && !status.pipeline) throw new Error("监控响应缺少已知的运行状态，请重新读取。");
    // An unreadable journal publishes revision zero. Keep its warning, but
    // never let it revive an older check button for the same saved policy.
    if (session.status?.revision !== status.revision) session.pipelineRevision = 0;
    if (status.pipeline?.available) {
      if (status.pipeline.revision < session.pipelineRevision) throw new Error("巡检记录版本已过期，请重新读取。");
      session.pipelineRevision = status.pipeline.revision;
    }
    if (status.pipeline) session.hasPipeline = true;
    if (status.safety?.targets.sub2api && status.safety.targets.cpa) session.hasSafety = true;
    const previous = session.saved;
    const changed = dirty();
    if (!previous) {
      session.saved = status;
      session.target ||= status.target;
    } else if (submitted) {
      session.saved = status;
      clearDraft(submitted.target);
      for (const name of targets) if (name !== submitted.target) retainOtherDraft(status,name);
      session.conflict = false;
    } else if (explicit && !status.safety?.saveBlocked) {
      if (discard) clearDraft(discard.target);
      for (const name of targets) {
        if (session.draftBases[name] && !samePolicy(session.draftBases[name],snapshotBase(status,name))) session.targetConflicts[name] = true;
      }
      session.saved = status;
      session.conflict = false;
    } else if (!changed && !session.uncertain) {
      session.saved = status;
      session.conflict = false;
      session.targetConflicts = {};
    } else if (status.revision !== previous.revision || !samePolicy(status.automationPolicies,previous.automationPolicies) ||
      targets.some(name => !sameInventoryRules(status.inventoryPolicies[name],previous.inventoryPolicies[name])) ||
      status.target !== previous.target || status.enabled !== previous.enabled) {
      session.conflict = true;
    } else if (!session.uncertain) {
      // Connections change independently of policy. Keep each pending edit's
      // original binding, including a master-only or relogin-only draft.
      for (const name of targets) {
        const base = session.draftBases[name];
        if (base && (base.inventoryPolicy.configRevision !== status.inventoryPolicies[name].configRevision ||
          name === "cpa" && base.cpaRevision !== status.cpaRevision)) session.targetConflicts[name] = true;
      }
      session.saved = status;
    }
    session.status = status;
    if (explicit && !status.safety?.saveBlocked) session.uncertain = false;
    publish({status,loaded:true,...(!session.uncertain ? {error:""} : {}),readError:offline() ? session.view?.readError : ""});
    return status;
  }
  async function request(suffix = "", options = {}) {
    const controller = new AbortController();
    let timer;
    const deadline = new Promise((_,reject) => { timer = window.setTimeout(() => {
      controller.abort(); const error = new Error("监控请求超时，请读取状态核实。"); error.outcome = "unknown"; reject(error);
    },options.method ? 130000 : 15000); });
    try { return await Promise.race([apiFetch(token,path + suffix,{...options,signal:controller.signal}),deadline]); }
    finally { window.clearTimeout(timer); }
  }
  async function read(explicit, discard = false) {
    if (!currentScope() || discard && !currentEditor() || !token || !enabled || session.busy || offline()) return false;
    const discardScope = discard ? {target} : null;
    session.busy = true; session.generation++;
    publish({loading:true,readError:"",notice:"",...(!session.uncertain ? {error:""} : {})});
    try {
      const data = await request("",{cache:"no-store"});
      if (!alive()) return false;
      const resolution = explicit && session.pendingResolution;
      const pending = explicit && session.pendingWrite;
      const check = explicit && session.pendingCheck;
      const status = validatePoolMonitor(data);
      if ((resolution || check) && !status.pipeline?.available) throw new Error(pipelineReasonText("pipeline_unavailable"));
      if (check && status.pipeline.revision < check.pipelineRevision) throw new Error("巡检记录版本已过期，请重新读取。");
      const confirmed = pending && selectionMatches(status,pending,true);
      adopt(status,{explicit,discard:!pending ? discardScope : null,submitted:confirmed ? pending : null});
      if (explicit && !status.safety?.saveBlocked) {
        session.pendingWrite = null;
        if (pending) publish({notice:confirmed ? savedNotice(status) : "本次提交与服务端当前策略不完全一致。原草稿仍保留，请核对后再决定是否保存。"});
        if (check) {
          session.pendingCheck = null;
          publish({notice:status.pipeline.revision === check.pipelineRevision
            ? "尚未读到新的巡检记录，请核对原请求。不会自动重试。"
            : "已读取更新的巡检状态，请在巡检记录中核对原请求。未重复执行。"});
        }
        if (resolution) {
          const settled = resolutionMatches(status,resolution);
          session.pendingResolution = null;
          publish({notice:!settled ? "已读取当前周期状态，请核对原任务与回执；不会自动重复结束等待。"
            : closedPipelineWaiting(status.pipeline) ? "已核实原周期结束等待。" + closedWaitingNote
            : "已核实原周期结束等待。原任务及待核实回执仍保留，未重试远端操作。"});
        }
      }
      return status;
    } catch (error) { if (alive()) publish({readError:error.message}); return false; }
    finally { session.busy = false; publish({loading:false}); }
  }
  function setDraft(update) {
    if (!currentScope() || session.busy || !session.saved || session.uncertain || conflict(target)) return;
    const previous = session.drafts[target] || policyDraft(session.saved,target);
    const next = typeof update === "function" ? update(previous) : update;
    captureBase(target);
    const updated = {target, enabled:typeof next.enabled === "boolean" ? next.enabled : previous.enabled,
      autoReloginEnabled:typeof next.autoReloginEnabled === "boolean" ? next.autoReloginEnabled : previous.autoReloginEnabled,
      excludedPlanTypes:normalizeExcludedPlanTypes(next.excludedPlanTypes ?? previous.excludedPlanTypes),
      cooldownMinutes:String(next.cooldownMinutes ?? previous.cooldownMinutes)};
    session.edit++;
    if (samePolicy(updated,policyDraft(session.saved,target))) delete session.drafts[target];
    else session.drafts[target] = updated;
    if (!configurationDirty(target)) delete session.draftBases[target];
    publish({error:"",notice:""});
  }
  function setInventoryDraft(name, update) {
    if (!currentScope() || name !== target || session.busy || session.uncertain || conflict(name)) return;
    captureBase(name);
    const original = session.draftBases[name]?.inventoryPolicy;
    const next = typeof update === "function" ? update(session.inventoryDrafts[name]) : update;
    session.edit++;
    if (next && !restoredInventory(next,original,session.status?.inventoryPolicies[name])) session.inventoryDrafts[name] = next;
    else delete session.inventoryDrafts[name];
    if (!configurationDirty(name)) delete session.draftBases[name];
    publish({notice:""});
  }
  function canReviewConnection(name) {
    const latest = session.status;
    const base = session.draftBases[name];
    const draft = session.inventoryDrafts[name];
    const currentPolicy = latest?.inventoryPolicies[name];
    return Boolean(base && currentPolicy?.configRevision && base.inventoryPolicy.configRevision !== currentPolicy.configRevision &&
      (!draft || currentPolicy.revision === draft.revision) && base.enabled === latest.enabled &&
      samePolicy(base.automationPolicy,latest.automationPolicies[name]) && sameInventoryRules(base.inventoryPolicy,currentPolicy));
  }
  function acknowledgeInventoryConnection(name, connectionRevision) {
    const latest = session.status;
    if (!currentScope() || !currentEditor() || name !== target || session.busy || unverified() || latest?.safety?.saveBlocked ||
      !canReviewConnection(name) || latest.inventoryPolicies[name].configRevision !== connectionRevision) {
      publish({error:"连接或已保存策略仍无法核实。请先读取并核实完整策略，再确认本次连接；原草稿已保留。"});
      return false;
    }
    // Acknowledge only the connection currently displayed by both APIs. A
    // concurrent policy change must use the separate explicit discard path.
    for (const other of targets.filter(value => value !== name)) {
      const prior = session.draftBases[other];
      if (prior && !samePolicy(prior,snapshotBase(latest,other))) session.targetConflicts[other] = true;
    }
    const draft = session.inventoryDrafts[name];
    session.edit++;
    if (draft) session.inventoryDrafts[name] = {...draft,configRevision:connectionRevision,editorConnection:connectionRevision};
    session.draftBases[name] = snapshotBase(latest,name);
    session.saved = latest; session.conflict = false; delete session.targetConflicts[name];
    publish({error:"",notice:"已按当前连接更新本目标草稿的核对基准，尚未保存或执行。"});
    return true;
  }
  function resetDraft() {
    if (!alive() || session.writing) return;
    session.drafts = {}; session.inventoryDrafts = {}; session.draftBases = {}; session.targetConflicts = {};
    session.target = session.saved?.target || null; session.scope++;
    // A route change never acknowledges an unknown mutation.
    publish({notice:""});
  }
  function mutationFailure(error, check = false) {
    const {code,outcome,uncertain} = error.data || {};
    // The monitor uses 409 for both a busy worker and a changed snapshot.
    // Other failures include the shared explicit maintenance refusal.
    session.uncertain = code === "save_unknown" || (error.status === 409
      ? error.outcome === "unknown" || outcome === "unknown" || uncertain === true
      : settingsFailure(error) === "unknown");
    const busy = busyCodes.includes(code);
    session.conflict = !session.uncertain && error.status === 409 && !busy;
    if (!session.uncertain) session.pendingWrite = session.pendingCheck = null;
    error.uncertain = session.uncertain;
    publish({error:session.uncertain ? `${check ? "巡检" : "保存"}结果待核实，请点击“读取并核实”；不会自动重试。` : error.message});
    return error;
  }
  function savedNotice(status) {
    if (status.uncertain || status.configurationError) return "已读到本次完整策略，运行状态仍需核实。请按提示处理。";
    const confirmed = "策略已保存并读回确认。";
    if (!status.enabled) return confirmed + "自动巡检总开关已关闭。";
    if (status.safety?.warning || status.pipeline?.available === false) return confirmed + "自动巡检仍暂停，请核对运行提示。";
    return confirmed + "自动巡检总开关已开启。";
  }
  async function write(body, check = false) {
    session.busy = true; session.writing = true; session.generation++;
    session.pendingWrite = check ? null : body;
    session.pendingCheck = check ? body : null;
    publish({[check ? "checking" : "saving"]:true,error:"",notice:""});
    try {
      const data = await request(check ? "/check" : "",{method:"POST",body:JSON.stringify(body)});
      if (!alive()) return false;
      const status = validatePoolMonitor(data,{submission:true});
      if (check && !checkAccepted(status,body,session.status)) throw new Error("目标连接、策略或本轮巡检记录无法确认。");
      if (!check && (data.inventoryPolicyTarget !== body.target ||
        !matchesPolicy(readInventory(data.inventoryPolicy,body.target),body.inventoryPolicy) || !selectionMatches(status,body))) {
        throw new Error("保存返回的目标、版本或完整策略无法确认。");
      }
      adopt(status,{explicit:true,submitted:check ? null : body});
      session.pendingWrite = session.pendingCheck = null;
      publish({notice:check ? "已提交按保存策略执行的巡检，请查看当前阶段与原操作记录。" : savedNotice(status)});
      return status;
    } catch (error) { if (alive()) throw mutationFailure(error,check); throw error; }
    finally { session.busy = false; session.writing = false; publish({checking:false,saving:false}); }
  }
  async function applyInventory(name, inventoryPolicy) {
    if (!currentScope() || !currentEditor() || !token || !enabled || name !== target || !session.saved || session.busy ||
      unverified() || conflict(name) || session.status?.safety?.saveBlocked || session.status?.pipeline?.saveBlocked) {
      const error = new Error("请先读取并核实当前目标与策略，再保存并应用。"); error.status = 409; throw error;
    }
    let checkedInventory;
    try { checkedInventory = readInventory(inventoryPolicy,name); }
    catch (problem) { problem.status = 400; throw problem; }
    const base = session.draftBases[name]?.inventoryPolicy || session.saved.inventoryPolicies[name];
    if (checkedInventory.revision !== base.revision || checkedInventory.configRevision !== base.configRevision ||
        checkedInventory.configRevision !== session.status.inventoryPolicies[name].configRevision) {
      const error = new Error("提交的策略或连接版本与原草稿不符，请重新读取并核对当前连接。"); error.status = 409; throw error;
    }
    const draft = session.drafts[name] || policyDraft(session.saved,name);
    const cooldown = draft.cooldownMinutes.trim();
    if (!/^\d+$/.test(cooldown) || Number(cooldown) > 1440) {
      const error = new Error("重登冷却必须为 0 至 1440 分钟的整数；0 表示不限制重登冷却。"); error.status = 400; throw error;
    }
    const connection = session.status.targets[name];
    if (draft.enabled && !connection.configured) {
      const error = new Error("请先到服务配置填写所选目标的连接地址和管理密钥。"); error.status = 400; throw error;
    }
    if (draft.enabled && connection.repairOnly && (session.saved.cpaRevision === undefined ||
        checkedInventory.configRevision || checkedInventory.enabled || checkedInventory.cleanupEnabled)) {
      const error = new Error("请核实 CPA 连接版本。仅内存连接只支持观察与账号修复，不能启用自动补充或清理。"); error.status = 400; throw error;
    }
    return await write({version:3,revision:session.saved.revision,target:name,enabled:draft.enabled,
      ...(name === "cpa" && session.saved.cpaRevision !== undefined ? {cpaRevision:session.saved.cpaRevision} : {}),
      automationPolicy:{autoReloginEnabled:draft.autoReloginEnabled,reloginFirst:true,
        excludedPlanTypes:draft.excludedPlanTypes,cooldownMinutes:Number(cooldown)},inventoryPolicy:checkedInventory});
  }
  function resolutionMatches(status, submitted) {
    const pipeline = status.pipeline;
    if (!pipeline?.available || pipeline.target !== submitted.target || pipeline.cycleId !== submitted.cycleId ||
      pipeline.revision <= submitted.revision || !pipeline.resolvedAt || pipeline.active) return false;
    // An independent recovery can still block new work. Only the exact
    // archived resolution proves that this particular wait has ended.
    return !pipeline.saveBlocked || pipeline.reason === "recovery_unconfirmed" && pipeline.phase === "settled" &&
      pipeline.state === "attention" && pipeline.finishedAt === pipeline.resolvedAt;
  }
  async function resolvePipeline(cycleId, revision) {
    const pipeline = session.status?.pipeline;
    if (!currentScope() || !token || !enabled || session.busy || session.inventoryBusy || unverified() ||
      !canResolvePipeline(pipeline,target) || pipeline.cycleId !== cycleId || pipeline.revision !== revision) return false;
    const body = {cycleId,revision,action:"finish-waiting"};
    session.busy = true; session.writing = true; session.generation++; session.pendingResolution = {...body,target};
    publish({resolving:true,error:"",notice:""});
    try {
      const data = await request("/resolve",{method:"POST",body:JSON.stringify(body)});
      if (!alive()) return false;
      const checked = validatePoolMonitor(data);
      if (data.outcome !== "waiting_ended" || !resolutionMatches(checked,session.pendingResolution)) throw new Error("本轮结束等待的结果无法确认。");
      adopt(checked,{explicit:true});
      session.pendingResolution = null;
      publish({notice:"本轮等待已结束。" + (closedPipelineWaiting(checked.pipeline) ? closedWaitingNote : "原任务及待核实回执仍保留，未重试，也未记为成功。")});
      return true;
    } catch (error) {
      if (alive()) {
        mutationFailure(error,true);
        if (!session.uncertain) session.pendingResolution = null;
        if (session.uncertain) publish({error:"结束等待的结果待核实，请点击“读取并核实”；不会自动重试。"});
      }
      return false;
    } finally { session.busy = false; session.writing = false; publish({resolving:false}); }
  }
  const renderedStatus = session.status;
  const renderedCheck = checkSnapshot(renderedStatus);
  async function check() {
    const status = session.status;
    if (!currentScope() || edit !== session.edit || !token || !enabled || !renderedCheck ||
      !samePolicy(renderedCheck,checkSnapshot(status)) || !sameCheckRules(status,renderedStatus,target) ||
      session.busy || session.inventoryBusy || activeDirty() || unverified() || conflict(target) ||
      status.running || status.uncertain || status.configurationError || status.safety?.warning || status.pipeline.active || status.pipeline.saveBlocked) return false;
    try { return Boolean(await write(renderedCheck,true)); } catch { return false; }
  }
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);
  useEffect(() => {
    if (!token || !enabled || !active) return;
    let readGeneration = session.generation;
    const polling = createPollingTask({intervalMs:() => session.status?.pipeline?.active || session.status?.running ? 1000 : 10000,
      request:async signal => {
        if (session.busy) return null;
        readGeneration = session.generation;
        return {data:await apiFetch(token,path,{signal,cache:"no-store"}),generation:readGeneration};
      },
      onData:result => { if (result && alive() && !session.busy && result.generation === session.generation) {
        try { adopt(validatePoolMonitor(result.data)); } catch (error) { publish({readError:error.message}); }
      } },
      onError:(error,source) => {
        if (alive() && (source === "availability" || !session.busy && readGeneration === session.generation)) publish({readError:error.message});
      },
    });
    return polling.stop;
  }, [session,active,enabled]);
  function browse(name) {
    if (!alive() || session.writing || session.inventoryBusy || !targets.includes(name)) return false;
    if (name !== currentTarget()) session.scope++;
    session.target = name;
    publish({notice:""});
    return true;
  }
  const currentPolicy = session.status?.inventoryPolicies[target];
  const reviewConnection = canReviewConnection(target);
  // The form needs both the latest public fingerprint and the original edit
  // binding. Keep view metadata off the authoritative snapshot and POST.
  const currentTargetPolicy = reviewConnection ? {...currentPolicy,editorConnection:session.draftBases[target].inventoryPolicy.configRevision} : currentPolicy;
  return {...view,status:session.status,draft:session.drafts[target] || policyDraft(session.saved,target),target,
    inventoryDrafts:session.inventoryDrafts,inventoryBusy:session.inventoryBusy,currentTargetPolicy,
    automationDirty:automationDirty(target),configurationDirty:configurationDirty(target),selectionDirty:selectionDirty(target),activeDirty:activeDirty(),
    targetDrafts:Object.fromEntries(targets.map(name => [name,configurationDirty(name) || Boolean(session.targetConflicts[name])])),
    loaded:Boolean(session.saved),dirty:dirty(),loading:Boolean(view.loading),saving:Boolean(view.saving),checking:Boolean(view.checking),resolving:Boolean(view.resolving),
    uncertain:session.uncertain,conflict:conflict(target),targetConflict:Boolean(session.targetConflicts[target]),
    checkUnavailable:session.status?.version === 3 && session.status.enabled && session.status.configured &&
      session.status.pipeline?.available !== false && !renderedCheck ? "缺少巡检记录或连接版本，请刷新并核对后再执行。" : "",
    repairRequired:Boolean(session.status?.uncertain || session.status?.configurationError || session.status?.migrationRequired),
    error:view.error || view.readError || (reviewConnection ? "目标连接已变更，原草稿已保留。请核对当前连接后再保存。"
      : session.targetConflicts[target] ? "当前目标策略已在其他位置修改，原草稿已保留。请放弃当前草稿并读取后重新编辑。"
      : session.conflict ? "监控配置已变化，草稿已保留。请读取当前策略并核对后再编辑。" : session.status?.configurationError || ""),
    browse,setDraft,setInventoryDraft,acknowledgeInventoryConnection,resetDraft,applyInventory,savePolicy:body => applyInventory(target,body),
    reload:() => read(true,true),verify:() => read(true),refresh:() => read(false),check,resolvePipeline,
    setInventoryActivity(value) { if (currentScope()) { session.inventoryBusy = value; publish(); } },
    isSaving:() => Boolean(session.writing || session.inventoryBusy),isDirty:dirty};
}
