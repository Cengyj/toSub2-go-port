import React, { useState } from "react";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { inventoryGroups, inventoryRequest, inventoryStates, reasonText, safeFailure, targetName, timeText } from "../../lib/inventory.js";
import { CopyButton, Notice, Pager } from "./common.jsx";
import { ImportDialog } from "./import.jsx";
import { ItemDialog } from "./item.jsx";

const initialFilter = {q: "", source: "", state: "", batchId: ""};
const pageSize = 25;
const eligible = state => ["pending", "paused", "available", "needs_update"].includes(state);

export function InventoryWarehouse({token, onActivity, recovery}) {
  const [page, setPage] = useState(1);
  const [filter, setFilter] = useState(initialFilter);
  const [draft, setDraft] = useState(initialFilter);
  const [selected, setSelected] = useState(new Map());
  const [mapSettings, setMapSettings] = useState(false);
  const [notice, setNotice] = useState("");
  const [warning, setWarning] = useState(false);
  const [results, setResults] = useState(null);
  const [unverified, updateUnverified] = useState(recovery.activation);
  function setUnverified(value) { recovery.activation = value; updateUnverified(value); }
  const [itemId, setItemId] = useState("");
  const [importOpen, setImportOpen] = useState(false);
  const [batchId, updateBatchId] = useState(recovery.lastBatch);
  function setBatchId(value) { recovery.lastBatch = value; updateBatchId(value); }
  const [pendingBatch, updatePendingBatch] = useState(recovery.importPending);
  function setPendingBatch(value) { recovery.importPending = value; updatePendingBatch(value); }
  const params = new URLSearchParams({...filter, page, pageSize});
  const list = useInventoryRead(token, "items?" + params);
  const action = useInventoryAction(token, onActivity);
  const rows = list.data?.items || [];
  const busy = action.busy;
  function changeFilter(key, value) { setDraft(current => ({...current, [key]: value})); }
  function applyFilter(event) {
    event.preventDefault();
    setFilter({...draft, q: draft.q.trim(), batchId: draft.batchId.trim()});
    setPage(1); setSelected(new Map()); setMapSettings(false); setResults(null);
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
  const selectedItems = [...selected.values()];
  const needsMapping = selectedItems.some(item => item.scoped && ["pending","paused"].includes(item.state));
  const canEnable = (!needsMapping || mapSettings) && selectedItems.length > 0 && selectedItems.every(item => ["pending","paused"].includes(item.state));
  const canPause = selectedItems.length > 0 && selectedItems.every(item => ["available","needs_update"].includes(item.state));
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
  return <section aria-label="库存">
    <div className="inventory-summary" aria-label="库存状态汇总">{inventoryGroups.map(([label, states]) =>
      <div key={label}><span>{label}</span><strong>{list.data?.counts ? states.reduce((n, state) => n + (list.data.counts[state] || 0), 0) : "—"}</strong></div>)}</div>
    <div className="section-card inventory-panel">
      <div className="inventory-title"><h2>凭证库存</h2><div className="inventory-actions">
        <button type="button" className="secondary-button" onClick={list.reload}>读取本地状态</button>
        <button type="button" className="primary-button" disabled={busy} onClick={() => setImportOpen(true)}>导入凭证</button>
      </div></div>
      <form className="inventory-filter" onSubmit={applyFilter}>
        <label>搜索<input value={draft.q} onChange={e => changeFilter("q",e.target.value)} placeholder="邮箱或身份编号" maxLength={256}/></label>
        <label>导入批次<input value={draft.batchId} onChange={e => changeFilter("batchId", e.target.value)} placeholder="批次编号" maxLength={100}/></label>
        <label>来源<select value={draft.source} onChange={e => changeFilter("source",e.target.value)}><option value="">全部来源</option><option value="cpa">CPA</option><option value="sub2api">Sub2API</option></select></label>
        <label>库存状态<select value={draft.state} onChange={e => changeFilter("state",e.target.value)}><option value="">全部状态</option>{Object.entries(inventoryStates).map(([key,title]) => <option value={key} key={key}>{title}</option>)}</select></label>
        <button disabled={busy} className="secondary-button">筛选</button>
      </form>
      <div className="inventory-actions">
        <span aria-live="polite">跨页已选 {selected.size} 条</span>
        <button type="button" className="selection-text-button" disabled={!selected.size || busy} onClick={() => setSelected(new Map())}>清除选择</button>
        <button type="button" className="secondary-button" disabled={busy || !list.fresh || !canEnable || !!unverified} onClick={() => activate(true)}>加入自动补充库存</button>
        <button type="button" className="secondary-button" disabled={busy || !list.fresh || !canPause || !!unverified} onClick={() => activate(false)}>暂停所选</button>
      </div>
      {needsMapping && <label className="inventory-mapping"><input type="checkbox" checked={mapSettings} disabled={busy} onChange={event => setMapSettings(event.target.checked)}/>派发时忽略源文件的分组和代理引用，使用目标服务已保存的配置。</label>}
      <Notice warning>{list.error}</Notice>
      <Notice warning={warning}>{busy ? "正在处理所选凭证…" : notice}</Notice>
      {unverified && <button type="button" className="secondary-button" disabled={busy} onClick={verifySelection}>核对所选凭证状态</button>}
      {results && <details className="inventory-receipt"><summary>查看逐项状态</summary><ul>{results.map(row => <li key={row.id}><code>{row.id}</code> · {inventoryStates[row.state] || "待核实"}{row.code && " · " + reasonText(row.code)}</li>)}</ul></details>}
      {batchId && <p className="inventory-muted">最近导入批次 <code>{batchId}</code> <CopyButton value={batchId}>复制批次编号</CopyButton></p>}
      <div className="inventory-table-wrap"><table className="inventory-table"><thead><tr>
        <th><input type="checkbox" aria-label="选择本页可操作凭证" checked={allChecked} disabled={busy || !list.fresh || !checkable.length} onChange={e => toggle(checkable,e.target.checked)}/></th>
        <th scope="col">身份 / 来源</th><th scope="col">库存状态</th><th scope="col">兼容目标</th><th scope="col">导入时间</th><th scope="col">操作</th>
      </tr></thead><tbody>{rows.map(item => <tr key={item.id}>
        <td><input type="checkbox" checked={selected.has(item.id)} aria-label={"选择 " + (item.email || item.id)} disabled={busy || !list.fresh || !eligible(item.state)} onChange={e => toggle([item],e.target.checked)}/></td>
        <td><strong>{item.email || item.userId || item.id}</strong><small>{targetName(item.source)} · {item.batchId || "批次待核实"}</small></td>
        <td>{inventoryStates[item.state] || "状态未知"}{item.target && <small>{targetName(item.target)}</small>}</td>
        <td>{(item.compatible || []).map(targetName).join("、") || "待核实"}</td><td>{timeText(item.importedAt)}</td>
        <td><button type="button" className="selection-text-button" disabled={busy} onClick={() => setItemId(item.id)}>详情</button></td>
      </tr>)}</tbody></table></div>
      {!rows.length && <p className="inventory-empty">{list.data ? "当前筛选下没有凭证" : list.error ? "库存列表待核实" : "正在读取库存…"}</p>}
      <Pager page={page} total={list.data?.total} pageSize={pageSize} onPage={setPage} disabled={busy}/>
    </div>
    {itemId && <ItemDialog key={itemId} token={token} id={itemId} onClose={() => setItemId("")} onActivity={onActivity}/>}
    {importOpen && <ImportDialog token={token} lastId={pendingBatch || batchId} initiallyUncertain={!!pendingBatch} onSettlement={setPendingBatch} onBatch={id => {setPendingBatch(id); setBatchId(id);}} onReceipt={batch => {
      setBatchId(batch.id); list.reload();
    }} onClose={() => setImportOpen(false)} onActivity={onActivity}/>}
  </section>;
}
