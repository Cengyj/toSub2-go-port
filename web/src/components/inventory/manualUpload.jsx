import React, { useEffect, useRef, useState } from "react";
import { FileText, RefreshCw, Send, X } from "lucide-react";
import { DialogFrame } from "../ui.jsx";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { inventoryStates, operationId, reasonText, targetName } from "../../lib/inventory.js";
import { maxManualUpload, waitForManualUpload } from "../../lib/manualUploadReceipt.js";
import { CopyButton, Notice, UploadProgress, UploadResults } from "./common.jsx";
import "./manualUpload.css";

function Sub2UploadSettings({options}) {
  const groups = options.groupIds || [];
  const mode = {off:"关闭", device:"仅设备", session:"设备与会话", full:"完全收敛"};
  const fields = [
    ["代理", options.proxyId ? "#" + options.proxyId : "未指定"],
    ["并发数", options.concurrency ?? "沿用凭证或服务默认值"],
    ["负载因子", options.loadFactor ?? "沿用凭证或服务默认值"],
    ["优先级", options.priority ?? "沿用凭证或服务默认值"],
    ["Codex 指纹", mode[options.codexFingerprintMode || "session"]],
    ["模型白名单", options.modelWhitelist?.join("、") || "未指定"],
  ];
  return <div className="inventory-upload-settings">
    <div className="inventory-upload-address"><span>上传号池</span><strong>{groups.length ? groups.map(id => "#" + id).join("、") : "未分组"}</strong></div>
    <details><summary>查看服务配置中的上传选项</summary>
      <dl className="inventory-facts">{fields.map(([label, value]) =>
        <div key={label}><dt>{label}</dt><dd>{value}</dd></div>
      )}</dl>
    </details>
  </div>;
}

