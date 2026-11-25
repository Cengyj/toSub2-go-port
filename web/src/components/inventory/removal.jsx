import React, { useState } from "react";
import { RefreshCw, Trash2, X } from "lucide-react";
import { DialogFrame } from "../ui.jsx";
import { useInventoryAction } from "../../hooks/inventory.js";
import { inventoryItemState, inventoryRequest, operationId, reasonText, safeFailure } from "../../lib/inventory.js";
import { Notice } from "./common.jsx";
import "./removal.css";

function completeResults(results, items) {
  if (!Array.isArray(results) || results.length !== items.length) return false;
  const ids = new Set(results.map(row => row?.id));
  return ids.size === items.length && items.every(item => ids.has(item.id)) && results.every(row => typeof row.code === "string" && row.code);
}

export function InventoryRemovalDialog({token, selection, previous, onPending, onReceipt, onActivity, onClose}) {
  const action = useInventoryAction(token, onActivity);
  const [record, setRecord] = useState(previous || null);
  const [results, setResults] = useState(null);
  const [checked, setChecked] = useState(null);
  const [message, setMessage] = useState("");
  const [warning, setWarning] = useState(false);
  const [reading, setReading] = useState(false);
  const items = record?.items || selection;
  const labels = new Map(items.map(item => [item.id, item.label]));
  const pending = record && !results;
  const resumable = checked?.filter(item => item.removalRequestedAt && !item.removedAt) || [];

  function submit(entries = selection) {
    if (action.busy || !entries.length) return;
    const expected = record || {id:operationId(), items: entries.map(item => ({...item, label:labels.get(item.id) || item.label || item.email || item.id})), outcomes:{}};
    setReading(false); setMessage(""); setChecked(null); setResults(null);
    void action.perform(() => {
      setRecord(expected); onPending(expected.id, expected);
      return inventoryRequest(token, "removal", {method:"POST", body:{ids:entries.map(({id, revision}) => ({id, revision}))}});
    }, response => {
      if (!completeResults(response.results, entries)) {
        setWarning(true); setMessage("删除回执尚不完整，请读取本地记录核实，勿重复提交。");
        return;
      }
      const outcomes = {...expected.outcomes};
      for (const row of response.results) {
        if (["local_removed", "revision_conflict", "removal_busy", "removal_recovery_required", "inventory_conflict", "inventory_not_found", "inventory_invalid"].includes(row.code.toLowerCase())) outcomes[row.id] = row;
      }
      const receipt = expected.items.map(item => outcomes[item.id]).filter(Boolean);
      const removed = receipt.filter(row => row.code.toLowerCase() === "local_removed").length;
      const uncertain = receipt.length !== expected.items.length;
      setWarning(removed !== expected.items.length);
      setMessage("已删除 " + removed + " 条本地凭证" + (removed !== expected.items.length ? "，其余 " + (expected.items.length - removed) + " 条请查看逐项结果。" : "，使用历史已保留。"));
      if (uncertain) {
        const next = {...expected,outcomes}; setRecord(next); onPending(next.id,next);
        setMessage("已确认删除 " + removed + " 条，其余本地提交仍待核实，请先读取删除结果。");
      } else {
        setResults(receipt); onPending(expected.id,null);
      }
      onReceipt();
    }, error => {
      setWarning(true); setMessage(safeFailure(error));
      if (!error.uncertain && !record) { setRecord(null); onPending(expected.id,null); }
      onReceipt();
    });
  }

  function verify() {
    if (!record || action.busy) return;
    setReading(true); setMessage("");
    void action.perform(async () => {
      const values = [];
      for (let offset = 0; offset < record.items.length; offset += 8) {
        const group = record.items.slice(offset, offset + 8);
        const rows = await Promise.all(group.map(item => inventoryRequest(token, "items/" + encodeURIComponent(item.id))));
        if (rows.some((item, index) => item?.id !== group[index].id)) throw new Error("删除记录的身份尚未核实。");
        values.push(...rows);
      }
      return values;
    }, values => {
      setChecked(values);
      const outcomes = {...record.outcomes};
      for (const item of values) {
        if (item.removedAt) outcomes[item.id] = {id:item.id,code:"LOCAL_REMOVED"};
        else if (!item.removalRequestedAt && item.revision !== record.items.find(pick => pick.id === item.id)?.revision) {
          // A delayed original request is fenced by its exact revision. A newer
          // unchanged-local-material record confirms that old selection is stale.
          outcomes[item.id] = {id:item.id,code:"REVISION_CONFLICT"};
        }
      }
      const removed = Object.values(outcomes).filter(row => row.code.toLowerCase() === "local_removed").length;
      const unfinished = values.filter(item => item.removalRequestedAt && !item.removedAt).length;
      setWarning(removed !== values.length);
      setMessage(removed === values.length ? "已核实 " + removed + " 条本地凭证均已删除，使用历史已保留。"
        : "已核实删除 " + removed + " 条" + (unfinished ? "，" + unfinished + " 条等待完成本地文件清理。" : "，其余记录尚未确认删除。"));
      if (Object.keys(outcomes).length === record.items.length) {
        setResults(record.items.map(item => outcomes[item.id])); onPending(record.id,null);
        if (removed !== values.length) setMessage("已核实删除 " + removed + " 条，其余所选版本已变化或操作被拒绝，请回到库存重新选择。");
      } else {
        const next={...record,outcomes}; setRecord(next); onPending(next.id,next);
      }
      onReceipt();
    }, error => { setWarning(true); setMessage(safeFailure(error)); });
  }

  return <DialogFrame busy={action.busy} onClose={onClose}>
    <section className="batch-dialog inventory-dialog inventory-removal-dialog" role="dialog" aria-modal="true" aria-labelledby="inventory-removal-title">
      <div className="dialog-header"><div><h2 id="inventory-removal-title">{record ? "本地删除结果" : "删除本地凭证"}</h2><span>已选 {items.length} 条凭证</span></div>
        <button type="button" className="icon-button" aria-label="关闭删除窗口" disabled={action.busy} onClick={onClose}><X size={17} aria-hidden="true"/></button>
      </div>
      <div className="inventory-removal-body">
        <p className="inventory-removal-hint">删除本地保存的 OAuth 授权材料，并从库存列表移除。导入记录、使用历史及远端关联仍会保留；CPA、Sub2API 上的账号不受影响。</p>
        {!record && <p className="inventory-muted">正在处理或结果待核实的凭证会由服务端拦截。已使用的凭证重新导入后也不能再次供应。</p>}
        <ul className="inventory-removal-items" aria-label="本地删除凭证清单">{items.map(item => {
          const receipt = results?.find(row => row.id === item.id);
          const current = checked?.find(row => row.id === item.id);
          return <li key={item.id}><bdi>{item.label || item.email || item.id}</bdi><span>{receipt ? reasonText(receipt.code) : current ? inventoryItemState(current) : inventoryItemState(item)}</span></li>;
        })}</ul>
        <Notice warning={warning}>{action.busy ? reading ? "正在核对本地删除结果…" : "正在删除本地凭证…" : message}</Notice>
        {pending && !action.busy && !message && <Notice warning>上次删除结果待核实，请先读取本地记录。</Notice>}
        {pending && checked?.some(item => !item.removedAt && !item.removalRequestedAt && !record.outcomes?.[item.id]) && <p className="inventory-muted">部分原请求仍可能迟到，暂未确认删除。可以关闭窗口并继续处理其他凭证；这些条目保留待核实记录。</p>}
      </div>
      <div className="dialog-footer">
        <button type="button" className="cancel-button" disabled={action.busy} onClick={onClose}>{record ? "关闭" : "取消"}</button>
        {pending && <button type="button" className="secondary-button" disabled={action.busy} onClick={verify}><RefreshCw size={14} aria-hidden="true"/>核对删除结果</button>}
        {pending && resumable.length > 0 && <button type="button" className="primary-button" disabled={action.busy} onClick={() => submit(resumable)}>完成本地清理（{resumable.length} 条）</button>}
        {!record && <button type="button" className="primary-button danger-confirm" disabled={action.busy || !selection.length} onClick={() => submit()}><Trash2 size={14} aria-hidden="true"/>删除 {selection.length} 条本地凭证</button>}
      </div>
    </section>
  </DialogFrame>;
}
