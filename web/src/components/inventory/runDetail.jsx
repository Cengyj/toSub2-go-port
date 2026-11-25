import React from "react";
import { ChevronLeft, ChevronDown } from "lucide-react";
import { actionNames, codeText, reasonText, sourceScopes, targetName, timeText } from "../../lib/inventory.js";
import { CopyButton, UploadResults } from "./common.jsx";
import "./runDetail.css";

const numberText = new Intl.NumberFormat("zh-CN", {maximumFractionDigits: 4});
const clockFormat = new Intl.DateTimeFormat("zh-CN", {hour:"2-digit", minute:"2-digit", second:"2-digit", hourCycle:"h23"});
function clockText(at) {
  const date = new Date(at);
  return !at || String(at).startsWith("0001-") || !Number.isFinite(date.getTime()) ? "—" : clockFormat.format(date);
}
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
  return <span className="inventory-run-metrics" aria-label={rechecked ? "起始观察指标" : "本轮观察指标"}>
    {rechecked && <span className="inventory-run-start-label">起始</span>}
    <span className="inventory-run-record-count">OAuth <b>{observedValue(observation, waiting)}</b>{observation && !observation.complete && " · 范围待核实"}</span>
    {[["正常", count], [quotaLabel(observation, policy) === "合计剩余额度" ? "额度" : "额度（旧规则）", quota]].map(([label, metric]) =>
      <span className="inventory-run-rule" key={label} title={showRules ? metric.verdict : undefined}>{label} <b>{metric.value}</b>{showRules && <><span className="inventory-run-rule-target"><span className="inventory-run-rule-divider" aria-hidden="true"> / </span>{metric.target}</span>{metric.verdict && metric.verdict !== metric.value && <small>{metric.verdict}</small>}</>}</span>)}
  </span>;
}

function ObservationNotes({observation, title}) {
  const plans = Object.entries(observation.plans || {});
  return <p className="inventory-run-evidence">
    <span>{title}</span>
    {!observation.complete && <span>范围待核实</span>}
    {observation.complete && !observation.countComplete && Number.isInteger(observation.normal) && <span>已确认正常 {amount(observation.normal, "条")}</span>}
    {observation.complete && Number.isInteger(observation.abnormal) && <span>异常 {amount(observation.abnormal, "条")}</span>}
    {observation.complete && Number.isInteger(observation.unknown) && <span>未知 {amount(observation.unknown, "条")}</span>}
    {plans.length > 0 && <span>套餐 {plans.map(([plan,count]) => (plan || "未知套餐") + " × " + numberText.format(count)).join(" · ")}</span>}
  </p>;
}

function ObservationComparison({first, last, rechecked, policy, showRules}) {
  if (!first) return null;
  const samples = rechecked ? [first,last] : [first];
  const titles = rechecked ? ["起始观察","派发后核实"] : ["本轮观察"];
  const rows = [["records","OAuth 记录"],["count","正常数量"],["quota",quotaLabel(first, policy)]];
  return <section className="inventory-run-observations">
    <table className="inventory-run-comparison" aria-label="数量与额度对照">
      <caption>{samples.map((obs,index) => <span key={titles[index]}>{titles[index]} <time dateTime={obs.at}>{timeText(obs.at)}</time></span>)}</caption>
      <thead><tr><th scope="col">观察项</th>{titles.map(title => <th key={title} scope="col">{title}</th>)}{showRules && <th scope="col">设定</th>}</tr></thead>
      <tbody>{rows.map(([kind,label]) => <tr key={kind} data-metric={kind}>
        <th scope="row">{label}</th>
        {samples.map((obs,index) => {
          const metric = kind === "records" ? null : comparison(obs,policy,kind,false);
          return <td key={titles[index]}><span>{metric ? metric.value : observedValue(obs,false)}</span>{showRules && metric?.verdict && metric.verdict !== metric.value && <small>{metric.verdict}{metric.deficit && " · 还差 " + metric.deficit}</small>}</td>;
        })}
        {showRules && <td>{kind === "records" ? "—" : comparison(first,policy,kind,false).target}</td>}
      </tr>)}</tbody>
    </table>
    {samples.map((obs,index) => <ObservationNotes key={titles[index]} title={titles[index]} observation={obs}/>)}
  </section>;
}