export function ManualUploadDialog({token, selection, confirmationProblem, initialTarget, initialRecord, pendingUploads, onPending, onActivity, onConfigure, onClose, onReceipt, onViewRun}) {
  const [target, setTarget] = useState(initialTarget || "cpa");
  const [binding, setBinding] = useState(null);
  const [override, setOverride] = useState(false);
  const [record, setRecord] = useState(initialRecord || null);
  const [receipt, setReceipt] = useState(null);
  const [progress, setProgress] = useState(null);
  const evidence = useRef(null);
  const [message, setMessage] = useState("");
  const [warn, setWarn] = useState(false);
  const [checking, setChecking] = useState(false);
  const path = "targets/" + target + "?view=manual";
  const status = useInventoryRead(token, record ? "" : path);
  const action = useInventoryAction(token, onActivity);
  const policy = status.data?.policy;
  const connection = status.data?.connection;
  // Bind the displayed destination to a deliberate selection. A poll may report
  // a newer saved address while this dialog is open; it needs a new review.
  const validConnection = status.fresh && connection?.configured && !!connection.revision && !!connection.baseUrl && Number.isSafeInteger(policy?.revision);
  const currentBinding = validConnection ? {baseUrl:connection.baseUrl, configRevision:connection.revision, policyRevision:policy.revision} : null;
  useEffect(() => {
    if (!record && validConnection && !binding) setBinding(currentBinding);
  }, [record, validConnection, connection?.revision, connection?.baseUrl, policy?.revision, binding]);
  const changed = binding && currentBinding && (binding.configRevision !== currentBinding.configRevision || binding.baseUrl !== currentBinding.baseUrl);
  const incompatible = !record && selection.some(item => !item.compatible?.includes(target));
  const needsMapping = selection.some(item => item.scoped);
  const selectedIds = new Set(selection.map(item => item.id));
  const earlier = Object.values(pendingUploads).find(pending => pending.items.some(item => selectedIds.has(item.id)));
  const repeated = selection.some(item => item.actions?.repeatUpload);
  const problem = !record && confirmationProblem?.(target);
  const canSend = !record && !problem && !action.busy && validConnection && binding && !changed && !status.data?.running && !incompatible && (!needsMapping || override) && selection.length > 0 && selection.length <= maxManualUpload;
  const allowed = useRef(null);
  allowed.current = canSend ? {binding, override, policyRevision:policy.revision} : null;

  function chooseTarget(value) {
    allowed.current = null;
    setTarget(value); setBinding(null); setOverride(false); setMessage("");
  }
  function readReceipt(value, expected) {
    const interrupted = value.code === "interrupted_check_receipts";
    const unresolved = value.results.some(row => row.outcome === "unknown" ||
      (!row.outcome && ["checking","claimed","dispatching","unconfirmed","upload_unknown"].includes(row.state)));
    setProgress(null);
    evidence.current = null;
    setReceipt(value);
    setWarn(unresolved);
    if (interrupted && unresolved) {
      setMessage("部分上传结果仍待核实。可按原编号再次读取回执。已发送但结果未知时，请在号池监控的策略配置中刷新该目标的远端观察。");
      return;
    }
    setMessage(unresolved ? "本次上传有待核实条目。请在号池监控的策略配置中刷新该目标的远端观察，再核对凭证详情。" :
      interrupted ? "上传已中断，已从本地操作历史核对逐条结果。" : "");
    onPending(expected.id,null); onReceipt(value,expected.items);
  }
  function submit(event) {
    event.preventDefault();
    if (!canSend || allowed.current?.binding !== binding || allowed.current.override !== override ||
      allowed.current.policyRevision !== policy.revision || confirmationProblem?.(target)) return;
    allowed.current = null;
    const expected = {...currentBinding, id:operationId(), action:"manual-upload", target, items:selection};
    const body = {operationId:expected.id, configRevision:expected.configRevision, policyRevision:expected.policyRevision,
      ids:selection.map(({id,revision,state,scoped}) => ({id,revision,expectedState:state,useTargetSettings:!!(scoped && override)}))};
    setChecking(false); setMessage(""); setProgress(null);
    void action.perform(signal => {
      evidence.current = null;
      onPending(expected.id,expected); setRecord(expected);
      return waitForManualUpload(token,expected,{body,signal,evidence,onProgress:setProgress});
    }, value => readReceipt(value,expected), error => {
      setWarn(true); setMessage(error.message);
      if (!error.uncertain) { onPending(expected.id,null); setRecord(null); status.reload(); }
    });
  }
  function verify(expected) {
    if (!expected || action.isBusy()) return;
    setChecking(true); setMessage("");
    void action.perform(signal => waitForManualUpload(token,expected,{signal,evidence,onProgress:setProgress,previous:progress,previousReceipt:receipt}),
      value => readReceipt(value,expected), error => { setWarn(true); setMessage(error.message); });
  }
  useEffect(() => { if (initialRecord) verify(initialRecord); }, [initialRecord]);
  function stopWaiting() {
    if (!action.stopWaiting()) return;
    setWarn(true);
    setMessage("已结束等待，上传结果待核实。可按原操作编号读取回执。");
  }
  const items = record?.items || selection;
  return <DialogFrame busy={action.busy} onClose={onClose}>
    <form className="batch-dialog inventory-dialog inventory-upload-dialog" role="dialog" aria-modal="true" aria-labelledby="inventory-upload-title" onSubmit={submit}>
      <div className="dialog-header">
        <div><h2 id="inventory-upload-title">{record ? "手动上传回执" : "手动上传凭证"}</h2>
          <span>{record ? targetName(record.target) + " · " : ""}已选 {items.length} 条凭证</span></div>
        <button type="button" className="icon-button" aria-label="关闭手动上传" disabled={action.busy} onClick={onClose}><X size={17} aria-hidden="true"/></button>
      </div>
      <div className="inventory-upload-body">
        {!record ? <>
          <label className="inventory-field">上传目标<select value={target} onChange={event => chooseTarget(event.target.value)}>
            <option value="cpa">CPA</option><option value="sub2api">Sub2API</option>
          </select></label>
          <div className="inventory-upload-address"><span>服务地址</span><strong>{binding?.baseUrl || connection?.baseUrl || (status.fresh ? "尚未保存" : "等待读取")}</strong></div>
          {target === "sub2api" && connection?.configured && connection.sub2apiUpload && <Sub2UploadSettings options={connection.sub2apiUpload}/>}
          <details className="inventory-upload-selection"><summary>查看所选凭证（{selection.length}）</summary>
            <ul>{selection.map(item => <li key={item.id}><bdi>{item.label}</bdi><span>{item.workspace && "工作区 " + item.workspace + " · "}{inventoryStates[item.state]}</span></li>)}</ul>
          </details>
          {needsMapping && <label className="inventory-mapping"><input type="checkbox" checked={override} onChange={event => setOverride(event.target.checked)}/>本次上传使用目标服务已保存的分组和代理配置，忽略源文件中的引用。</label>}
          <p className="inventory-muted">确认后只上传所选凭证。已启用的模型质量探测可能消耗额度。</p>
          {target === "sub2api" && <p className="inventory-muted">Sub2API 将为所选凭证新增账号。已有相同账号时，重新上传可能创建重复记录。</p>}
          {repeated && target !== "sub2api" && <p className="inventory-muted">所选凭证已有上传记录。此次确认将发起新的上传操作。</p>}
          {problem && <Notice warning>{problem}</Notice>}
          {!problem && incompatible && <Notice warning>所选凭证中有材料与此目标不兼容，请更换目标或重新选择凭证。</Notice>}
          {status.fresh && !connection?.configured && <div className="inventory-upload-prompt"><span>{connection?.issue ? reasonText(connection.issue) : "请先在服务配置中保存目标连接。"}</span><button type="button" className="selection-text-button" onClick={() => { onClose(); onConfigure(target); }}>打开服务配置</button></div>}
          {changed && <div className="inventory-upload-prompt"><span>目标连接已变更，请核对最新配置。</span><button type="button" className="selection-text-button" onClick={() => { setBinding(currentBinding); setOverride(false); }}>读取最新配置</button></div>}
          {status.data?.running && <Notice>该目标正在执行操作，请等待本轮结束。</Notice>}
          {earlier && <div className="inventory-upload-prompt"><span>上次发往 {targetName(earlier.target)} 的上传结果未知。可以先核对回执，或确认发起另一次上传。</span><button type="button" className="selection-text-button" onClick={() => {setRecord(earlier); verify(earlier);}}>查看上传回执</button></div>}
          {status.error && <div className="inventory-upload-prompt"><span>{status.error}</span><button type="button" className="selection-text-button" disabled={status.loading} onClick={status.reload}>{status.loading ? "正在重新读取…" : "重新读取"}</button></div>}
        </> : <>
          {record.baseUrl && <div className="inventory-upload-address"><span>上传地址</span><strong>{record.baseUrl}</strong></div>}
          <div className="inventory-upload-operation"><span>操作编号</span><code>{record.id}</code><CopyButton value={record.id}/></div>
          {action.busy && progress ? <UploadProgress progress={progress} items={items} total={items.length}/>
            : action.busy ? <Notice>{checking ? "正在读取上传回执…" : "已提交上传请求，等待读取本地回执…"}</Notice>
            : !receipt && !message && <Notice>本次上传回执待核实，可按操作编号读取。</Notice>}
          {!action.busy && !receipt && progress?.savedIds.length > 0 && <Notice>最近一次回执已确认保存 {progress.savedIds.length} / {items.length} 条。</Notice>}
          {receipt && <><p className="inventory-upload-summary" role="status">{reasonText(receipt.code,record.target)} · 实际派发 {receipt.dispatched} 条，确认保存 {receipt.accepted} 条。</p>
            <UploadResults run={receipt} items={items}/>
            {["management_unauthorized", "management_forbidden", "management_locked", "management_denied"].includes(receipt.code) &&
              <button type="button" className="selection-text-button" onClick={() => { onClose(); onConfigure(record.target); }}>打开服务配置</button>}</>}
        </>}
        <Notice warning={warn}>{message}</Notice>
      </div>
      <div className="dialog-footer">
        <button type="button" className="cancel-button" onClick={action.busy ? stopWaiting : onClose}>{action.busy ? "结束等待" : record ? "关闭" : "取消"}</button>
        {!record && <button type="submit" className="primary-button" disabled={!canSend}><Send size={15} aria-hidden="true"/>上传 {selection.length} 条凭证</button>}
        {record && pendingUploads[record.id] && !action.busy && <button type="button" className="secondary-button" onClick={() => verify(record)}><FileText size={15} aria-hidden="true"/>核对上传回执</button>}
        {record && onViewRun && <button type="button" className="secondary-button" disabled={action.busy}
          onClick={() => { if (action.isBusy()) return; onClose(); onViewRun(record.id, record.target); }}><FileText size={15} aria-hidden="true"/>查看巡检记录</button>}
        {action.busy && <span className="inventory-upload-working"><RefreshCw size={14} className="spin" aria-hidden="true"/>{checking ? "正在核对" : "等待回执"}</span>}
      </div>
    </form>
  </DialogFrame>;
}
