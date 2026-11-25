import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { ChevronDown, CircleAlert, FileText, Filter, FolderInput, ListPlus, LoaderCircle, Pause, RefreshCw, Search, Send, Trash2, X } from "lucide-react";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { inventoryGroups, inventoryRemovalBlocked, inventoryRequest, inventoryStates, reasonText, safeFailure, targetName } from "../../lib/inventory.js";
import { CopyButton, Notice, Pager } from "./common.jsx";
import { droppedFiles, ImportDialog, isFileDrag } from "./import.jsx";
import { InspectionState, InventoryStateBadge, InventoryTime, ItemDialog } from "./item.jsx";
import { ManualUploadDialog, maxManualUpload } from "./manualUpload.jsx";
import { InventoryRemovalDialog } from "./removal.jsx";
import { StockRowActions } from "./row-actions.jsx";
import "./warehouse.css";

const initialFilter = {q: "", source: "", state: "", batchId: ""};
const pageSize = 25;
const canUploadItem = item => !item.removedAt && !item.removalRequestedAt && ["pending", "paused", "available"].includes(item.state);
const selectable = item => canUploadItem(item) || !inventoryRemovalBlocked(item);
const selectionItem = item => ({id:item.id, revision:item.revision, state:item.state, label:item.email || item.userId || item.id,
  compatible:item.compatible || [], removalRequestedAt:item.removalRequestedAt,
  scoped:item.scopedReferences === true && !item.useTargetSettings});
const cardGroups = inventoryGroups.filter(([label]) => ["待启用", "可领取", "已使用", "待核实"].includes(label));
const groupCount = (counts, states) => counts ? states.reduce((sum, state) => sum + (counts[state] ?? 0), 0) : "—";

function StockEmpty({filtered, list}) {
  if (!list.data || list.error) {
    const Icon = list.error ? CircleAlert : LoaderCircle;
    return <div className="stock-empty" role="status">
      <Icon size={22} className={list.error ? "" : "spin"} aria-hidden="true"/>
      <strong>{list.error ? "库存列表待核实" : "正在读取库存…"}</strong>
      {list.error && <button type="button" className="selection-text-button" onClick={list.reload}>重新读取</button>}
    </div>;
  }
  const Icon = filtered ? Search : FolderInput;
  return <div className={"stock-empty" + (filtered ? "" : " stock-empty-drop")} role="status">
    <span className="stock-empty-icon"><Icon size={24} aria-hidden="true"/></span>
    <h3>{filtered ? "当前筛选下没有凭证" : "还没有导入凭证"}</h3>
    <p>{filtered ? "试试其他搜索词，或重置筛选。" : "将 CPA 或 Sub2API 的 JSON 文件拖到这里。"}</p>
  </div>;
}

