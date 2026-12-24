import { validUnifiedInventoryPolicy } from "./inventoryPolicy.js";

export const pipelineStateLabels = {
  idle:"等待下一轮", queued:"已排队", running:"正在执行", waiting_input:"等待人工输入",
  finalizing:"正在结案", settled:"已结案", attention:"结果待核实",
};
export const pipelinePhaseLabels = {
  observe:"观察号池", repair:"重登与上传", maintain:"清理与补充",
  repair_plan:"观察号池并检查重登条件", repair_wait:"等待重登与上传结案",
  maintenance_intent:"准备清理与补充", maintenance_wait:"执行清理与补充",
  finalizing:"保存整轮结果", settled:"整轮结案", resolved:"等待已结束，原结果待核实",
};
export const pipelineRepairMetrics = {
  checked:"已检查", started:"已排队重登", missing:"未匹配本地登录账号", excludedPlan:"按套餐跳过",
  busy:"正在处理", cooldown:"冷却中", ineligible:"不符合重登条件", failed:"入队失败",
};
const historyPhases = new Set(["repair_plan", "repair_wait", "maintenance_intent", "maintenance_wait", "finalizing", "settled", "resolved"]);
const workingStates = new Set(["queued", "running", "waiting_input", "finalizing"]);
const identifier = value => typeof value === "string" && /^[A-Za-z0-9_-]{1,96}$/.test(value);
export { identifier as validPipelineID };
// Job IDs follow jobs.safeID, independently of the shorter operation IDs.
export const validJobId = value => typeof value === "string" && value !== "." && value !== ".." && /^[A-Za-z0-9._-]{1,128}$/.test(value);
const code = value => typeof value === "string" && (value === "" || /^[A-Za-z0-9_-]{1,96}$/.test(value));
const object = value => Boolean(value && typeof value === "object" && !Array.isArray(value));
const revision = value => Number.isSafeInteger(value) && value >= 0;
const configurationRevision = value => typeof value === "string" && value.length > 0 && value.length <= 256 && value.trim() === value;

export function pipelineCapabilityText(value) {
  if (value === "supported") return "支持对符合条件的账号执行自动重登。";
  if (value === "unsupported_scoped_identity") return "此历史巡检使用了尚未适配 Sub2API 自动重登的版本。";
  if (value === "account_evidence_required") return "逐个核实 401 错误与授权身份；仅修复可匹配的原账号，资料不足的账号跳过。";
  if (value === "disabled") return "本轮自动重登已关闭。";
  return "自动重登能力待核实。";
}

const reasons = {
  recovery_pending:"该账号仍受保护，请在账号管理中核对原任务。",
  child_unconfirmed:"子任务的受理或保存结果待核实，请核对原任务。",
  operation_unconfirmed:"清理与补充的原操作结果待核实。",
  repair_observed:"已完成本轮新的号池观察，本阶段未派发清理或补号。",
  repair_observation_failed:"本轮新的号池观察失败，本阶段未派发清理或补号。",
  not_started:"该操作确认尚未受理。",
  not_admitted:"该子任务未受理，未因此执行重登。",
  pipeline_unavailable:"本轮记录无法可靠读取，请核对本地状态。",
  recovery_unconfirmed:"补号或调度回执暂时无法核实。请检查原操作记录，新的自动巡检已暂停。",
  legacy_check_failed:"上次旧版巡检未完成，请核对原任务和服务连接。已保存的策略仍然保留。",
  outcome_unconfirmed:"仍有执行或持久化结果待核实。",
  configuration_changed:"本轮巡检所用配置已变化，请核对原任务与操作回执。",
  configuration_unconfirmed:"巡检配置无法核实，新的自动任务已暂停。请核对目标连接与已保存策略。",
  interrupted_check_receipts:"运行中断，请核对逐项回执并刷新远端观察",
};

export function pipelineReasonText(value) {
  if (Object.hasOwn(reasons, value)) return reasons[value];
  return value && code(value) ? "结果码：" + value : "尚未取得最终结果。";
}

// The same scope is required when rendering the action, after its confirmation
// dialog, and before sending the request. A storage fault has no actionable ID.
export function canResolvePipeline(pipeline, target) {
  return Boolean(pipeline?.available && pipeline.target === target && identifier(pipeline.cycleId) &&
    revision(pipeline.revision) && pipeline.needsReview && pipeline.saveBlocked && !pipeline.finishedAt && !pipeline.resolvedAt);
}

