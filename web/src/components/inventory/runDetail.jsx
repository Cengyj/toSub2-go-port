import React from "react";
import { ChevronLeft, ChevronDown } from "lucide-react";
import { actionNames, codeText, reasonText, sourceScopes, targetName, timeText } from "../../lib/inventory.js";
import { CopyButton, UploadResults } from "./common.jsx";
import { amount, cleanupActions, clockText, comparison, countMetric, deficitReasons, numberText, observationBreakdown, observationValues, observedValue, outcome, quotaLabel, scopeText } from "../../lib/inventoryRunPresentation.js";
import "./runDetail.css";

function CheckSummary({observation, policy, waiting, showRules, rechecked}) {
  const count = comparison(observation, policy, "count", waiting);
  const quota = comparison(observation, policy, "quota", waiting);
  return <span className="inventory-run-metrics" aria-label={rechecked ? "起始观察指标" : "本轮观察指标"}>
    {rechecked && <span className="inventory-run-start-label">起始</span>}
    <span className="inventory-run-record-count">OAuth <b>{observedValue(observation, waiting)}</b>{observation && !observation.complete && " · 范围待核实"}</span>
    {[[countMetric(observation).label, count], [quotaLabel(observation, policy) === "合计剩余额度" ? "额度" : "额度（旧规则）", quota]].map(([label, metric]) =>
      <span className="inventory-run-rule" key={label} title={showRules ? metric.verdict : undefined}>{label} <b>{metric.value}</b>{showRules && <><span className="inventory-run-rule-target"><span className="inventory-run-rule-divider" aria-hidden="true"> / </span>{metric.target}</span>{metric.verdict && metric.verdict !== metric.value && <small>{metric.verdict}</small>}</>}</span>)}
  </span>;
}

function ObservationNotes({observation, title, target}) {
  const plans = Object.entries(observation.plans || {});
  return <p className="inventory-run-evidence">
    <span>{title}</span>
    {!observation.complete && <span>范围待核实</span>}
    {observation.complete && !observation.countComplete && Number.isInteger(observation.normal) && <span>已确认正常 {amount(observation.normal, "条")}</span>}
    {observation.complete && observationBreakdown(observation,target).filter(([,value]) => Number.isInteger(value)).map(([label,value]) =>
      <span key={label}>{label} {amount(value,"条")}</span>)}
    {plans.length > 0 && <span>套餐 {plans.map(([plan,count]) => (plan || "未知套餐") + " × " + numberText.format(count)).join(" · ")}</span>}
  </p>;
}

function ObservationComparison({first, last, rechecked, policy, target, showRules}) {
  if (!first) return null;
  const samples = rechecked ? [first,last] : [first];
  const titles = rechecked ? ["起始观察","派发后核实"] : ["本轮观察"];
  const rows = [["records","OAuth 记录"],["count",countMetric(first).label],["quota",quotaLabel(first, policy)]];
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
    {samples.map((obs,index) => <ObservationNotes key={titles[index]} title={titles[index]} observation={obs} target={target}/>)}
  </section>;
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

function RunOutcome({run}) {
  const status = outcome(run);
  return <span className="inventory-run-status" data-tone={status.tone} title={reasonText(run.code,run.target)}>{status.label}</span>;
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
      <p className="inventory-run-result">{waiting ? "本轮正在运行。" : reasonText(run.code,run.target)}{trigger && <span>触发原因：{reasonText(trigger)}</span>}</p>
      {inspector && observeOnly && run.pending > 0 && <p className="inventory-run-pending-count">待核实操作 {amount(run.pending,"条")}</p>}
      {inspector && !observeOnly && <RunExecution run={run} cleanup={cleanup} manual={manual}/>}
      {!manual && <section className="inventory-run-inspection">
        {inspector && <h3>巡检观察</h3>}
        {inspector && !first && <p className="inventory-run-awaiting">{waiting ? "正在获取本轮观察…" : "本轮未取得远端观察"}</p>}
        <div className="inventory-run-context"><span>{scopeText(run.target, policy)} · {scopeSource}</span></div>
        <ObservationComparison first={first} last={last} rechecked={rechecked} policy={policy} target={run.target} showRules={!cleanup}/>
      </section>}
      {!inspector && !observeOnly && <RunExecution run={run} cleanup={cleanup} manual={manual}/>}
      {manual && run.results?.length > 0 && <section className="inventory-run-upload-details" aria-label="本轮上传回执">
        <h4>逐条上传结果 · {run.results.length} 条</h4>
        <UploadResults results={run.results} target={run.target}/>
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
          {run.httpStatus > 0 && <div><dt>HTTP 状态</dt><dd>{run.httpStatus}</dd></div>}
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
