import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { CheckCircle2, ChevronDown, CircleAlert, FileText, FolderInput, History, ListPlus, LoaderCircle, Plus, X } from "lucide-react";
import { DialogFrame } from "../ui.jsx";
import { useInventoryAction } from "../../hooks/inventory.js";
import { inventoryRequest, knownInventoryReason, operationId, reasonText } from "../../lib/inventory.js";
import { matchesBatch, maxImportFiles } from "../../lib/inventoryLocalReceipt.js";
import { readImportPreview } from "../../lib/inventoryImportPreview.js";
import { CopyButton, Notice } from "./common.jsx";
import "./import.css";

const rowStatus = {saved: "已保存到本地", duplicate: "重复导入", rejected: "已拒绝", conflict: "授权冲突", save_pending: "保存结果待核实"};
const batchStatus = {complete: "批次处理完成", partial: "批次部分保存", pending: "批次待核实", rejected: "批次已拒绝"};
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
    else if (items.length >= maxImportFiles) reason = "已达到本批 " + maxImportFiles + " 个文件上限";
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

function summarizeFiles(items) {
  let accounts = 0, counted = 0, pending = 0, unknown = 0, unrecognized = 0;
  for (const {preview} of items) {
    if (!preview) pending++;
    else {
      unrecognized += preview.unrecognized || 0;
      if (Number.isInteger(preview.count)) { accounts += preview.count; counted++; }
      else unknown++;
    }
  }
  return {accounts, counted, pending, unknown, unrecognized, partial: pending + unknown + unrecognized > 0};
}

function importLabel(summary, resuming) {
  if (summary.pending) return "正在统计账号…";
  const action = resuming ? "继续导入" : "导入";
  const quantity = summary.accounts + " 个账号";
  if (!summary.partial) return action + " " + quantity;
  return action + "凭证（" + (summary.counted ? "已识别 " + quantity : "数量待核实") + "）";
}

function FileQueue({selection, summary, disabled, onRemove, addButton}) {
  const {accounts, counted, pending, unknown, unrecognized, partial} = summary;
  const details = [];
  if (pending) details.push(pending + " 个文件统计中");
  if (unknown) details.push(unknown + " 个文件无法统计");
  if (unrecognized) details.push(unrecognized + " 项格式未识别");
  return <div className="inventory-import-queue">
    <div className="inventory-import-queue-heading">
      <div>
        <h3>待导入文件</h3>
        <p className="inventory-import-queue-summary" role="status" aria-atomic="true">
          {counted > 0 && <><strong>{partial ? "已识别 " : "共 "}{accounts} 个账号</strong>{" · "}</>}
          <span>{selection.items.length} 个文件</span>{" · "}<span>{displayBytes(selection.bytes)}</span>
          {details.length > 0 && <span className="import-preview-issues">{details.join(" · ")}</span>}
        </p>
      </div>
      {addButton}
    </div>
    <ul aria-label="待导入文件">{selection.items.map(({key, file, preview}) => {
      const known = Number.isInteger(preview?.count);
      const meta = [preview?.format, displayBytes(file.size), preview?.reason];
      if (preview?.unrecognized) meta.push(preview.unrecognized + " 项格式未识别");
      return <li key={key}>
        <FileText className="inventory-import-file-icon" size={18} aria-hidden="true"/>
        <span className="inventory-import-file-info"><bdi className="inventory-import-file-name" title={file.name}>{file.name}</bdi>
          <span className="inventory-import-file-size">{meta.filter(Boolean).join(" · ")}</span>
        </span>
        <span className="inventory-import-file-count" data-tone={!preview ? "pending" : known && !preview.unrecognized ? "ready" : "warning"}>
          {!preview ? "统计中…" : known ? preview.count + " 个账号" : "无法统计"}
        </span>
        <button type="button" className="icon-button danger remove-import-file" aria-label={"移除 " + file.name} title={"移除 " + file.name}
          disabled={disabled} onClick={event => onRemove(event, key)}><X size={14} aria-hidden="true"/></button>
      </li>;
    })}</ul>
  </div>;
}

