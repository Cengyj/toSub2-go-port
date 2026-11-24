import React from "react";
import { ChevronDown } from "lucide-react";
import { actionNames, codeText, reasonText, sourceScopes, targetName, timeText } from "../../lib/inventory.js";
import { CopyButton, UploadResults } from "./common.jsx";
import "./runDetail.css";

const numberText = new Intl.NumberFormat("zh-CN", {maximumFractionDigits: 4});
const cleanupActions = new Set(["cleanup", "cleanup-preview", "auto-cleanup"]);
const deficitReasons = new Set(["count_low", "quota_low", "count_and_quota_low"]);
const observationValues = [
  "at", "observedRecords", "complete", "countComplete", "quotaComplete",
  "normal", "abnormal", "unknown", "percent", "reason",
];
function amount(value, unit) {
  if (!Number.isFinite(value)) return "—";
  return numberText.format(value) + (unit === "%" ? "%" : " " + unit);
}

function comparison(observation, policy, kind, waiting) {
  const count = kind === "count";
  const unit = count ? "条" : "%";
  const value = count ? observation?.normal : observation?.percent;
  const complete = (count ? observation?.countComplete : observation?.quotaComplete) && Number.isFinite(value);
  const low = complete && (count ? observation.countLow : observation.quotaLow);
  const enabled = count ? policy?.countEnabled : policy?.quotaEnabled;
  const configured = count ? policy?.targetCount : policy?.thresholdPercent;
  const targetLabel = count ? "目标" : "阈值";
  const hasTarget = Number.isFinite(configured);
  let verdict = "";
  let tone = "";
  if (enabled === false) {
    verdict = "已关闭";
  } else if (low) {
    verdict = "未达标";
    tone = "low";
  } else if (enabled === true && complete) {
    verdict = "已达标";
    tone = "good";
  } else if (enabled === true && !waiting) {
    verdict = "待核实";
    tone = "unknown";
  }
  const gap = low && enabled && hasTarget ? configured - value : 0;
  return {
    value: complete ? amount(value, unit) : observation ? "待核实" : waiting ? "等待观察" : "未取得",
    target: hasTarget ? targetLabel + " " + amount(configured, unit) : targetLabel + "未记录",
    verdict,
    tone,
    deficit: gap > 0 ? amount(gap, count ? "条" : "个百分点") : "",
  };
}

function observedValue(observation, waiting) {
  if (Number.isInteger(observation?.observedRecords)) return amount(observation.observedRecords, "条");
  if (observation) return observation.complete ? "未记录" : "待核实";
  return waiting ? "等待观察" : "未取得";
}

function quotaLabel(observation, policy) {
  return policy || observation?.quotaBasis === "sum" || !observation
    ? "合计剩余额度" : "剩余额度占目标比例（旧规则）";
}

function CheckSummary({observation, policy, waiting, showRules, rechecked}) {
  const count = comparison(observation, policy, "count", waiting);
  const quota = comparison(observation, policy, "quota", waiting);
  const prefix = rechecked ? "起始" : "";
  return <span className="inventory-run-metrics">
    <span className="inventory-run-metric">
      <span className="inventory-run-label">{rechecked ? "起始 OAuth 凭证" : "读到的 OAuth 凭证"}</span>
      <span className="inventory-run-value">{observedValue(observation, waiting)}</span>
      {observation && !observation.complete && Number.isInteger(observation.observedRecords) && <small>范围待核实</small>}
    </span>
    {[["正常数量", count], [quotaLabel(observation, policy), quota]].map(([label, metric]) =>
      <span className="inventory-run-metric" key={label}>
        <span className="inventory-run-label">{prefix}{label}</span>
        <span className="inventory-run-value" data-tone={showRules ? metric.tone : undefined}>{metric.value}</span>
        {showRules && <small>{metric.target}{metric.verdict && <> · <span data-tone={metric.tone}>{metric.verdict}</span></>}</small>}
      </span>)}
  </span>;
}