export function InventoryWarehouse({token, onActivity, onConfigure, preferredTarget, recovery}) {
  const [page, setPage] = useState(1);
  const [filter, setFilter] = useState(initialFilter);
  const [draft, setDraft] = useState(initialFilter);
  const [filtersOpen, setFiltersOpen] = useState(false);
  const filtersButton = useRef(null);
  const [selected, setSelected] = useState(new Map());
  const [mapSettings, setMapSettings] = useState(false);
  const [changedSelections, setChangedSelections] = useState(0);
  const [notice, setNotice] = useState("");
  const [warning, setWarning] = useState(false);
  const [results, setResults] = useState(null);
  const [unverified, updateUnverified] = useState(recovery.activation);
  function setUnverified(value) { recovery.activation = value; updateUnverified(value); }
  const [itemId, setItemId] = useState("");
  const [upload, setUpload] = useState(null);
  const [removal, setRemoval] = useState(null);
  const [pendingRemovals, setPendingRemovals] = useState(recovery.removals || {});
  const removalReturnFocus = useRef(null);
  const [pendingUploads, setPendingUploads] = useState(recovery.uploads);
  const uploadReturnFocus = useRef(null);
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
  const counts = list.data?.counts;
  const inventoryTotal = counts ? Object.values(counts).reduce((sum, count) => sum + count, 0) : null;
  const firstResult = (page - 1) * pageSize + 1;
  const resultRange = rows.length ? `显示 ${firstResult}–${firstResult + rows.length - 1} 条，` : "";
  useEffect(() => {
    // The mounted dialog owns its queue and releases each file on removal or submission.
    initialFiles.current = [];
  }, [importOpen]);
  useEffect(() => {
    if (list.fresh && Number.isInteger(total)) setPage(value => Math.min(value, Math.max(1, Math.ceil(total / pageSize))));
  }, [total, list.fresh]);
  useLayoutEffect(() => {
    if (!list.fresh || !selected.size || !list.data?.items) return;
    // Invalidate only the selections the latest page can disprove before showing its controls.
    const changed = list.data.items.filter(item => {
      const pick = selected.get(item.id);
      return pick && (pick.revision !== item.revision || !selectable(item));
    });
    if (!changed.length) return;
    const next = new Map(selected);
    for (const item of changed) next.delete(item.id);
    setSelected(next);
    setMapSettings(false);
    setChangedSelections(count => count + changed.length);
  }, [list.data, list.fresh, selected]);
  function changeFilter(key, value) { setDraft(current => ({...current, [key]: value})); }
  function replaceFilter(next) {
    setFilter(next); setDraft(next);
    setPage(1); setSelected(new Map()); setMapSettings(false); setChangedSelections(0); setResults(null);
  }
  function applyFilter(event) {
    event.preventDefault();
    if (busy) return;
    if (draftChanged) replaceFilter({...draft, q: draft.q.trim(), batchId: draft.batchId.trim()});
    else list.reload();
    if (event.currentTarget.querySelector("#stock-filter-options")?.contains(document.activeElement)) filtersButton.current?.focus();
    setFiltersOpen(false);
  }
  function openImport(files = []) {
    initialFiles.current = files; setImportOpen(true);
  }
  function closeImport() {
    initialFiles.current = []; setImportOpen(false);
  }
  function fileDrag(event) {
    return !importOpen && !itemId && !upload && !removal && isFileDrag(event);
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
    setChangedSelections(0);
    setSelected(previous => {
      const next = new Map(previous);
      for (const item of items) {
        if (!selectable(item)) continue;
        if (check) next.set(item.id, selectionItem(item));
        else next.delete(item.id);
      }
      return next;
    });
  }
  const checkable = rows.filter(selectable);
  const allChecked = checkable.length > 0 && checkable.every(item => selected.has(item.id));
  const partialChecked = !allChecked && checkable.some(item => selected.has(item.id));
  useEffect(() => {
    if (selectPage.current) selectPage.current.indeterminate = partialChecked;
  }, [partialChecked, rows.length]);
  const selectedItems = [...selected.values()];
  const removalRecords = Object.values(pendingRemovals);
  const pendingRemovalIds = new Set(removalRecords.flatMap(record => record.items.filter(item => !record.outcomes?.[item.id]).map(item => item.id)));
  const uploadRecords = Object.values(pendingUploads);
  const pendingUploadIds = new Set(uploadRecords.flatMap(record => record.items.map(item => item.id)));
  const pendingActivationIds = new Set(unverified?.ids?.map(item => item.id) || []);
  function pendingReason(id) {
    if (pendingActivationIds.has(id)) return "请先核对所选凭证的启用或暂停结果";
    if (pendingRemovalIds.has(id)) return "请先核对本地删除结果";
    if (pendingUploadIds.has(id)) return "请先核对上传回执";
    return "";
  }
  const selectionPending = selectedItems.some(item => pendingReason(item.id));
  const needsMapping = selectedItems.some(item => item.scoped && ["pending","paused"].includes(item.state));
  const canEnable = (!needsMapping || mapSettings) && selectedItems.length > 0 && selectedItems.every(item => !item.removalRequestedAt && ["pending","paused"].includes(item.state));
  const canPause = selectedItems.length > 0 && selectedItems.every(item => !item.removalRequestedAt && ["available","needs_update"].includes(item.state));
  const canRemove = selectedItems.length > 0 && selectedItems.every(item => !inventoryRemovalBlocked(item));
  const uploadIneligible = selectedItems.some(item => !canUploadItem(item));
  const mixedSelection = selectedItems.some(item => ["pending","paused"].includes(item.state)) && selectedItems.some(item => ["available","needs_update"].includes(item.state));
  const uploadLimitReached = selected.size > maxManualUpload;
  const requiresUpdate = selectedItems.some(item => item.state === "needs_update");
  function openUpload(event, items = selectedItems, previous = null) {
    uploadReturnFocus.current = event.currentTarget;
    setUpload({selection:items, target:previous?.target || preferredTarget, previous});
  }
  function rememberUpload(id, record) {
    const next = {...recovery.uploads};
    if (record) next[id] = record;
    else delete next[id];
    recovery.uploads = next;
    setPendingUploads(next);
  }
  function restoreFocus(trigger) {
    requestAnimationFrame(() => {
      if (trigger?.isConnected && !trigger.disabled) trigger.focus({preventScroll:true});
      else {
        const details = trigger?.isConnected && trigger.closest("tr")?.querySelector("[data-stock-details]:enabled");
        (details || importButton.current)?.focus({preventScroll:true});
      }
    });
  }
  function closeUpload() {
    setUpload(null);
    restoreFocus(uploadReturnFocus.current);
  }
  function openRemoval(event, items = selectedItems, previous = null) {
    removalReturnFocus.current = event?.currentTarget || null;
    setRemoval({selection:items, previous});
  }
  function rememberRemoval(id, record) {
    const next = {...recovery.removals};
    if (record) next[id] = record;
    else delete next[id];
    recovery.removals = next; setPendingRemovals(next);
  }
  function closeRemoval() {
    setRemoval(null);
    restoreFocus(removalReturnFocus.current);
  }
  function refreshAfterAction(items) {
    if (items.some(item => selected.has(item.id))) setMapSettings(false);
    setSelected(previous => {
      const next = new Map(previous);
      for (const item of items) next.delete(item.id);
      return next.size === previous.size ? previous : next;
    });
    list.reload();
  }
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
    <dl className="stock-quantity-cards" aria-label="库存数量">
      {cardGroups.map(([label, states]) => <div key={label}><dt>{label}</dt><dd>{groupCount(counts, states)}</dd></div>)}
    </dl>
    <div className="section-card stock-collection">
      <header className="card-header stock-header">
        <div className="stock-heading"><h2>共享凭证库存</h2>
          {inventoryTotal !== null && <span className="stock-total" aria-label={"库存总数 " + inventoryTotal}>{inventoryTotal} 条</span>}
        </div>
        <div className="stock-tools">
          <button type="button" className="icon-button stock-reload" title="读取本地状态" aria-label="读取本地状态" disabled={busy} onClick={list.reload}><RefreshCw size={16} aria-hidden="true"/></button>
          <button ref={importButton} type="button" className="primary-button" disabled={busy} onClick={() => openImport()}><ListPlus size={16} aria-hidden="true"/>导入凭证</button>
        </div>
      </header>
      <form className="stock-filter" role="search" aria-label="筛选凭证" onSubmit={applyFilter}>
        <div className="stock-filter-bar">
          <div className="stock-query">
            <input type="search" aria-label="搜索凭证" value={draft.q} onChange={e => changeFilter("q",e.target.value)} placeholder="搜索邮箱、用户或库存编号" autoComplete="off" maxLength={256}/>
            <button type="submit" disabled={busy} aria-label="搜索凭证" title="搜索凭证"><Search size={16} aria-hidden="true"/></button>
          </div>
          <button ref={filtersButton} type="button" className={"secondary-button stock-more-filters" + (advancedCount ? " filter-active" : "")} aria-expanded={filtersOpen} aria-controls="stock-filter-options" onClick={() => setFiltersOpen(open => !open)}><Filter size={15} aria-hidden="true"/>筛选条件{advancedCount > 0 && `（${advancedCount}）`}<ChevronDown size={13} aria-hidden="true"/></button>
          {(filtered || draftChanged) && <button type="button" disabled={busy} className="selection-text-button stock-reset" onClick={() => replaceFilter(initialFilter)}><X size={14} aria-hidden="true"/>重置</button>}
        </div>
        <div id="stock-filter-options" className="stock-filter-options" hidden={!filtersOpen}>
          <label>来源<select value={draft.source} onChange={e => changeFilter("source",e.target.value)}><option value="">全部来源</option><option value="cpa">CPA</option><option value="sub2api">Sub2API</option></select></label>
          <label>库存状态<span className="stock-filter-caption">全库计数</span><select value={draft.state} onChange={e => changeFilter("state",e.target.value)}>
            <option value="">全部状态{inventoryTotal !== null && `（${inventoryTotal}）`}</option>
            {Object.entries(inventoryStates).map(([key,title]) => <option value={key} key={key}>{title}{counts && `（${counts[key] ?? 0}）`}</option>)}
          </select></label>
          <label>导入批次<input value={draft.batchId} onChange={e => changeFilter("batchId", e.target.value)} placeholder="批次编号" autoComplete="off" spellCheck={false} maxLength={96}/></label>
          <button disabled={busy} className="secondary-button" type="submit"><Filter size={14} aria-hidden="true"/>筛选</button>
          {filtersOpen && counts && <details className="stock-counts"><summary>查看全库状态汇总</summary>
            <dl>{inventoryGroups.map(([label, states]) => <div key={label}><dt>{label}</dt><dd>{groupCount(counts, states)}</dd></div>)}</dl>
            <p>同一凭证可同时计入已使用和待核实等分组。</p>
          </details>}
        </div>
      </form>
      {selected.size > 0 && <div className="stock-selection">
        <div className="stock-selection-head">
          <strong aria-live="polite">跨页已选 {selected.size} 条</strong>
          <button type="button" className="selection-text-button" disabled={busy} onClick={() => {setSelected(new Map()); setMapSettings(false); setChangedSelections(0);}}>清除选择</button>
          <div className="stock-tools">
            <button type="button" className="secondary-button" disabled={busy || !list.fresh || selectionPending || uploadLimitReached || uploadIneligible} onClick={event => openUpload(event)}><Send size={14} aria-hidden="true"/>手动上传</button>
            <button type="button" className={canEnable ? "primary-button" : "secondary-button"} disabled={busy || !list.fresh || selectionPending || !canEnable || !!unverified} onClick={() => activate(true)}><ListPlus size={14} aria-hidden="true"/>加入自动补充库存</button>
            <button type="button" className="secondary-button" disabled={busy || !list.fresh || selectionPending || !canPause || !!unverified} onClick={() => activate(false)}><Pause size={14} aria-hidden="true"/>暂停所选</button>
            <button type="button" className="secondary-button stock-remove" disabled={busy || !list.fresh || selectionPending || !canRemove} onClick={event => openRemoval(event)}><Trash2 size={14} aria-hidden="true"/>删除所选</button>
          </div>
        </div>
        {mixedSelection && <p className="stock-selection-note">要加入或暂停自动补充，请分别选择相应状态的凭证。</p>}
        {(uploadLimitReached || requiresUpdate) && <p className="stock-selection-note">{uploadLimitReached ? "手动上传每次最多选择 " + maxManualUpload + " 条。" : "所选凭证中有授权需要更新，请先取消选择该项再手动上传。"}</p>}
        {uploadIneligible && !requiresUpdate && <p className="stock-selection-note">所选凭证包含已使用或等待本地删除的记录，只能执行符合资格的本地删除。</p>}
        {selectionPending && <p className="stock-selection-note">所选凭证有操作等待核实，请先查看回执。</p>}
        {needsMapping && <label className="inventory-mapping"><input type="checkbox" checked={mapSettings} disabled={busy} onChange={event => setMapSettings(event.target.checked)}/>派发时忽略源文件的分组和代理引用，使用目标服务已保存的配置。</label>}
      </div>}
      <Notice warning>{changedSelections > 0 && "有 " + changedSelections + " 条凭证状态或版本已变化，已取消勾选。"}</Notice>
      <Notice warning>{list.error}</Notice>
      <Notice warning={warning}>{busy ? "正在处理所选凭证…" : notice}</Notice>
      {unverified && <button type="button" className="secondary-button stock-verify" disabled={busy} onClick={verifySelection}><RefreshCw size={14} aria-hidden="true"/>核对所选凭证状态</button>}
      {removalRecords.map(record => <div key={record.id} className="stock-recent"><Trash2 size={14} aria-hidden="true"/><span>{record.items.length} 条本地删除结果待核实</span>
        <button type="button" className="selection-text-button" disabled={busy} onClick={event => openRemoval(event,record.items,record)}>查看删除结果</button></div>)}
      {uploadRecords.map(record => <div key={record.id} className="stock-recent">
        <FileText size={14} aria-hidden="true"/><span>{targetName(record.target)} 手动上传回执待核实</span>
        <button type="button" className="selection-text-button" disabled={busy} onClick={event => openUpload(event,record.items,record)}>查看上传回执</button>
      </div>)}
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
        <th scope="col" className="stock-identity-col">凭证身份 / 来源</th><th scope="col" className="stock-state-col">库存状态</th>
        <th scope="col">导入时间</th><th scope="col">上传时间</th><th scope="col">最近发现问题时间</th>
        <th scope="col" className="stock-inspection-col">自动巡检状态</th><th scope="col">操作</th>
      </tr></thead><tbody>{rows.map(item => <tr key={item.id} className={selected.has(item.id) ? "is-selected" : undefined}>
        <td className="stock-select-cell"><input type="checkbox" checked={selected.has(item.id)} aria-label={"选择 " + (item.email || item.id)} disabled={busy || !list.fresh || !selectable(item)} onChange={e => toggle([item],e.target.checked)}/></td>
        <td className="stock-identity">
          <strong title={item.email || item.userId || item.id}>{item.email || item.userId || item.id}</strong>
          <div><span>{targetName(item.source)}</span>{item.batchId && <code title={item.batchId}>{item.batchId}</code>}</div>
        </td>
        <td className="stock-state"><InventoryStateBadge state={item.state} item={item}/>{item.target && <small>使用目标 · {targetName(item.target)}</small>}</td>
        <td className="stock-time stock-imported" data-label="导入时间"><InventoryTime value={item.importedAt}/></td>
        <td className="stock-time stock-uploaded" data-label="上传时间"><InventoryTime value={item.uploadedAt} source={item.uploadTimeSource}/></td>
        <td className="stock-time stock-problem" data-label="最近发现问题时间"><InventoryTime value={item.autoInspection?.lastProblemAt}/></td>
        <td className="stock-inspection" data-label="自动巡检状态"><InspectionState inspection={item.autoInspection}/></td>
        <td className="stock-row-action"><StockRowActions item={item} busy={busy} fresh={list.fresh}
          pendingReason={pendingReason(item.id)} canUpload={canUploadItem(item)}
          onUpload={event => openUpload(event,[selectionItem(item)])} onRemove={event => openRemoval(event,[selectionItem(item)])}
          onDetails={event => {removalReturnFocus.current = event.currentTarget; setItemId(item.id);}}/></td>
      </tr>)}</tbody></table></div> : <StockEmpty filtered={filtered} list={list}/>}
      {rows.length > 0 && (filtered || total > pageSize) && <div className="stock-pagination">
        <span aria-live="polite">{Number.isInteger(total) ? resultRange + "共 " + total + " 条" : "正在核对条数"}</span>
        {total > pageSize && <Pager page={page} total={total} pageSize={pageSize} onPage={setPage} disabled={busy || !list.fresh}/>}
      </div>}
    </div>
    {dragging && <div className="stock-drop-overlay" role="status"><span><ListPlus size={24} aria-hidden="true"/>松开文件，查看待导入清单</span></div>}
    {upload && <ManualUploadDialog token={token} selection={upload.selection} initialTarget={upload.target} initialRecord={upload.previous}
      pendingUploads={pendingUploads} onPending={rememberUpload} onActivity={onActivity} onClose={closeUpload} onConfigure={onConfigure}
      onReceipt={() => refreshAfterAction(upload.selection)}/>}
    {itemId && <ItemDialog key={itemId} token={token} id={itemId} onClose={() => setItemId("")} onActivity={onActivity}
      pendingReason={pendingReason(itemId)} onRemove={item => { setItemId(""); setRemoval({selection:[selectionItem(item)]}); }}/>}
    {removal && <InventoryRemovalDialog token={token} selection={removal.selection} previous={removal.previous} onPending={rememberRemoval}
      onActivity={onActivity} onClose={closeRemoval} onReceipt={() => refreshAfterAction(removal.selection)}/>}
    {importOpen && <ImportDialog token={token} initialFiles={initialFiles.current} lastId={pendingBatch || batchId} initiallyUncertain={!!pendingBatch} onSettlement={setPendingBatch} onBatch={id => {setPendingBatch(id); setBatchId(id);}} onReceipt={batch => {
      setBatchId(batch.id); list.reload();
    }} onClose={closeImport} onActivity={onActivity}/>}
  </section>;
}
