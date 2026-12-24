import React, { useRef, useState } from "react";
import { RefreshCw, Trash2, X } from "lucide-react";
import { DialogFrame } from "../ui.jsx";
import { useInventoryAction } from "../../hooks/inventory.js";
import { inventoryItemState, inventoryRequest, inventoryStates, operationId, readInventoryItems, reasonText } from "../../lib/inventory.js";
import { Notice } from "./common.jsx";
import "./removal.css";

// Removing a live item commits an intent and then a tombstone. A retried
// intent has only the final commit left. A later tombstone at this ID can
// belong to another login even if its inventory state is identical.
function removedResult(original, {id,revision,state}) {
  if (!Number.isSafeInteger(revision) || revision < 1 || typeof state !== "string" || !Object.hasOwn(inventoryStates,state)) return null;
  // A verified resume submits the intent at N+1. It cannot extend the
  // completion bound of the original selection beyond N+2.
  const delta = revision - original.revision;
  if (delta !== 1 && (delta !== 2 || original.removalRequestedAt)) return {id,code:"REVISION_CONFLICT"};
  // Removing an unfinished import can restore the previous remote state.
  if (original.state && original.state !== "save_pending" && state !== original.state) return {id,code:"STATE_CONFLICT"};
  return {id,code:"LOCAL_REMOVED"};
}

function removalResults(results, items, previous) {
  if (!Array.isArray(results) || results.length !== items.length) return null;
  const selections = new Map(items.map(item => [item.id,item]));
  const outcomes = {...previous};
  for (const row of results) {
    const original = selections.get(row?.id);
    if (!original || typeof row.code !== "string" || !row.code) return null;
    selections.delete(row.id);
    if (!finalRemovalResult(row)) continue;
    const result = row.code.toLowerCase() === "local_removed" ? removedResult(original,row) : {id:row.id,code:row.code};
    if (result) outcomes[row.id] = result;
  }
  return outcomes;
}

const finalRemovalCodes = new Set(["local_removed", "revision_conflict", "state_conflict", "removal_busy", "removal_recovery_required", "inventory_conflict", "inventory_not_found", "inventory_invalid"]);

export function finalRemovalResult(row) {
  return typeof row?.code === "string" && finalRemovalCodes.has(row.code.toLowerCase());
}