function FilePicker({selection, summary, disabled, dragging, onAdd, onRemove}) {
  const input = useRef(null);
  const picker = useRef(null);
  const returnFocus = useRef(null);
  useLayoutEffect(() => {
    if (returnFocus.current) {
      (returnFocus.current.isConnected ? returnFocus.current : picker.current)?.focus();
      returnFocus.current = null;
    }
  }, [selection.items]);
  const queued = selection.items.length > 0;
  function remove(event, key) {
    const row = event.currentTarget.closest("li");
    const other = row.nextElementSibling || row.previousElementSibling;
    returnFocus.current = other?.querySelector("button") || picker.current;
    onRemove(key);
  }
  const choose = () => input.current?.click();
  return <div className={"inventory-import-picker" + (dragging ? " is-dragging" : "")}>
    <input ref={input} hidden aria-label="凭证文件" type="file" accept=".json,application/json" multiple disabled={disabled}
      onChange={event => {
        const files = Array.from(event.target.files);
        event.target.value = "";
        if (files.length) onAdd(files);
      }}/>
    {queued ? <FileQueue selection={selection} summary={summary} disabled={disabled} onRemove={remove}
      addButton={<button ref={picker} type="button" className="inventory-import-dropzone secondary-button import-append" disabled={disabled} onClick={choose}>
        <Plus size={15} aria-hidden="true"/>{dragging ? "松开以追加" : "追加文件"}</button>}/>
      : <button ref={picker} type="button" className="inventory-import-dropzone import-drop-empty" disabled={disabled} onClick={choose}
        aria-label="选择凭证文件" aria-describedby="inventory-import-formats">
        <FolderInput size={25} aria-hidden="true"/>
        <span className="import-drop-copy"><strong>{dragging ? "松开以预览账号" : "拖入 JSON 文件"}</strong>
          <span id="inventory-import-formats">CPA Codex、Sub2API 或 JSON 数组</span>
        </span>
        <span className="secondary-button import-browse-action">选择文件</span>
      </button>}
    {!queued && <p className="inventory-import-limits">单文件 ≤ 8 MiB · 每批最多 64 个文件、24 MiB、2,000 条记录</p>}
    <SelectionIssues selection={selection}/>
  </div>;
}

export const BatchReceipt = React.memo(function BatchReceipt({batch}) {
  const [expanded, setExpanded] = useState(batch?.status !== "complete");
  if (!batch) return null;
  const counts = new Map();
  let joined = 0;
  for (const row of batch.results) {
    counts.set(row.status, (counts.get(row.status) || 0) + 1);
    if (row.status === "saved" && row.code === "SAVED_AVAILABLE") joined++;
  }
  const complete = batch.status === "complete";
  const ResultIcon = complete ? CheckCircle2 : CircleAlert;
  const labels = {saved: "已保存", duplicate: "重复", rejected: "已拒绝", conflict: "授权冲突", save_pending: "待核实"};
  let title = batchStatus[batch.status];
  if (counts.has("save_pending")) title = "批次待核实";
  else if (batch.status === "partial" && !counts.has("saved")) title = "本批没有新增凭证";
  return <div className="inventory-batch inventory-import-receipt" data-tone={complete ? "complete" : "warning"}>
    <div className="inventory-import-result-heading">
      <ResultIcon size={18} aria-hidden="true"/><h3 tabIndex={-1}>{title}</h3>
    </div>
    <ul className="inventory-import-result-counts" aria-label="批次处理摘要">
      {Object.entries(labels).filter(([status]) => counts.has(status)).map(([status, label]) =>
        <li key={status} data-status={status}><span>{status === "saved" && joined === counts.get(status) ? "已加入自动补充" : label}</span><strong>{counts.get(status)}</strong></li>)}
    </ul>
    <details className="inventory-import-receipt-rows" open={expanded} onToggle={event => setExpanded(event.currentTarget.open)}>
      <summary>逐项回执（{batch.results.length}）<ChevronDown size={15} aria-hidden="true"/></summary>
      {expanded && <ol aria-label="逐项导入回执">{batch.results.map(result => {
        const savedLabel = result.status === "saved" && ({
          SAVED_AVAILABLE: "已加入自动补充库存",
          SAVED_PENDING_ACTIVATION: "已保存，待加入自动补充库存",
        })[result.code];
        return <li key={result.fileIndex + "/" + result.itemIndex} data-status={result.status}>
          <span>文件 {result.fileIndex}{result.itemIndex > 0 ? " · 第 " + result.itemIndex + " 项" : " · 文件结构"}</span>
          <div>{savedLabel || rowStatus[result.status]}
            {result.code && !savedLabel && (result.status !== "duplicate" || result.code.toLowerCase() === "removed_grant_retained") &&
              <small>{knownInventoryReason(result.code) ? reasonText(result.code) : "未识别的回执原因，请核对原批次。"}</small>}
          </div>
        </li>;
      })}</ol>}
    </details>
    <div className="inventory-import-batch-id">
      <span>批次编号</span><code>{batch.id}</code><CopyButton value={batch.id}>复制批次编号</CopyButton>
    </div>
  </div>;
});

