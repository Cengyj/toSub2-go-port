import React from "react";
import { ChevronDown, FileText } from "lucide-react";
import { codeText, reasonText, sourceScopes, timeText } from "../../lib/inventory.js";
import {
  amount, cleanupActions, cleanupPreview, clockText, comparison, countMetric, deficitReasons, numberText,
  observationBreakdown, observationValues, observedValue, quotaLabel, replenishPreview, runReason, scopeText, stockShortfallText
} from "../../lib/inventoryRunPresentation.js";
import { CopyButton, UploadResults } from "./common.jsx";
import "./runExpanded.css";

function ExecutionFacts({run, cleanup, manual}) {
  const counts = [
    [manual ? "选中凭证" : "计划", run.planned],
    ...(cleanup ? [["清理已派发", run.cleanupDispatched], ["已清理", run.cleaned]]
      : [["实际派发", run.dispatched], ["确认保存", run.accepted]]),
    ["待核实操作", run.pending], ["未执行", run.remaining]
  ];
  return <div>
    <dl className="rf-exec-facts" aria-label="执行结果">{counts.map(([label, value]) =>
      <div key={label} data-attention={label === "待核实操作" && value > 0}>
        <dt>{label}</dt><dd>{Number.isInteger(value) ? numberText.format(value) : "—"}</dd>
      </div>)}</dl>
    {run.pending > 0 && <p className="rf-pending-note">待核实数可能包含此前的操作，与本轮已确认数可能重叠。</p>}
  </div>;
}

function ObservationNotes({observation, title, target, countIsVisible}) {
  const notes = [];
  if (!observation.complete && !countIsVisible) notes.push("范围待核实");
  if (observation.complete) {
    if (!observation.countComplete && !countIsVisible && Number.isInteger(observation.normal)) {
      notes.push("已确认正常 " + amount(observation.normal, "条"));
    }
    for (const [label, value] of observationBreakdown(observation, target)) {
      if (Number.isInteger(value)) notes.push(label + " " + amount(value, "条"));
    }
  }
  const plans = Object.entries(observation.plans || {});
  if (plans.length) notes.push("套餐 " + plans.map(([plan, count]) =>
    (plan || "未知套餐") + " × " + numberText.format(count)).join(" · "));
  if (!notes.length) return null;
  return <p className="rf-obs-notes">
    {title && <strong>{title}</strong>}
    {notes.map(note => <span key={note}>{note}</span>)}
  </p>;
}

function ObservationCell({kind, observation, policy, showRules}) {
  if (kind === "records") return <td><span>{observedValue(observation, false)}</span></td>;
  const metric = comparison(observation, policy, kind, false);
  const partial = kind === "count" && observation.countBasis === "visible_oauth_records" &&
    !observation.complete;
  const partialValue = partial && Number.isInteger(observation.observedRecords)
    ? "已读 " + observedValue(observation, false) : null;
  return <td>
    <span>{partialValue || metric.value}</span>
    {partial && <small>范围待核实</small>}
    {showRules && metric.verdict && metric.verdict !== metric.value &&
      <small data-tone={metric.tone}>{metric.verdict}{metric.deficit && " · 还差 " + metric.deficit}</small>}
  </td>;
}

