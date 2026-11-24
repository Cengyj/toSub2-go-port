import React, { useState } from "react";
import { DialogFrame } from "../ui.jsx";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { codeText, inventoryRequest, inventoryStates, reasonText, safeFailure, targetName, timeText } from "../../lib/inventory.js";
import { CopyButton, Notice } from "./common.jsx";

export function ItemDialog({token, id, onClose, onActivity}) {
  const path = "items/" + encodeURIComponent(id);
  const details = useInventoryRead(token, path);
  const action = useInventoryAction(token, onActivity);
  const [verifyAfterRecovery,setVerifyAfterRecovery] = useState(false);
  const [message, setMessage] = useState("");
  const [failed, setFailed] = useState(false);
  const item = details.data;
  function download() {
    setMessage(""); setFailed(false);
    void action.perform(() => inventoryRequest(token, path + "/download", {download:true}), blob => {
      const url = URL.createObjectURL(blob);
      const link = document.createElement("a");
      try {
        link.href = url; link.download = "oauth-" + id + ".json";
        link.rel = "noreferrer"; document.body.appendChild(link); link.click();
        setMessage("已交给浏览器下载，请将授权文件保存在受保护的位置。");
      } finally { link.remove(); window.setTimeout(() => URL.revokeObjectURL(url), 1000); }
    }, error => { setFailed(true); setMessage(safeFailure(error)); });
  }
  const downloadable = item && ["pending","paused","available","needs_update"].includes(item.state);
  const recoverable = item && ["save_pending","refreshing","refresh_unknown","refresh_save_pending","dispatching","upload_unknown","deleting","delete_unknown"].includes(item.state);
  function recover() {
    if (!recoverable || !details.fresh || verifyAfterRecovery) return;
    setMessage(""); setFailed(false);
    void action.perform(() => inventoryRequest(token,path+"/recover",{method:"POST",body:{revision:item.revision}}), value => {
      setMessage(value.id === id ? "本地恢复操作已读回，当前状态为「" + (inventoryStates[value.state] || "待核实") + "」。" : "本地恢复回执待核实。");
      setVerifyAfterRecovery(value.id !== id); details.reload();
    }, problem => {
      setFailed(true); setVerifyAfterRecovery(problem.uncertain);
      setMessage(problem.status === 409 ? "请等待活动操作收尾，再使用目标的远端观察核对归属。" : safeFailure(problem));
      details.reload();
    });
  }
  function confirmReadback() {
    void action.perform(() => inventoryRequest(token,path), value => {
      if (value.id !== id) { setFailed(true); setMessage("库存编号待核实。"); return; }
      setVerifyAfterRecovery(false); setFailed(false); setMessage("已核对本地状态 · " + (inventoryStates[value.state] || "待核实")); details.reload();
    }, problem=>{setFailed(true);setMessage(safeFailure(problem));});
  }
  const fields = item ? [
    ["库存编号", item.id],["邮箱", item.email],["用户", item.userId],["工作区", item.workspace],["OAuth client", item.clientId],
    ["来源", targetName(item.source)],["导入批次", item.batchId],["批次位置", item.fileIndex && item.itemIndex ? "文件 " + item.fileIndex + " · 第 " + item.itemIndex + " 项" : null],["导入时间", timeText(item.importedAt)],["授权代际", item.generation],
    ["来源引用", item.scopedReferences ? (item.useTargetSettings ? "使用目标服务配置" : "分组或代理需要映射") : "无待映射引用"],["到期时间", timeText(item.expiresAt)],["库存状态", inventoryStates[item.state]],["兼容目标", (item.compatible || []).map(targetName).join("、")],
    ["使用目标", item.target ? targetName(item.target) : null],["目标实例", item.instance],["远端关联", item.remoteId],["操作编号", item.operationId],
    ...(item.configVersion ? [["派发配置版本",item.configVersion],["派发策略版本",item.policyVersion ?? 0]] : []),
    ...(item.cleanupOperationId ? [["清理操作编号",item.cleanupOperationId],["清理配置版本",item.cleanupConfigVersion || "未记录"],["清理策略版本",item.cleanupPolicyVersion || "未记录"]] : []),
  ] : [];
  return <DialogFrame busy={action.busy} onClose={onClose}>
    <section className="batch-dialog inventory-dialog" role="dialog" aria-modal="true" aria-labelledby="inventory-item-title">
      <div className="dialog-header"><h2 id="inventory-item-title">凭证详情</h2></div>
      <Notice warning>{details.error}</Notice>
      {item ? <>
        <dl className="inventory-facts">{fields.map(([name,value]) => <div key={name}><dt>{name}</dt><dd>{value ?? "—"}</dd></div>)}</dl>
        <h3>操作历史</h3>
        <ol className="inventory-history">{(item.history || []).map((event,i) => <li key={i}>
          <time>{timeText(event.at)}</time> {inventoryStates[event.state] || "状态待核实"}{event.target && " · " + targetName(event.target)}{event.code && <small> · {reasonText(event.code)}</small>}
          {(event.operationId || event.cleanupOperationId) && <details><summary>操作编号与结果码</summary>
            {event.operationId && <p>操作 <code>{event.operationId}</code> <CopyButton value={event.operationId}/></p>}
            {event.cleanupOperationId && <p>清理 <code>{event.cleanupOperationId}</code> <CopyButton value={event.cleanupOperationId}/></p>}
            {codeText(event.code) && <p>结果码 <code>{event.code}</code></p>}
          </details>}
        </li>)}</ol>
      </> : <p>{details.error ? "详情待核实" : "正在读取库存详情…"}</p>}
      <Notice warning={failed}>{message}</Notice>
      <div className="dialog-footer">
        <button type="button" className="cancel-button" disabled={action.busy} onClick={onClose}>关闭</button>
        <button type="button" className="secondary-button" onClick={details.reload}>读取本地状态</button>
        {recoverable && <button type="button" className="secondary-button" disabled={action.busy || !details.fresh || verifyAfterRecovery} onClick={recover}>恢复本地记录</button>}
        {verifyAfterRecovery && <button type="button" className="secondary-button" disabled={action.busy} onClick={confirmReadback}>核对本地恢复结果</button>}
        {downloadable && <button type="button" className="primary-button" disabled={action.busy || !details.fresh} onClick={download}>私密下载授权文件</button>}
      </div>
    </section>
  </DialogFrame>;
}
