import { codeText, consistentSelectedDeletion, hasPendingAccountTransfer, inconsistentCleanupRow, interruptedAccountTransfer, inventoryTime, isAccountWaitEnd, reasonText, runInProgress, uncertainCleanupReceipt, validAccountWaitReceipt } from "./inventory.js";
import { accountUploadStop, isAccountUploadStop, pendingReplenishmentReason, replenishmentEvidence } from "./replenishmentReceipt.js";
import { pipelineOutcome } from "./poolPipeline.js";

export const numberText = new Intl.NumberFormat("zh-CN", {maximumFractionDigits: 4});

export function runDate(at) {
  return inventoryTime(at) ? new Date(at) : null;
}

// Intl fixes the time zone at construction. Group headings and clock labels
// must change together, including when a conditional read returns the same run.
export function runCalendar(timeZone) {
  const day = new Intl.DateTimeFormat("zh-CN", {year:"numeric", month:"long", day:"numeric", timeZone});
  const clock = new Intl.DateTimeFormat("zh-CN", {hour:"2-digit", minute:"2-digit", second:"2-digit", hourCycle:"h23", timeZone});
  return {
    dayText(at) {
      const d = runDate(at);
      return d ? day.format(d) : "时间未记录";
    },
    clockText(at) {
      const d = runDate(at);
      return d ? clock.format(d) : "—";
    },
  };
}
export function amount(value, unit) {
  if (!Number.isFinite(value)) return "—";
  return numberText.format(value) + (unit === "%" ? "%" : " " + unit);
}

export function advanceAmount(advance, field) {
  if (!advance || ["advance_state_unavailable", "advance_count_incomplete"].includes(advance.reason)) return "待核实";
  return Number.isInteger(advance[field]) && advance[field] >= 0 ? amount(advance[field], "条") : "待核实";
}

export const cleanupActions = new Set(["cleanup", "cleanup-preview", "auto-cleanup", "delete-account"]);

// Reconcile only counters for the original cleanup stage. Later CPA evidence
// and pending work from earlier runs cannot change those historical counts.
export function inconsistentCleanup(run) {
  if (run.action === "delete-account" || run.action !== "auto-maintain" && !cleanupActions.has(run.action)) return false;
  const {cleanupResults:rows = [],cleanupStage:stage} = run;
  if (run.cleanupConflict || uncertainCleanupReceipt(run) || uncertainCleanupReceipt(stage) || !Array.isArray(rows)) return true;
  let sent = 0, deleted = 0;
  const seen = rows.length > 1 ? new Set() : null;
  for (const row of rows) {
    if (inconsistentCleanupRow(run,row)) return true;
    if (row.outcome !== "deleted" && row.outcome !== "rejected" && row.outcome !== "unknown") continue;
    if (run.action === "cleanup-preview" || row.outcome === "unknown" && (stage?.code ?? run.code) === "cleanup_complete") return true;
    if (seen?.has(row.remoteId)) return true;
    seen?.add(row.remoteId);
    sent++;
    if (row.outcome === "deleted") deleted++;
  }
  return run.cleaned !== undefined && run.cleaned !== deleted ||
    run.cleanupDispatched !== undefined && run.cleanupDispatched !== sent ||
    stage?.code !== "started" && (stage?.cleaned !== undefined && stage.cleaned !== deleted ||
      stage?.dispatched !== undefined && stage.dispatched !== sent);
}
export const deficitReasons = new Set(["count_low", "quota_low", "count_and_quota_low", "advance_ready"]);
export const observationValues = ["at","observedRecords","eligibleRecords","complete","countBasis","countComplete","quotaComplete","quotaAvailability","normal","abnormal","unknown","percent","reason","advanceLow"];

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
  if (observation?.countBasis === "eligible_oauth_records") {
    return {label:"可用 OAuth 账号", value:observation.eligibleRecords};
  }
  const visible = observation?.countBasis === "visible_oauth_records";
  return {label:visible ? "可见 OAuth 数量" : "正常凭证", value:visible ? observation.observedRecords : observation?.normal};
}

export function quotaUnsupported(observation) {
  if (!observation?.complete || observation.quotaComplete) return false;
  if (observation.quotaAvailability) return observation.quotaAvailability === "unsupported";
  return observation.identitiesRedacted === true || ["visible_oauth_records", "eligible_oauth_records"].includes(observation.countBasis);
}