function ScopeDiagnostic({mismatch}) {
  const group = mismatch.groupId > 0;
  return <div className="inventory-run-scope-note">
    <span>{group
      ? "号池 " + mismatch.groupId + " 列表可见 OAuth " + amount(mismatch.visible, "条") + " · 监控待比对 " + amount(mismatch.realtime, "条")
      : "列表可见 OpenAI 账号 " + amount(mismatch.visible, "条") + " · 实时监控 " + amount(mismatch.realtime, "条") + "（含其他账号类型）"}</span>
    {mismatch.realtimeOnly > 0 && <span>仅见于监控 {amount(mismatch.realtimeOnly, "条")}</span>}
    {mismatch.visibleOnly > 0 && <span>仅见于账号列表 {amount(mismatch.visibleOnly, "条")}</span>}
  </div>;
}

function RunObservation({title, observation, policy, showRules, recheck = false}) {
  if (!observation) return null;
  const count = comparison(observation, policy, "count", false);
  const quota = comparison(observation, policy, "quota", false);
  const plans = Object.entries(observation.plans || {});
  return <section className="inventory-run-observation" aria-label={title}>
    <div className="inventory-run-subheading"><h4>{title}</h4><time dateTime={observation.at}>{timeText(observation.at)}</time></div>
    {recheck && <dl className="inventory-run-observation-values">
      <div><dt>读到的 OAuth 凭证</dt><dd>{observedValue(observation, false)}</dd></div>
      {[["正常数量", count], [quotaLabel(observation, policy), quota]].map(([label, metric]) => <div key={label}>
        <dt>{label}</dt><dd>{metric.value}{showRules && metric.verdict && <span data-tone={metric.tone}> · {metric.verdict}</span>}</dd>
      </div>)}
    </dl>}
    <p className="inventory-run-evidence">
      {showRules && count.deficit && <span>正常数量还差 {count.deficit}</span>}
      {showRules && quota.deficit && <span>合计额度还差 {quota.deficit}</span>}
      {observation.complete && !observation.countComplete && Number.isInteger(observation.normal) && <span>已确认正常 {amount(observation.normal, "条")}</span>}
      {observation.complete && Number.isInteger(observation.abnormal) && <span>异常 {amount(observation.abnormal, "条")}</span>}
      {observation.complete && Number.isInteger(observation.unknown) && <span>未知 {amount(observation.unknown, "条")}</span>}
    </p>
    {plans.length > 0 && <p className="inventory-run-plans">套餐构成 {plans.map(([plan, count]) => (plan || "未知套餐") + " × " + numberText.format(count)).join(" · ")}</p>}
    {observation.scopeMismatch && <ScopeDiagnostic mismatch={observation.scopeMismatch}/>}
  </section>;
}

function scopeText(target, policy) {
  if (target === "cpa") return "整个 CPA 实例";
  if (target !== "sub2api" || !Number.isInteger(policy?.groupId)) return "目标范围未记录";
  return policy.groupId > 0 ? "Sub2API 号池 " + policy.groupId : "整个 Sub2API 实例";
}

function RunExecution({run, cleanup, manual}) {
  const counts = [
    [manual ? "选中凭证" : "计划", run.planned],
    ...(cleanup ? [["清理已派发", run.cleanupDispatched], ["已清理", run.cleaned]] : [["实际派发", run.dispatched], ["确认保存", run.accepted]]),
    ["待核实", run.pending],
    ["未执行", run.remaining],
  ];
  return <dl className="inventory-compact-facts" aria-label="执行结果">
    {counts.map(([label, value]) => <div key={label} className={label === "待核实" && value > 0 ? "inventory-run-pending" : undefined}>
      <dt>{label}</dt><dd>{Number.isInteger(value) ? numberText.format(value) : "—"}</dd>
    </div>)}
  </dl>;
}

