import { codeText, reasonText } from "./inventory.js";

const dayFormat = new Intl.DateTimeFormat("zh-CN", {year:"numeric", month:"long", day:"numeric"});
const clockFormat = new Intl.DateTimeFormat("zh-CN", {hour:"2-digit", minute:"2-digit", second:"2-digit", hourCycle:"h23"});
export const numberText = new Intl.NumberFormat("zh-CN", {maximumFractionDigits: 4});

export function dayText(at) {
  const d = new Date(at);
  if (!at || String(at).startsWith("0001-") || !Number.isFinite(d.getTime())) return "时间未记录";
  return dayFormat.format(d);
}
export function clockText(at) {
  const d = new Date(at);
  return !at || String(at).startsWith("0001-") || !Number.isFinite(d.getTime()) ? "—" : clockFormat.format(d);
}
export function amount(value, unit) {
  if (!Number.isFinite(value)) return "—";
  return numberText.format(value) + (unit === "%" ? "%" : " " + unit);
}

export const cleanupActions = new Set(["cleanup", "cleanup-preview", "auto-cleanup", "delete-account"]);
export const deficitReasons = new Set(["count_low", "quota_low", "count_and_quota_low"]);
export const observationValues = ["at","observedRecords","complete","countBasis","countComplete","quotaComplete","quotaAvailability","normal","abnormal","unknown","percent","reason"];

export const accountStatusLabels = {active:"已启用", inactive:"已停用", disabled:"已停用", error:"异常", expired:"已到期"};

export function observationBreakdown(observation, target) {
  if (target !== "sub2api") return [["异常", observation.abnormal], ["巡检待核实", observation.unknown]];
  if (!observation.complete) return [["账号状态", null]];
  const totals = new Map();
  let reported = 0;
  for (const [status, label] of Object.entries(accountStatusLabels)) {
    const count = observation.accountStatuses?.[status];
    if (Number.isInteger(count) && count > 0) {
      totals.set(label, (totals.get(label) || 0) + count);
      reported += count;
    }
  }
  const missing = observation.observedRecords - reported;
  if (missing > 0) totals.set("状态未记录", missing);
  return [...totals];
}

export function countMetric(observation) {
  const visible = observation?.countBasis === "visible_oauth_records";
  return {label:visible ? "可见 OAuth 数量" : "正常凭证", value:visible ? observation.observedRecords : observation?.normal};
}

export function quotaUnsupported(observation) {
  if (!observation?.complete || observation.quotaComplete) return false;
  if (observation.quotaAvailability) return observation.quotaAvailability === "unsupported";
  return observation.identitiesRedacted === true || observation.countBasis === "visible_oauth_records";
}

// Older receipts used quota_incomplete for both an unavailable API field and a failed measurement.
export function runReason(run) {
  if (run.code !== "quota_incomplete" || run.target !== "sub2api") return run.code;
  const observation = run.observation || run.initialObservation;
  if (!quotaUnsupported(observation)) return run.code;
  return run.policySnapshot?.countEnabled && observation.countComplete && observation.countLow === false
    ? "count_satisfied_quota_unsupported" : "quota_unsupported";
}

const estimatedPreviewCodes = new Set(["plan_ready", "inventory_limited", "inventory_empty", "satisfied", "count_satisfied_quota_unsupported", "round_limit", "total_limit", "cooldown"]);

export function replenishPreview(run) {
  let code = runReason(run);
  const observation = run.observation || run.initialObservation;
  // Pending older dispatches can pause execution after this preview has
  // already established that the current range needs no additional accounts.
  if (code === "verification_pending" && run.pending > 0 && run.planned === 0 && observation?.complete &&
      ["satisfied", "count_satisfied_quota_unsupported"].includes(observation.reason)) {
    code = observation.reason;
  }
  const planned = estimatedPreviewCodes.has(code) && Number.isInteger(run.planned) && run.planned >= 0 ? run.planned : null;
  const title = planned !== null ? "预计补充 " + amount(planned, "条") : code === "quota_unsupported" ? "额度条件不可用" : "预计数量待核实";
  return {planned, title, reason:code === "plan_ready" ? run.trigger : code};
}