function scopeText(target, policy) {
  if (target === "cpa") return "整个 CPA 实例";
  if (target === "sub2api" && Array.isArray(policy?.groupIds)) {
    return policy.groupIds.length ? "Sub2API 号池 " + policy.groupIds.map(id => "#" + id).join("、") : "Sub2API 未分组账号";
  }
  // Older runs recorded the separate policy filter. Keep its original meaning.
  if (target !== "sub2api" || !Number.isInteger(policy?.groupId)) return "目标范围未记录";
  return policy.groupId > 0 ? "Sub2API 号池 " + policy.groupId : "Sub2API 密钥可见的全部号池及未分组账号";
}

function RunExecution({run, cleanup, manual}) {
  const counts = [
    [manual ? "选中凭证" : "计划", run.planned],
    ...(cleanup ? [["清理已派发", run.cleanupDispatched], ["已清理", run.cleaned]] : [["实际派发", run.dispatched], ["确认保存", run.accepted]]),
    ["待核实操作", run.pending],
    ["未执行", run.remaining],
  ];
  return <dl className="inventory-compact-facts" aria-label="执行结果">
    {counts.map(([label, value]) => <div key={label} className={label === "待核实操作" && value > 0 ? "inventory-run-pending" : undefined}>
      <dt>{label}</dt><dd>{Number.isInteger(value) ? numberText.format(value) : "—"}</dd>
    </div>)}
  </dl>;
}

// These labels describe the recorded operation, never the health of every
// remote credential. Unknown receipts and ongoing work stay distinct.
function outcome(run) {
  if (run.code === "started" || run.code === "running") return {label:"运行中", tone:"running"};
  if (run.pending > 0 && ["cleanup_complete", "satisfied", "manual_upload_complete"].includes(run.code)) {
    return {label:"部分完成，待核实", tone:"low"};
  }
  const labels = {
    satisfied:["条件已达标", "good"], gap_rechecked:["已无缺口", "good"],
    manual_upload_complete:["上传已核实", "good"], manual_upload_partial:["部分完成", "low"],
    plan_ready:["预览已生成", "neutral"], cleanup_plan_ready:["预览已生成", "neutral"],
    cleanup_complete:["清理巡检完成", "neutral"], cleanup_limit:["达到清理上限", "low"],
    count_low:["数量不足", "low"], quota_low:["额度不足", "low"], count_and_quota_low:["数量与额度不足", "low"],
    inventory_empty:["库存不足", "low"], inventory_limited:["库存不足", "low"],
    round_limit:["达到单轮上限", "low"], total_limit:["达到总量上限", "low"],
    cooldown:["冷却中", "neutral"], disabled:["策略已关闭", "neutral"], maintenance:["维护中", "neutral"], paused:["已暂停", "neutral"],
    management_denied:["管理连接被拒绝", "danger"], observation_failed:["观察失败", "danger"],
    upload_rejected:["上传被拒绝", "danger"], cleanup_blocked:["清理未执行", "low"],
    verification_pending:["等待核实", "low"], upload_result_unknown:["上传待核实", "low"],
    quota_incomplete:["额度待核实", "low"], count_incomplete:["数量待核实", "low"], incomplete:["范围待核实", "low"],
    interrupted_check_receipts:["运行已中断", "low"], local_commit_pending:["本地记录待恢复", "low"],
    revision_changed:["配置已变化", "neutral"], connection_required:["待配置连接", "neutral"],
    upload_unsent:["尚未上传", "low"], remote_exists:["远端已存在", "neutral"],
    authorization_expired:["授权已过期", "low"], quality_gate_blocked:["质量检查未通过", "low"],
    refresh_rejected:["刷新被拒绝", "danger"], refresh_result_unknown:["刷新待核实", "low"], refresh_save_pending:["新授权待保存", "low"],
    material_unreadable:["材料无法读取", "danger"], material_missing:["材料缺失", "danger"],
    inventory_unavailable:["库存无法读取", "danger"], inventory_conflict:["库存状态已变化", "low"],
    account_busy:["账号正在处理", "neutral"], account_guard_blocked:["账号操作冲突", "low"],
    delete_result_unknown:["清理待核实", "low"], local_write_failed:["本地写入失败", "danger"],
    range_incomplete:["范围待核实", "low"], identity_conflict:["身份冲突", "low"],
  };
  if (run.code === "satisfied" && run.accepted > 0) return {label:"补充后达标", tone:"good"};
  const [label, tone] = Object.hasOwn(labels, run.code) ? labels[run.code] : codeText(run.code) ? ["未完成", "low"] : ["结果待核实", "unknown"];
  return {label, tone};
}

