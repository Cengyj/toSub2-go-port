import React, { useEffect, useRef, useState } from "react";
import { BadgeCheck, ChevronDown, CircleAlert, FileText, FolderInput, History, Plus, ShieldCheck, X } from "lucide-react";
import { DialogFrame } from "../ui.jsx";
import { useInventoryAction } from "../../hooks/inventory.js";
import { inventoryRequest, operationId, reasonText, safeFailure } from "../../lib/inventory.js";
import { readImportPreview } from "../../lib/inventoryImportPreview.js";
import { CopyButton, Notice } from "./common.jsx";
import "./import.css";

const rowStatus = {saved: "已保存，待加入自动补充库存", duplicate: "重复导入", rejected: "已拒绝", conflict: "授权冲突", save_pending: "保存结果待核实"};
const batchStatus = {complete: "批次处理完成", partial: "批次部分保存", pending: "批次待核实", rejected: "批次已拒绝"};
const limitFiles = 64;
const limitBytes = 8 * 1024 * 1024;
const limitTotal = 24 * 1024 * 1024;
const emptySelection = {items: [], bytes: 0, skipped: 0, issues: []};

export function isFileDrag(event) {
  const data = event.dataTransfer;
  return !!data && (Array.from(data.types || []).includes("Files") || data.files?.length > 0);
}

export function droppedFiles(event) {
  return Array.from(event.dataTransfer?.files || []);
}

function displayBytes(bytes) {
  if (bytes < 1024) return bytes + " B";
  const mib = 1024 * 1024;
  return bytes < mib ? Number((bytes / 1024).toFixed(1)) + " KiB" : Number((bytes / mib).toFixed(1)) + " MiB";
}

function appendFiles(current, additions) {
  const items = [...current.items];
  let bytes = current.bytes;
  let skipped = 0;
  const issues = [];
  for (const file of additions) {
    let reason;
    if (!/\.json$/i.test(file.name) && file.type !== "application/json") reason = "请选择 JSON 文件";
    else if (!file.size) reason = "文件为空";
    else if (file.size > limitBytes) reason = "超过单文件 8 MiB 上限";
    else if (items.length >= limitFiles) reason = "已达到本批 64 个文件上限";
    else if (bytes + file.size > limitTotal) reason = "加入后超过本批 24 MiB 上限";
    if (reason) {
      skipped++;
      if (issues.length < 4) issues.push({name: file.name, reason});
      continue;
    }
    const key = (items.at(-1)?.key || 0) + 1;
    items.push({key, file});
    bytes += file.size;
  }
  return {items, bytes, skipped, issues};
}

function SelectionIssues({selection}) {
  if (!selection.skipped) return null;
  return <div className="inventory-import-issues" role="alert">
    <CircleAlert size={16} aria-hidden="true"/>
    <div><strong>已跳过 {selection.skipped} 个文件</strong>
      <ul>{selection.issues.map(({name, reason}, i) => <li key={i}><bdi>{name}</bdi> · {reason}</li>)}</ul>
      {selection.skipped > selection.issues.length && <small>另有 {selection.skipped - selection.issues.length} 个文件未加入。</small>}
    </div>
  </div>;
}

function useFilePreviews(selection, setSelection) {
  // Read one file at a time. Appending more files keeps the active read alive.
  const next = selection.items.find(item => !item.preview);
  useEffect(() => {
    if (!next) return;
    return readImportPreview(next.file, preview => {
      setSelection(current => {
        if (!current.items.includes(next)) return current;
        return {...current, items: current.items.map(item => item === next ? {...item, preview} : item)};
      });
    });
  }, [next, setSelection]);
}

