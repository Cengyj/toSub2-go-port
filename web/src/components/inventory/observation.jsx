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

export function Observation({observation, policy, target, refreshButton}) {
  const [page,setPage] = useState(1);
  const rows = (observation?.records || []).filter(row => row.inScope !== false);
  const effectivePage = Math.min(page, Math.max(1, Math.ceil(rows.length/25)));
  const asOf = observation?.at || observation?.observedAt;
  const observed = Boolean(asOf && !String(asOf).startsWith("0001-"));
  const plans = Object.entries(observation?.plans || {});
  const scope = target === "cpa" ? "CPA 不支持分组" : policy.groupId ? "号池 " + policy.groupId : "密钥可见的全部号池及未分组账号";
  const source = sourceScopes[(observed ? observation.sourceScope : policy.sourceScope) || "all"];
  const incomplete = observed && !observation.complete;
  const quotaIncomplete = observed && !observation.quotaComplete;
  const reason = observed && observation.reason;
  const reasonWarning = reason !== "satisfied";
  const countMeasured = observed && observation.countComplete && Number.isFinite(observation.normal);
  const quotaMeasured = observed && observation.quotaComplete && Number.isFinite(observation.percent);
  const hasReadCount = Number.isInteger(observation?.observedRecords) && observation.observedRecords >= 0;
  const readCountDetail = reason === "observation_stale" ? "上次观察值" : incomplete && hasReadCount ? "已读条目，范围待核实" : "";
  return <section className="inventory-observation" aria-label="远端观察">
    <header className="inventory-observation-header">
      <div><span>{target === "sub2api" ? "OpenAI OAuth" : "Codex OAuth"} 统计范围</span><strong>{source || "来源待核实"} · {scope}</strong></div>{refreshButton}
    </header>
    {observed ? <>
      <div className="inventory-observation-asof"><Clock3 size={13} aria-hidden="true"/>观察时间 <time dateTime={asOf}>{timeText(asOf)}</time></div>
      <dl className="inventory-observation-metrics" aria-label="OAuth 凭证统计">
        <ObservationMetric title="远端 OAuth 记录" value={hasReadCount ? metric(observation.observedRecords) + " 条" : "待核实"} detail={readCountDetail}/>
        <ObservationMetric title="正常凭证" value={countMeasured ? metric(observation.normal) : "待核实"}
          detail={policy.countEnabled ? "数量目标 " + policy.targetCount + " 条" : "数量条件已关闭"} tone={observation.countLow ? "low" : null}/>
        <ObservationMetric title="合计剩余额度" value={quotaMeasured ? metric(observation.percent) + "%" : "待核实"}
          detail={policy.quotaEnabled ? "合计阈值 " + policy.thresholdPercent + "%" : "额度条件已关闭"} tone={observation.quotaLow ? "low" : null}/>
      </dl>
      <dl className="inventory-observation-health" aria-label="OAuth 状态分布">
        <div><dt>异常</dt><dd>{observation.complete ? metric(observation.abnormal) : "待核实"}</dd></div>
        <div><dt>状态未知</dt><dd>{observation.complete ? metric(observation.unknown) : "待核实"}</dd></div>
      </dl>
      {reason && <div className={"inventory-observation-result" + (reasonWarning ? " is-warning" : "")}>
        {reasonWarning ? <CircleAlert size={15} aria-hidden="true"/> : <CheckCircle2 size={15} aria-hidden="true"/>}<span>{reasonText(reason)}</span>
      </div>}
      <Notice warning>{incomplete ? reason !== "observation_stale" && reason !== "management_denied" && "本轮远端观察未完成，请重新刷新观察。"
        : observation.identitiesRedacted ? observation.unknown > 0 && "Sub2API 列表仅提供调度状态，授权健康和剩余额度待核实。"
        : quotaIncomplete && reason !== "quota_incomplete" ? "本轮汇总额度无法确认。可展开各项查看额度窗口。" : ""}</Notice>
      {plans.length > 0 && <div className="inventory-observation-plans"><span>套餐构成</span>{plans.map(([plan,count]) => <span key={plan}>{plan || "未知套餐"} × {count}</span>)}</div>}
      {rows.length > 0 && <details className="inventory-observed-list"><summary>查看 OAuth 账号明细（{rows.length} 条）<ChevronDown size={15} aria-hidden="true"/></summary>
        {rows.slice((effectivePage-1)*25,effectivePage*25).map((row,i) => <details className="inventory-record" key={row.remoteId || i}>
          <summary><span>{target === "sub2api" && row.remoteId ? "账号 #" + row.remoteId : row.email || row.userId || row.remoteId || "身份待核实"}</span><span>{remoteState(row.state).label}</span></summary>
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
