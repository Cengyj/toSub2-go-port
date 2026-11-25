import React, { useState } from "react";
import { Activity, CheckCircle2, ChevronDown, CircleAlert, CircleHelp, Clock3, ListPlus, Search } from "lucide-react";
import { reasonText, remoteState, sourceScopes, timeText } from "../../lib/inventory.js";
import { Pager } from "./common.jsx";
import "./observation.css";

const formatter = new Intl.NumberFormat("zh-CN", {maximumFractionDigits: 4});
const metric = value => Number.isFinite(value) ? formatter.format(value) : "待核实";
const windowStatus = {known:"已观察", missing:"缺失", failed:"查询失败", stale:"已过期", unknown:"未知", unsupported:"无适用百分比", not_applicable:"已确认不适用", unlimited:"无限额"};
const accountStatuses = {active:"已启用", inactive:"已停用", disabled:"已停用", error:"异常", expired:"已到期"};
const sourceLabel = source => ({sub2_scoped_account:"Sub2API 账号列表", cpa_codex_wham:"CPA · Codex 额度接口"})[source] || source;

function QuotaWindow({title, window, previous}) {
  const state = windowStatus[window?.status] || "未知";
  const hasValue = Number.isInteger(window?.remainingBP) && window.remainingBP >= 0 && window.remainingBP <= 10000;
  let reading = state;
  if (window?.status === "known") {
    reading = hasValue ? (previous ? "上次观察 " : "") + metric(window.remainingBP / 100) + "%" : "读数待核实";
  } else if (window?.status === "stale" && hasValue) {
    reading = "已过期（上次 " + metric(window.remainingBP / 100) + "%）";
  }
  return <div><dt>{title}</dt><dd>{reading}
    {window?.source && <small>{sourceLabel(window.source)}</small>}
    {window?.updatedAt && !window.updatedAt.startsWith("0001-") && <small>更新于 {timeText(window.updatedAt)}</small>}
    {window?.validUntil && !window.validUntil.startsWith("0001-") && <small>有效至 {timeText(window.validUntil)}</small>}
  </dd></div>;
}

function ConditionReading({title, value, unit, measured, enabled, goal, goalLabel, inactiveLabel, low}) {
  return <div className="observation-condition" data-low={enabled && measured && low}>
    <dt>{title}</dt>
    <dd className="observation-condition-value" data-measured={measured}>
      {measured ? <>{metric(value)}{unit === "%" && <small>%</small>}</> : "待核实"}
    </dd>
    <dd className="observation-condition-target">
      {enabled ? <>{goalLabel} <bdi>{metric(goal)}{unit === "%" ? "%" : " 条"}</bdi></> : inactiveLabel}
    </dd>
  </div>;
}

function ObservationResult({observation, policy}) {
  const {reason, complete, quotaComplete, unknown, identitiesRedacted} = observation;
  let detail = "";
  if (reason === "management_denied") {
    detail = "请在服务配置中核对管理密钥，再刷新观察。";
  } else if (identitiesRedacted && unknown > 0) {
    detail = "Sub2API 账号列表未提供授权健康和额度读数。";
  } else if (complete && !quotaComplete && reason !== "quota_incomplete") {
    detail = "本轮汇总额度无法确认。可在账号明细中核对额度窗口。";
  }
  if (!reason) return null;
  const conditionsOff = reason === "satisfied" && !policy.countEnabled && !policy.quotaEnabled;
  const tone = conditionsOff ? "neutral" : reason === "satisfied" ? "good" : "attention";
  const Icon = conditionsOff ? Activity : tone === "good" ? CheckCircle2 : CircleAlert;
  return <div className="observation-result" data-tone={tone}>
    <Icon size={16} aria-hidden="true"/>
    <div><strong>{conditionsOff ? "补充条件均已关闭" : reasonText(reason)}</strong>{detail && <p>{detail}</p>}</div>
  </div>;
}

function AccountReadings({rows, target, previous}) {
  const [page,setPage] = useState(1);
  const [expanded,setExpanded] = useState(false);
  const pageSize = expanded ? 25 : 5;
  const effectivePage = Math.min(page, Math.max(1, Math.ceil(rows.length / pageSize)));
  return <section className="inventory-observed-list observation-account-list" aria-label="OAuth 账号明细">
    <header><h3>OAuth 账号明细</h3><span>共 {metric(rows.length)} 条</span>
      {rows.length > 5 && <button type="button" className="selection-text-button" onClick={() => { setExpanded(!expanded); setPage(1); }}>{expanded ? "只看前 5 条" : "查看全部"}</button>}
    </header>
    <div className="observation-column-labels" aria-hidden="true"><span>凭证</span><span>巡检状态</span><span>观察时间</span></div>
    {rows.slice((effectivePage - 1) * pageSize, effectivePage * pageSize).map((row, i) => {
      const state = remoteState(row.state);
      const account = row.account;
      const label = target === "sub2api"
        ? account?.name || (row.remoteId && "账号 #" + row.remoteId) || "未命名账号"
        : row.email || row.userId || row.remoteId || "身份待核实";
      return <details className="inventory-record observation-account" key={row.remoteId || i}>
        <summary><span><bdi>{label}</bdi></span><span className="observation-account-state" data-tone={previous ? undefined : state.tone}>{previous && "上次观察 · "}{state.label}</span>
          <span className="observation-row-time">{timeText(row.observedAt)}</span><ChevronDown className="observation-chevron" size={13} aria-hidden="true"/></summary>
        <dl className="inventory-facts">
          <div><dt>远端编号</dt><dd>{row.remoteId || "待核实"}</dd></div>
          {account && <>
            <div><dt>号池</dt><dd>{account.groupIds?.length ? account.groupIds.map(id => "#" + id).join("、") : "未分组"}</dd></div>
            <div><dt>账号状态</dt><dd>{accountStatuses[account.status] || "未提供"}</dd></div>
            <div><dt>调度开关</dt><dd>{account.schedulable === true ? "开启" : account.schedulable === false ? "关闭" : "未提供"}</dd></div>
            {Number.isInteger(account.concurrency) && <div><dt>并发数</dt><dd>{account.concurrency}</dd></div>}
            {Number.isInteger(account.priority) && <div><dt>优先级</dt><dd>{account.priority}</dd></div>}
            {Number.isInteger(account.loadFactor) && <div><dt>负载因子</dt><dd>{account.loadFactor}</dd></div>}
          </>}
          <div><dt>{previous ? "上次状态原因" : "状态原因"}</dt><dd>{reasonText(row.reason)}</dd></div>
          <div><dt>证据来源</dt><dd>{sourceLabel(row.source) || "—"}</dd></div>
          {(row.generation || target !== "sub2api") && <div><dt>授权代际</dt><dd>{row.generation || "待核实"}</dd></div>}
          <div><dt>观察时间</dt><dd>{timeText(row.observedAt)}</dd></div>
          <QuotaWindow title="短周期" window={row.short} previous={previous}/><QuotaWindow title="周窗口" window={row.week} previous={previous}/>
        </dl>
      </details>;
    })}
    {expanded && rows.length > pageSize && <Pager page={effectivePage} pageSize={pageSize} total={rows.length} onPage={setPage}/>}
  </section>;
}