export function InventoryRemovalDialog({token, selection, confirmationProblem, previous, onPending, onReceipt, onActivity, onClose}) {
  const action = useInventoryAction(token, onActivity);
  const [record, setRecord] = useState(previous || null);
  const [results, setResults] = useState(null);
  const [checked, setChecked] = useState(null);
  const [message, setMessage] = useState("");
  const [warning, setWarning] = useState(false);
  const [reading, setReading] = useState(false);
  const items = record?.items || selection;
  const problem = !record && confirmationProblem?.();
  const pending = record && !results;
  const resumable = checked?.resumable || [];
  const retryable = checked?.retryable || [];
  // A verified retry gets a new set of rows. A stopped request must never
  // restore the permission held by its original confirmation button.
  const allowed = useRef(null);
  const permission = record ? checked : selection;
  allowed.current = action.busy || results || problem ? null : permission;

  function applyOutcomes(operation, outcomes, verified = false) {
    let remaining = 0, removed = 0;
    for (const item of operation.items) {
      const receipt = outcomes[item.id];
      if (!receipt) remaining++;
      else if (receipt.code.toLowerCase() === "local_removed") removed++;
    }
    if (remaining) {
      const next = {...operation, outcomes};
      setRecord(next);
      onPending(next.id, next);
      setWarning(true);
      setMessage(verified ? "已核实删除 " + removed + " 条，" + remaining + " 条仍待核实。"
        : "已确认删除 " + removed + " 条，" + remaining + " 条本地提交仍待核实。");
    } else {
      onPending(operation.id, null);
      if (removed === operation.items.length) {
        onClose(true, "已删除 " + removed + " 条本地凭证。");
      } else {
        setResults(outcomes);
        setWarning(true);
        setMessage(verified ? "已核实删除 " + removed + " 条，其余所选版本已变化或操作被拒绝，请回到库存重新选择。"
          : "已删除 " + removed + " 条本地凭证，其余 " + (operation.items.length - removed) + " 条请查看逐项结果。");
      }
    }
    onReceipt();
  }

  function submit(entries = selection) {
    if (!permission || allowed.current !== permission || !entries.length || !record && confirmationProblem?.()) return;
    allowed.current = null;
    const expected = record || {id:operationId(), items: entries.map(({id, revision, label, workspace, state, removalRequestedAt}) =>
      ({id, revision, label, workspace, state, removalRequestedAt})), outcomes:{}};
    setReading(false); setMessage(""); setChecked(null); setResults(null);
    void action.perform(() => {
      setRecord(expected); onPending(expected.id, expected);
      return inventoryRequest(token, "removal", {method:"POST", body:{ids:entries.map(({id, revision, state}) => ({id, revision, expectedState:state}))}});
    }, response => {
      const settled = removalResults(response.results, entries, expected.outcomes);
      if (!settled) {
        setWarning(true); setMessage("删除回执尚不完整，请读取本地记录核实，勿重复提交。");
        return;
      }
      applyOutcomes(expected, settled);
    }, error => {
      setWarning(true); setMessage(error.message);
      if (!error.uncertain && !record) { setRecord(null); onPending(expected.id,null); }
      onReceipt();
    });
  }

  function verify() {
    if (!record || action.busy) return;
    allowed.current = null;
    setReading(true); setMessage(""); setChecked(null);
    const selectedVersions = new Map();
    for (const item of record.items) {
      if (!record.outcomes[item.id]) selectedVersions.set(item.id, item);
    }
    void action.perform(signal => readInventoryItems(token, [...selectedVersions.keys()], signal), values => {
      const outcomes = {...record.outcomes};
      const rows = new Map(), resumable = [], retryable = [];
      for (const item of values) {
        rows.set(item.id, item);
        if (item.readError) continue;
        const original = selectedVersions.get(item.id);
        if (item.removedAt) {
          const result = removedResult(original,item);
          if (result) outcomes[item.id] = result;
        } else if (item.revision !== original.revision && !(item.removalRequestedAt && item.revision === original.revision + 1)) {
          // The removal intent advances the selected revision exactly once.
          // Never use an old dialog to finish a later reimport's new intent.
          outcomes[item.id] = {id:item.id,code:"REVISION_CONFLICT"};
        } else if (original.state && original.state !== item.state) {
          outcomes[item.id] = {id:item.id,code:"STATE_CONFLICT"};
        } else if (item.actions?.remove === true) {
          if (item.removalRequestedAt) resumable.push(item);
          else retryable.push(item);
        }
      }
      setChecked({rows,resumable,retryable});
      applyOutcomes(record, outcomes, true);
    }, error => { setWarning(true); setMessage(error.message); });
  }

  function stopWaiting() {
    if (!action.stopWaiting()) return;
    // Keep confirmed outcomes, but a stopped read cannot authorize a retry.
    setChecked(null);
    setWarning(true);
    setMessage("已结束等待。服务端可能仍在处理删除请求，结果待核实。请先核对删除结果。");
  }

  function close() {
    const confirmed = Object.values(results || record?.outcomes || {});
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
          const receipt = results?.[item.id] || record?.outcomes?.[item.id];
          const current = checked?.rows.get(item.id);
          return <li key={item.id}><bdi>{item.label || item.email || item.id}</bdi><span>{item.workspace && "工作区 " + item.workspace + " · "}{receipt ? reasonText(receipt.code) : current?.readError || inventoryItemState(current || item)}</span></li>;
        })}</ul>
        {problem && <Notice warning>{problem}</Notice>}
        <Notice warning={warning}>{action.busy ? reading ? "正在核对本地删除结果…" : "正在删除本地凭证…" : message}</Notice>
        {pending && !action.busy && !message && <Notice warning>上次删除结果待核实，请先读取本地记录。</Notice>}
        {pending && retryable.length > 0 && <p className="inventory-muted">这些条目的原请求仍可能迟到。可按相同版本重试删除，服务端会核对每条结果。</p>}
      </div>
      <div className="dialog-footer">
        <button type="button" className="cancel-button" onClick={action.busy ? stopWaiting : close}>{action.busy ? "结束等待" : record ? "关闭" : "取消"}</button>
        {pending && <button type="button" className="secondary-button" disabled={action.busy} onClick={verify}><RefreshCw size={14} aria-hidden="true"/>核对删除结果</button>}
        {pending && resumable.length > 0 && <button type="button" className="primary-button" disabled={action.busy} onClick={() => submit(resumable)}>完成本地清理（{resumable.length} 条）</button>}
        {pending && retryable.length > 0 && <button type="button" className="primary-button" disabled={action.busy} onClick={() => submit(retryable)}>重试本地删除（{retryable.length} 条）</button>}
        {!record && <button type="button" className="primary-button danger-confirm" disabled={action.busy || !selection.length || !!problem} onClick={() => submit()}><Trash2 size={14} aria-hidden="true"/>删除 {selection.length} 条本地凭证</button>}
      </div>
    </section>
  </DialogFrame>;
}