// Live status projects a resolved history phase as "settled". Neither
// phase alone proves that the original wait is closed and archivable.
export function closedPipelineWaiting(pipeline) {
  return pipeline?.closedWaiting === true && Boolean(pipeline.resolvedAt) && pipeline.finishedAt === pipeline.resolvedAt &&
    pipeline.state === "attention" && (pipeline.phase === "resolved" || pipeline.phase === "settled") &&
    Array.isArray(pipeline.children) && pipeline.children.every(child => settledChild(child) || unstartedChild(child, true));
}
export const closedWaitingNote = "未执行的阶段不会补跑。请在账号管理中核对原任务和账号状态。";

function settledChild(child) {
  return child.state === "settled" && child.settled && child.persistenceConfirmed && !child.needsReview;
}

function childFailure(child) {
  if (child.code === "not_admitted" || child.loginFailed === child.syncFailed) return "";
  return child.loginFailed === true ? "loginFailed" : child.syncFailed === true ? "syncFailed" : "";
}

// Only a closed parent rules out an in-flight admission for a queued plan.
function unstartedChild(child, closed) {
  return closed && child.state === "queued" && !child.code && !child.needsReview && !child.settled && !child.persistenceConfirmed;
}

export function pipelineChildSummary(children, closed = false) {
  const summary = {settled:0,loginFailed:0,syncFailed:0,unstarted:0,pending:[]};
  for (const child of children) {
    if (unstartedChild(child,closed)) { summary.unstarted++; continue; }
    if (!settledChild(child)) { summary.pending.push(child); continue; }
    summary.settled++;
    const failure = childFailure(child);
    if (failure) summary[failure]++;
  }
  return summary;
}

export function pipelineChildOutcome(child, closed = false) {
  if (unstartedChild(child,closed)) return {label:"本轮未执行", tone:"neutral", unstarted:true};
  if (child.needsReview || child.state === "attention") return {label:"结果待核实", tone:"low"};
  if (!Object.hasOwn(pipelineStateLabels, child.state)) return {label:"状态待核实", tone:"unknown"};
  if (settledChild(child)) {
    const failure = childFailure(child);
    if (failure === "loginFailed") return {label:"重登失败，未上传", tone:"low"};
    if (failure === "syncFailed") return {label:"回传失败或未执行", tone:"low"};
    return {label:child.code === "not_admitted" ? "未受理，已结案" : "已完整结案", tone:"neutral"};
  }
  if (child.settled || child.state === "settled" || child.state === "finalizing") return {label:"等待完整结案", tone:"low"};
  return Object.hasOwn(pipelineStateLabels, child.state)
    ? {label:pipelineStateLabels[child.state], tone:workingStates.has(child.state) ? "running" : "neutral"}
    : {label:"状态待核实", tone:"unknown"};
}

export function pipelineInProgress(run) {
  const pipeline = run?.pipeline;
  return Boolean(pipeline && historyPhases.has(pipeline.phase) && !["settled", "resolved"].includes(pipeline.phase) &&
    !pipeline.needsReview && !pipeline.children?.some(child => child.needsReview || child.state === "attention" || !Object.hasOwn(pipelineStateLabels, child.state)) && workingStates.has(pipeline.state));
}

export function pipelineOutcome(run) {
  const pipeline = run?.pipeline;
  if (!pipeline || !historyPhases.has(pipeline.phase) || !Object.hasOwn(pipelineStateLabels, pipeline.state)) {
    return {label:"阶段待核实", tone:"unknown"};
  }
  if (closedPipelineWaiting(pipeline)) return {label:"本轮等待已结束", tone:"neutral"};
  if (pipeline.phase === "resolved" || pipeline.resolvedAt || pipeline.resolution === "finish-waiting") return {label:"等待已结束，原结果待核实", tone:"low"};
  if (pipeline.needsReview || pipeline.state === "attention" || pipeline.children.some(child => child.needsReview || child.state === "attention" || !Object.hasOwn(pipelineStateLabels, child.state))) {
    return {label:"本轮结果待核实", tone:"low"};
  }
  if (pipeline.phase === "settled") {
    if (!pipeline.finishedAt || pipeline.state !== "settled" || pipeline.children.some(child => child.state !== "settled" || !child.settled || !child.persistenceConfirmed)) {
      return {label:"结案状态待核实", tone:"unknown"};
    }
    // Settlement is durable completion, not evidence of login or upload success.
    return {label:pipeline.code === "repair_observation_failed" ? "本轮结案，观察失败" : "本轮已结案", tone:pipeline.code === "repair_observation_failed" ? "low" : "neutral"};
  }
  return {label:pipelineStateLabels[pipeline.state] || "状态待核实", tone:pipelineInProgress(run) ? "running" : "unknown"};
}

