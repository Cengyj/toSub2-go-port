import React, { useState } from "react";
import { CheckCircle2, ChevronDown, CircleAlert, Clock3 } from "lucide-react";
import { reasonText, remoteState, sourceScopes, timeText } from "../../lib/inventory.js";
import { Notice, Pager } from "./common.jsx";

const metric = value => Number.isFinite(value) ? Number(value.toFixed(4)).toLocaleString("zh-CN", {maximumFractionDigits: 4}) : "待核实";
const windowStatus = {known:"已观察", missing:"缺失", failed:"查询失败", stale:"已过期", unknown:"未知", unsupported:"无适用百分比", not_applicable:"已确认不适用", unlimited:"无限额"};

function QuotaWindow({title, window}) {
  const state = windowStatus[window?.status] || "未知";
  const measured = window?.status === "known" && Number.isInteger(window.remainingBP) && window.remainingBP >= 0 && window.remainingBP <= 10000;
  return <div><dt>{title}</dt><dd>{measured ? metric(window.remainingBP/100) + "%" : window?.status === "known" ? "读数待核实" : state}
    {window?.source && <small>{window.source}</small>}
    {window?.updatedAt && <small>更新于 {timeText(window.updatedAt)}</small>}
    {window?.validUntil && <small>有效至 {timeText(window.validUntil)}</small>}
  </dd></div>;
}

function ObservationMetric({title,value,detail,tone}) {
  return <div className={tone ? "metric-" + tone : undefined}><dt>{title}</dt><dd>{value}</dd>{detail && <dd className="inventory-metric-detail">{detail}</dd>}</div>;
}

function ScopeMismatchNotice({mismatch, complete}) {
  const group = mismatch.groupId > 0;
  const title = group ? "号池 " + mismatch.groupId + " 的读取范围待核实" : complete
    ? "所选号池范围已核实，实例查重待核实" : "Sub2API 实例读取范围待核实";
  const difference = [
    mismatch.realtimeOnly > 0 && "仅实时监控有 " + metric(mismatch.realtimeOnly) + " 条",
    mismatch.visibleOnly > 0 && "仅密钥可见 " + metric(mismatch.visibleOnly) + " 条",
  ].filter(Boolean).join(" · ");
  const guidance = mismatch.visibleOnly > 0
    ? "请刷新远端观察。差异持续时，请在 Sub2API 核对密钥的账号读取权限。"
    : group ? "请在 Sub2API 核对 accounts.read 是否覆盖该号池的 OAuth 账号及分组关系。"
      : "请在 Sub2API 核对 OpenAI 的 accounts.read 是否覆盖所有账号类型、所有号池及未分组账号。";
  return <div className="inventory-scope-diagnostic" role="status">
    <div className="inventory-observation-result is-warning"><CircleAlert size={15} aria-hidden="true"/><strong>{title}</strong></div>
    <p>{group ? "号池账号核对" : "实例账号核对"} · 密钥可见 {metric(mismatch.visible)} 条 · 实时监控 {metric(mismatch.realtime)} 条</p>
    {difference && <p>{difference}</p>}
    <p>库存派发已暂停。{guidance}</p>
  </div>;
}

