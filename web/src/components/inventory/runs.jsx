import React, { useId, useRef, useState } from "react";
import { CircleAlert, ChevronDown, FileText, RefreshCw, Search, X } from "lucide-react";
import { useInventoryRead } from "../../hooks/inventory.js";
import { Notice, Pager } from "./common.jsx";
import { actionNames, targetName, timeText } from "../../lib/inventory.js";
import { amount, cleanupActions, cleanupPreview, clockText, comparison, countMetric, dayText, numberText, outcome, quotaLabel, replenishPreview } from "../../lib/inventoryRunPresentation.js";
import { RunExpandedBody } from "./runExpanded.jsx";
import "./runs.css";

const isRunning = run => run.code === "started" || run.code === "running";
const needsAttention = run => run.pending > 0 || ["low", "danger", "unknown"].includes(outcome(run).tone);

function RunMetrics({run}) {
  const observation = run.observation || run.initialObservation;
  const facts = [];
  function count(label, value) {
    if (Number.isInteger(value)) facts.push([label, amount(value, "条")]);
  }
  if (run.action === "manual-upload") {
    count("选中", run.planned);
    if (run.accepted > 0 || !isRunning(run)) count("已保存", run.accepted);
  } else if (run.action === "preview" || run.action === "cleanup-preview") {
    const cleanup = run.action === "cleanup-preview";
    const preview = cleanup ? cleanupPreview(run) : replenishPreview(run);
    if (preview.planned === null) facts.push(["", preview.title]);
    else count(cleanup ? "预计清理" : "预计补充", preview.planned);
  } else if (cleanupActions.has(run.action)) {
    if (run.action === "delete-account" && run.remoteId) facts.push(["账号", "#" + run.remoteId]);
    else if (run.cleaned > 0 || run.code === "cleanup_complete" || run.code === "cleanup_limit") count("已清理", run.cleaned);
  } else {
    if (run.dispatched > 0) count("已保存", run.accepted);
    if (observation) {
      const visible = observation.countBasis === "visible_oauth_records";
      facts.push([visible ? "可见账号" : countMetric(observation).label, comparison(observation,run.policySnapshot,"count",false).value]);
      const quota = quotaLabel(observation,run.policySnapshot);
      facts.push([quota === "合计剩余额度" ? "剩余额度" : "额度（旧规则）", comparison(observation,run.policySnapshot,"quota",false).value]);
    }
  }
  if (run.pending > 0) count("待核实",run.pending);
  if (run.remaining > 0 && run.action !== "preview" && run.action !== "cleanup-preview") count("未执行",run.remaining);
  return <span className="rf-metrics">
    {facts.length ? facts.map(([label,value]) => <span className="rf-metric" key={label}>
      {label && <span>{label}</span>}<b>{value}</b>
    </span>) : <span className="rf-muted">{isRunning(run) ? "等待回执" : "—"}</span>}
  </span>;
}

function RunFeedRow({run, open, onToggle}) {
  const id = useId();
  const status = outcome(run);
  return <article className={open ? "rf-item rf-item--open" : "rf-item"} data-action={run.action} data-operation-id={run.operationId}>
    <button type="button" className="rf-row" id={id + "-heading"} aria-expanded={open} aria-controls={id + "-detail"} onClick={onToggle}>
      <time className="rf-time" dateTime={run.at} title={timeText(run.at)}>{clockText(run.at)}</time>
      <span className="rf-target">{targetName(run.target)}</span>
      <RunMetrics run={run}/>
      <span className="rf-status" data-tone={status.tone}>{status.label}</span>
      <span className="rf-action">{actionNames[run.action] || run.action || "操作未记录"}</span>
      <ChevronDown className="rf-chevron" size={15} aria-hidden="true"/>
      <span className="sr-only">{open ? "收起详情" : "展开详情"}</span>
    </button>
    {open && <RunExpandedBody run={run} id={id + "-detail"} headingId={id + "-heading"}/>}
  </article>;
}

function PageOverview({items, total, filtered, available}) {
  const stats = [[filtered ? "匹配" : "共",total],["本页运行中",items.filter(isRunning).length],["本页需关注",items.filter(needsAttention).length]];
  return <dl className="rf-overview" aria-label="记录概览">{stats.map(([label,value]) =>
    <div key={label}><dt>{label}</dt><dd><strong>{available && Number.isInteger(value) ? numberText.format(value) : "—"}</strong>{label === "共" || label === "匹配" ? " 条" : ""}</dd></div>
  )}</dl>;
}