export function ImportDialog({token, pending, initialFiles = [], onPending, onReceipt, onClose, onActivity,
  embedded = false, active = true, canAct}) {
  const dialog = useRef(null);
  const admission = useRef(null);
  admission.current = {active, canAct};
  const mayAct = () => admission.current.active && (!admission.current.canAct || admission.current.canAct());
  const pendingId = pending?.id;
  const submitted = useRef(pending);
  const [selection, setSelection] = useState(() => pendingId ? emptySelection : appendFiles(emptySelection, initialFiles));
  useFilePreviews(selection, setSelection);
  const [id, setId] = useState(pendingId || "");
  const [batch, setBatch] = useState(null);
  const [error, setError] = useState("");
  const [uncertain, setUncertain] = useState(!!pendingId);
  const [resumeAllowed, setResumeAllowed] = useState(false);
  const [lookupOpen, setLookupOpen] = useState(false);
  const [requestKind, setRequestKind] = useState("saving");
  const [dragging, setDragging] = useState(false);
  const dragDepth = useRef(0);
  const action = useInventoryAction(token, onActivity);
  const count = selection.items.length;
  const summary = summarizeFiles(selection.items);
  const settled = !!batch && !uncertain;
  const canChoose = active && !action.busy && !settled && (!uncertain || resumeAllowed);
  const stage = action.busy ? requestKind : uncertain ? "recovery" : settled ? "receipt" : count ? "review" : "choose";
  const previousStage = useRef({active, stage});
  useEffect(() => {
    const previous = previousStage.current;
    previousStage.current = {active, stage};
    if (!active) return;
    if (stage === "choose" && lookupOpen) {
      dialog.current?.querySelector("#inventory-import-lookup-form input")?.focus();
      return;
    }
    if (previous.active && previous.stage === stage) return;
    const selectors = {
      choose: ".inventory-import-dropzone", review: ".inventory-import-dropzone",
      receipt: ".inventory-import-result-heading h3", recovery: ".inventory-import-state h3, .inventory-import-result-heading h3",
      checking: ".inventory-import-state h3", saving: ".inventory-import-state h3",
    };
    dialog.current?.querySelector(selectors[stage])?.focus();
  }, [active, stage, lookupOpen]);
  useEffect(() => {
    if (!active) return;
    // Dropping a file on the backdrop would otherwise navigate away with a private file open.
    const preventNavigation = event => {
      if (admission.current.active && isFileDrag(event)) {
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
  }, [active]);
  useEffect(() => {
    if (active) return;
    dragDepth.current = 0;
    setDragging(false);
  }, [active]);
  function add(files) {
    if (!mayAct() || action.isBusy() || !canChoose) return;
    setSelection(current => appendFiles(current, files));
    setError(""); setLookupOpen(false);
  }
  function remove(key) {
    if (!mayAct() || action.isBusy() || !canChoose) return;
    setSelection(current => {
      const items = current.items.filter(entry => entry.key !== key);
      return {...emptySelection, items, bytes: items.reduce((sum, entry) => sum + entry.file.size, 0)};
    });
  }
  function handleDrag(event) {
    if (!isFileDrag(event)) return;
    event.preventDefault();
    event.stopPropagation();
    if (!mayAct() || action.isBusy() || !canChoose) {
      event.dataTransfer.dropEffect = "none";
      dragDepth.current = 0; setDragging(false);
      return;
    }
    if (event.type === "dragover") {
      event.dataTransfer.dropEffect = canChoose ? "copy" : "none";
    } else if (event.type === "drop") {
      dragDepth.current = 0;
      setDragging(false);
      if (!canChoose) return;
      const incoming = droppedFiles(event);
      if (incoming.length) add(incoming);
      else setError("请选择 JSON 文件，文件夹需展开后导入。");
    } else {
      dragDepth.current = Math.max(0, dragDepth.current + (event.type === "dragenter" ? 1 : -1));
      setDragging(canChoose && dragDepth.current > 0);
    }
  }
  function received(value, expected) {
    const request = submitted.current || {id:expected,count:0};
    if (!matchesBatch(value, expected, request.count, request.entries)) {
      setError("批次编号或逐项回执不完整，请按原批次编号重新读取。");
      // A malformed historical lookup proves no local submission. Keep the
      // ID editable, but preserve an admitted POST or a known pending batch.
      if (!submitted.current && !uncertain) return;
      setUncertain(true); onPending(request);
      setBatch(null); setResumeAllowed(false); setSelection(emptySelection); setLookupOpen(false);
      return;
    }
    setBatch(value);
    const waiting = value.status === "pending" || value.results?.some(row => row.status === "save_pending");
    setUncertain(!!waiting); onPending(waiting ? request : null);
    setResumeAllowed(!!waiting);
    setSelection(emptySelection); setLookupOpen(false);
    // A manual lookup stays open so the user can read the historical receipt.
    onReceipt(value, value.status === "complete" && request.count > 0);
  }
  function submit(event) {
    event.preventDefault();
    if (!mayAct() || action.isBusy() || !canChoose || !count || summary.pending) return;
    const resuming = uncertain && resumeAllowed;
    const prior = resuming ? submitted.current : null;
    if (prior?.count && prior.count !== count) {
      setError("原批次共有 " + prior.count + " 个文件，请按原顺序选择后继续保存。");
      return;
    }
    const entries = selection.items.map(({preview},i) => preview.entries ?? prior?.entries?.[i] ?? null);
    if (prior?.entries?.some((n,i) => n !== null && n !== entries[i])) {
      setError("文件条目数与原批次不同，请按原顺序选择原文件。");
      return;
    }
    const batchId = resuming ? id : operationId();
    const form = new FormData();
    form.append("operationId", batchId);
    for (const {file} of selection.items) form.append("files", file);
    void action.perform(() => {
      // The action admits one request synchronously, before React renders busy.
      // A second click must not replace that request's recovery identifier.
      submitted.current = {id:batchId,count,entries};
      setRequestKind("saving");
      setId(batchId); setBatch(null); setError(""); setResumeAllowed(false);
      onPending(submitted.current);
      return inventoryRequest(token, "imports", {method: "POST", body: form});
    }, value => received(value, batchId), problem => {
      const waiting = resuming || problem.uncertain;
      if (!waiting) submitted.current = null;
      setUncertain(waiting); onPending(waiting ? submitted.current : null);
      if (problem.uncertain) setSelection(emptySelection);
      else if (resuming) setResumeAllowed(true);
      setError(problem.message);
    });
  }
  function verify(event) {
    event.preventDefault();
    if (!mayAct() || action.isBusy() || count) return;
    if (!/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,95}$/.test(id)) { setError("请输入有效的批次编号。"); return; }
    setError(""); setRequestKind("checking");
    void action.perform(signal => inventoryRequest(token, "imports/" + encodeURIComponent(id), {signal}), value => received(value, id), problem => {
      setResumeAllowed(uncertain && problem.status === 404);
      setError(problem.message);
    });
  }
  function stopWaiting() {
    if (!admission.current.active) return;
    if (!action.stopWaiting()) return;
    // A POST may still commit. Its submitted ID and coverage were recorded
    // before dispatch. A historical lookup alone must not create a new batch.
    setResumeAllowed(false);
    if (requestKind === "saving") {
      setSelection(emptySelection);
      setUncertain(true);
      setError("已结束等待，导入可能仍在处理。请按原批次编号核对回执，勿重复提交。");
    } else {
      setError("已结束等待，尚未取得新的批次回执。可按原编号再次读取。");
    }
  }
  // Only a historical GET can create a zero-file recovery marker. Let
  // the user leave that lookup without unlocking a submitted batch.
  const lookupOnly = uncertain && !resumeAllowed && pending?.id === id && pending.count === 0;
  const canStartAnother = settled || (uncertain && !count && (resumeAllowed || lookupOnly));
  function startAnother() {
    if (!mayAct() || !canStartAnother || action.isBusy()) return;
    if (uncertain) {
      onPending(null);
      setUncertain(false);
    }
    submitted.current = null;
    setSelection(emptySelection); setBatch(null); setLookupOpen(lookupOnly); setError("");
    setResumeAllowed(false); setDragging(false); dragDepth.current = 0;
  }
  function close() {
    if (mayAct() && !action.isBusy()) onClose();
  }
  const content = <section ref={dialog} data-stage={stage} hidden={!active}
      className={(embedded ? "inventory-import-panel" : "batch-dialog") + " inventory-dialog inventory-import-dialog"}
      role={embedded ? undefined : "dialog"} aria-modal={embedded ? undefined : "true"}
      aria-labelledby={embedded ? undefined : "inventory-import-title"} aria-describedby="inventory-import-hint"
      onDragEnter={handleDrag} onDragOver={handleDrag} onDragLeave={handleDrag} onDrop={handleDrag}>
      {!embedded && <header className="dialog-header">
        <div><h2 id="inventory-import-title">导入 OAuth 凭证</h2>
          <span id="inventory-import-hint">新凭证默认加入自动补充，派发时使用目标服务的分组和代理配置。</span>
        </div>
        <button type="button" className="icon-button" disabled={action.busy} onClick={close} aria-label="关闭导入弹窗" title="关闭"><X size={18} aria-hidden="true"/></button>
      </header>}
      <div className="inventory-import-body">
      {embedded && <p id="inventory-import-hint" className="inventory-import-resume-hint">新凭证默认加入自动补充，派发时使用目标服务的分组和代理配置。</p>}
      {action.busy && <div className="inventory-import-state" role="status"><LoaderCircle className="spin" size={18} aria-hidden="true"/>
        <h3 tabIndex={-1}>{stage === "saving" ? "正在保存凭证" : "正在核对批次回执"}</h3>
      </div>}
      {action.busy && <p id="inventory-import-wait" className="inventory-import-resume-hint">
        {stage === "saving" ? "结束等待不会取消已提交的导入，稍后可按原批次编号核对回执。" : "结束等待只停止本次回执查询。"}
      </p>}
      {!action.busy && batch && <BatchReceipt batch={batch}/>}
      {uncertain && !action.busy && !batch && <div className="inventory-import-state" data-tone="warning">
        <CircleAlert size={18} aria-hidden="true"/><h3 tabIndex={-1}>导入结果待核实</h3>
        <div className="inventory-import-batch-id"><span>批次编号</span><code>{id}</code></div>
      </div>}
      {!action.busy && <Notice warning>{error}</Notice>}
      {uncertain && resumeAllowed && !action.busy && <p className="inventory-import-resume-hint">按原顺序选择原文件可继续此批次。也可开始新批次，原批次仍可按编号核对。</p>}
      {canChoose && <FilePicker selection={selection} summary={summary} disabled={false} dragging={dragging} onAdd={add} onRemove={remove}/>}
      {stage === "choose" && <div className="inventory-import-lookup" hidden={!lookupOpen}>
        <form id="inventory-import-lookup-form" onSubmit={verify}>
          <label className="inventory-field"><span>批次编号</span><input type="text" value={id} maxLength={96}
            placeholder="输入批次编号" autoComplete="off" spellCheck={false} onChange={event => { if (!mayAct() || action.isBusy()) return; submitted.current = null; setError(""); setId(event.target.value); }}/></label>
          <button type="submit" className="secondary-button" disabled={!id || action.busy}>读取批次回执</button>
        </form>
      </div>}
      </div>
      <footer className="dialog-footer inventory-import-footer">
        {stage === "choose" && <button type="button" className="inventory-import-lookup-toggle" aria-expanded={lookupOpen} aria-controls="inventory-import-lookup-form"
          onClick={() => { if (mayAct() && !action.isBusy()) setLookupOpen(open => !open); }}><History size={15} aria-hidden="true"/>核对导入批次<ChevronDown size={14} aria-hidden="true"/></button>}
        <button type="button" className="cancel-button" disabled={action.busy} onClick={close}>关闭</button>
        {action.busy && <button type="button" className="secondary-button" aria-describedby="inventory-import-wait" onClick={stopWaiting}>结束等待</button>}
        {canChoose && count > 0 && <button type="button" className="primary-button" disabled={summary.pending > 0} onClick={submit}>
          <ListPlus size={16} aria-hidden="true"/>{importLabel(summary, uncertain)}</button>}
        {stage === "recovery" && !count && <button type="button" className="primary-button" onClick={verify}><History size={15} aria-hidden="true"/>读取批次回执</button>}
        {canStartAnother && !action.busy && <button type="button" className={settled ? "primary-button" : "secondary-button"} onClick={startAnother}><Plus size={15} aria-hidden="true"/>{settled ? "继续导入" : lookupOnly ? "结束查询" : "开始新批次"}</button>}
      </footer>
    </section>;
  if (embedded) return content;
  return active ? <DialogFrame onClose={close} busy={action.busy}>{content}</DialogFrame> : null;
}