// Older receipts used quota_incomplete for both an unavailable API field and a failed measurement.
export function runReason(run) {
  if (run.target === "cpa" && run.code === "verification_pending" && ["automatic","execute","preview"].includes(run.action) &&
      run.pending > 0 && run.receiptChecks?.length === run.pending &&
      run.receiptChecks.every(row => row.state === "pending" && row.code === "cpa_saved_health_pending")) {
    return "cpa_saved_health_pending";
  }
  if (run.code !== "quota_incomplete" || run.target !== "sub2api") return run.code;
  const observation = run.observation || run.initialObservation;
  if (!quotaUnsupported(observation)) return run.code;
  return run.policySnapshot?.countEnabled && observation.countComplete && observation.countLow === false
    ? "count_satisfied_quota_unsupported" : "quota_unsupported";
}

const settledAdvanceCodes = new Set(["advance_limit_zero", "advance_batch_limit", "advance_waiting", "advance_time_unknown", "advance_already_handled", "advance_headroom_full", "advance_waiting_for_count", "advance_next_cycle"]);
const estimatedPreviewCodes = new Set(["plan_ready", "inventory_limited", "inventory_empty", "satisfied", "count_satisfied_quota_unsupported", "round_limit", "total_limit", "cooldown", ...settledAdvanceCodes]);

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
  if (run.code === "cleanup_unsupported") return {planned:null, title:"自动清理不支持"};
  if (run.code === "cleanup_verification_pending") return {planned:run.planned, title:"预计清理 " + amount(run.planned,"条") + "，另有原删除待核实"};
  if (run.code === "cleanup_evidence_unavailable") return run.planned > 0
    ? {planned:run.planned, title:"已确认可清理 " + amount(run.planned,"条") + "，其余依据待核实"}
    : {planned:null, title:"清理依据待核实"};
  const planned = ["cleanup_plan_ready", "cleanup_limit"].includes(run.code) && Number.isInteger(run.planned) && run.planned >= 0 ? run.planned : null;
  return {planned, title:planned === null ? "预计清理数量待核实" : "预计清理 " + amount(planned, "条")};
}

// A preview limits both sources together. Stock counts cover credentials alone.
function limitedPreviewWithAccounts(run) {
  return run.action === "preview" && run.code === "inventory_limited" && Array.isArray(run.accountPlan) && run.accountPlan.length > 0;
}

export function replenishmentNotice(run) {
  const evidence = replenishmentEvidence(run);
  if (!evidence) return null;
  const {blocked, conflict} = evidence;
  if (conflict) return {label:"补号回执待核实", tone:"unknown", conflict:true,
    detail:"补号回执不完整或存在冲突，请按原操作编号核对，勿重复上传。"};
  const code = runReason(run);
  const unconfirmed = pendingReplenishmentReason(run);
  const other = run.accepted > 0 ? "已补充 " + amount(run.accepted,"条") : "";
  const explanation = (blocked ? accountUploadStop(run,blocked).label : "") + (other ? (blocked ? "其他候选" : "") + other + "。" : "");
  if (unconfirmed && (code === unconfirmed || code === "automatic_attention" || unconfirmed === "local_commit_pending")) {
    const reason = reasonText(unconfirmed,run.target);
    return {label:"补号结果待核实", tone:"unknown",
      detail:"补号结果待核实。" + reason + (reason.endsWith("。") ? "" : "。") + explanation};
  }
  // A later target-wide failure keeps its own status. The individual
  // account row still explains why its preparation did not lead to a send.
  if (!blocked || !isAccountUploadStop(code) && !settledAdvanceCodes.has(code) &&
      !["automatic_complete","automatic_attention","inventory_empty","inventory_limited","satisfied","remote_binding_confirmed",
        "count_satisfied_quota_unsupported","count_satisfied_pending_visibility","saved_waiting_quota_reading","round_limit","total_limit","gap_rechecked"].includes(code)) return null;
  const pending = run.pending > 0 || run.replenishStage?.pending > 0 || run.action === "auto-maintain" && run.cleanupStage?.pending > 0;
  const note = settledAdvanceCodes.has(code) || ["round_limit","total_limit","saved_waiting_quota_reading","count_satisfied_pending_visibility","count_satisfied_quota_unsupported"].includes(code)
    ? reasonText(code,run.target) : "";
  return {label:pending ? "补号结果待核实" : other ? other + "，另有账号未上传" : "账号未上传", tone:"low",
    detail:(pending ? "仍有结果待核实。" : "") + explanation + note};
}

