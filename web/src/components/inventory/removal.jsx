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

async function readRemovalItem(token, id) {
  try {
    const item = await inventoryRequest(token, "items/" + encodeURIComponent(id));
    if (item.id !== id || !Number.isSafeInteger(item.revision) || item.revision < 1) {
      return {id, readError:"库存编号或版本尚未核实。"};
    }
    return item;
  } catch (error) {
    return {id, readError:safeFailure(error)};
  }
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
  const pending = record && !results;
  const resumable = checked?.filter(item => item.removalRequestedAt && !item.removedAt) || [];
  const retryable = checked?.filter(item => !item.readError && !item.removalRequestedAt && !record.outcomes?.[item.id]) || [];

  function applyOutcomes(operation, outcomes, verified = false) {
    const receipt = operation.items.map(item => outcomes[item.id]).filter(Boolean);
    const removed = receipt.filter(row => row.code.toLowerCase() === "local_removed").length;
    const remaining = operation.items.length - receipt.length;
    if (remaining) {
      const next = {...operation, outcomes};
      setRecord(next);
      onPending(next.id, next);
      setWarning(true);
      setMessage(verified ? "已核实删除 " + removed + " 条，" + remaining + " 条仍待核实。"
        : "已确认删除 " + removed + " 条，" + remaining + " 条本地提交仍待核实。");
    } else {
      onPending(operation.id, null);
      if (removed === receipt.length) {
        onClose(true, "已删除 " + removed + " 条本地凭证。");
      } else {
        setResults(receipt);
        setWarning(true);
        setMessage(verified ? "已核实删除 " + removed + " 条，其余所选版本已变化或操作被拒绝，请回到库存重新选择。"
          : "已删除 " + removed + " 条本地凭证，其余 " + (receipt.length - removed) + " 条请查看逐项结果。");
      }
    }
    onReceipt();
  }

  function submit(entries = selection) {
    if (action.busy || !entries.length) return;
    const expected = record || {id:operationId(), items: entries.map(({id, revision, label, state, removalRequestedAt}) =>
      ({id, revision, label, state, removalRequestedAt})), outcomes:{}};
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
      applyOutcomes(expected, outcomes);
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
      // A new import can reuse an already deleted inventory ID. Re-read
      // only unresolved selections and preserve their siblings' receipts.
      const pendingItems = record.items.filter(item => !record.outcomes[item.id]);
      const values = [];
      for (let offset = 0; offset < pendingItems.length; offset += 8) {
        const group = pendingItems.slice(offset, offset + 8);
        const rows = await Promise.all(group.map(item => readRemovalItem(token, item.id)));
        values.push(...rows);
      }
      return values;
    }, values => {
      setChecked(values);
      const outcomes = {...record.outcomes};
      const selectedVersions = new Map(record.items.map(item => [item.id, item.revision]));
      for (const item of values) {
        if (item.readError) continue;
        if (item.removedAt) outcomes[item.id] = {id:item.id,code:"LOCAL_REMOVED"};
        else if (!item.removalRequestedAt && item.revision !== selectedVersions.get(item.id)) {
          // A delayed original request is fenced by its exact revision. A newer
          // unchanged-local-material record confirms that old selection is stale.
          outcomes[item.id] = {id:item.id,code:"REVISION_CONFLICT"};
        }
      }
      applyOutcomes(record, outcomes, true);
    }, error => { setWarning(true); setMessage(safeFailure(error)); });
  }

  function close() {
    const confirmed = results || Object.values(record?.outcomes || {});
    onClose(confirmed.some(row => row.code.toLowerCase() === "local_removed"));
  }

  return <DialogFrame busy={action.busy} onClose={close}>
    <section className="batch-dialog inventory-dialog inventory-removal-dialog" role="dialog" aria-modal="true" aria-labelledby="inventory-removal-title">
      <div className="dialog-header"><div><h2 id="inventory-removal-title">{record ? "本地删除结果" : "删除本地凭证"}</h2><span>已选 {items.length} 条凭证</span></div>
        <button type="button" className="icon-button" aria-label="关闭删除窗口" disabled={action.busy} onClick={close}><X size={17} aria-hidden="true"/></button>
      </div>
      <div className="inventory-removal-body">
        <p className="inventory-removal-hint">删除本地保存的 OAuth 授权材料，并从库存列表移除。导入记录、使用历史及远端关联仍会保留；CPA、Sub2API 上的账号不受影响。</p>
        <ul className="inventory-removal-items" aria-label="本地删除凭证清单">{items.map(item => {
          const receipt = results?.find(row => row.id === item.id) || record?.outcomes?.[item.id];
          const current = checked?.find(row => row.id === item.id);
          return <li key={item.id}><bdi>{item.label || item.email || item.id}</bdi><span>{receipt ? reasonText(receipt.code) : current?.readError || inventoryItemState(current || item)}</span></li>;
        })}</ul>
        <Notice warning={warning}>{action.busy ? reading ? "正在核对本地删除结果…" : "正在删除本地凭证…" : message}</Notice>
        {pending && !action.busy && !message && <Notice warning>上次删除结果待核实，请先读取本地记录。</Notice>}
        {pending && retryable.length > 0 && <p className="inventory-muted">这些条目的原请求仍可能迟到。可按相同版本重试删除，服务端会核对每条结果。</p>}
      </div>
      <div className="dialog-footer">
        <button type="button" className="cancel-button" disabled={action.busy} onClick={close}>{record ? "关闭" : "取消"}</button>
        {pending && <button type="button" className="secondary-button" disabled={action.busy} onClick={verify}><RefreshCw size={14} aria-hidden="true"/>核对删除结果</button>}
        {pending && resumable.length > 0 && <button type="button" className="primary-button" disabled={action.busy} onClick={() => submit(resumable)}>完成本地清理（{resumable.length} 条）</button>}
        {pending && retryable.length > 0 && <button type="button" className="primary-button" disabled={action.busy} onClick={() => submit(retryable)}>重试本地删除（{retryable.length} 条）</button>}
        {!record && <button type="button" className="primary-button danger-confirm" disabled={action.busy || !selection.length} onClick={() => submit()}><Trash2 size={14} aria-hidden="true"/>删除 {selection.length} 条本地凭证</button>}
      </div>
    </section>
  </DialogFrame>;
}
