import React, { useMemo, useState } from "react";
import { Activity, CheckCircle2, ChevronDown, CircleAlert, CircleHelp, Clock3 } from "lucide-react";
import { reasonText, remoteState, sourceScopes, timeText } from "../../lib/inventory.js";
import { accountStatusLabels, advanceAmount, countMetric, observationBreakdown, quotaUnsupported } from "../../lib/inventoryRunPresentation.js";
import { Pager } from "./common.jsx";
import "./observation.css";

const formatter = new Intl.NumberFormat("zh-CN", {maximumFractionDigits: 4});
const metric = value => Number.isFinite(value) ? formatter.format(value) : "待核实";
const windowStatus = {known:"已观察", missing:"缺失", failed:"查询失败", stale:"已过期", unknown:"未知", unsupported:"无适用百分比", not_applicable:"已确认不适用", unlimited:"无限额"};
const sourceLabel = source => ({sub2_scoped_account:"Sub2API 账号列表", sub2_quota_snapshot:"Sub2API 额度快照", cpa_codex_wham:"CPA · Codex 额度接口"})[source] || source;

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

function ConditionReading({title, value, unit, measured, enabled, goal, goalLabel, inactiveLabel, low, missing = "待核实", note}) {
  return <div className="observation-condition" data-low={enabled && measured && low}>
    <dt>{title}</dt>
    <dd className="observation-condition-value" data-measured={measured}>
      {measured ? <>{metric(value)}{unit === "%" && <small>%</small>}</> : missing}
    </dd>
    <dd className="observation-condition-target">
      {enabled ? <>{goalLabel} <bdi>{metric(goal)}{unit === "%" ? "%" : " 条"}</bdi>{note && <> · {note}</>}</> : inactiveLabel}
    </dd>
  </div>;
}

function observationReason(observation, policy) {
  const reason = observation?.reason;
  if (reason !== "satisfied" && reason !== "count_satisfied_quota_unsupported") return reason;
  if (observation.complete !== true) return "range_incomplete";
  if (policy.countEnabled && !observation.countComplete) return "count_incomplete";
  if (reason === "satisfied" && policy.quotaEnabled && !observation.quotaComplete) return "quota_incomplete";
  return reason;
}

function ObservationResult({reason, policy, target, noQuotaReadings}) {
  if (!reason) return null;
  if (noQuotaReadings && ["quota_incomplete","count_satisfied_quota_unsupported","quota_unsupported"].includes(reason)) return null;
  let detail = "";
  if (["management_denied", "management_forbidden", "management_unauthorized"].includes(reason)) {
    detail = "请在服务配置中核对管理密钥，再刷新观察。";
  }
  const conditionsOff = reason === "satisfied" && !policy.countEnabled && !policy.quotaEnabled && !policy.advanceEnabled;
  const tone = conditionsOff ? "neutral" : reason === "satisfied" ? "good" : "attention";
  const Icon = conditionsOff ? Activity : tone === "good" ? CheckCircle2 : CircleAlert;
  const label = conditionsOff ? "补充条件均已关闭" : reason === "satisfied" ? "策略已达标" : reasonText(reason,target);
  return <div className="observation-result" data-tone={tone}>
    <Icon size={16} aria-hidden="true"/>
    <div><strong>{label}</strong>{detail && <p>{detail}</p>}</div>
  </div>;
}

