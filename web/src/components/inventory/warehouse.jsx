import React, { useEffect, useRef, useState } from "react";
import { BadgeCheck, CheckCircle2, ChevronRight, CircleAlert, FileText, Filter, HardDrive, Hourglass, KeyRound, Layers3, ListPlus, LoaderCircle, Pause, RefreshCw, X } from "lucide-react";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { inventoryGroups, inventoryRequest, inventoryStates, reasonText, safeFailure, targetName, timeText } from "../../lib/inventory.js";
import { CopyButton, Notice, Pager } from "./common.jsx";
import { droppedFiles, ImportDialog, isFileDrag } from "./import.jsx";
import { InventoryStateBadge, ItemDialog } from "./item.jsx";
import "./warehouse.css";

const initialFilter = {q: "", source: "", state: "", batchId: ""};
const pageSize = 25;
const eligible = state => ["pending", "paused", "available", "needs_update"].includes(state);

const primaryStates = [
  ["待启用", Hourglass, "pending"],
  ["可领取", CheckCircle2, "available"],
  ["已使用", BadgeCheck, "used"],
  ["待核实", CircleAlert, "attention"],
];
const secondaryStates = ["处理中", "需要更新", "已隔离", "已暂停"];

function WarehouseSummary({counts}) {
  // Some states (such as an accepted upload awaiting verification) belong to more than one metric.
  const values = Object.fromEntries(inventoryGroups.map(([label, states]) => [
    label, counts ? states.reduce((sum, state) => sum + (counts[state] || 0), 0) : "—",
  ]));
  return <div className="stock-overview" role="group" aria-label="库存状态汇总">
    <div className="stock-overview-primary">{primaryStates.map(([label, Icon, tone]) =>
      <div className={"stock-metric stock-metric-" + tone} key={label}>
        <div className="stock-metric-copy"><span>{label}</span><strong>{values[label]}</strong></div>
        <Icon size={18} aria-hidden="true"/>
      </div>
    )}</div>
    <dl className="stock-other-metrics">{secondaryStates.map(label =>
      <div key={label}><dt>{label}</dt><dd>{values[label]}</dd></div>
    )}</dl>
  </div>;
}

function StockEmpty({filtered, list, onClear, onImport, onRetry}) {
  if (!list.data || list.error) {
    const Icon = list.error ? CircleAlert : LoaderCircle;
    return <div className="stock-empty" role="status">
      <Icon size={22} className={list.error ? "" : "spin"} aria-hidden="true"/>
      <strong>{list.error ? "库存列表待核实" : "正在读取库存…"}</strong>
      {list.error && <button type="button" className="selection-text-button" onClick={onRetry}>重新读取</button>}
    </div>;
  }
  const Icon = filtered ? Filter : KeyRound;
  return <div className="stock-empty">
    <span className="stock-empty-icon"><Icon size={24} aria-hidden="true"/></span>
    <h3>{filtered ? "当前筛选下没有凭证" : "还没有导入凭证"}</h3>
    <p>{filtered ? "调整搜索词、来源或库存状态后重新筛选。" : "拖入 CPA 或 Sub2API 的 JSON 文件，或从本机选择文件。"}</p>
    <button type="button" className="secondary-button" onClick={filtered ? onClear : onImport}>
      {filtered ? <X size={15} aria-hidden="true"/> : <ListPlus size={15} aria-hidden="true"/>}{filtered ? "清除筛选" : "选择文件导入"}
    </button>
  </div>;
}