export function InventoryRuns({token, initialRun}) {
  const [page,setPage] = useState(1);
  const [target,setTarget] = useState(initialRun?.target || "");
  const [draft,setDraft] = useState(initialRun?.operationId || "");
  const [operationId,setOperationId] = useState(initialRun?.operationId || "");
  const [openKey,setOpenKey] = useState(initialRun ? initialRun.target + "/" + initialRun.operationId : null);
  const search = useRef(null);
  const pageSize = 15;
  const runs = useInventoryRead(token,"runs?"+new URLSearchParams({target,operationId,page,pageSize}));
  const items = runs.data?.items || [];
  const total = runs.data?.total;
  const loading = !runs.fresh && !runs.error;
  const groups = [];
  for (const run of items) {
    const day = dayText(run.at);
    if (groups.at(-1)?.day !== day) groups.push({day,items:[]});
    groups.at(-1).items.push(run);
  }
  function filter(event) {
    event.preventDefault(); setOpenKey(null); setPage(1);
    if (operationId === draft.trim()) runs.reload(); else setOperationId(draft.trim());
  }
  function clear() { setOpenKey(null); setPage(1); setDraft(""); setOperationId(""); search.current?.focus(); }
  function changePage(value) { setOpenKey(null); setPage(value); }
  const emptyTitle = !runs.data ? runs.error ? "暂时无法读取运行记录" : "正在读取记录…"
    : operationId ? "未找到此操作编号的记录" : target ? "此目标尚无运行记录" : "尚无运行记录";

  return <section className="rf-page" aria-label="全部目标运行记录">
    <div className="rf-collection">
      <header className="rf-heading"><h2>运行记录</h2>
        <PageOverview items={items} total={total} filtered={Boolean(target || operationId)} available={Boolean(runs.data)}/>
        {loading && <span className="rf-update-note" role="status">读取中</span>}
      </header>
      <form className="rf-filter" onSubmit={filter} role="search" aria-label="查找运行记录">
        <label className="rf-filter-target"><span className="sr-only">记录目标</span><select aria-label="记录目标" value={target}
          onChange={event => {setOpenKey(null);setTarget(event.target.value);setPage(1);}}>
          <option value="">全部目标</option><option value="cpa">CPA</option><option value="sub2api">Sub2API</option>
        </select></label>
        <div className="rf-filter-search">
          <button type="submit" aria-label="查找记录" title="查找记录"><Search size={15} aria-hidden="true"/></button>
          <label><span className="sr-only">按操作编号查找</span><input ref={search} type="text" aria-label="按操作编号查找"
            value={draft} maxLength={96} pattern="[A-Za-z0-9_\-]{8,96}" placeholder="查找完整操作编号" title="请输入 8–96 位完整操作编号（字母、数字、下划线或连字符）"
            autoComplete="off" spellCheck={false} onChange={event => setDraft(event.target.value)}/></label>
          {(operationId || draft) && <button type="button" aria-label="清除筛选" title="清除筛选" onClick={clear}><X size={14} aria-hidden="true"/></button>}
        </div>
        {operationId && <span className="rf-active-filter"><span>已筛选</span><code title={operationId}>{operationId}</code></span>}
        <button type="button" className="secondary-button rf-reload" aria-label="读取本地记录" title="刷新记录" disabled={loading} onClick={runs.reload}><RefreshCw size={15} aria-hidden="true"/><span>刷新记录</span></button>
      </form>
      {runs.error && <div className="rf-error"><Notice warning>{runs.error}{runs.data && " 当前显示上次读取的记录。"}</Notice><button type="button" className="selection-text-button" onClick={runs.reload}>重新读取</button></div>}
      {items.length > 0 ? <div className="rf-list" aria-busy={loading}>
        {groups.map(group => <section key={group.day} aria-label={group.day}>
          <div className="rf-columns"><h3 className="rf-day">{group.day}</h3><span>目标</span><span>运行摘要</span><span>结果</span><span>操作</span></div>
          {group.items.map(run => {
            const key = run.target + "/" + run.operationId;
            return <RunFeedRow key={key} run={run} open={openKey === key} onToggle={() => setOpenKey(prev => prev === key ? null : key)}/>;
          })}
        </section>)}
      </div> : <div className="rf-empty" role="status">{runs.error ? <CircleAlert size={22}/> : <FileText size={22}/>}
        <h3>{emptyTitle}</h3>{operationId && runs.data && <button type="button" className="selection-text-button" onClick={clear}>清除筛选</button>}
      </div>}
      {(page > 1 || total > 0) && <footer className="rf-footer"><div className="rf-page-info"><span>{items.length ? `第 ${(page-1)*pageSize+1}–${(page-1)*pageSize+items.length} 条` : "本页暂无记录"}</span>
        <span className="rf-update-note">每 10 秒更新</span></div>
        <Pager page={page} total={total} pageSize={pageSize} onPage={changePage} disabled={loading}/>
      </footer>}
    </div>
  </section>;
}