export function RunDetail({run, showTarget = false}) {
  if (!run?.operationId) return <p className="inventory-muted">尚无运行记录</p>;
  const manual = run.action === "manual-upload";
  const cleanup = cleanupActions.has(run.action);
  const observeOnly = run.action === "observe";
  const waiting = run.code === "started" || run.code === "running";
  const policy = run.policySnapshot;
  const first = run.initialObservation || run.observation;
  const last = run.observation;
  const rechecked = first && last && observationValues.some(key => first[key] !== last[key]);
  const scopeSource = sourceScopes[policy?.sourceScope || first?.sourceScope] || "统计来源未记录";
  const trigger = deficitReasons.has(run.trigger) && run.trigger !== run.code ? run.trigger : "";
  return <details className="inventory-run">
    <summary className="inventory-run-summary">
      <span className="inventory-run-description">
        <strong>{showTarget && targetName(run.target) + " · "}{actionNames[run.action] || "巡检"}</strong>
        <span className="inventory-run-result">{waiting ? "本轮正在运行" : reasonText(run.code)}</span>
      </span>
      <time dateTime={run.at}>{timeText(run.at)}</time><ChevronDown size={16} aria-hidden="true"/>
      {manual
        ? <span className="inventory-run-manual-summary">选中 {amount(run.planned, "条")} · 确认保存 {amount(run.accepted, "条")}{run.pending > 0 && " · 待核实 " + amount(run.pending, "条")}</span>
        : <CheckSummary observation={first} policy={policy} waiting={waiting} showRules={!cleanup} rechecked={rechecked}/>}
    </summary>
    <div className="inventory-run-body">
      {!manual && <>
        <div className="inventory-run-context"><span>{scopeText(run.target, policy)} · {scopeSource}</span>
          {trigger && <span>触发原因 · {reasonText(trigger)}</span>}
        </div>
        <RunObservation title={rechecked ? "起始观察" : "本轮观察"} observation={first} policy={policy} showRules={!cleanup}/>
        {rechecked && <RunObservation title="派发后核实" observation={last} policy={policy} showRules={!cleanup} recheck/>}
      </>}
      {!observeOnly && <RunExecution run={run} cleanup={cleanup} manual={manual}/>}
      {manual && run.results?.length > 0 && <UploadResults results={run.results}/>}
      {run.claims?.length > 0 && <><h4>本轮领取</h4><ul className="inventory-run-claims">{run.claims.map(claim => <li key={claim.operationId}>
        库存 <code>{claim.id}</code> · 授权代际 {claim.generation}<br/>操作 <code>{claim.operationId}</code> <CopyButton value={claim.operationId}/>
      </li>)}</ul></>}
      <details className="inventory-run-diagnostics">
        <summary>操作详情</summary>
        <dl className="inventory-facts">
          <div><dt>操作编号</dt><dd><code>{run.operationId}</code> <CopyButton value={run.operationId}/></dd></div>
          <div><dt>策略 / 配置版本</dt><dd>{run.policyRevision ?? "—"} / {run.configRevision || "—"}</dd></div>
          {policy && !observeOnly && <div><dt>{cleanup ? "单轮清理上限" : "派发限制"}</dt>
            <dd>{cleanup ? amount(policy.cleanupLimit, "条") : "单轮 " + amount(policy.roundLimit, "条") + " · 远端总量 " + amount(policy.totalLimit, "条") + " · 冷却 " + amount(policy.cooldownMinutes, "分钟")}</dd>
          </div>}
          <div><dt>结果码</dt><dd>{codeText(run.code) || "未取得"}</dd></div>
          {run.inspectionCode && <div><dt>巡检状态记录</dt><dd>{reasonText(run.inspectionCode)}</dd></div>}
          {run.finishedAt && <div><dt>完成时间</dt><dd><time dateTime={run.finishedAt}>{timeText(run.finishedAt)}</time></dd></div>}
        </dl>
      </details>
    </div>
  </details>;
}
