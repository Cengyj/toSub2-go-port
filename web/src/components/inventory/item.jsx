import React, { useState } from "react";
import { Download, History, KeyRound, RefreshCw, RotateCcw, Trash2, X } from "lucide-react";
import { DialogFrame } from "../ui.jsx";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { codeText, inventoryItemState, inventoryRemovalBlocked, inventoryRequest, inventoryStates, reasonText, remoteState, safeFailure, targetName, timeText } from "../../lib/inventory.js";
import { CopyButton, Notice } from "./common.jsx";

const stateTone = {
  available:"good", verified:"good", deleted:"neutral", pending:"pending",
  claimed:"working", refreshing:"working", dispatching:"working", deleting:"working",
  save_pending:"warning", refresh_save_pending:"warning", refresh_unknown:"warning",
  upload_unknown:"warning", accepted:"warning", quota_pending:"warning", delete_unknown:"warning",
  needs_update:"warning", quarantined:"danger",
};
export function InventoryStateBadge({state, item}) {
  return <span className={"stock-status tone-" + (item?.removalRequestedAt ? "warning" : stateTone[state] || "neutral")}>{item ? inventoryItemState(item) : inventoryStates[state] || "状态未知"}</span>;
}

const absoluteTime = new Intl.DateTimeFormat("zh-CN", {dateStyle:"medium", timeStyle:"long"});
export function InventoryTime({value, source, full = false}) {
  const display = timeText(value);
  if (display === "—" || display === "-") return <span className="stock-no-record">—</span>;
  const precise = absoluteTime.format(new Date(value));
  return <><time dateTime={value} title={precise}>{full ? precise : display}</time>
    {source === "confirmation" && <small className="stock-time-source">核实时间</small>}</>;
}

export function InspectionState({inspection}) {
  if (!inspection) return <span className="stock-no-record">无巡检记录</span>;
  const {label, tone} = remoteState(inspection.state);
  return <span className={"stock-inspection-state tone-" + (tone || "neutral")} title={inspection.reason ? reasonText(inspection.reason) : undefined}>
    {label}
  </span>;
}

function Facts({rows}) {
  return <dl className="stock-facts">
    {rows.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value ?? "—"}</dd></div>)}
  </dl>;
}