export function cleanupPreview(run) {
  const planned = ["cleanup_plan_ready", "cleanup_limit"].includes(run.code) && Number.isInteger(run.planned) && run.planned >= 0 ? run.planned : null;
  return {planned, title:planned === null ? "预计清理数量待核实" : "预计清理 " + amount(planned, "条")};
}

export function stockShortfallText(run) {
  if (run.code !== "inventory_empty" && run.code !== "inventory_limited") return "";
  const stock = run.stockShortfall;
  if (!Number.isInteger(stock?.total)) return reasonText(run.code, run.target);
  if (stock.total === 0) return "本轮本地库存为 0 条，可以导入凭证参与补充。";
  const counts = ["本轮本地库存 " + amount(stock.total, "条")];
  if (stock.pending > 0) counts.push("待启用 " + amount(stock.pending, "条"));
  if (stock.paused > 0) counts.push("已暂停 " + amount(stock.paused, "条"));
  return counts.join("，") + "。" + (run.code === "inventory_limited" ? "可领取的凭证只能补足部分缺口。" : "当前目标没有可领取的补充凭证。");
}

export function outcome(run) {
  const code = runReason(run);
  if (run.code === "started" || run.code === "running") return {label:"运行中", tone:"running"};
  if (run.code === "manual_upload_complete" && run.accepted > 0) return {label:"上传成功", tone:"good"};
  if (run.action === "preview" && code === "verification_pending" && replenishPreview(run).planned !== null)
    return {label:"预览已生成", tone:"neutral"};
  // Observations report current conditions; outstanding dispatches are a separate count.
  const confirmedObservation = run.action === "observe" && run.observation?.complete && run.observation.reason === run.code;
  if (!confirmedObservation && run.pending > 0 && ["cleanup_complete","satisfied","count_satisfied_quota_unsupported"].includes(code))
    return {label:"部分完成，待核实", tone:"low"};
  if (run.code === "satisfied" && run.accepted > 0) return {label:"补充后达标", tone:"good"};
  const labels = {
    delete_confirmed:["所选远端账号已删除","good"], delete_account_unavailable:["所选账号需重新核对","low"],
    delete_account_not_found_or_forbidden:["账号不存在或缺少删除权限","low"], delete_rejected:["删除被拒绝","danger"],
    delete_unsent:["删除请求未发送","low"], delete_unknown:["删除结果待核实","low"],
    satisfied:["条件已达标","good"], gap_rechecked:["已无缺口","good"],
    count_satisfied_quota_unsupported:["数量已达标","good"], quota_unsupported:["额度条件不可用","neutral"],
    manual_upload_complete:["上传已核实","good"], manual_upload_partial:["部分完成","low"],
    plan_ready:["预览已生成","neutral"], cleanup_plan_ready:["预览已生成","neutral"],
    cleanup_complete:["清理巡检完成","neutral"], cleanup_limit:["达到清理上限","low"],
    count_low:["数量不足","low"], quota_low:["额度不足","low"], count_and_quota_low:["数量与额度不足","low"],
    inventory_empty:["无可补充凭证","low"], inventory_limited:["可补充凭证不足","low"],
    round_limit:["达到单轮上限","low"], total_limit:["达到总量上限","low"],
    cooldown:["冷却中","neutral"], disabled:["策略已关闭","neutral"],
    maintenance:["维护中","neutral"], paused:["已暂停","neutral"],
    management_denied:["管理连接被拒绝","danger"], management_unauthorized:["管理密钥无效","danger"],
    management_forbidden:["管理权限不足","danger"], management_locked:["管理服务已锁定","danger"], observation_failed:["观察失败","danger"],
    upload_rejected:["上传被拒绝","danger"], cleanup_blocked:["清理未执行","low"],
    verification_pending:["等待核实","low"], upload_result_unknown:["上传待核实","low"],
    quota_incomplete:["额度待核实","low"], count_incomplete:["数量待核实","low"],
    incomplete:["范围待核实","low"], interrupted_check_receipts:["运行已中断","low"],
    local_commit_pending:["本地记录待恢复","low"], revision_changed:["配置已变化","neutral"],
    connection_required:["待配置连接","neutral"], upload_unsent:["尚未上传","low"],
    remote_exists:["远端已存在","neutral"], authorization_expired:["授权已过期","low"],
    quality_gate_blocked:["质量检查未通过","low"], refresh_rejected:["刷新被拒绝","danger"],
    refresh_result_unknown:["刷新待核实","low"], refresh_save_pending:["新授权待保存","low"],
    material_unreadable:["材料无法读取","danger"], material_missing:["材料缺失","danger"],
    inventory_unavailable:["库存无法读取","danger"], inventory_conflict:["库存状态已变化","low"],
    account_busy:["账号正在处理","neutral"], account_guard_blocked:["账号操作冲突","low"],
    delete_result_unknown:["清理待核实","low"], local_write_failed:["本地写入失败","danger"],
    range_incomplete:["范围待核实","low"], identity_conflict:["身份冲突","low"],
  };
  const [label, tone] = Object.hasOwn(labels, code) ? labels[code] : codeText(code) ? ["未完成","low"] : ["结果待核实","unknown"];
  return {label, tone};
}