export function Observation({observation, policy, target, refreshButton, configured = true}) {
  const asOf = observation?.at || observation?.observedAt;
  const observed = Boolean(asOf && !String(asOf).startsWith("0001-"));
  const source = sourceScopes[(observed ? observation.sourceScope : policy.sourceScope) || "all"];
  const rows = (observation?.records || []).filter(row => row.inScope !== false);
  const plans = Object.entries(observation?.plans || {});
  const count = observation?.observedRecords;
  const hasCount = Number.isInteger(count) && count >= 0;
  const previous = observation?.reason === "observation_stale";
  const countNote = previous ? "上次观察值"
    : hasCount && !observation.complete ? "已读条目，范围待核实" : "";
  return <section className="inventory-observation" aria-label="远端观察">
    <header className="inventory-observation-header">
      <div className="observation-heading">
        <h2><Activity size={18} aria-hidden="true"/>远端观察</h2>
        <div className="observation-context">
          <span>{target === "sub2api" ? "OpenAI OAuth" : "Codex OAuth"} · {source || "来源待核实"}</span>
          {observed && <span className="observation-timestamp"><Clock3 size={12} aria-hidden="true"/><span className="sr-only">观察时间</span><time dateTime={asOf} title={new Date(asOf).toLocaleString("zh-CN")}>{timeText(asOf)}</time></span>}
        </div>
      </div>
      {refreshButton}
    </header>
    <div className="observation-content">
      {observed ? <>
        <div className="observation-readings" role="group" aria-label="OAuth 凭证统计">
          <div className="observation-overview">
            <dl className="observation-record-count">
              <dt>远端 OAuth 记录</dt>
              <dd data-measured={hasCount}>{hasCount ? <>{metric(count)}<small> 条</small></> : "待核实"}</dd>
              {countNote && <dd className="observation-count-note">{countNote}</dd>}
            </dl>
            <dl className="observation-health" aria-label="OAuth 状态分布">
              <div data-active={observation.complete && observation.abnormal > 0}><dt>异常</dt><dd>{observation.complete ? metric(observation.abnormal) : "待核实"}</dd></div>
              <div><dt>状态未知</dt><dd>{observation.complete ? metric(observation.unknown) : "待核实"}</dd></div>
            </dl>
          </div>
          <dl className="observation-conditions">
            <ConditionReading title="正常凭证" value={observation.normal} unit="条" measured={Boolean(observation.countComplete && Number.isFinite(observation.normal))}
              enabled={policy.countEnabled} goal={policy.targetCount} goalLabel="数量目标" inactiveLabel="数量条件已关闭" low={observation.countLow}/>
            <ConditionReading title="合计剩余额度" value={observation.percent} unit="%" measured={Boolean(observation.quotaComplete && Number.isFinite(observation.percent))}
              enabled={policy.quotaEnabled} goal={policy.thresholdPercent} goalLabel="合计阈值" inactiveLabel="额度条件已关闭" low={observation.quotaLow}/>
          </dl>
        </div>
        <ObservationResult observation={observation} policy={policy}/>
        {plans.length > 0 && <div className="observation-plans"><span>套餐构成</span>{plans.map(([plan,count]) => <bdi key={plan}>{plan || "未知套餐"} × {metric(count)}</bdi>)}</div>}
        {rows.length > 0 && <AccountReadings rows={rows} target={target} previous={previous}/>}
      </> : <div className="observation-empty">
        <span className="observation-empty-icon"><Search size={22} aria-hidden="true"/></span>
        <div><h3>尚无远端观察</h3><p>{configured ? "刷新观察，获取此范围内的 OAuth 数量、状态和额度。" : "在服务配置中保存目标连接后，即可刷新观察。"}</p></div>
      </div>}
      <details className="observation-formula">
        <summary><CircleHelp size={15} aria-hidden="true"/><span>额度计算方式</span><ChevronDown className="observation-chevron" size={15} aria-hidden="true"/></summary>
        <p>每个独立额度身份取短周期与周额度中较低的剩余百分比，再直接相加。合计可超过 100%。</p>
        <div><ListPlus size={15} aria-hidden="true"/><span>5% + 10% + 8% <b>= 23%</b></span></div>
      </details>
    </div>
  </section>;
}