function AccountReadings({rows, target, previous, quotaUnsupported}) {
  const [page,setPage] = useState(1);
  const [expanded,setExpanded] = useState(false);
  const pageSize = expanded ? 25 : 5;
  const effectivePage = Math.min(page, Math.max(1, Math.ceil(rows.length / pageSize)));
  const sub2 = target === "sub2api";
  return <section className="inventory-observed-list observation-account-list" aria-label="OAuth 账号明细">
    <div className="observation-column-labels">
      <span>{sub2 ? "账号" : "凭证"}</span><span>{sub2 ? "账号状态 / 调度" : "巡检状态"}</span>
      <div><span>观察时间</span>
        {rows.length > 5 && <button type="button" className="selection-text-button" aria-expanded={expanded}
          onClick={() => { setExpanded(!expanded); setPage(1); }}>{expanded ? "只看前 5 条" : "查看全部"}</button>}
      </div>
    </div>
    {rows.slice((effectivePage - 1) * pageSize, effectivePage * pageSize).map((row, i) => {
      const state = remoteState(row.state);
      const observedAt = timeText(row.observedAt);
      const account = row.account;
      const status = accountStatusLabels[account?.status] || "未记录";
      const scheduling = account?.schedulable === true ? "开启" : account?.schedulable === false ? "关闭" : "未记录";
      const listOnly = quotaUnsupported && row.source === "sub2_scoped_account" &&
        [row.short, row.week].every(window => !window?.status || window.status === "unknown");
      const label = sub2
        ? account?.name || (row.remoteId && "账号 #" + row.remoteId) || "未命名账号"
        : row.email || row.userId || row.remoteId || "身份待核实";
      return <details className="inventory-record observation-account" key={row.remoteId || i}>
        <summary><span><bdi>{label}</bdi></span><span className="observation-account-reading">
          <span className="observation-account-state" data-tone={previous || sub2 ? undefined : state.tone}>{previous && "上次观察 · "}{sub2 ? status : state.label}</span>
          {sub2 && typeof account?.schedulable === "boolean" && <small>调度{scheduling}</small>}
          {row.upstreamStatus >= 400 && <small>账号错误 HTTP {row.upstreamStatus}</small>}
        </span>
          <span className="observation-row-time">{observedAt}</span><ChevronDown className="observation-chevron" size={13} aria-hidden="true"/></summary>
        <dl className="inventory-facts">
          <div><dt>远端编号</dt><dd>{row.remoteId || "待核实"}</dd></div>
          {account && <>
            <div><dt>号池</dt><dd>{Array.isArray(account.groupIds) ? account.groupIds.map(id => "#" + id).join("、") || "未分组" : "未记录"}</dd></div>
            <div><dt>账号状态</dt><dd>{status}</dd></div>
            <div><dt>调度开关</dt><dd>{scheduling}</dd></div>
            {Number.isInteger(account.concurrency) && <div><dt>并发数</dt><dd>{account.concurrency}</dd></div>}
            {Number.isInteger(account.priority) && <div><dt>优先级</dt><dd>{account.priority}</dd></div>}
            {Number.isInteger(account.loadFactor) && <div><dt>负载因子</dt><dd>{account.loadFactor}</dd></div>}
          </>}
          {sub2 && <div><dt>授权健康</dt><dd>{["normal","authorization_rejected","irrecoverable"].includes(row.state) ? state.label : "未核实"}</dd></div>}
          {row.upstreamStatus > 0 && <div><dt>账号上游状态</dt><dd>HTTP {row.upstreamStatus}</dd></div>}
          {(!sub2 || row.reason !== "scoped_grant_redacted") && <div><dt>{previous ? "上次状态原因" : "状态原因"}</dt><dd>{reasonText(row.reason)}</dd></div>}
          <div><dt>证据来源</dt><dd>{sourceLabel(row.source) || "—"}</dd></div>
          {(row.generation || target !== "sub2api") && <div><dt>授权代际</dt><dd>{row.generation || "待核实"}</dd></div>}
          <div><dt>观察时间</dt><dd>{observedAt}</dd></div>
          {listOnly ? <div><dt>额度窗口</dt><dd>接口未提供</dd></div>
            : <><QuotaWindow title="短周期" window={row.short} previous={previous}/><QuotaWindow title="周窗口" window={row.week} previous={previous}/></>}
        </dl>
      </details>;
    })}
    {expanded && rows.length > pageSize && <Pager page={effectivePage} pageSize={pageSize} total={rows.length} onPage={setPage}/>}
  </section>;
}

function AdvanceReading({advance, previous}) {
  return <section className="observation-advance" aria-label="提前补充观察">
    <h3>提前补充{previous && " · 上次观察"}</h3>
    {advance ? <>
      <dl className="inventory-facts">
        <div><dt>本批上限</dt><dd>{advanceAmount(advance, "limit")}</dd></div>
        <div><dt>已用名额</dt><dd>{advanceAmount(advance, "used")}</dd></div>
        <div><dt>尚未触发的临近账号</dt><dd>{advanceAmount(advance, "eligible")}</dd></div>
        <div><dt>本轮可提前补充</dt><dd>{advanceAmount(advance, "remaining")}</dd></div>
        {advance.unknownTime > 0 && <div><dt>上传时间未知</dt><dd>{advanceAmount(advance, "unknownTime")} · 跳过提前条件</dd></div>}
      </dl>
      <p>{reasonText(advance.reason)}</p>
    </> : <p>等待下一次远端观察核对提前条件。</p>}
  </section>;
}

