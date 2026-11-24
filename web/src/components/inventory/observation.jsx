import React, { useState } from "react";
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

export function Observation({observation, policy, target}) {
  const [page,setPage] = useState(1);
  const rows = (observation?.records || []).filter(row => row.inScope !== false);
  const effectivePage = Math.min(page, Math.max(1, Math.ceil(rows.length/25)));
  const asOf = observation?.at || observation?.observedAt;
  const plans = Object.entries(observation?.plans || {});
  return <section className="section-card inventory-panel" aria-label="远端观察">
    <div className="inventory-title"><h2>远端观察</h2><time>{timeText(asOf)}</time></div>
    <p className="inventory-muted">范围为目标中的 OpenAI / Codex OAuth 凭证，含其他工具上传的记录。{target === "cpa" ? "CPA 管理列表不提供分组筛选。" : (policy.groupId ? "已选分组 " + policy.groupId + "。" : "当前包含全部分组。")}</p>
    {!observation || !asOf || String(asOf).startsWith("0001-") ? <p className="inventory-empty">尚无可用观察，请刷新远端观察。</p> : <>
      <Notice warning>{!observation.complete ? "目标范围未完整核实，自动修改已暂停。" : !observation.quotaComplete ? "本轮汇总额度无法确认，各窗口详情可在记录中查看。" : ""}</Notice>
      {observation.reason && <Notice warning>{reasonText(observation.reason)}</Notice>}
      <dl className="inventory-compact-facts">
        <div><dt>正常凭证</dt><dd>{observation.countComplete ? metric(observation.normal) : "待核实"} / {policy.targetCount}</dd></div>
        <div><dt>异常</dt><dd>{observation.complete ? metric(observation.abnormal) : "待核实"}</dd></div>
        <div><dt>未知</dt><dd>{observation.complete ? metric(observation.unknown) : "待核实"}</dd></div>
        <div><dt>合计剩余额度</dt><dd>{observation.quotaComplete && Number.isFinite(observation.percent) ? metric(observation.percent) + "%" : "待核实"}</dd></div>
        <div><dt>合计阈值</dt><dd>{policy.quotaEnabled ? policy.thresholdPercent + "%" : "未启用"}</dd></div>
      </dl>
      {plans.length > 0 && <p className="inventory-muted">套餐构成 · {plans.map(([plan,count]) => plan + " × " + count).join(" / ")}</p>}
      <p className="inventory-muted">每个账号取短周期与周窗口中较低的剩余百分比，按独立身份相加。5% + 10% + 8% = 23%。合计可以超过 100%。</p>
      {rows.length > 0 && <details><summary>查看范围内的 {rows.length} 条观察</summary>
        {rows.slice((effectivePage-1)*25,effectivePage*25).map((row,i) => <details className="inventory-record" key={row.remoteId || i}><summary>{row.email || row.userId || row.remoteId || "身份待核实"} · {health[row.state] || "状态未知"}</summary>
          <dl className="inventory-facts"><div><dt>远端编号</dt><dd>{row.remoteId}</dd></div>
            <div><dt>状态原因</dt><dd>{reasonText(row.reason)}</dd></div>
            <div><dt>证据来源</dt><dd>{row.source || "—"}</dd></div>
            <div><dt>授权代际</dt><dd>{row.generation || "待核实"}</dd></div>
            <div><dt>观察时间</dt><dd>{timeText(row.observedAt)}</dd></div>
            <QuotaWindow title="短周期" window={row.short}/><QuotaWindow title="周窗口" window={row.week}/>
          </dl>
        </details>)}
        <Pager page={effectivePage} pageSize={25} total={rows.length} onPage={setPage}/>
      </details>}
    </>}
  </section>;
}