export function stockShortfallText(run) {
  const notice = replenishmentNotice(run);
  if (notice) return notice.detail;
  if (run.code !== "inventory_empty" && run.code !== "inventory_limited") return "";
  const stock = run.stockShortfall;
  const partialPlan = limitedPreviewWithAccounts(run) ? "本次候选只能补足部分缺口。" : "";
  if (!Number.isInteger(stock?.total)) return partialPlan || reasonText(run.code, run.target);
  if (!partialPlan && stock.total === 0) return "本轮本地库存为 0 条，可以导入凭证参与补充。";
  const counts = [(partialPlan ? "本轮凭证库存为 " : "本轮本地库存 ") + amount(stock.total, "条")];
  if (stock.pending > 0) counts.push("待启用 " + amount(stock.pending, "条"));
  if (stock.paused > 0) counts.push("已暂停 " + amount(stock.paused, "条"));
  const reason = partialPlan || (run.code === "inventory_limited" ? "可领取的凭证只能补足部分缺口。" : "当前目标没有可领取的补充凭证。");
  return counts.join("，") + "。" + reason;
}

// A combined run's top-level counters describe replenishment. Never use them
// to fill a missing cleanup-stage counter or to replace that stage's failure.
export function maintenanceStage(run, cleanup) {
  const stage = (cleanup ? run.cleanupStage : run.replenishStage) || {};
  const conflict = cleanup && inconsistentCleanup(run);
  return {...run, ...stage, action:cleanup ? "auto-cleanup" : "automatic", code:stage.code || "not_attempted", cleanupConflict:conflict,
    replenishmentConflict:!cleanup && replenishmentNotice(run)?.conflict,
    planned:stage.planned, dispatched:stage.dispatched, accepted:stage.accepted, cleaned:conflict ? undefined : stage.cleaned,
    cleanupDispatched:stage.dispatched, pending:stage.pending, remaining:stage.remaining,
    httpStatus:stage.httpStatus, inspectionCode:stage.inspectionCode};
}

export const reviewSettingText = review => review?.enabled ? `每条额外复核 ${review.count} 次，每次间隔 ${review.intervalSeconds} 秒` : "关闭";
export const reviewProgressText = review => `上传前复核第 ${review.attempt}/${review.count} 次，间隔 ${review.intervalSeconds} 秒`;

export function accountWaitWarning(run) {
  if (run.code === "waiting_account" && !validAccountWaitReceipt(run))
    return "账号等待状态与原任务回执不一致。请按原操作编号重新读取。";
  if (isAccountWaitEnd(run.code) && !validAccountWaitReceipt(run))
    return "结束等待的完成时间或原任务回执无法核实。请按原操作编号重新读取，勿重复提交。";
  if (run.finishedAt !== undefined && run.code !== "account_wait_ended_review" &&
      ["execute","automatic","auto-maintain"].includes(run.action) && hasPendingAccountTransfer(run))
    return "原上传的本地交接仍待核实。请按原操作编号重新读取，勿重复发送。";
  return "";
}

