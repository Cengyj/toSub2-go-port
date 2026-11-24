import React, { useRef, useState } from "react";
import { DialogFrame } from "../ui.jsx";
import { useInventoryAction } from "../../hooks/inventory.js";
import { inventoryRequest, operationId, reasonText, safeFailure } from "../../lib/inventory.js";
import { CopyButton, Notice } from "./common.jsx";

const rowStatus = {saved: "已保存，待加入自动补充库存", duplicate: "重复导入", rejected: "已拒绝", conflict: "授权冲突", save_pending: "保存结果待核实"};
const batchStatus = {complete: "批次处理完成", partial: "批次部分保存", pending: "批次待核实", rejected: "批次已拒绝"};

function matchesBatch(batch, id, fileCount) {
  if (batch?.id !== id || !Array.isArray(batch.results) || !batch.results.length || batch.results.length > 2000) return false;
  const files = new Set();
  const positions = new Set();
  const statuses = new Set();
  for (const row of batch.results) {
    if (!row || !Object.hasOwn(rowStatus, row.status) || !Number.isInteger(row.fileIndex) ||
        row.fileIndex < 1 || row.fileIndex > (fileCount || 64) || !Number.isInteger(row.itemIndex) || row.itemIndex < 0) return false;
    const position = row.fileIndex + "/" + row.itemIndex;
    if (positions.has(position)) return false;
    if (["saved","duplicate"].includes(row.status) && (!/^[a-f0-9]{64}$/.test(row.id) || !row.itemIndex)) return false;
    files.add(row.fileIndex);
    positions.add(position);
    statuses.add(row.status);
  }
  const only = (...allowed) => [...statuses].every(value => allowed.includes(value));
  const status = only("saved", "duplicate") ? "complete" : only("conflict", "rejected") ? "rejected" : only("save_pending") ? "pending" : "partial";
  return status === batch.status && (!fileCount || files.size === fileCount);
}

export function BatchReceipt({batch}) {
  if (!batch) return null;
  return <div className="inventory-batch">
    <strong>{batchStatus[batch.status] || "批次状态待核实"}</strong>
    <p>批次编号 <code>{batch.id}</code> <CopyButton value={batch.id}>复制批次编号</CopyButton></p>
    <ol>{(batch.results || []).map((result, i) => <li key={i}>
      文件 {result.fileIndex}{result.itemIndex > 0 ? " · 第 " + result.itemIndex + " 项" : " · 文件结构"} · {rowStatus[result.status] || "待核实"}
      {result.code && <small> {reasonText(result.code)}</small>}
    </li>)}</ol>
  </div>;
}

export function ImportDialog({token, lastId, initiallyUncertain, onSettlement, onBatch, onReceipt, onClose, onActivity}) {
  const input = useRef(null);
  const submittedFiles = useRef(0);
  const [count, setCount] = useState(0);
  const [id, setId] = useState(lastId || "");
  const [batch, setBatch] = useState(null);
  const [error, setError] = useState("");
  const [uncertain, setUncertain] = useState(initiallyUncertain);
  const [resumeAllowed, setResumeAllowed] = useState(false);
  const action = useInventoryAction(token, onActivity);
  function received(value, expected) {
    if (!matchesBatch(value, expected, submittedFiles.current)) {
      setUncertain(true); onSettlement(expected);
      setBatch(null); setResumeAllowed(false);
      setError("批次编号或逐项回执不完整，请按原批次编号重新读取。");
      return;
    }
    setBatch(value);
    const waiting = value.status === "pending" || value.results?.some(row => row.status === "save_pending");
    setUncertain(!!waiting); onSettlement(waiting ? value.id : "");
    setResumeAllowed(!!waiting);
    onReceipt(value);
  }
  function submit(event) {
    event.preventDefault();
    if (action.busy || !input.current?.files?.length || (uncertain && !resumeAllowed)) return;
    const files = [...input.current.files];
    if (files.length > 64 || files.some(file => file.size > 8*1024*1024) || files.reduce((total,file) => total+file.size,0) > 24*1024*1024) {
      setError("单批最多 64 个文件，单文件上限 8 MiB，批次上限 24 MiB。");
      return;
    }
    const resuming = uncertain && resumeAllowed;
    const batchId = resuming ? id : operationId();
    const form = new FormData();
    form.append("operationId", batchId);
    for (const file of files) form.append("files", file);
    submittedFiles.current = files.length;
    input.current.value = "";
    setCount(0);
    setId(batchId); setBatch(null); setError(""); setResumeAllowed(false);
    onBatch(batchId);
    void action.perform(() => inventoryRequest(token, "imports", {method: "POST", body: form}), value => received(value, batchId), problem => {
      const waiting = resuming || problem.uncertain;
      setUncertain(waiting); onSettlement(waiting ? batchId : "");
      setError(safeFailure(problem));
    });
  }
  function verify() {
    if (!/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,95}$/.test(id)) { setError("请输入有效的批次编号。"); return; }
    setError("");
    void action.perform(() => inventoryRequest(token, "imports/" + encodeURIComponent(id)), value => received(value, id), problem => {
      setResumeAllowed(uncertain && problem.status === 404);
      setError(safeFailure(problem));
    });
  }
  return <DialogFrame onClose={onClose} busy={action.busy}>
    <form className="batch-dialog inventory-dialog" role="dialog" aria-modal="true" aria-labelledby="inventory-import-title" onSubmit={submit}>
      <div className="dialog-header"><h2 id="inventory-import-title">导入 OAuth 凭证</h2></div>
      <p className="dialog-hint">选择 CPA Codex JSON、Sub2API 多账号文档或受支持的数组。文件仅提交到当前控制台。保护保存后，可在库存中选择加入自动补充。</p>
      {resumeAllowed && <Notice>可按原顺序重新选择原批次文件，继续本地保存。服务器按批次编号与原文件内容核对。</Notice>}
      <label className="inventory-field">凭证文件<input ref={input} type="file" accept=".json,application/json" multiple disabled={action.busy || (uncertain && !resumeAllowed)} onChange={event => setCount(event.target.files.length)}/></label>
      <Notice>{action.busy && "正在处理本地材料与回执…"}</Notice>
      <Notice warning>{error}</Notice>
      <BatchReceipt batch={batch}/>
      <label className="inventory-field">核对导入批次<input type="text" value={id} maxLength={96} disabled={action.busy || uncertain} placeholder="批次编号" autoComplete="off" spellCheck={false} onChange={event => { submittedFiles.current = 0; setBatch(null); setId(event.target.value); }}/></label>
      <div className="dialog-footer">
        <button type="button" className="cancel-button" disabled={action.busy} onClick={onClose}>关闭</button>
        <button type="button" className="secondary-button" disabled={!id || action.busy} onClick={verify}>读取批次回执</button>
        <button className="primary-button" disabled={!count || action.busy || (uncertain && !resumeAllowed)}>{uncertain ? "继续保存原批次" : "保存所选文件"}{count > 0 && "（" + count + "）"}</button>
      </div>
    </form>
  </DialogFrame>;
}
