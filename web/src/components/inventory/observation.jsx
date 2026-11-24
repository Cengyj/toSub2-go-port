import React, { useState } from "react";
import { Activity, CheckCircle2, ChevronDown, CircleAlert, Clock3 } from "lucide-react";
import { reasonText, timeText } from "../../lib/inventory.js";
import { Notice, Pager } from "./common.jsx";

const metric = value => Number.isFinite(value) ? Number(value.toFixed(4)).toLocaleString("zh-CN", {maximumFractionDigits: 4}) : "待核实";
const health = {
  normal: "正常", authorization_rejected: "上游拒绝授权", irrecoverable: "已确认不可恢复",
  disabled: "已停用或不参与调度", quota_or_rate_limited: "额度耗尽或临时限流",
  query_failed: "查询失败", stale: "观察过期", identity_conflict: "身份冲突", unknown: "状态未知",
};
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
  const scope = target === "cpa" ? "全部授权文件 · CPA 不支持分组" : policy.groupId ? "分组 " + policy.groupId : "全部分组";
  const incomplete = observed && !observation.complete;
  const quotaIncomplete = observed && !observation.quotaComplete;
  const reason = observed && observation.reason;
  const reasonWarning = reason !== "satisfied";
  const countMeasured = observed && observation.countComplete && Number.isFinite(observation.normal);
  const quotaMeasured = observed && observation.quotaComplete && Number.isFinite(observation.percent);
  return <section className="inventory-observation" aria-label="远端观察">
    <header className="inventory-observation-header"><div><h3>远端观察</h3>
      <p>{scope} · OpenAI / Codex OAuth，含其他来源</p></div>{refreshButton}</header>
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
      {reason && <div className={"inventory-observation-result" + (reasonWarning ? " is-warning" : "")}>
        {reasonWarning ? <CircleAlert size={15} aria-hidden="true"/> : <CheckCircle2 size={15} aria-hidden="true"/>}<span>{reasonText(reason)}</span>
      </div>}
      <Notice warning>{incomplete ? "目标范围未完整核实，自动修改已暂停。" : quotaIncomplete && reason !== "quota_incomplete" ? "本轮汇总额度无法确认。可展开各项查看额度窗口。" : ""}</Notice>
      {plans.length > 0 && <div className="inventory-observation-plans"><span>套餐构成</span>{plans.map(([plan,count]) => <span key={plan}>{plan || "未知套餐"} × {count}</span>)}</div>}
      {rows.length > 0 && <details className="inventory-observed-list"><summary>查看范围内的 {rows.length} 条观察<ChevronDown size={15} aria-hidden="true"/></summary>
        {rows.slice((effectivePage-1)*25,effectivePage*25).map((row,i) => <details className="inventory-record" key={(row.remoteId || "") + ":" + i}>
          <summary><span>{row.email || row.userId || row.remoteId || "身份待核实"}</span><span>{health[row.state] || "状态未知"}</span></summary>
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
    </> : <div className="inventory-observation-empty"><Activity size={19} aria-hidden="true"/>
      <div><strong>尚无远端观察</strong><p>刷新后可查看正常数量、汇总额度和各条授权的状态。</p></div>
    </div>}
    <details className="inventory-quota-help"><summary>额度计算方式</summary><p>每个独立额度身份取短周期与周额度中较低的剩余百分比，再直接相加。5% + 10% + 8% = 23%，合计可超过 100%。</p></details>
  </section>;
}