function FileQueue({selection, disabled, onRemove}) {
  let accounts = 0, counted = 0, pending = 0, unknown = 0, unrecognized = 0;
  for (const {preview} of selection.items) {
    if (!preview) pending++;
    else {
      unrecognized += preview.unrecognized || 0;
      if (Number.isInteger(preview.count)) { accounts += preview.count; counted++; }
      else unknown++;
    }
  }
  const partial = pending || unknown || unrecognized;
  const details = [];
  if (pending) details.push(pending + " 个文件统计中");
  if (unknown) details.push(unknown + " 个文件无法统计");
  if (unrecognized) details.push(unrecognized + " 项格式未识别");
  return <div className="inventory-import-queue">
    <div className="inventory-import-queue-heading"><strong>待导入文件</strong>
      <span className="inventory-import-queue-summary" role="status" aria-atomic="true">
        {selection.items.length} 个文件 · {displayBytes(selection.bytes)}
        {!!counted && <> · <strong>{partial ? "已识别 " : "共 "}{accounts} 个账号</strong></>}
        {details.length > 0 && " · " + details.join(" · ")}
      </span>
    </div>
    <ul aria-label="待导入文件">{selection.items.map(({key, file, preview}) => {
      const known = Number.isInteger(preview?.count);
      const meta = [preview?.format, displayBytes(file.size), preview?.reason];
      if (preview?.unrecognized) meta.push(preview.unrecognized + " 项格式未识别");
      return <li key={key}>
        <span className="inventory-import-file-icon"><FileText size={16} aria-hidden="true"/></span>
        <span className="inventory-import-file-info"><bdi className="inventory-import-file-name" title={file.name}>{file.name}</bdi>
          <span className="inventory-import-file-size">{meta.filter(Boolean).join(" · ")}</span>
        </span>
        <span className="inventory-import-file-count" data-tone={!preview ? "pending" : known ? "ready" : "warning"}>
          {!preview ? "统计中…" : known ? preview.count + " 个账号" : "无法统计"}
        </span>
        <button type="button" className="icon-button" aria-label={"移除 " + file.name} title={"移除 " + file.name}
          disabled={disabled} onClick={event => onRemove(event, key)}><X size={14} aria-hidden="true"/></button>
      </li>;
    })}</ul>
  </div>;
}

function FilePicker({selection, disabled, dragging, onAdd, onRemove}) {
  const input = useRef(null);
  const picker = useRef(null);
  function remove(event, key) {
    const row = event.currentTarget.closest("li");
    const other = row.nextElementSibling || row.previousElementSibling;
    (other?.querySelector("button") || picker.current)?.focus();
    onRemove(key);
  }
  return <div className="inventory-import-picker">
    <input ref={input} hidden aria-label="凭证文件" type="file" accept=".json,application/json" multiple disabled={disabled}
      onChange={event => {
        const files = Array.from(event.target.files);
        event.target.value = "";
        if (files.length) onAdd(files);
      }}/>
    <button ref={picker} type="button" className={"inventory-import-dropzone" + (dragging ? " is-dragging" : "")}
      disabled={disabled} onClick={() => input.current?.click()} aria-label="选择凭证文件" aria-describedby="inventory-import-formats">
      <span className="inventory-import-drop-icon"><FolderInput size={24} aria-hidden="true"/></span>
      <span className="inventory-import-drop-prompt"><strong>{dragging ? "松开以预览账号数量" : "拖入 JSON 文件"}</strong>
        <span id="inventory-import-formats">CPA Codex 或 Sub2API，支持多文件和 JSON 数组</span>
      </span>
      <span className="inventory-import-browse"><Plus size={14} aria-hidden="true"/>选择文件</span>
    </button>
    <p className="inventory-import-limits">单文件最多 8 MiB · 每批最多 64 个文件、24 MiB、2,000 条记录</p>
    {!!selection.items.length && <>
      <FileQueue selection={selection} disabled={disabled} onRemove={remove}/>
      <p className="inventory-import-limits">账号数按文件结构预估，实际入库数量见保存回执。</p>
    </>}
    <SelectionIssues selection={selection}/>
  </div>;
}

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
  const ResultIcon = batch.status === "complete" ? BadgeCheck : CircleAlert;
  const counts = new Map();
  for (const row of batch.results) counts.set(row.status, (counts.get(row.status) || 0) + 1);
  const labels = {saved: "已保存", duplicate: "重复", rejected: "拒绝", conflict: "冲突", save_pending: "待核实"};
  return <div className="inventory-batch inventory-import-receipt">
    <div className="inventory-import-result-heading" role="status">
      <ResultIcon size={18} aria-hidden="true" className={batch.status === "complete" ? "is-complete" : "is-warning"}/>
      <strong>{batchStatus[batch.status] || "批次状态待核实"}</strong>
      <span>{[...counts].map(([status, count]) => labels[status] + " " + count).join(" · ")}</span>
    </div>
    <p>批次编号 <code>{batch.id}</code> <CopyButton value={batch.id}>复制批次编号</CopyButton></p>
    <ol aria-label="逐项导入回执">{batch.results.map(result => <li key={result.fileIndex + "/" + result.itemIndex}>
      <span>文件 {result.fileIndex}{result.itemIndex > 0 ? " · 第 " + result.itemIndex + " 项" : " · 文件结构"}</span>
      <div>{rowStatus[result.status]}{result.code && <small>{reasonText(result.code)}</small>}</div>
    </li>)}</ol>
  </div>;
}