function validConfiguration(value, target) {
  if (!object(value) || ![value.autoReloginEnabled, value.reloginFirst].every(v => typeof v === "boolean") ||
    value.repairBeforeCleanup !== undefined && typeof value.repairBeforeCleanup !== "boolean" ||
    value.repairBeforeCleanup && (target !== "sub2api" || !value.autoReloginEnabled || !value.policy?.cleanupEnabled) ||
    !Number.isInteger(value.cooldownMinutes) || value.cooldownMinutes < 0 || value.cooldownMinutes > 1440 ||
    !Array.isArray(value.excludedPlanTypes) || value.excludedPlanTypes.some(plan => !identifier(plan))) return false;
  return validUnifiedInventoryPolicy(value.policy, target);
}

// Older status snapshots can omit either boundary. A supplied boundary
// must be a real timestamp and must agree with the resolution time.
export function validResolutionTime(pipeline, validTime) {
  const resolved = validTime(pipeline.resolvedAt);
  if (!resolved) return false;
  if (pipeline.startedAt !== undefined) {
    const start = validTime(pipeline.startedAt);
    if (!start || start > resolved) return false;
  }
  if (pipeline.finishedAt !== undefined) {
    const finish = validTime(pipeline.finishedAt);
    if (!finish || finish < resolved) return false;
  }
  return true;
}

// Time parsing is supplied by the history reader so that this module remains
// usable by both the current-status UI and the inventory history presentation.
export function validPipelineRun(run, validTime) {
  if (!object(run) || run.action !== "pool-inspection" || !identifier(run.operationId) || !["cpa", "sub2api"].includes(run.target) ||
    !validTime(run.at) || !revision(run.policyRevision) || !configurationRevision(run.configRevision) || !code(run.code)) return false;
  const pipeline = run.pipeline;
  if (!object(pipeline) || pipeline.cycleId !== run.operationId || pipeline.target !== run.target ||
    !identifier(pipeline.phase) || !identifier(pipeline.state) || !code(pipeline.code) ||
    validTime(pipeline.startedAt) !== validTime(run.at) || typeof pipeline.needsReview !== "boolean" ||
    !code(pipeline.repairCapability) || !Array.isArray(pipeline.children) || !validConfiguration(pipeline.configuration, run.target)) return false;
  if (run.finishedAt !== undefined || pipeline.finishedAt !== undefined) {
    const finished = validTime(run.finishedAt);
    if (!finished || finished !== validTime(pipeline.finishedAt) || finished < validTime(run.at)) return false;
  }
  if (pipeline.resolvedAt !== undefined && !validResolutionTime(pipeline,validTime) ||
    pipeline.resolution !== undefined && !code(pipeline.resolution)) return false;
  if (pipeline.repairSummary !== undefined && (!object(pipeline.repairSummary) ||
    Object.keys(pipelineRepairMetrics).some(key => !Number.isSafeInteger(pipeline.repairSummary[key]) || pipeline.repairSummary[key] < 0))) return false;
  const children = new Set();
  for (const child of pipeline.children) {
    if (!object(child) || !identifier(child.childId) || !validJobId(child.jobId) || !identifier(child.purpose) || !identifier(child.state) ||
      ![child.settled, child.persistenceConfirmed, child.needsReview].every(value => typeof value === "boolean") ||
      child.code !== undefined && !code(child.code) || children.has(child.childId)) return false;
    children.add(child.childId);
  }
  if (pipeline.maintenanceOperationId !== undefined && pipeline.maintenanceOperationId !== "" && !identifier(pipeline.maintenanceOperationId) ||
    pipeline.maintenanceCode !== undefined && !code(pipeline.maintenanceCode)) return false;
  const maintenance = run.maintenanceRun;
  if (maintenance !== undefined && (!object(maintenance) || !pipeline.maintenanceOperationId ||
    maintenance.operationId !== pipeline.maintenanceOperationId || maintenance.target !== run.target ||
    typeof maintenance.action !== "string" || maintenance.action === "pool-inspection" || !revision(maintenance.policyRevision) ||
    !configurationRevision(maintenance.configRevision))) return false;
  return true;
}