function RunOutcome({run}) {
  const status = outcome(run);
  return <span className="inventory-run-status" data-tone={status.tone} title={reasonText(run.code)}>{status.label}</span>;
}

function DispatchSummary({run, cleanup, observeOnly}) {
  if (observeOnly) return run.pending > 0 ? <span className="inventory-run-dispatch">待核实操作 {amount(run.pending,"条")}</span> : null;
  const preview = run.action?.includes("preview");
  const parts = preview ? [["计划",run.planned]] : cleanup ? [["已清理",run.cleaned]]
    : run.action === "manual-upload" || run.dispatched > 0 || run.accepted > 0 ? [["已保存",run.accepted]] : [];
  if (run.pending > 0) parts.push(["待核实操作",run.pending]);
  if (run.remaining > 0 && !preview) parts.push(["未执行",run.remaining]);
  return parts.length ? <span className="inventory-run-dispatch">{parts.map(([label,n])=><span key={label}>{label} {amount(n,"条")}</span>)}</span> : null;
}

export function RunDetail({run, showTarget = false, grouped = false}) {
  if (!run?.operationId) return <p className="inventory-muted">尚无运行记录</p>;
  const manual = run.action === "manual-upload";
  const cleanup = cleanupActions.has(run.action);
  const observeOnly = run.action === "observe";
  const waiting = run.code === "started" || run.code === "running";
  const policy = run.policySnapshot;
  const first = run.initialObservation || run.observation;
  const last = run.observation;
  const rechecked = first && last && observationValues.some(key => first[key] !== last[key]);
  return <details className="inventory-run" data-action={run.action}>
    <summary className="inventory-run-summary">
      <span className="inventory-run-description">
        <strong>{actionNames[run.action] || "巡检"}</strong>
        <span className="inventory-run-meta">{showTarget && <span className="inventory-run-target-label">{targetName(run.target)}</span>}
          <time className="inventory-run-time" dateTime={run.at} title={timeText(run.at)}>{grouped ? clockText(run.at) : timeText(run.at)}</time>
        </span>
      </span>
      <span className="inventory-run-brief">
        {manual ? <span className="inventory-run-manual-summary"><span>选中 <b>{amount(run.planned,"条")}</b></span><span>派发 <b>{amount(run.dispatched,"条")}</b></span></span>
          : <CheckSummary observation={first} policy={policy} waiting={waiting} showRules={!cleanup} rechecked={rechecked}/>}
      </span>
      <span className="inventory-run-outcome">
        <RunOutcome run={run}/>
        <DispatchSummary run={run} cleanup={cleanup} observeOnly={observeOnly}/>
      </span>
      <ChevronDown className="inventory-run-chevron" size={16} aria-hidden="true"/>
    </summary>
    <RunContent run={run}/>
  </details>;
}