function ObservationTable({first, last, rechecked, policy, target, showRules}) {
  const samples = rechecked
    ? [["起始观察", first], ["派发后核实", last]]
    : [["本轮观察", first]];
  const visibleCount = samples.every(([, obs]) => obs.countBasis === "visible_oauth_records");
  const rows = [
    ...(!visibleCount ? [["records", "OAuth 记录"]] : []),
    ["count", visibleCount ? "可见 OAuth 账号" : countMetric(first).label],
    ["quota", quotaLabel(first, policy)]
  ];
  return <>
    <div className="rf-obs-scroll" data-rechecked={!!rechecked} tabIndex={rechecked ? 0 : undefined}
      role="region" aria-label={rechecked ? "两次观察数据对照，可横向滚动" : "本轮观察数据"}>
      <table className="rf-obs-table" aria-label="数量与额度对照">
        <caption className="sr-only">运行时取得的读数与当时的策略设定</caption>
        <thead><tr><th scope="col">观察项</th>
          {samples.map(([title, obs]) => <th scope="col" key={title}>{title}
            {clockText(obs.at) !== "—" && <time dateTime={obs.at} title={timeText(obs.at)}>{clockText(obs.at)}</time>}
          </th>)}
          {showRules && <th scope="col">当时设定</th>}
        </tr></thead>
        <tbody>{rows.map(([kind, label]) => <tr key={kind} data-metric={kind}>
          <th scope="row">{label}</th>
          {samples.map(([title, obs]) => <ObservationCell key={title} kind={kind} observation={obs} policy={policy} showRules={showRules}/>)}
          {showRules && <td className="rf-rule-value">{kind === "records" ? "—" : comparison(first, policy, kind, false).target}</td>}
        </tr>)}</tbody>
      </table>
    </div>
    {samples.map(([title, obs]) => <ObservationNotes key={title} observation={obs} target={target}
      countIsVisible={visibleCount} title={rechecked ? title : ""}/>)}
  </>;
}

function RunObservation({run, cleanup, running}) {
  const policy = run.policySnapshot;
  const first = run.initialObservation || run.observation;
  const last = run.observation;
  const rechecked = first && last && observationValues.some(key => first[key] !== last[key]);
  const scope = sourceScopes[policy?.sourceScope || first?.sourceScope] || "统计来源未记录";
  return <section className="rf-observation">
    <div className="rf-section-heading">
      <h3>{rechecked ? "观察前后对照" : "远端观察"}</h3>
      <span>{scopeText(run.target, policy)} · {scope}</span>
    </div>
    {first ? <ObservationTable first={first} last={last} rechecked={rechecked} policy={policy}
      target={run.target} showRules={!cleanup}/> : <div className="rf-awaiting">
      <span>{running ? "正在获取远端观察…" : "本轮未取得远端观察数据"}</span>
      {policy && !cleanup && <span>当时设定 · 数量目标 {amount(policy.targetCount, "条")}{policy.countEnabled === false && "（已关闭）"}
        {" · 额度阈值 " + amount(policy.thresholdPercent, "%")}{policy.quotaEnabled === false && "（已关闭）"}</span>}
    </div>}
  </section>;
}

function DiagnosticTime({value, fallback = "未记录"}) {
  if (clockText(value) === "—") return fallback;
  return <time dateTime={value}>{timeText(value)}</time>;
}

function DiagnosticId({value, label}) {
  if (!value) return "—";
  return <div className="rf-id-value">
    <code dir="ltr" title={value}>{value}</code>
    <CopyButton value={value} iconOnly>{label}</CopyButton>
  </div>;
}