export function comparison(observation, policy, kind, waiting) {
  const count = kind === "count";
  const unit = count ? "条" : "%";
  const value = count ? countMetric(observation).value : observation?.percent;
  const complete = (count ? observation?.countComplete : observation?.quotaComplete) && Number.isFinite(value);
  const unsupported = !count && quotaUnsupported(observation);
  const low = complete && (count ? observation.countLow : observation.quotaLow);
  const enabled = count ? policy?.countEnabled : policy?.quotaEnabled;
  const configured = count ? policy?.targetCount : policy?.thresholdPercent;
  const targetLabel = count ? "目标" : "阈值";
  const hasTarget = Number.isFinite(configured);
  let verdict = "", tone = "";
  if (enabled === false) { verdict = "已关闭"; }
  else if (unsupported) { verdict = ""; }
  else if (low) { verdict = "未达标"; tone = "low"; }
  else if (enabled === true && complete) { verdict = "已达标"; tone = "good"; }
  else if (enabled === true && !waiting) { verdict = "待核实"; tone = "unknown"; }
  const gap = low && enabled && hasTarget ? configured - value : 0;
  return {
    value: complete ? amount(value, unit) : unsupported ? "接口未提供" : observation ? "待核实" : waiting ? "等待观察" : "未取得",
    target: hasTarget ? targetLabel + " " + amount(configured, unit) : targetLabel + "未记录",
    verdict, tone,
    deficit: gap > 0 ? amount(gap, count ? "条" : "个百分点") : "",
  };
}

export function observedValue(observation, waiting) {
  if (Number.isInteger(observation?.observedRecords)) return amount(observation.observedRecords, "条");
  if (observation) return observation.complete ? "未记录" : "待核实";
  return waiting ? "等待观察" : "未取得";
}

export function quotaLabel(observation, policy) {
  return policy || observation?.quotaBasis === "sum" || !observation
    ? "合计剩余额度" : "剩余额度占目标比例（旧规则）";
}

export function scopeText(target, policy) {
  if (target === "cpa") return "整个 CPA 实例";
  if (target === "sub2api" && Array.isArray(policy?.groupIds)) {
    return policy.groupIds.length ? "Sub2API 号池 " + policy.groupIds.map(id => "#" + id).join("、") : "Sub2API 未分组账号";
  }
  if (target !== "sub2api" || !Number.isInteger(policy?.groupId)) return "目标范围未记录";
  return policy.groupId > 0 ? "Sub2API 号池 " + policy.groupId : "Sub2API 密钥可见的全部号池及未分组账号";
}