function RunContent({run, inspector = false}) {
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
  return (
    <div className="inventory-run-body">
      {inspector && <div className="inventory-run-result-title"><RunOutcome run={run}/></div>}
      <p className="inventory-run-result">{waiting ? "本轮正在运行。" : reasonText(run.code)}{trigger && <span>触发原因：{reasonText(trigger)}</span>}</p>
      {inspector && observeOnly && run.pending > 0 && <p className="inventory-run-pending-count">待核实操作 {amount(run.pending,"条")}</p>}
      {inspector && !observeOnly && <RunExecution run={run} cleanup={cleanup} manual={manual}/>}
      {!manual && <section className="inventory-run-inspection">
        {inspector && <h3>巡检观察</h3>}
        {inspector && !first && <p className="inventory-run-awaiting">{waiting ? "正在获取本轮观察…" : "本轮未取得远端观察"}</p>}
        <div className="inventory-run-context"><span>{scopeText(run.target, policy)} · {scopeSource}</span></div>
        <ObservationComparison first={first} last={last} rechecked={rechecked} policy={policy} showRules={!cleanup}/>
      </section>}
      {!inspector && !observeOnly && <RunExecution run={run} cleanup={cleanup} manual={manual}/>}
      {manual && run.results?.length > 0 && <section className="inventory-run-upload-details" aria-label="本轮上传回执">
        <h4>逐条上传结果 · {run.results.length} 条</h4>
        <UploadResults results={run.results}/>
      </section>}
      <details className="inventory-run-diagnostics">
        <summary>操作与凭证明细<ChevronDown size={13} aria-hidden="true"/></summary>
        <dl className="inventory-facts">
          <div><dt>操作编号</dt><dd><code>{run.operationId}</code> <CopyButton value={run.operationId}/></dd></div>
          <div><dt>策略 / 配置版本</dt><dd>{run.policyRevision ?? "—"} / {run.configRevision || "—"}</dd></div>
          {policy && !observeOnly && !manual && <div><dt>{cleanup ? "单轮清理上限" : "派发限制"}</dt>
            <dd>{cleanup ? amount(policy.cleanupLimit, "条") : "单轮 " + amount(policy.roundLimit, "条") + " · 远端总量 " + amount(policy.totalLimit, "条") + " · 冷却 " + amount(policy.cooldownMinutes, "分钟")}</dd>
          </div>}
          <div><dt>结果码</dt><dd>{codeText(run.code) || "未取得"}</dd></div>
          {run.inspectionCode && <div><dt>巡检状态记录</dt><dd>{reasonText(run.inspectionCode)}</dd></div>}
          {run.finishedAt && <div><dt>完成时间</dt><dd><time dateTime={run.finishedAt}>{timeText(run.finishedAt)}</time></dd></div>}
        </dl>
        {run.claims?.length > 0 && <><h4>本轮领取 · {run.claims.length} 条</h4><ul className="inventory-run-claims">{run.claims.map(claim => <li key={claim.operationId}>
          库存 <code>{claim.id}</code> · 授权代际 {claim.generation}<br/>操作 <code>{claim.operationId}</code> <CopyButton value={claim.operationId}/>
        </li>)}</ul></>}
      </details>
    </div>
  );
}

export function RunListEntry({run, selected, onSelect, entryRef}) {
  return <button type="button" ref={entryRef} className="inventory-run-entry" data-operation-id={run.operationId} data-action={run.action}
    aria-pressed={selected} aria-controls="inventory-run-inspector" onClick={onSelect}>
    <span className="inventory-run-description"><strong>{actionNames[run.action] || "巡检"}</strong>
      <time className="inventory-run-time" dateTime={run.at} title={timeText(run.at)}>{clockText(run.at)}</time>
    </span>
    <span className="inventory-run-entry-bottom"><RunOutcome run={run}/><span className="inventory-run-target-label">{targetName(run.target)}</span></span>
  </button>;
}

export function RunInspector({run, headingRef, onBack}) {
  return <article className="inventory-run inventory-run-inspector" id="inventory-run-inspector" data-operation-id={run.operationId} data-action={run.action} aria-label="运行详情">
    <header className="inventory-run-inspector-header">
      <button type="button" className="inventory-run-back" onClick={onBack}><ChevronLeft size={15} aria-hidden="true"/>返回运行列表</button>
      <div className="inventory-run-heading"><h2 ref={headingRef} tabIndex={-1}>{actionNames[run.action] || "巡检"}</h2>
        <span>{targetName(run.target)}<span aria-hidden="true"> / </span><time dateTime={run.at}>{timeText(run.at)}</time></span>
      </div>
    </header>
    <RunContent run={run} inspector/>
  </article>;
}