export function outcome(run) {
  if (run?.action === "pool-inspection") {
    const result = pipelineOutcome(run);
    if (run.pipeline?.phase === "settled" && result.tone === "neutral" && run.maintenanceRun) {
      const child = outcome(run.maintenanceRun);
      if (child.detail) return {label:"本轮已结案，" + child.label, tone:child.tone};
      if (["low", "danger", "unknown"].includes(child.tone)) return {label:"本轮已结案，需关注", tone:"low"};
    }
    return result;
  }
  if (run.action === "delete-account" && !consistentSelectedDeletion(run))
    return {label:"删除回执待核实", tone:"unknown", warning:"删除回执不完整或存在冲突。请按原操作编号重新读取并核对远端账号，勿重复删除。"};
  const warning = accountWaitWarning(run);
  if (warning) return {label:isAccountWaitEnd(run.code) ? "结束等待的结果待核实" : "账号等待状态待核实", tone:"unknown", warning};
  if (interruptedAccountTransfer(run)) return {label:"本地交接待核实",tone:"low"};
  if (runInProgress(run)) return {label:run.code === "waiting_account" ? "等待账号结案" : "运行中", tone:"running"};
  // Older histories may omit the timestamp. Do not normalize impossible
  // completion dates into evidence for a successful outcome.
  if (run.finishedAt !== undefined && !inventoryTime(run.finishedAt))
    return {label:"完成时间待核实", tone:"unknown", warning:"记录的完成时间无效，操作结果待核实。请按原操作编号重新读取。"};
  // Restart can preserve a matching deletion receipt without a finish time.
  // Keep the recorded result and account, but flag the missing completion.
  if (run.action === "delete-account" && run.code === "delete_confirmed") {
    const undatedDeletion = run.finishedAt === undefined;
    return {label:"所选远端账号已删除", tone:undatedDeletion ? "low" : "good", undatedDeletion};
  }
  if (inconsistentCleanup(run)) return {label:"清理回执待核实", tone:"unknown"};
  const code = runReason(run);
  if (isAccountWaitEnd(code)) {
    return code === "account_wait_ended_review"
      ? {label:"补号等待已结束，结果待核实", tone:"low"}
      : {label:"补号等待已结束", tone:"neutral"};
  }
  if (code === "account_recovery_complete") {
    return run.pending > 0 || !run.finishedAt
      ? {label:"账号回执已恢复，结果待核实", tone:"low"}
      : {label:"账号回执已恢复", tone:"neutral"};
  }
  const notice = replenishmentNotice(run);
  if (notice) return notice;
  if (code === "saved_waiting_quota_reading") return {label:"已保存，等待新额度读数", tone:"neutral"};
  if (code === "count_satisfied_pending_visibility") return {label:"已保存，等待列表更新", tone:"neutral"};
  if (code === "remote_binding_confirmed" && run.uploadReadback?.code === code) {
    // One confirmed delivery does not settle the other checks in this run.
    if (run.pending > 0) return {label:"部分完成，待核实", tone:"low"};
    if (run.action === "auto-maintain") {
      const {cleanupStage:cleanup, replenishStage:replenishment} = run;
      if (cleanup?.pending > 0 || replenishment?.pending > 0)
        return {label:"部分完成，待核实", tone:"low"};
      if (cleanup?.inspectionCode || replenishment?.inspectionCode ||
          cleanup && !["automatic_disabled","cleanup_complete"].includes(cleanup.code))
        return {label:"巡检完成，需关注", tone:"low"};
    }
    return {label:"已核实保存", tone:"good"};
  }
  if (run.action === "auto-maintain" && ["automatic_complete", "automatic_attention"].includes(run.code)) {
    const stages = [maintenanceStage(run, true), maintenanceStage(run, false)];
    const [cleanup, replenishment] = stages;
    if (run.pending === replenishment.pending && cleanup.pending === 0 && !cleanup.inspectionCode && !replenishment.inspectionCode &&
        ["automatic_disabled","cleanup_complete","cleanup_limit"].includes(cleanup.code) && runReason(replenishment) === "cpa_saved_health_pending") {
      return outcome(replenishment);
    }
    if (run.pending > 0 || stages.some(stage => stage.pending > 0)) return {label:"部分完成，待核实", tone:"low"};
    const attention = run.code === "automatic_attention" || stages.some(stage => stage.inspectionCode ||
      ["low", "danger", "unknown", "running"].includes(outcome(stage).tone));
    return attention ? {label:"巡检完成，需关注", tone:"low"} : {label:"巡检完成", tone:"good"};
  }
  if (run.code === "manual_upload_complete" && run.accepted > 0) return {label:"上传成功", tone:"good"};
  if (run.action === "preview" && code === "verification_pending" && replenishPreview(run).planned !== null)
    return {label:"预览已生成", tone:"neutral"};
  if (limitedPreviewWithAccounts(run)) return {label:"补充候选不足", tone:"low"};
  // Observations report current conditions; outstanding dispatches are a separate count.
  const confirmedObservation = run.action === "observe" && run.observation?.complete && run.observation.reason === run.code;
  if (!confirmedObservation && run.pending > 0 && (["cleanup_complete","satisfied","count_satisfied_quota_unsupported"].includes(code) || settledAdvanceCodes.has(code)))
    return {label:"部分完成，待核实", tone:"low"};
  if (run.code === "satisfied" && run.accepted > 0) return {label:"补充后达标", tone:"good"};
  if (run.accepted > 0 && settledAdvanceCodes.has(code)) return {label:"补充已完成", tone:"good"};
  const labels = {
    delete_account_unavailable:["所选账号需重新核对","low"],
    delete_account_not_found_or_forbidden:["账号不存在或缺少删除权限","low"], delete_rejected:["删除被拒绝","danger"],
    delete_unsent:["删除请求未发送","low"], delete_unknown:["删除结果待核实","low"],
    satisfied:["条件已达标","good"], gap_rechecked:["已无缺口","good"],
    count_satisfied_quota_unsupported:["数量已达标","good"], quota_unsupported:["额度条件不可用","neutral"],
    manual_upload_complete:["上传已核实","good"], manual_upload_partial:["部分完成","low"],
    plan_ready:["预览已生成","neutral"], cleanup_plan_ready:["预览已生成","neutral"],
    cleanup_complete:["清理巡检完成","neutral"], cleanup_limit:["达到清理上限","low"],
    count_low:["数量不足","low"], quota_low:["额度不足","low"], count_and_quota_low:["数量与额度不足","low"],
    advance_ready:["符合提前补充条件","neutral"], advance_limit_zero:["提前名额为零","neutral"],
    advance_batch_limit:["本批提前补充已达上限","good"], advance_waiting:["等待提前窗口","neutral"],
    advance_time_unknown:["上传时间未知","neutral"], advance_already_handled:["本批账号已处理","good"],
    advance_headroom_full:["提前数量已足够","good"], advance_waiting_for_count:["先补足数量目标","neutral"],
    advance_count_incomplete:["提前数量待核实","low"], advance_verification_pending:["提前上传待核实","low"],
    advance_state_unavailable:["提前补充记录不可读","danger"],
    inventory_empty:["无可补充凭证","low"], inventory_limited:["可补充凭证不足","low"],
    round_limit:["达到单轮上限","low"], total_limit:["达到总量上限","low"],
    cooldown:["冷却中","neutral"], disabled:["策略已关闭","neutral"],
    automatic_disabled:["已关闭","neutral"], automatic_target_changed:["已切换目标，本轮已停止","neutral"], not_attempted:["未执行","low"],
    maintenance:["维护中","neutral"], paused:["已暂停","neutral"],
    management_denied:["管理连接被拒绝","danger"], management_unauthorized:["管理密钥无效","danger"],
    management_forbidden:["管理权限不足","danger"], management_locked:["管理服务已锁定","danger"], observation_failed:["观察失败","danger"],
    upload_rejected:["上传被拒绝","danger"], cleanup_blocked:["清理未执行","low"], cleanup_unsupported:["自动清理不支持","neutral"],
    cleanup_local_unavailable:["本地资料无法核实，已停止清理","danger"],
    cleanup_evidence_unavailable:["清理依据待核实","low"], cleanup_verification_pending:["删除结果待核实","low"], cleanup_account_changed:["账号已变化，未清理","low"],
    cpa_saved_health_pending:["已上传凭证等待健康核实","low"],
    saved_scope_check_failed:["历史上传核对失败","low"], verification_pending:["等待核实","low"], upload_result_unknown:["上传待核实","low"],
    quota_incomplete:["额度待核实","low"], count_incomplete:["数量待核实","low"],
    incomplete:["范围待核实","low"], interrupted_check_receipts:["运行已中断","low"],
    local_commit_pending:["本地记录待恢复","low"], revision_changed:["配置已变化","neutral"],
    connection_required:["待配置连接","neutral"], upload_unsent:["尚未上传","low"],
    remote_exists:["远端已存在","neutral"], authorization_expired:["授权已过期","low"],
    quality_gate_blocked:["质量检查未通过","low"], refresh_rejected:["刷新被拒绝","danger"],
    quality_probe_http_402:["模型检查返回 HTTP 402，未发送","danger"],
    quality_settings_unavailable:["质量策略不可读","danger"], run_timeout:["本轮超时结束","low"],
    refresh_result_unknown:["刷新待核实","low"], refresh_save_pending:["新授权待保存","low"],
    material_unreadable:["材料无法读取","danger"], material_missing:["材料缺失","danger"],
    inventory_unavailable:["库存无法读取","danger"], inventory_conflict:["库存状态已变化","low"],
    account_busy:["账号正在处理","neutral"], account_guard_blocked:["账号操作冲突","low"],
    account_prepare_unconfirmed:["账号准备待核实","low"], account_preparation_mismatch:["准备回执不一致","low"],
    account_upload_unknown:["账号上传待核实","low"], account_preparation_review:["账号准备需核对","low"],
    delete_result_unknown:["清理待核实","low"], local_write_failed:["本地写入失败","danger"],
    range_incomplete:["范围待核实","low"], identity_conflict:["身份冲突","low"],
  };
  const [label, tone] = Object.hasOwn(labels, code) ? labels[code] : codeText(code) ? ["未完成","low"] : ["结果待核实","unknown"];
  return {label, tone};
}

export function comparison(observation, policy, kind) {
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
  else if (enabled === true) { verdict = "待核实"; tone = "unknown"; }
  const gap = low && enabled && hasTarget ? configured - value : 0;
  return {
    value: complete ? amount(value, unit) : unsupported ? "接口未提供" : observation ? "待核实" : "未取得",
    target: hasTarget ? targetLabel + " " + amount(configured, unit) : targetLabel + "未记录",
    verdict, tone,
    deficit: gap > 0 ? amount(gap, count ? "条" : "个百分点") : "",
  };
}

export function observedValue(observation) {
  if (Number.isInteger(observation?.observedRecords)) return amount(observation.observedRecords, "条");
  if (observation) return observation.complete ? "未记录" : "待核实";
  return "未取得";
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