function RunDiagnostics({run, running, cleanup}) {
  const policy = run.policySnapshot;
  const hasLimits = policy && !["observe", "manual-upload", "delete-account"].includes(run.action);
  return <details className="rf-diagnostics">
    <summary><FileText size={14} aria-hidden="true"/><span>操作与凭证明细</span><ChevronDown size={14} aria-hidden="true"/></summary>
    <div className="rf-diagnostic-panel">
      <section>
        <h4>运行信息</h4>
        <dl className="rf-diagnostic-facts">
          <div className="rf-operation-id"><dt>操作编号</dt><dd><DiagnosticId value={run.operationId} label="复制操作编号"/></dd></div>
          <div><dt>结果码</dt><dd><code>{codeText(run.code) || "未取得"}</code></dd></div>
          {run.httpStatus > 0 && <div><dt>HTTP 状态</dt><dd>{run.httpStatus}</dd></div>}
          <div><dt>开始时间</dt><dd><DiagnosticTime value={run.at}/></dd></div>
          <div><dt>完成时间</dt><dd><DiagnosticTime value={run.finishedAt} fallback={running ? "运行中" : "未记录"}/></dd></div>
          {run.inspectionCode && <div><dt>巡检状态</dt><dd>{reasonText(run.inspectionCode, run.target)}</dd></div>}
        </dl>
      </section>
      <section>
        <h4>策略配置</h4>
        <dl className="rf-diagnostic-facts">
          <div><dt>策略版本</dt><dd>{run.policyRevision ?? "—"}</dd></div>
          <div><dt>配置版本</dt><dd><DiagnosticId value={run.configRevision} label="复制配置版本"/></dd></div>
          {hasLimits && (cleanup
            ? <div><dt>单轮清理上限</dt><dd>{amount(policy.cleanupLimit, "条")}</dd></div>
            : <><div><dt>单轮派发上限</dt><dd>{amount(policy.roundLimit, "条")}</dd></div>
              <div><dt>远端总量上限</dt><dd>{amount(policy.totalLimit, "条")}</dd></div>
              <div><dt>冷却时间</dt><dd>{amount(policy.cooldownMinutes, "分钟")}</dd></div></>)}
        </dl>
      </section>
    </div>
    {run.claims?.length > 0 && <section className="rf-claims">
      <h4>领取凭证 · {amount(run.claims.length, "条")}</h4>
      <div className="rf-claim-list" role="region" aria-label="领取凭证明细" tabIndex={0}>
        <table><thead><tr><th scope="col">库存编号</th><th scope="col">操作编号</th><th scope="col">授权代际</th></tr></thead>
          <tbody>{run.claims.map(claim => <tr key={claim.operationId}>
            <td data-label="库存编号"><DiagnosticId value={claim.id} label="复制库存编号"/></td>
            <td data-label="操作编号"><DiagnosticId value={claim.operationId} label="复制操作编号"/></td>
            <td data-label="授权代际">{claim.generation ?? "—"}</td>
          </tr>)}</tbody>
        </table>
      </div>
    </section>}
  </details>;
}

export function RunExpandedBody({run, id, headingId}) {
  const manual = run.action === "manual-upload";
  const cleanup = cleanupActions.has(run.action);
  const observe = run.action === "observe";
  const preview = run.action === "preview" ? replenishPreview(run)
    : run.action === "cleanup-preview" ? cleanupPreview(run) : null;
  const running = run.code === "started" || run.code === "running";
  const reason = run.code === "verification_pending" && preview?.reason ? preview.reason : runReason(run);
  return <div className="rf-body" id={id} role="region" aria-labelledby={headingId} data-operation-id={run.operationId}>
    <div className={"rf-detail-intro" + (preview ? " rf-preview" : "")}>
      {preview && <strong className="rf-plan-amount">{preview.title}</strong>}
      <span className="rf-reason">
        {run.action === "delete-account" && run.remoteId && <>远端账号 <bdi>#{run.remoteId}</bdi> · </>}
        {running ? "本轮正在运行，结果将自动更新。" : stockShortfallText(run) || reasonText(reason, run.target)}
      </span>
      {preview && <span>本次预览未执行{cleanup ? "清理" : "上传"}。</span>}
      {deficitReasons.has(run.trigger) && run.trigger !== reason &&
        <span>触发原因 · {reasonText(run.trigger, run.target)}</span>}
      {(observe || preview) && run.pending > 0 && <span className="rf-pending-count">待核实操作 {amount(run.pending, "条")}</span>}
    </div>
    {manual && run.results?.length > 0 && <section className="rf-upload-section" aria-label="本轮上传回执">
      <div className="rf-section-heading"><h3>逐条上传结果</h3><span>{amount(run.results.length, "条")}</span></div>
      <UploadResults results={run.results} target={run.target}/>
    </section>}
    {!observe && !preview && <ExecutionFacts run={run} cleanup={cleanup} manual={manual}/>}
    {!manual && <RunObservation run={run} cleanup={cleanup} running={running}/>}
    <RunDiagnostics run={run} running={running} cleanup={cleanup}/>
  </div>;
}