export function Observation({observation, policy, target, refreshButton, configured = true, fresh = true}) {
  const asOf = observation?.at || observation?.observedAt;
  const observed = typeof asOf === "string" && !asOf.startsWith("0001-") && Number.isFinite(Date.parse(asOf));
  const source = sourceScopes[(observed ? observation.sourceScope : policy.sourceScope) || "all"];
  const records = observation?.records;
  const rows = useMemo(() => Array.isArray(records) ? records.filter(row => row && row.inScope !== false) : [], [records]);
  const plans = Object.entries(observation?.plans || {});
  const count = observation?.observedRecords;
  const ruleCount = countMetric(observation);
  const hasCount = Number.isInteger(count) && count >= 0;
  const expired = observation?.reason === "observation_stale";
  const previous = expired || !fresh;
  const current = !previous && observation?.complete === true;
  const visibleCount = target === "sub2api" && (observation?.countBasis === "visible_oauth_records" ||
    !observation?.countBasis && observation?.identitiesRedacted === true);
  const noQuotaReadings = target === "sub2api" && quotaUnsupported(observation);
  const reason = observationReason(observation,policy);
  const resultInHeader = current && reason === "satisfied";
  const result = observed && !previous && <ObservationResult reason={reason} policy={policy} target={target} noQuotaReadings={noQuotaReadings}/>;
  const breakdown = observed ? observationBreakdown(observation,target) : [];
  const countNote = previous ? "上次观察值"
    : hasCount && !observation.complete ? "已读条目，范围待核实" : "";
  const inlineReadings = observed && visibleCount;
  const context = <div className="observation-context">
    <span>{inlineReadings ? <span className="sr-only">OpenAI OAuth · </span> : target === "sub2api" ? "OpenAI OAuth · " : "Codex OAuth · "}{source || "来源待核实"}</span>
    {observed && <span className="observation-timestamp"><Clock3 size={12} aria-hidden="true"/><span className="sr-only">观察时间</span><time dateTime={asOf} title={new Date(asOf).toLocaleString("zh-CN")}>{timeText(asOf)}</time></span>}
    {observed && previous && <span className="observation-stale">{expired ? reasonText(observation.reason, target) : "上次读取，等待核对本地状态"}</span>}
  </div>;
  const readings = observed && <div className="observation-readings" data-visible-count={visibleCount} role="group" aria-label="OAuth 凭证统计">
    <div className="observation-overview">
      <dl className="observation-record-count">
        <dt>{target === "sub2api" ? "可见 OAuth 账号" : "远端 OAuth 记录"}</dt>
        <dd data-measured={hasCount}>{hasCount ? <>{metric(count)}<small> 条</small></> : "待核实"}</dd>
        {visibleCount && <dd className="observation-count-target">{policy.countEnabled
          ? <>目标 <bdi>{metric(policy.targetCount)} 条</bdi>{current && !resultInHeader && hasCount && observation.countComplete && !observation.countLow && count >= policy.targetCount && <span> · 已达标</span>}</> : "数量条件已关闭"}</dd>}
        {countNote && <dd className={previous ? "sr-only" : "observation-count-note"}>{countNote}</dd>}
      </dl>
    </div>
    <dl className="observation-conditions">
      {!visibleCount && <ConditionReading title={ruleCount.label} value={ruleCount.value} unit="条" measured={Boolean(current && observation.countComplete && Number.isFinite(ruleCount.value))}
        enabled={policy.countEnabled} goal={policy.targetCount} goalLabel="数量目标" inactiveLabel="数量条件已关闭" low={observation.countLow}/>}
      <ConditionReading title="合计剩余额度" value={observation.percent} unit="%" measured={Boolean(current && observation.quotaComplete && Number.isFinite(observation.percent))}
        missing={noQuotaReadings ? "接口未提供" : observation.quotaAvailability === "failed" ? "查询失败" : "待核实"}
        note={noQuotaReadings ? (policy.countEnabled ? "本轮未评估" : "无法按额度补充") : undefined}
        enabled={policy.quotaEnabled} goal={policy.thresholdPercent} goalLabel="阈值" inactiveLabel="额度条件已关闭" low={observation.quotaLow}/>
    </dl>
    {breakdown.length > 0 && <dl className="observation-health" aria-label={target === "sub2api" ? "账号状态分布" : "OAuth 巡检分布"}>
      {breakdown.map(([label,value]) => <div key={label} data-active={observation.complete && label === "异常" && value > 0}>
        <dt>{label}</dt><dd>{observation.complete ? metric(value) : "待核实"}</dd>
      </div>)}
    </dl>}
  </div>;
  return <section className="inventory-observation" aria-label="远端观察">
    <header className="inventory-observation-header" data-inline-readings={inlineReadings} data-stale={previous}>
      <div className="observation-heading">
        <h2>{observed ? "远端观察" : fresh ? "尚无远端观察" : "远端观察待核实"}</h2>
        {!inlineReadings && context}
      </div>
      {inlineReadings && readings}
      {inlineReadings && context}
      {resultInHeader && result}
      {refreshButton}
    </header>
    {!observed && fresh && !configured && <p className="observation-connection-hint">在服务配置中保存连接后即可刷新观察。</p>}
    {observed && <div className="observation-content">
      {!inlineReadings && readings}
      {!resultInHeader && result}
      {policy.advanceEnabled && <AdvanceReading advance={observation.advance} previous={previous}/>}
      {plans.length > 0 && <div className="observation-plans"><span>套餐构成</span>{plans.map(([plan,count]) => <bdi key={plan}>{plan || "未知套餐"} × {metric(count)}</bdi>)}</div>}
      {rows.length > 0 && <AccountReadings rows={rows} target={target} previous={previous} quotaUnsupported={noQuotaReadings}/>}
    </div>}
  </section>;
}

export function QuotaFormula() {
  return <details className="observation-formula">
    <summary><CircleHelp size={15} aria-hidden="true"/><span>额度计算方式</span><ChevronDown className="observation-chevron" size={14} aria-hidden="true"/></summary>
    <p>每个独立额度身份取短周期与周额度中较低的剩余百分比，再直接相加。合计可超过 100%。</p>
    <p className="observation-formula-example">5% + 10% + 8% = 23%</p>
  </details>;
}
