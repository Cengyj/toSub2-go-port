import React, { useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { CircleAlert, ChevronDown, FileText, RefreshCw, Search, Trash2, X } from "lucide-react";
import { useInventoryAction, useInventoryPage } from "../../hooks/inventory.js";
import { apiFetch } from "../../lib/console.js";
import { useConfirmation } from "../ui.jsx";
import { CopyButton, Notice, Pager } from "./common.jsx";
import { actionNames, historyActivities, runInProgress, targetName, timeText } from "../../lib/inventory.js";
import { consistentManualReceipt } from "../../lib/manualUploadReceipt.js";
import { closedPipelineWaiting, pipelineChildSummary } from "../../lib/poolPipeline.js";
import { amount, cleanupActions, cleanupPreview, comparison, countMetric, inconsistentCleanup, numberText, outcome, quotaLabel, replenishPreview, replenishmentNotice, runCalendar } from "../../lib/inventoryRunPresentation.js";
import { RunExpandedBody } from "./runExpanded.jsx";
import "./runs.css";

const runKey = run => run.target + "/" + run.operationId;
function historyStatus(run) {
  if (run.action === "manual-upload" && !consistentManualReceipt(run))
    return {label:"上传回执待核实", tone:"unknown", warning:"手动上传回执不完整或存在冲突。请按原操作编号重新读取并核对远端记录，勿重复上传。"};
  return outcome(run);
}

function RunMetrics({run, undatedDeletion}) {
  const observation = run.observation || run.initialObservation;
  const facts = [];
  function count(label, value, kind) {
    if (Number.isInteger(value)) facts.push([label, amount(value, "条"), value > 0 ? kind : undefined]);
  }
  function maintenanceCounts(receipt) {
    if (!inconsistentCleanup(receipt)) count("已清理", receipt.cleanupStage?.cleaned ?? receipt.cleaned, "cleanup");
    if (!replenishmentNotice(receipt)?.conflict) count("已补充", receipt.replenishStage?.accepted ?? receipt.accepted, "replenish");
  }
  if (run.action === "pool-inspection") {
    const children = run.pipeline.children;
    const summary = pipelineChildSummary(children,closedPipelineWaiting(run.pipeline));
    count("重登子任务", children.length, "relogin");
    count("已完整结案", summary.settled, "settled");
    if (summary.loginFailed) count("重登失败", summary.loginFailed);
    if (summary.syncFailed) count("回传失败或未执行", summary.syncFailed);
    if (summary.unstarted) count("未执行", summary.unstarted);
    if (run.maintenanceRun) maintenanceCounts(run.maintenanceRun);
  } else if (run.action === "auto-maintain") {
    maintenanceCounts(run);
    if (observation) facts.push([countMetric(observation).label, comparison(observation,run.policySnapshot,"count").value]);
  } else if (run.action === "manual-upload") {
    count("选中", run.planned);
    if (run.accepted > 0 || !runInProgress(run)) count("已保存", run.accepted);
  } else if (run.action === "preview" || run.action === "cleanup-preview") {
    const cleanup = run.action === "cleanup-preview";
    const preview = cleanup ? cleanupPreview(run) : replenishPreview(run);
    if (preview.planned === null) facts.push(["", preview.title]);
    else count(cleanup ? "预计清理" : "预计补充", preview.planned);
  } else if (cleanupActions.has(run.action)) {
    if (run.action === "delete-account" && run.remoteId) facts.push(["账号", "#" + run.remoteId]);
    else if (!inconsistentCleanup(run) && (run.cleaned > 0 || run.code === "cleanup_complete" || run.code === "cleanup_limit")) count("已清理", run.cleaned, "cleanup");
  } else {
    if (run.dispatched > 0 && !replenishmentNotice(run)?.conflict) count("已保存", run.accepted, "replenish");
    if (observation) {
      const visible = observation.countBasis === "visible_oauth_records";
      facts.push([visible ? "可见账号" : countMetric(observation).label, comparison(observation,run.policySnapshot,"count").value]);
      const quota = quotaLabel(observation,run.policySnapshot);
      facts.push([quota === "合计剩余额度" ? "剩余额度" : "额度（旧规则）", comparison(observation,run.policySnapshot,"quota").value]);
    }
  }
  if (undatedDeletion) facts.push(["","完成时间待核实"]);
  if (run.pending > 0) count("待核实",run.pending);
  if (run.remaining > 0 && run.action !== "preview" && run.action !== "cleanup-preview") count("未执行",run.remaining);
  return <span className="rf-metrics">
    {facts.length ? facts.map(([label,value,kind]) => <span className="rf-metric" data-metric={kind} key={label}>
      {label && <span>{label}</span>}<b>{value}</b>
    </span>) : <span className="rf-muted">{runInProgress(run) ? "等待回执" : "—"}</span>}
  </span>;
}

function RunFeedRow({run, status, open, onToggle, clockText, focusedHeading, onReviewWaiting, allowLegacyWait}) {
  const id = useId();
  const heading = useRef(null);
  const key = runKey(run);
  // A split or merge can move a different, keyboard-focused heading.
  // Carry its identity only between detach and attach in the same commit.
  useLayoutEffect(() => {
    const node = heading.current;
    if (focusedHeading.current === key) node.focus({preventScroll:true});
    return () => {
      if (document.activeElement === node) focusedHeading.current = key;
    };
  }, [focusedHeading,key]);
  const clock = clockText(run.at);
  return <article className={open ? "rf-item rf-item--open" : "rf-item"} data-action={run.action} data-operation-id={run.operationId}>
    <button ref={heading} type="button" className="rf-row" id={id + "-heading"} aria-expanded={open} aria-controls={open ? id + "-detail" : undefined} onClick={onToggle}>
      {clock === "—" ? <span className="rf-time">—</span> :
        <time className="rf-time" dateTime={run.at} title={timeText(run.at)}>{clock}</time>}
      <span className="rf-target">{targetName(run.target)}</span>
      {status.warning ? <span className="rf-metrics">—</span> : <RunMetrics run={run} undatedDeletion={status.undatedDeletion}/>}
      <span className="rf-status" data-tone={status.tone}>{status.label}</span>
      <span className="rf-action">{actionNames[run.action] || run.action || "操作未记录"}</span>
      <ChevronDown className="rf-chevron" size={15} aria-hidden="true"/>
      <span className="sr-only">{open ? "收起详情" : "展开详情"}</span>
    </button>
    {open && (status.warning
      ? <div className="rf-body" role="region" id={id + "-detail"} aria-labelledby={id + "-heading"} data-operation-id={run.operationId}>
        <Notice warning>{status.warning}</Notice>
        <code>{run.operationId}</code> <CopyButton value={run.operationId}/>
      </div>
      : <RunExpandedBody run={run} undatedDeletion={status.undatedDeletion} id={id + "-detail"} headingId={id + "-heading"}
          day={new Date().toDateString()} clockText={clockText} onReviewWaiting={onReviewWaiting} allowLegacyWait={allowLegacyWait}/>)}
  </article>;
}

function PageOverview({items, total, filtered, available, statuses}) {
  const stats = [[filtered ? "匹配" : "共",total],["本页运行中",items.filter(runInProgress).length],
    ["本页需关注",items.filter(run => run.pending > 0 || ["low", "danger", "unknown"].includes(statuses.get(run).tone)).length]];
  return <dl className="rf-overview" aria-label="记录概览">{stats.map(([label,value]) =>
    <div key={label}><dt>{label}</dt><dd><strong>{available && Number.isInteger(value) ? numberText.format(value) : "—"}</strong>{label === "共" || label === "匹配" ? " 条" : ""}</dd></div>
  )}</dl>;
}

export function InventoryRuns({token, initialRun, fixedTarget, allowAllTargets = false, unified = false, onReviewWaiting, allowLegacyWait}) {
  const [page,setPage] = useState(1);
  const [target,setTarget] = useState(fixedTarget || initialRun?.target || "");
  const [activity,setActivity] = useState("");
  const [draft,setDraft] = useState(initialRun?.operationId || "");
  const [operationId,setOperationId] = useState(initialRun?.operationId || "");
  const [selection,setSelection] = useState(() => initialRun?.operationId ? {key:runKey(initialRun), section:"initial", open:true} : null);
  const search = useRef(null);
  const focusedHeading = useRef(null);
  const expandedSearch = useRef("");
  useLayoutEffect(() => { focusedHeading.current = null; });
  const pageSize = 15;
  const runs = useInventoryPage(token, unified ? "pool-runs" : "runs", {target,operationId,page,pageSize,...(activity && {activity})});
  const items = runs.data?.items || [];
  const {dayText, clockText} = useMemo(() => runCalendar(runs.timeZone), [runs.timeZone]);
  const statuses = useMemo(() => new Map(items.map(run => [run,historyStatus(run)])), [items]);
  const total = runs.data?.total;
  const loading = runs.loading;
  const confirm = useConfirmation();
  const clearScope = useMemo(() => ({token, target, activity, operationId, draft, page}), [token, target, activity, operationId, draft, page]);
  const clearing = useInventoryAction(clearScope);
  const [feedback,setFeedback] = useState(null);
  const searching = Boolean(activity || operationId || draft.trim());
  async function clearHistory(event) {
    const trigger = event.currentTarget;
    const scope = target || "all";
    const name = target ? targetName(target) : "全部目标（Sub2API 和 CPA）";
    const accepted = await confirm(
      `将清空 ${name} 所有页的已结案记录，保留运行中和待核实的记录。重登失败且未发起上传的记录结案后可归档，上传结果未确认的记录仍保留。清空后仍可按原操作编号查询，不会删除账号或影响巡检任务。`,
      {title:"清空巡检记录？", confirmLabel:"确认清空", danger:true});
    if (!accepted || !trigger.isConnected || trigger.disabled) return;
    // perform checks the initiating scope again after the confirmation.
    await clearing.perform(async signal => {
      setFeedback(null);
      const result = await apiFetch(token, "/api/pool-monitor/runs/clear", {
        method:"POST", body:JSON.stringify({target:scope}), redirect:"error",
        signal:AbortSignal.any ? AbortSignal.any([signal, AbortSignal.timeout(130000)]) : signal,
      });
      if (result.target !== scope || ![result.cleared,result.retained].every(value => Number.isSafeInteger(value) && value >= 0) ||
          result.uncertain !== undefined && result.uncertain !== false || result.ok !== undefined && result.ok !== true ||
          result.success !== undefined && result.success !== true || result.outcome !== undefined && result.outcome !== "completed" ||
          result.error || result.code) {
        throw new Error("清空回执不完整");
      }
      return result;
    }, ({cleared,retained}) => {
      setFeedback({message:`${name}已清空 ${numberText.format(cleared)} 条记录，保留 ${numberText.format(retained)} 条。`});
      setSelection(null);
      if (page === 1) runs.reload();
      else setPage(1);
    }, error => {
      const {status,data} = error;
      let message = "清空结果待核实，请核对刷新后的记录。未自动重试。";
      const refused = error.outcome !== "unknown" && (data?.outcome === undefined || data.outcome === "not_accepted") &&
        (data?.uncertain === undefined || data.uncertain === false);
      if (refused && status === 503 && data?.code === "MAINTENANCE_ACTIVE" && data.outcome === "not_accepted") {
        message = "维护期间未清空记录，请在维护结束后重试。";
      } else if (refused && status >= 400 && status < 500) {
        message = [400,409].includes(status) && data?.error ? error.message : "清空请求被拒绝，请刷新记录后再试。";
      }
      setFeedback({warning:true, message});
      runs.reload();
    });
  }
  useLayoutEffect(() => {
    if (!unified || !operationId) { expandedSearch.current = ""; return; }
    const key = target + "/" + activity + "/" + operationId;
    if (!runs.fresh || items.length !== 1 || expandedSearch.current === key) return;
    // A child or maintenance lookup returns its owning cycle. Open that real
    // parent once, then preserve the operator's expand/collapse choice.
    expandedSearch.current = key;
    setSelection({key:runKey(items[0]), section:dayText(items[0].at), open:true});
  }, [unified, operationId, target, activity, items, runs.fresh, dayText]);
  const groups = [];
  let selectedGroup;
  for (const run of items) {
    const day = dayText(run.at);
    if (groups.at(-1)?.day !== day) groups.push({day,key:day,items:[]});
    const group = groups.at(-1);
    group.items.push(run);
    if (selection && runKey(run) === selection.key) selectedGroup = group;
  }
  // A change of time zone can split or merge days. Keep the selected
  // article under the same React parent, including when it is collapsed.
  if (selectedGroup && selectedGroup.day !== selection.section) {
    const prior = groups.find(group => group.day === selection.section);
    // Insert a new section for any rows left behind. Swapping section
    // keys physically moves the focused subtree and can reset scrolling.
    if (prior) prior.key = "remaining/" + prior.day;
    selectedGroup.key = selection.section;
  }
  function toggle(key, section) {
    setSelection(previous => ({key, section, open:previous?.key !== key || !previous.open}));
  }
  function filter(event) {
    event.preventDefault();
    if (clearing.isBusy()) return;
    setFeedback(null);
    const next = draft.trim();
    if (page === 1 && next === operationId) {
      if (!loading) runs.reload();
      return;
    }
    setSelection(null); setPage(1); setOperationId(next);
  }
  function clear() { setSelection(null); setPage(1); setDraft(""); setOperationId(""); search.current?.focus(); }
  function changePage(value) { setSelection(null); setPage(value); }
  function changeScope(setValue, value) {
    expandedSearch.current = "";
    setFeedback(null); setSelection(null); setPage(1); setValue(value);
  }
  const awaitingPage = !runs.data || ((loading || runs.error) && !items.length);
  const pageHint = runs.error ? "本页结果待核实" : awaitingPage ? "正在核对条数" :
    items.length ? `第 ${(page-1)*pageSize+1}–${(page-1)*pageSize+items.length} 条` : "本页暂无记录";
  const emptyTitle = runs.error ? "本页巡检记录待核实" : awaitingPage ? "正在读取记录…"
    : total > 0 ? "本页暂无记录，请返回上一页。" : activity ? "没有符合筛选条件的巡检记录" :
      operationId ? "未找到此操作编号的记录" : target ? "此目标尚无巡检记录" : "尚无巡检记录";

  return <section className="rf-page" data-history={unified ? "pool" : "inventory"} aria-label={fixedTarget && target ? targetName(fixedTarget) + " 巡检记录" : "全部目标巡检记录"}>
    <div className="rf-collection">
      <header className="rf-heading"><h2>巡检记录</h2>
        <PageOverview items={items} total={total} filtered={Boolean(target || operationId || activity)} available={!awaitingPage} statuses={statuses}/>
        <span className={loading ? "rf-update-note" : "sr-only"} role="status" aria-atomic="true">
          {loading ? "读取中" : runs.error ? "" : items.length ? `巡检记录，共 ${total} 条，${pageHint}` : emptyTitle}
        </span>
      </header>
      <form className="rf-filter" onSubmit={filter} role="search" aria-label="查找巡检记录">
        {fixedTarget && allowAllTargets ? <label className="rf-filter-target rf-filter-scope"><span>记录范围</span>
          <select aria-label="记录范围" title="仅改变历史查询范围，不改变策略或自动巡检目标" value={target ? "current" : "all"} disabled={clearing.busy}
            onChange={event => changeScope(setTarget,event.target.value === "all" ? "" : fixedTarget)}>
            <option value="current">当前目标</option><option value="all">全部目标</option>
          </select>
        </label> : <label className="rf-filter-target"><span className="sr-only">记录目标</span><select aria-label="记录目标" value={target} disabled={Boolean(fixedTarget) || clearing.busy}
          onChange={event => changeScope(setTarget,event.target.value)}>
          <option value="">全部目标</option><option value="cpa">CPA</option><option value="sub2api">Sub2API</option>
        </select></label>}
        {unified && <label className="rf-filter-target rf-filter-activity">
          <select aria-label="操作筛选" title="按巡检中的实际操作筛选记录" value={activity} disabled={clearing.busy}
            onChange={event => changeScope(setActivity,event.target.value)}>
            <option value="">全部记录</option>
            {Object.entries(historyActivities).map(([key,label]) => <option key={key} value={key}>{label}</option>)}
          </select>
        </label>}
        <div className="rf-filter-search">
          <button type="submit" aria-label="查找记录" title="查找记录" disabled={clearing.busy}><Search size={15} aria-hidden="true"/></button>
          <label><span className="sr-only">按操作编号查找</span><input ref={search} type="text" aria-label="按操作编号查找" disabled={clearing.busy}
            value={draft} maxLength={96} pattern="[A-Za-z0-9_\-]{8,96}" placeholder="完整操作编号" title="请输入 8–96 位完整操作编号（字母、数字、下划线或连字符）"
            autoComplete="off" spellCheck={false} onChange={event => setDraft(event.target.value)}/></label>
          {(operationId || draft) && <button type="button" aria-label="清除筛选" title="清除筛选" onClick={clear}><X size={14} aria-hidden="true"/></button>}
        </div>
        {operationId && <span className="rf-active-filter"><span>已筛选</span><code title={operationId}>{operationId}</code></span>}
        <button type="button" className="secondary-button rf-reload" aria-label="读取本地记录" title="刷新记录" disabled={loading || clearing.busy} onClick={runs.reload}><RefreshCw size={15} aria-hidden="true"/><span>刷新记录</span></button>
        {unified && <button type="button" className="secondary-button rf-clear" aria-label="清空记录" title={searching ? "请先清除操作编号并选择全部记录" : "清空所选范围内已结案的记录"}
          disabled={!confirm || !runs.fresh || loading || !(total > 0) || searching || clearing.busy} onClick={clearHistory}>
          <Trash2 size={15} aria-hidden="true"/><span>{clearing.busy ? "清空中…" : "清空记录"}</span>
        </button>}
      </form>
      {feedback && <div className="rf-clear-feedback"><Notice warning={feedback.warning}>{feedback.message}</Notice></div>}
      {runs.error && <div className="rf-error"><Notice warning>{runs.error}{items.length > 0 && " 当前显示上次读取的记录。"}</Notice><button type="button" className="selection-text-button" disabled={loading} onClick={runs.reload}>重新读取</button></div>}
      {items.length > 0 ? <div className="rf-list" aria-busy={loading}>
        {groups.map(group => <section key={group.key} aria-label={group.day}>
          <div className="rf-columns"><h3 className="rf-day">{group.day}</h3><span>目标</span><span>运行摘要</span><span>结果</span><span>操作</span></div>
          {group.items.map(run => {
            const key = runKey(run);
            const open = selection?.key === key && selection.open;
            return <RunFeedRow key={key} run={run} focusedHeading={focusedHeading} clockText={clockText} status={statuses.get(run)} open={open}
              onToggle={() => toggle(key,group.key)} onReviewWaiting={onReviewWaiting} allowLegacyWait={unified && runs.fresh && allowLegacyWait}/>;
          })}
        </section>)}
      </div> : <div className="rf-empty">{runs.error ? <CircleAlert size={22}/> : <FileText size={22}/>}
        <h3>{emptyTitle}</h3>{operationId && runs.data && <button type="button" className="selection-text-button" onClick={clear}>清除筛选</button>}
      </div>}
      {(page > 1 || total > 0) && <footer className="rf-footer"><div className="rf-page-info"><span>{pageHint}</span>
        <span className="rf-update-note">{runs.data?.running ? "运行中，每秒更新" : "每 10 秒更新"}</span></div>
        <Pager page={page} total={runs.fresh ? total : undefined} pageSize={pageSize} onPage={changePage} disabled={loading || clearing.busy}/>
      </footer>}
    </div>
  </section>;
}
