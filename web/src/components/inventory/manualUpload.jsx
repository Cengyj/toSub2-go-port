import React, { useEffect, useState } from "react";
import { FileText, RefreshCw, Send, X } from "lucide-react";
import { DialogFrame } from "../ui.jsx";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { inventoryRequest, inventoryStates, matchesRun, operationId, reasonText, runFinished, safeFailure, targetName } from "../../lib/inventory.js";
import { CopyButton, Notice, UploadResults } from "./common.jsx";
import "./manualUpload.css";

export const maxManualUpload = 100;

function completeResults(run, selected) {
  return Array.isArray(run?.results) && run.results.length === selected.length && selected.every((item, index) => {
    const result = run.results[index];
    return result?.id === item.id && typeof result.state === "string" && result.state !== "" && typeof result.code === "string" && result.code !== "";
  });
}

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

export function ManualUploadDialog({token, selection, initialTarget, initialRecord, pendingUploads, onPending, onActivity, onConfigure, onClose, onReceipt}) {
  const [target, setTarget] = useState(initialTarget || "cpa");
  const [binding, setBinding] = useState(null);
  const [override, setOverride] = useState(false);
  const [record, setRecord] = useState(initialRecord || null);
  const [receipt, setReceipt] = useState(null);
  const [message, setMessage] = useState("");
  const [warn, setWarn] = useState(false);
  const [checking, setChecking] = useState(false);
  const path = "targets/" + target;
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
  const incompatible = selection.some(item => !item.compatible.includes(target));
  const needsMapping = selection.some(item => item.scoped);
  const selectedIds = new Set(selection.map(item => item.id));
  const earlier = Object.values(pendingUploads).find(pending => pending.items.some(item => selectedIds.has(item.id)));
  const repeated = selection.some(item => item.actions?.repeatUpload);
  const canSend = !record && !action.busy && validConnection && binding && !changed && !status.data?.running && !incompatible && (!needsMapping || override) && selection.length > 0 && selection.length <= maxManualUpload;

  function chooseTarget(value) {
    setTarget(value); setBinding(null); setOverride(false); setMessage("");
  }
  function readReceipt(value, expected) {
    setWarn(true);
    if (!matchesRun(value,expected)) {
      setMessage("尚未取得与本次上传匹配的回执，请按原操作编号核对。");
    } else if (value.code === "interrupted_check_receipts" && completeResults(value,expected.items)) {
      // The server reconstructs each interrupted row from that operation's
      // journal. A confirmed stop may still have unresolved individual sends.
      setReceipt(value);
      const uncertain = value.results.some(item => ["checking","claimed","dispatching","unconfirmed","upload_unknown"].includes(item.state));
      setMessage(uncertain ? "上传已中断，部分请求结果未知。可在目标服务核对，再决定是否重新上传。" : "上传已中断，已从本地操作历史核对逐条结果。");
      onPending(expected.id,null); onReceipt();
    } else if (!runFinished(value)) {
      setWarn(value.code === "interrupted_check_receipts");
      setMessage(value.code === "interrupted_check_receipts" ? "上传中断，请在策略设置中刷新该目标的远端观察，并核对凭证详情。" : "目标已受理本次上传，正在等待逐条回执。");
    } else if (!completeResults(value,expected.items)) {
      setMessage("逐条回执尚不完整，请按原操作编号核对。");
    } else {
      setReceipt(value); setMessage(""); onPending(expected.id,null); onReceipt();
    }
  }
  function submit(event) {
    event.preventDefault();
    if (!canSend) return;
    const expected = {...currentBinding, id:operationId(), action:"manual-upload", target, items:selection};
    const body = {operationId:expected.id, configRevision:expected.configRevision, policyRevision:expected.policyRevision,
      ids:selection.map(({id,revision,scoped}) => ({id,revision,useTargetSettings:scoped && override}))};
    setChecking(false); setMessage("");
    void action.perform(() => {
      onPending(expected.id,expected); setRecord(expected);
      return inventoryRequest(token,path + "/manual-upload",{method:"POST",body});
    }, value => readReceipt(value,expected), error => {
      setWarn(true); setMessage(safeFailure(error));
      if (!error.uncertain) { onPending(expected.id,null); setRecord(null); status.reload(); }
    });
  }
  function verify() {
    if (!record || action.busy) return;
    setChecking(true); setMessage("");
    const params = new URLSearchParams({target:record.target, operationId:record.id, page:1, pageSize:1});
    void action.perform(() => inventoryRequest(token,"runs?" + params), response => {
      readReceipt(response.items?.find(value => matchesRun(value,record)),record);
    }, error => { setWarn(true); setMessage(safeFailure(error)); });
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
            <ul>{selection.map(item => <li key={item.id}><bdi>{item.label}</bdi><span>{inventoryStates[item.state]}</span></li>)}</ul>
          </details>
          {needsMapping && <label className="inventory-mapping"><input type="checkbox" checked={override} onChange={event => setOverride(event.target.checked)}/>本次上传使用目标服务已保存的分组和代理配置，忽略源文件中的引用。</label>}
          <p className="inventory-muted">确认后只上传所选凭证。已启用的模型质量探测可能消耗额度。</p>
          {target === "sub2api" && <p className="inventory-muted">Sub2API 将为所选凭证新增账号。已有相同账号时，重新上传可能创建重复记录。</p>}
          {repeated && target !== "sub2api" && <p className="inventory-muted">所选凭证已有上传记录。此次确认将发起新的上传操作。</p>}
          {incompatible && <Notice warning>所选凭证中有材料与此目标不兼容，请更换目标或重新选择凭证。</Notice>}
          {status.fresh && !connection?.configured && <div className="inventory-upload-prompt"><span>{connection?.issue ? reasonText(connection.issue) : "请先在服务配置中保存目标连接。"}</span><button type="button" className="selection-text-button" onClick={() => { onClose(); onConfigure(target); }}>打开服务配置</button></div>}
          {changed && <div className="inventory-upload-prompt"><span>目标连接已变更，请核对最新配置。</span><button type="button" className="selection-text-button" onClick={() => { setBinding(currentBinding); setOverride(false); }}>读取最新配置</button></div>}
          {status.data?.running && <Notice>该目标正在执行操作，请等待本轮结束。</Notice>}
          {earlier && <div className="inventory-upload-prompt"><span>上次发往 {targetName(earlier.target)} 的上传结果未知。可以先核对回执，或确认发起另一次上传。</span><button type="button" className="selection-text-button" onClick={() => {setMessage(""); setRecord(earlier);}}>查看上传回执</button></div>}
          {status.error && <div className="inventory-upload-prompt"><span>{status.error}</span><button type="button" className="selection-text-button" onClick={status.reload}>重新读取</button></div>}
        </> : <>
          <div className="inventory-upload-address"><span>上传地址</span><strong>{record.baseUrl}</strong></div>
          <div className="inventory-upload-operation"><span>操作编号</span><code>{record.id}</code><CopyButton value={record.id}/></div>
          {action.busy ? <Notice>{checking ? "正在读取上传回执…" : "正在逐条核对并上传所选凭证…"}</Notice>
            : !receipt && !message && <Notice>本次上传回执待核实，可按操作编号读取。</Notice>}
          {receipt && <><p className="inventory-upload-summary" role="status">{reasonText(receipt.code,record.target)} · 实际派发 {receipt.dispatched} 条，确认保存 {receipt.accepted} 条。</p>
            <UploadResults results={receipt.results} items={items} target={record.target}/>
            {["management_unauthorized", "management_forbidden", "management_locked", "management_denied"].includes(receipt.code) &&
              <button type="button" className="selection-text-button" onClick={() => { onClose(); onConfigure(record.target); }}>打开服务配置</button>}</>}
        </>}
        <Notice warning={warn}>{message}</Notice>
      </div>
      <div className="dialog-footer">
        <button type="button" className="cancel-button" disabled={action.busy} onClick={onClose}>{record ? "关闭" : "取消"}</button>
        {!record && <button type="submit" className="primary-button" disabled={!canSend}><Send size={15} aria-hidden="true"/>上传 {selection.length} 条凭证</button>}
        {record && pendingUploads[record.id] && !action.busy && <button type="button" className="secondary-button" onClick={verify}><FileText size={15} aria-hidden="true"/>核对上传回执</button>}
        {action.busy && <span className="inventory-upload-working" role="status"><RefreshCw size={14} className="spin" aria-hidden="true"/>{checking ? "正在核对" : "上传中"}</span>}
      </div>
    </form>
  </DialogFrame>;
}