export function ItemDialog({token, id, onClose, onActivity, onRemove, pendingReason = ""}) {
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
  const downloadable = item && !item.removalRequestedAt && ["pending","paused","available","needs_update"].includes(item.state);
  const removalBlock = inventoryRemovalBlocked(item);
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
  const hasBinding = !!(item?.target || item?.instance || item?.remoteId || item?.operationId || item?.configVersion || item?.cleanupOperationId);
  return <DialogFrame busy={action.busy} onClose={onClose}>
    <section className="batch-dialog inventory-dialog stock-detail" role="dialog" aria-modal="true" aria-labelledby="inventory-item-title">
      <div className="dialog-header">
        <div className="stock-dialog-heading"><span className="stock-dialog-icon"><KeyRound size={19} aria-hidden="true"/></span>
          <div><h2 id="inventory-item-title">凭证详情</h2>{item && <p>{item.email || item.userId || item.id}</p>}</div>
        </div>
        <button type="button" className="icon-button" disabled={action.busy} onClick={onClose} aria-label="关闭凭证详情"><X size={17} aria-hidden="true"/></button>
      </div>
      <Notice warning>{details.error}</Notice>
      {item ? <>
        <div className="stock-detail-state"><InventoryStateBadge state={item.state} item={item}/><span>{targetName(item.source)} 导入</span></div>
        <section className="stock-detail-section"><h3>授权与来源</h3>
          <Facts rows={[
            ["兼容目标", (item.compatible || []).map(targetName).join("、") || "待核实"], ["到期时间", timeText(item.expiresAt)],
            ["授权代际", item.generation], ["导入时间", timeText(item.importedAt)],
            ["导入批次", item.batchId], ["批次位置", item.fileIndex && item.itemIndex ? "文件 " + item.fileIndex + " · 第 " + item.itemIndex + " 项" : null],
            ["来源引用", item.scopedReferences ? (item.useTargetSettings ? "使用目标服务配置" : "分组或代理需要映射") : "无待映射引用"],
          ]}/>
          <details className="stock-identifiers"><summary>查看身份编号</summary>
            <Facts rows={[["库存编号", item.id], ["邮箱", item.email], ["用户", item.userId], ["工作区", item.workspace], ["OAuth client", item.clientId]]}/>
          </details>
        </section>
        {hasBinding && <section className="stock-detail-section"><h3>派发与远端关联</h3>
          <Facts rows={[
            ["使用目标", item.target ? targetName(item.target) : null], ["上传时间", <InventoryTime value={item.uploadedAt} source={item.uploadTimeSource} full/>],
            ["自动巡检状态", <InspectionState inspection={item.autoInspection}/>], ["最近发现问题时间", <InventoryTime value={item.autoInspection?.lastProblemAt} full/>],
            ...(item.autoInspection ? [["巡检时间", <InventoryTime value={item.autoInspection.observedAt} full/>], ["状态原因", reasonText(item.autoInspection.reason)]] : []),
            ["目标实例", item.instance], ["远端关联", item.remoteId], ["操作编号", item.operationId],
            ...(item.configVersion ? [["派发配置版本",item.configVersion],["派发策略版本",item.policyVersion ?? 0]] : []),
            ...(item.cleanupOperationId ? [["清理操作编号",item.cleanupOperationId],["清理配置版本",item.cleanupConfigVersion ?? "未记录"],["清理策略版本",item.cleanupPolicyVersion ?? "未记录"]] : []),
          ]}/>
        </section>}
        <section className="stock-detail-section"><h3><History size={15} aria-hidden="true"/>操作历史</h3>
          {item.history?.length ? <ol className="stock-history" aria-label="最近操作在前">{[...item.history].reverse().map((event,i) => <li key={item.history.length-i}>
            <div><strong>{inventoryStates[event.state] || "状态待核实"}</strong><time dateTime={event.at}>{timeText(event.at)}</time></div>
            {event.target && <span>{targetName(event.target)}</span>}{event.code && <p>{reasonText(event.code)}</p>}
            {(event.operationId || event.cleanupOperationId || codeText(event.code)) && <details><summary>操作编号与结果码</summary>
              {event.operationId && <p>操作 <code>{event.operationId}</code> <CopyButton value={event.operationId}/></p>}
              {event.cleanupOperationId && <p>清理 <code>{event.cleanupOperationId}</code> <CopyButton value={event.cleanupOperationId}/></p>}
              {codeText(event.code) && <p>结果码 <code>{event.code}</code></p>}
            </details>}
          </li>)}</ol> : <p className="inventory-muted">尚无操作记录。</p>}
        </section>
      </> : <p>{details.error ? "详情待核实" : "正在读取库存详情…"}</p>}
      <Notice warning={failed}>{message}</Notice>
      {item && onRemove && !item.removedAt && (pendingReason || removalBlock) && <p className="inventory-muted">{pendingReason || reasonText(removalBlock)}</p>}
      <div className="dialog-footer">
        <button type="button" className="cancel-button" disabled={action.busy} onClick={onClose}>关闭</button>
        <button type="button" className="secondary-button" disabled={action.busy} onClick={details.reload}><RefreshCw size={14} aria-hidden="true"/>读取本地状态</button>
        {item && onRemove && !item.removedAt && <button type="button" className="secondary-button stock-remove" disabled={action.busy || !details.fresh || !!removalBlock || !!pendingReason} onClick={() => onRemove(item)}><Trash2 size={14} aria-hidden="true"/>删除本地凭证</button>}
        {recoverable && <button type="button" className="secondary-button" disabled={action.busy || !details.fresh || verifyAfterRecovery} onClick={recover}><RotateCcw size={14} aria-hidden="true"/>恢复本地记录</button>}
        {verifyAfterRecovery && <button type="button" className="secondary-button" disabled={action.busy} onClick={confirmReadback}>核对本地恢复结果</button>}
        {downloadable && <button type="button" className="primary-button" disabled={action.busy || !details.fresh} onClick={download}><Download size={15} aria-hidden="true"/>私密下载授权文件</button>}
      </div>
    </section>
  </DialogFrame>;
}