export function Observation({observation, policy, target, refreshButton}) {
  const [page,setPage] = useState(1);
  const rows = (observation?.records || []).filter(row => row.inScope !== false);
  const effectivePage = Math.min(page, Math.max(1, Math.ceil(rows.length/25)));
  const asOf = observation?.at || observation?.observedAt;
  const observed = Boolean(asOf && !String(asOf).startsWith("0001-"));
  const plans = Object.entries(observation?.plans || {});
  const scope = target === "cpa" ? "CPA 不支持分组" : policy.groupId ? "号池 " + policy.groupId : "整个 Sub2API 实例";
  const source = sourceScopes[(observed ? observation.sourceScope : policy.sourceScope) || "all"];
  const incomplete = observed && !observation.complete;
  const quotaIncomplete = observed && !observation.quotaComplete;
  const reason = observed && observation.reason;
  const mismatch = target === "sub2api" && observation?.scopeMismatch;
  const showReason = reason && !(mismatch && reason === "management_scope_unconfirmed");
  const reasonWarning = reason !== "satisfied";
  const countMeasured = observed && observation.countComplete && Number.isFinite(observation.normal);
  const quotaMeasured = observed && observation.quotaComplete && Number.isFinite(observation.percent);
  return <section className="inventory-observation" aria-label="远端观察">
    <header className="inventory-observation-header">
      <div><span>远端统计范围</span><strong>{source || "来源待核实"} · {scope}</strong></div>{refreshButton}
    </header>
    <p className="inventory-observation-scope">OpenAI / Codex OAuth{target === "sub2api" && observed && observation.identitiesRedacted &&
      (observation.complete ? " · 范围内 " + metric(rows.length) + " 条" : rows.length > 0 && " · 已读到 " + metric(rows.length) + " 条")}</p>
    {observed ? <>
      <div className="inventory-observation-asof"><Clock3 size={13} aria-hidden="true"/>观察时间 <time dateTime={asOf}>{timeText(asOf)}</time></div>
      <dl className="inventory-observation-metrics">
        <ObservationMetric title="正常凭证" value={countMeasured ? metric(observation.normal) : "待核实"}
          detail={policy.countEnabled ? "数量目标 " + policy.targetCount + " 条" : "数量条件已关闭"} tone={observation.countLow ? "low" : null}/>
        <ObservationMetric title="合计剩余额度" value={quotaMeasured ? metric(observation.percent) + "%" : "待核实"}
          detail={policy.quotaEnabled ? "合计阈值 " + policy.thresholdPercent + "%" : "额度条件已关闭"} tone={observation.quotaLow ? "low" : null}/>
        <ObservationMetric title="异常" value={observation.complete ? metric(observation.abnormal) : "待核实"} tone={observation.complete && observation.abnormal > 0 ? "low" : null}/>
        <ObservationMetric title="未知" value={observation.complete ? metric(observation.unknown) : "待核实"}/>
      </dl>
      {showReason && <div className={"inventory-observation-result" + (reasonWarning ? " is-warning" : "")}>
        {reasonWarning ? <CircleAlert size={15} aria-hidden="true"/> : <CheckCircle2 size={15} aria-hidden="true"/>}<span>{reasonText(reason)}</span>
      </div>}
      {mismatch && <ScopeMismatchNotice mismatch={mismatch} complete={observation.complete}/>}
      <Notice warning>{incomplete ? !mismatch && "本轮远端观察未完成，远端修改已暂停。" : observation.identitiesRedacted
        ? !mismatch && "受限密钥可读取调度状态。实例已有 OAuth 账号时，身份和额度待核实，库存派发会暂停。"
        : quotaIncomplete && reason !== "quota_incomplete" ? "本轮汇总额度无法确认。可展开各项查看额度窗口。" : ""}</Notice>
      {plans.length > 0 && <div className="inventory-observation-plans"><span>套餐构成</span>{plans.map(([plan,count]) => <span key={plan}>{plan || "未知套餐"} × {count}</span>)}</div>}
      {rows.length > 0 && <details className="inventory-observed-list"><summary>查看范围内的 {rows.length} 条观察<ChevronDown size={15} aria-hidden="true"/></summary>
        {rows.slice((effectivePage-1)*25,effectivePage*25).map((row,i) => <details className="inventory-record" key={(row.remoteId || "") + ":" + i}>
          <summary><span>{row.email || row.userId || row.remoteId || "身份待核实"}</span><span>{remoteState(row.state).label}</span></summary>
          <dl className="inventory-facts"><div><dt>远端编号</dt><dd>{row.remoteId || "待核实"}</dd></div>
            <div><dt>状态原因</dt><dd>{reasonText(row.reason)}</dd></div>
            <div><dt>证据来源</dt><dd>{row.source || "—"}</dd></div>
            <div><dt>授权代际</dt><dd>{row.generation || "待核实"}</dd></div>
            <div><dt>观察时间</dt><dd>{timeText(row.observedAt)}</dd></div>
            <QuotaWindow title="短周期" window={row.short}/><QuotaWindow title="周窗口" window={row.week}/>
          </dl>
        </details>)}
        {rows.length > 25 && <Pager page={effectivePage} pageSize={25} total={rows.length} onPage={setPage}/>}
      </details>}
    </> : <p className="inventory-observation-empty">尚无远端观察</p>}
    <details className="inventory-quota-help"><summary>额度计算方式</summary><p>每个独立额度身份取短周期与周额度中较低的剩余百分比，再直接相加。5% + 10% + 8% = 23%，合计可超过 100%。</p></details>
  </section>;
}