export function InventoryWarehouse({token, onActivity, recovery}) {
  const [page, setPage] = useState(1);
  const [filter, setFilter] = useState(initialFilter);
  const [draft, setDraft] = useState(initialFilter);
  const [filtersOpen, setFiltersOpen] = useState(false);
  const [selected, setSelected] = useState(new Map());
  const [mapSettings, setMapSettings] = useState(false);
  const [notice, setNotice] = useState("");
  const [warning, setWarning] = useState(false);
  const [results, setResults] = useState(null);
  const [unverified, updateUnverified] = useState(recovery.activation);
  function setUnverified(value) { recovery.activation = value; updateUnverified(value); }
  const [itemId, setItemId] = useState("");
  const [importOpen, setImportOpen] = useState(false);
  const initialFiles = useRef([]);
  const [dragging, setDragging] = useState(false);
  const dragDepth = useRef(0);
  const importButton = useRef(null);
  const selectPage = useRef(null);
  const [batchId, updateBatchId] = useState(recovery.lastBatch);
  function setBatchId(value) { recovery.lastBatch = value; updateBatchId(value); }
  const [pendingBatch, updatePendingBatch] = useState(recovery.importPending);
  function setPendingBatch(value) { recovery.importPending = value; updatePendingBatch(value); }
  const params = new URLSearchParams({...filter, page, pageSize});
  const list = useInventoryRead(token, "items?" + params);
  const action = useInventoryAction(token, onActivity);
  const rows = list.data?.items || [];
  const busy = action.busy;
  const filtered = Object.values(filter).some(Boolean);
  const advancedCount = [filter.source, filter.state, filter.batchId].filter(Boolean).length;
  const draftChanged = Object.keys(draft).some(key => draft[key].trim() !== filter[key]);
  const total = list.data?.total;
  const inventoryTotal = list.data?.counts ? Object.values(list.data.counts).reduce((sum, count) => sum + count, 0) : null;
  const firstResult = (page - 1) * pageSize + 1;
  const resultRange = rows.length ? `显示 ${firstResult}–${firstResult + rows.length - 1} 条，` : "";
  useEffect(() => {
    // The mounted dialog owns its queue and releases each file on removal or submission.
    initialFiles.current = [];
  }, [importOpen]);
  useEffect(() => {
    if (list.fresh && Number.isInteger(total)) setPage(value => Math.min(value, Math.max(1, Math.ceil(total / pageSize))));
  }, [total, list.fresh]);
  function changeFilter(key, value) { setDraft(current => ({...current, [key]: value})); }
  function replaceFilter(next) {
    setFilter(next); setDraft(next);
    setPage(1); setSelected(new Map()); setMapSettings(false); setResults(null);
  }
  function applyFilter(event) {
    event.preventDefault();
    if (busy) return;
    if (draftChanged) replaceFilter({...draft, q: draft.q.trim(), batchId: draft.batchId.trim()});
    else list.reload();
    setFiltersOpen(false);
  }
  function openImport(files = []) {
    initialFiles.current = files; setImportOpen(true);
  }
  function closeImport() {
    initialFiles.current = []; setImportOpen(false);
  }
  function fileDrag(event) {
    return !importOpen && !itemId && isFileDrag(event);
  }
  function dragEnter(event) {
    if (!fileDrag(event)) return;
    event.preventDefault();
    if (busy || pendingBatch) return;
    dragDepth.current++;
    setDragging(true);
  }
  function dragOver(event) {
    if (!fileDrag(event)) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = busy || pendingBatch ? "none" : "copy";
  }
  function dragLeave(event) {
    if (!fileDrag(event)) return;
    dragDepth.current = Math.max(0, dragDepth.current - 1);
    if (!dragDepth.current) setDragging(false);
  }
  function drop(event) {
    if (!fileDrag(event)) return;
    event.preventDefault();
    dragDepth.current = 0; setDragging(false);
    if (busy) return;
    if (pendingBatch) {
      setWarning(true); setNotice("上次导入结果待核实，请先读取原批次回执。");
      return;
    }
    const files = droppedFiles(event);
    if (!files.length) {
      setWarning(true); setNotice("未取得文件，请拖入 JSON 文件或点击导入凭证。");
      return;
    }
    importButton.current?.focus({preventScroll:true});
    openImport(files);
  }
  function toggle(items, check) {
    setMapSettings(false);
    setSelected(previous => {
      const next = new Map(previous);
      for (const item of items) {
        if (!eligible(item.state)) continue;
        if (check) next.set(item.id, {id:item.id, revision:item.revision, state:item.state, scoped:item.scopedReferences === true && !item.useTargetSettings});
        else next.delete(item.id);
      }
      return next;
    });
  }
  const checkable = rows.filter(item => eligible(item.state));
  const allChecked = checkable.length > 0 && checkable.every(item => selected.has(item.id));
  const partialChecked = !allChecked && checkable.some(item => selected.has(item.id));
  useEffect(() => {
    if (selectPage.current) selectPage.current.indeterminate = partialChecked;
  }, [partialChecked, rows.length]);
  const selectedItems = [...selected.values()];
  const needsMapping = selectedItems.some(item => item.scoped && ["pending","paused"].includes(item.state));
  const canEnable = (!needsMapping || mapSettings) && selectedItems.length > 0 && selectedItems.every(item => ["pending","paused"].includes(item.state));
  const canPause = selectedItems.length > 0 && selectedItems.every(item => ["available","needs_update"].includes(item.state));
  const mixedSelection = selectedItems.some(item => ["pending","paused"].includes(item.state)) && selectedItems.some(item => ["available","needs_update"].includes(item.state));
  function activate(enabled) {
    const ids = selectedItems.map(({id,revision,scoped}) => ({id,revision,useTargetSettings:enabled && scoped && mapSettings}));
    const state = enabled ? "available" : "paused";
    setNotice(""); setResults(null);
    void action.perform(() => inventoryRequest(token, "activation", {method: "POST", body: {ids,enabled}}), response => {
      const receipt = response.results;
      const received = new Set(Array.isArray(receipt) ? receipt.map(item => item?.id) : []);
      if (!Array.isArray(receipt) || receipt.length !== ids.length || !ids.every(pick => received.has(pick.id)) ||
          receipt.some(item => item.code?.toLowerCase() === "inventory_commit_uncertain")) {
        setUnverified({ids,state}); setWarning(true); setNotice("逐项回执尚未核实，请读取所选凭证当前状态。");
      } else {
        const changed = receipt.filter(item => item.state === state).length;
        setWarning(changed !== ids.length);
        setNotice("已读取 " + ids.length + " 条回执，" + changed + " 条处于「" + inventoryStates[state] + "」。");
        setResults(receipt);
      }
      setSelected(new Map()); list.reload();
    }, problem => {
      setNotice(safeFailure(problem)); setWarning(true);
      if (problem.uncertain) setUnverified({ids,state});
      list.reload();
    });
  }
  function verifySelection() {
    if (!unverified) return;
    void action.perform(async () => {
      // Bound the number of simultaneous safe metadata reads for a cross-page selection.
      const receipts = [];
      for (let i = 0; i < unverified.ids.length; i += 8) {
        const group = unverified.ids.slice(i, i + 8);
        const rows = await Promise.all(group.map(({id}) => inventoryRequest(token, "items/" + encodeURIComponent(id))));
        if (rows.some((item, n) => item.id !== group[n].id)) throw new Error("库存编号尚未核实。");
        receipts.push(...rows);
      }
      return receipts;
    }, receipt => {
      const matched = receipt.filter(item => item.state === unverified.state).length;
      setNotice("已重新读取 " + receipt.length + " 条当前状态，其中 " + matched + " 条符合提交目标。");
      setWarning(matched !== receipt.length); setUnverified(null); setResults(receipt);
      setSelected(new Map()); list.reload();
    }, problem => { setWarning(true); setNotice(safeFailure(problem)); });
  }
  return <section className="stock-view" aria-label="库存" onDragEnter={dragEnter} onDragLeave={dragLeave} onDragOver={dragOver} onDrop={drop}>
    <WarehouseSummary counts={list.data?.counts}/>
    <div className="section-card stock-collection">
      <header className="card-header stock-header">
        <div className="stock-heading"><HardDrive size={18} aria-hidden="true"/><h2>凭证库存</h2>
          {inventoryTotal !== null && <span className="stock-total" aria-label={"库存总数 " + inventoryTotal}>{inventoryTotal}</span>}
        </div>
        <div className="stock-tools">
          <button type="button" className="secondary-button" disabled={busy} onClick={list.reload}><RefreshCw size={15} aria-hidden="true"/>读取本地状态</button>
          <button ref={importButton} type="button" className="primary-button" disabled={busy} onClick={() => openImport()}><ListPlus size={16} aria-hidden="true"/>导入凭证</button>
        </div>
      </header>
      <form className="stock-filter" role="search" aria-label="筛选凭证" onSubmit={applyFilter}>
        <label className="stock-query">搜索<input type="search" value={draft.q} onChange={e => changeFilter("q",e.target.value)} placeholder="邮箱、用户或库存编号" autoComplete="off" maxLength={256}/></label>
        <button type="button" className="secondary-button stock-more-filters" aria-expanded={filtersOpen} aria-controls="stock-filter-options" onClick={() => setFiltersOpen(open => !open)}><Filter size={15} aria-hidden="true"/>筛选条件{advancedCount > 0 && `（${advancedCount}）`}</button>
        <div id="stock-filter-options" className={"stock-filter-options" + (filtersOpen ? " open" : "")}>
        <label>来源<select value={draft.source} onChange={e => changeFilter("source",e.target.value)}><option value="">全部来源</option><option value="cpa">CPA</option><option value="sub2api">Sub2API</option></select></label>
        <label>库存状态<select value={draft.state} onChange={e => changeFilter("state",e.target.value)}><option value="">全部状态</option>{Object.entries(inventoryStates).map(([key,title]) => <option value={key} key={key}>{title}</option>)}</select></label>
        <label>导入批次<input value={draft.batchId} onChange={e => changeFilter("batchId", e.target.value)} placeholder="批次编号" autoComplete="off" spellCheck={false} maxLength={96}/></label>
        </div>
        <div className={"stock-filter-actions" + (filtersOpen || filtered || draftChanged ? " active" : "")}>
          <button disabled={busy} className="secondary-button" type="submit"><Filter size={14} aria-hidden="true"/>筛选</button>
          {(filtered || draftChanged) && <button type="button" disabled={busy} className="selection-text-button" onClick={() => replaceFilter(initialFilter)}>重置</button>}
        </div>
      </form>
      {selected.size > 0 && <div className="stock-selection">
        <div className="stock-selection-head">
          <strong aria-live="polite">跨页已选 {selected.size} 条</strong>
          <button type="button" className="selection-text-button" disabled={busy} onClick={() => {setSelected(new Map()); setMapSettings(false);}}>清除选择</button>
          <div className="stock-tools">
            <button type="button" className={canEnable ? "primary-button" : "secondary-button"} disabled={busy || !list.fresh || !canEnable || !!unverified} onClick={() => activate(true)}><ListPlus size={14} aria-hidden="true"/>加入自动补充库存</button>
            <button type="button" className="secondary-button" disabled={busy || !list.fresh || !canPause || !!unverified} onClick={() => activate(false)}><Pause size={14} aria-hidden="true"/>暂停所选</button>
          </div>
        </div>
        {mixedSelection && <p className="stock-selection-note">所选凭证的可用操作不同，请分别选择要加入或暂停的凭证。</p>}
        {needsMapping && <label className="inventory-mapping"><input type="checkbox" checked={mapSettings} disabled={busy} onChange={event => setMapSettings(event.target.checked)}/>派发时忽略源文件的分组和代理引用，使用目标服务已保存的配置。</label>}
      </div>}
      <Notice warning>{list.error}</Notice>
      <Notice warning={warning}>{busy ? "正在处理所选凭证…" : notice}</Notice>
      {unverified && <button type="button" className="secondary-button stock-verify" disabled={busy} onClick={verifySelection}><RefreshCw size={14} aria-hidden="true"/>核对所选凭证状态</button>}
      {results && <details className="inventory-receipt stock-feedback"><summary>查看逐项状态</summary><ul>{results.map(row => <li key={row.id}><code>{row.id}</code> · {inventoryStates[row.state] || "待核实"}{row.code && " · " + reasonText(row.code)}</li>)}</ul></details>}
      {batchId && <div className="stock-recent">
        <FileText size={14} aria-hidden="true"/><span>{pendingBatch ? "待核实批次" : "最近导入批次"}</span>
        <code title={batchId}>{batchId}</code><CopyButton value={batchId}>复制批次编号</CopyButton>
        {pendingBatch
          ? <button type="button" className="selection-text-button" disabled={busy} onClick={() => openImport()}>核对导入回执</button>
          : <button type="button" className="selection-text-button" disabled={busy || filter.batchId === batchId} onClick={() => replaceFilter({...initialFilter, batchId})}>查看本批库存</button>}
      </div>}
      {rows.length ? <div className="stock-table-wrap"><table className="stock-table" aria-label="凭证库存列表"><thead><tr>
        <th scope="col"><input ref={selectPage} type="checkbox" aria-label="选择本页可操作凭证" checked={allChecked} disabled={busy || !list.fresh || !checkable.length} onChange={e => toggle(checkable,e.target.checked)}/></th>
        <th scope="col">凭证身份 / 来源</th><th scope="col">库存状态</th><th scope="col">兼容目标</th><th scope="col">导入时间</th><th scope="col">操作</th>
      </tr></thead><tbody>{rows.map(item => <tr key={item.id} className={selected.has(item.id) ? "is-selected" : undefined}>
        <td className="stock-select-cell"><input type="checkbox" checked={selected.has(item.id)} aria-label={"选择 " + (item.email || item.id)} disabled={busy || !list.fresh || !eligible(item.state)} onChange={e => toggle([item],e.target.checked)}/></td>
        <td className="stock-identity">
          <strong title={item.email || item.userId || item.id}>{item.email || item.userId || item.id}</strong>
          <div><span>{targetName(item.source)}</span>{item.batchId && <code title={item.batchId}>{item.batchId}</code>}</div>
        </td>
        <td className="stock-state"><InventoryStateBadge state={item.state}/>{item.target && <small>使用目标 · {targetName(item.target)}</small>}</td>
        <td className="stock-targets" data-label="兼容目标"><span>{(item.compatible || []).map(targetName).join("、") || "待核实"}</span></td>
        <td className="stock-time" data-label="导入时间"><time dateTime={item.importedAt}>{timeText(item.importedAt)}</time></td>
        <td className="stock-row-action"><button type="button" className="secondary-button" aria-label={"查看凭证详情 " + (item.email || item.id)} disabled={busy} onClick={() => setItemId(item.id)}>详情<ChevronRight size={14} aria-hidden="true"/></button></td>
      </tr>)}</tbody></table></div> : <StockEmpty filtered={filtered} list={list} onClear={() => replaceFilter(initialFilter)} onImport={() => openImport()} onRetry={list.reload}/>}
      <div className="stock-pagination">
        <span aria-live="polite">{Number.isInteger(total) ? resultRange + "共 " + total + " 条" : "正在核对条数"}</span>
        <Pager page={page} total={total} pageSize={pageSize} onPage={setPage} disabled={busy || !list.fresh}/>
      </div>
    </div>
    {dragging && <div className="stock-drop-overlay" role="status"><span><ListPlus size={24} aria-hidden="true"/>松开文件，查看待导入清单</span></div>}
    {itemId && <ItemDialog key={itemId} token={token} id={itemId} onClose={() => setItemId("")} onActivity={onActivity}/>}
    {importOpen && <ImportDialog token={token} initialFiles={initialFiles.current} lastId={pendingBatch || batchId} initiallyUncertain={!!pendingBatch} onSettlement={setPendingBatch} onBatch={id => {setPendingBatch(id); setBatchId(id);}} onReceipt={batch => {
      setBatchId(batch.id); list.reload();
    }} onClose={closeImport} onActivity={onActivity}/>}
  </section>;
}