export function ImportDialog({token, lastId, initiallyUncertain, initialFiles = [], onSettlement, onBatch, onReceipt, onClose, onActivity}) {
  const submittedFiles = useRef(0);
  const [selection, setSelection] = useState(() => initiallyUncertain ? emptySelection : appendFiles(emptySelection, initialFiles));
  useFilePreviews(selection, setSelection);
  const [id, setId] = useState(lastId || "");
  const [batch, setBatch] = useState(null);
  const [error, setError] = useState("");
  const [uncertain, setUncertain] = useState(initiallyUncertain);
  const [resumeAllowed, setResumeAllowed] = useState(false);
  const [lookupOpen, setLookupOpen] = useState(!!initiallyUncertain);
  const [dragging, setDragging] = useState(false);
  const dragDepth = useRef(0);
  const action = useInventoryAction(token, onActivity);
  const count = selection.items.length;
  const pickerDisabled = action.busy || (uncertain && !resumeAllowed);
  useEffect(() => {
    // Dropping a file on the backdrop would otherwise navigate away with a private file open.
    const preventNavigation = event => {
      if (isFileDrag(event)) {
        event.preventDefault();
        event.dataTransfer.dropEffect = "none";
      }
    };
    window.addEventListener("dragover", preventNavigation);
    window.addEventListener("drop", preventNavigation);
    return () => {
      window.removeEventListener("dragover", preventNavigation);
      window.removeEventListener("drop", preventNavigation);
    };
  }, []);
  function add(files) {
    if (pickerDisabled) return;
    setSelection(current => appendFiles(current, files));
    setError("");
  }
  function remove(key) {
    setSelection(current => {
      const items = current.items.filter(entry => entry.key !== key);
      return {...emptySelection, items, bytes: items.reduce((sum, entry) => sum + entry.file.size, 0)};
    });
  }
  function handleDrag(event) {
    if (!isFileDrag(event)) return;
    event.preventDefault();
    event.stopPropagation();
    if (event.type === "dragover") {
      event.dataTransfer.dropEffect = pickerDisabled ? "none" : "copy";
    } else if (event.type === "drop") {
      dragDepth.current = 0;
      setDragging(false);
      if (pickerDisabled) return;
      const incoming = droppedFiles(event);
      if (incoming.length) add(incoming);
      else setError("请选择 JSON 文件，文件夹需展开后导入。");
    } else {
      dragDepth.current = Math.max(0, dragDepth.current + (event.type === "dragenter" ? 1 : -1));
      setDragging(!pickerDisabled && dragDepth.current > 0);
    }
  }
  function received(value, expected) {
    if (!matchesBatch(value, expected, submittedFiles.current)) {
      setUncertain(true); onSettlement(expected);
      setBatch(null); setResumeAllowed(false); setSelection(emptySelection); setLookupOpen(true);
      setError("批次编号或逐项回执不完整，请按原批次编号重新读取。");
      return;
    }
    setBatch(value);
    const waiting = value.status === "pending" || value.results?.some(row => row.status === "save_pending");
    setUncertain(!!waiting); onSettlement(waiting ? value.id : "");
    setResumeAllowed(!!waiting);
    if (waiting) { setSelection(emptySelection); setLookupOpen(true); }
    onReceipt(value);
  }
  function submit(event) {
    event.preventDefault();
    if (pickerDisabled || !count) return;
    const resuming = uncertain && resumeAllowed;
    const batchId = resuming ? id : operationId();
    const form = new FormData();
    form.append("operationId", batchId);
    for (const {file} of selection.items) form.append("files", file);
    submittedFiles.current = count;
    setSelection(emptySelection);
    setId(batchId); setBatch(null); setError(""); setResumeAllowed(false);
    onBatch(batchId);
    void action.perform(() => inventoryRequest(token, "imports", {method: "POST", body: form}), value => received(value, batchId), problem => {
      const waiting = resuming || problem.uncertain;
      setUncertain(waiting); onSettlement(waiting ? batchId : "");
      if (waiting) setLookupOpen(true);
      setError(safeFailure(problem));
    });
  }
  function verify(event) {
    event.preventDefault();
    if (action.busy) return;
    if (!/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,95}$/.test(id)) { setError("请输入有效的批次编号。"); return; }
    setError("");
    void action.perform(() => inventoryRequest(token, "imports/" + encodeURIComponent(id)), value => received(value, id), problem => {
      setResumeAllowed(uncertain && problem.status === 404);
      setError(safeFailure(problem));
    });
  }
  return <DialogFrame onClose={onClose} busy={action.busy}>
    <section className="batch-dialog inventory-dialog inventory-import-dialog" role="dialog" aria-modal="true" aria-labelledby="inventory-import-title" aria-describedby="inventory-import-hint"
      onDragEnter={handleDrag} onDragOver={handleDrag} onDragLeave={handleDrag} onDrop={handleDrag}>
      <div className="dialog-header"><h2 id="inventory-import-title">导入 OAuth 凭证</h2></div>
      <div className="inventory-import-body">
      <p id="inventory-import-hint" className="inventory-import-hint"><ShieldCheck size={17} aria-hidden="true"/>保存到 CPA 和 Sub2API 共用的本地库存，导入后待启用。</p>
      {uncertain && <Notice>{resumeAllowed
        ? "可按原顺序重新选择原批次文件，继续本地保存。服务器按批次编号与原文件内容核对。"
        : "上次导入的结果待核实，请先读取原批次回执。"}</Notice>}
      <FilePicker selection={selection} disabled={pickerDisabled} dragging={dragging} onAdd={add} onRemove={remove}/>
      <Notice>{action.busy && "正在处理本地材料与回执…"}</Notice>
      <Notice warning>{error}</Notice>
      <BatchReceipt batch={batch}/>
      <div className="inventory-import-lookup">
        <button type="button" className="inventory-import-lookup-toggle" aria-expanded={lookupOpen} aria-controls="inventory-import-lookup-form"
          onClick={() => setLookupOpen(open => !open)}><History size={15} aria-hidden="true"/>核对导入批次<ChevronDown size={15} aria-hidden="true"/></button>
        <form id="inventory-import-lookup-form" hidden={!lookupOpen} onSubmit={verify}>
          <label className="inventory-field"><span>批次编号</span><input type="text" value={id} maxLength={96} disabled={action.busy || uncertain}
            placeholder="输入批次编号" autoComplete="off" spellCheck={false} onChange={event => { submittedFiles.current = 0; setBatch(null); setId(event.target.value); }}/></label>
          <button type="submit" className="secondary-button" disabled={!id || action.busy}>读取批次回执</button>
        </form>
      </div>
      </div>
      <form className="dialog-footer" onSubmit={submit}>
        <button type="button" className="cancel-button" disabled={action.busy} onClick={onClose}>关闭</button>
        <button type="submit" className="primary-button" disabled={!count || pickerDisabled}><ShieldCheck size={15} aria-hidden="true"/>{uncertain ? "继续保存原批次" : "保存所选文件"}{count > 0 && "（" + count + "）"}</button>
      </form>
    </section>
  </DialogFrame>;
}
