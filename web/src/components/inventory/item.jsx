import React, { useState } from "react";
import { ChevronDown, CircleAlert, Download, FileText, History, RefreshCw, RotateCcw, Trash2, X } from "lucide-react";
import { DialogFrame } from "../ui.jsx";
import { useInventoryAction, useInventoryRead } from "../../hooks/inventory.js";
import { codeText, inventoryItemState, inventoryRemovalBlocked, inventoryRequest, inventoryStates, reasonText, remoteState, safeFailure, targetName, timeText } from "../../lib/inventory.js";
import { CopyButton, Notice } from "./common.jsx";
import "./item.css";

const stateTone = {
  available:"good", verified:"good", deleted:"neutral", pending:"pending",
  claimed:"working", refreshing:"working", dispatching:"working", deleting:"working",
  save_pending:"warning", refresh_save_pending:"warning", refresh_unknown:"warning",
  upload_unknown:"warning", accepted:"warning", quota_pending:"warning", delete_unknown:"warning",
  needs_update:"warning", quarantined:"danger",
};
export function InventoryStateBadge({state, item, children}) {
  return <span className={"stock-status tone-" + (item?.removalRequestedAt ? "warning" : stateTone[state] || "neutral")}>{children ?? (item ? inventoryItemState(item) : inventoryStates[state] || "状态未知")}</span>;
}

const absoluteTime = new Intl.DateTimeFormat("zh-CN", {dateStyle:"medium", timeStyle:"long"});
const detailTime = new Intl.DateTimeFormat("zh-CN", {dateStyle:"short", timeStyle:"medium", hour12:false});
export function InventoryTime({value, source, full = false}) {
  const display = timeText(value);
  if (display === "—" || display === "-") return <span className="stock-no-record">—</span>;
  const date = new Date(value);
  const precise = absoluteTime.format(date);
  return <><time dateTime={value} title={precise}>{full ? detailTime.format(date) : display}</time>
    {source === "confirmation" && <small className="stock-time-source">核实时间</small>}</>;
}

export function InspectionState({inspection}) {
  if (!inspection) return <span className="stock-no-record">无巡检记录</span>;
  const {label, tone} = remoteState(inspection.state, inspection.reason);
  return <span className={"stock-inspection-state tone-" + (tone || "neutral")} title={inspection.reason ? reasonText(inspection.reason) : undefined}>
    {label}
  </span>;
}

function Facts({rows}) {
  return <dl className="stock-facts">{rows.map(([label, value]) =>
    <div key={label}><dt>{label}</dt><dd>{value === "" || value == null ? "—" : value}</dd></div>
  )}</dl>;
}

function Metadata({label, rows}) {
  return <details className="stock-identifiers">
    <summary><FileText size={16} aria-hidden="true"/>{label}<ChevronDown size={15} aria-hidden="true"/></summary>
    <Facts rows={rows}/>
  </details>;
}

function RemoteDetails({item}) {
  const inspection = item.autoInspection;
  const identifiers = [
    ["目标实例", item.instance], ["远端关联", item.remoteId], ["操作编号", item.operationId],
    ...(item.configVersion ? [["派发配置版本", item.configVersion], ["派发策略版本", item.policyVersion ?? 0]] : []),
    ...(item.cleanupOperationId ? [["清理操作编号", item.cleanupOperationId], ["清理配置版本", item.cleanupConfigVersion ?? "未记录"], ["清理策略版本", item.cleanupPolicyVersion ?? "未记录"]] : []),
  ].filter(([, value]) => value != null && value !== "");
  const facts = [
    ...(item.target ? [["使用目标", targetName(item.target)]] : []),
    ...(item.uploadedAt ? [["上传时间", <InventoryTime value={item.uploadedAt} source={item.uploadTimeSource} full/>]] : []),
    ...(inspection ? [["自动巡检状态", <InspectionState inspection={inspection}/>]] : []),
    ...(inspection?.lastProblemAt ? [["最近发现问题时间", <InventoryTime value={inspection.lastProblemAt} full/>]] : []),
    ...(inspection?.observedAt ? [["巡检时间", <InventoryTime value={inspection.observedAt} full/>]] : []),
    ...(inspection?.reason ? [["状态原因", reasonText(inspection.reason)]] : []),
  ];
  if (!facts.length && !identifiers.length) return null;
  return <section className="stock-detail-section">
    <h3>派发与远端关联</h3>
    {facts.length > 0 && <Facts rows={facts}/>}
    {identifiers.length > 0 && <Metadata label="远端编号与配置版本" rows={identifiers}/>}
  </section>;
}

function OperationHistory({history = []}) {
  if (!history.length) return <p className="stock-history-empty"><History size={15} aria-hidden="true"/>操作历史<span>暂无记录</span></p>;
  return <details className="stock-history-disclosure">
    <summary><History size={15} aria-hidden="true"/>操作历史<span className="stock-history-count">{history.length} 条</span><ChevronDown size={15} aria-hidden="true"/></summary>
    <ol className="stock-history" aria-label="最近操作在前">{[...history].reverse().map((event, index) => {
      const label = inventoryStates[event.state] || (event.state === "upload_failed" ? "上传失败" : "状态待核实");
      const title = <><strong>{label}</strong><InventoryTime value={event.at} full/></>;
      return <li key={history.length - index}>
        {event.target || event.code || event.operationId || event.cleanupOperationId ? <details className="stock-event-detail">
          <summary className="stock-history-line">{title}<ChevronDown size={13} aria-hidden="true"/></summary>
          <div className="stock-event-info">
            {event.target && <p>目标 <bdi>{targetName(event.target)}</bdi></p>}
            {event.code && <p>{reasonText(event.code, event.target)}</p>}
            {event.operationId && <p>操作 <code>{event.operationId}</code> <CopyButton value={event.operationId}/></p>}
            {event.cleanupOperationId && <p>清理 <code>{event.cleanupOperationId}</code> <CopyButton value={event.cleanupOperationId}/></p>}
            {codeText(event.code) && <p>结果码 <code>{event.code}</code></p>}
          </div>
        </details> : <div className="stock-history-line">{title}</div>}
      </li>;
    })}</ol>
  </details>;
}

export function ItemDialog({token, id, onClose, onActivity, onRecovered, onRemove, pendingReason = ""}) {
  const path = "items/" + encodeURIComponent(id);
  const details = useInventoryRead(token, path);
  const action = useInventoryAction(token, onActivity);
  const [verifyAfterRecovery,setVerifyAfterRecovery] = useState(false);
  const [message, setMessage] = useState("");
  const [failed, setFailed] = useState(false);
  const item = details.data;
  function download(version) {
    setMessage(""); setFailed(false);
    void action.perform(() => inventoryRequest(token, path + "/download?version=" + version, {download:true}), blob => {
      const url = URL.createObjectURL(blob);
      const link = document.createElement("a");
      try {
        const name = version === "current" && item.actions?.currentUnconfirmed ? "last-saved" : version;
        link.href = url; link.download = "oauth-" + name + "-" + id + ".json";
        link.rel = "noreferrer"; document.body.appendChild(link); link.click();
        setMessage("已交给浏览器下载，请将授权文件保存在受保护的位置。");
      } finally { link.remove(); window.setTimeout(() => URL.revokeObjectURL(url), 1000); }
    }, error => { setFailed(true); setMessage(safeFailure(error)); });
  }
  const downloadable = item?.actions?.download;
  const removalBlock = inventoryRemovalBlocked(item);
  const recoverable = item?.actions?.recover;
  function recover() {
    if (!recoverable || !details.fresh || verifyAfterRecovery) return;
    setMessage(""); setFailed(false);
    void action.perform(() => inventoryRequest(token,path+"/recover",{method:"POST",body:{revision:item.revision}}), value => {
      setMessage(value.id === id ? "本地恢复操作已读回，当前状态为「" + (inventoryStates[value.state] || "待核实") + "」。" : "本地恢复回执待核实。");
      setVerifyAfterRecovery(value.id !== id); details.reload(); onRecovered();
    }, problem => {
      setFailed(true); setVerifyAfterRecovery(problem.uncertain);
      setMessage(problem.status === 409 ? "请等待活动操作收尾，再使用目标的远端观察核对归属。" : safeFailure(problem));
      details.reload();
    });
  }
  function confirmReadback() {
    void action.perform(() => inventoryRequest(token,path), value => {
      if (value.id !== id) { setFailed(true); setMessage("库存编号待核实。"); return; }
      setVerifyAfterRecovery(false); setFailed(false); setMessage("已核对本地状态 · " + (inventoryStates[value.state] || "待核实")); details.reload(); onRecovered();
    }, problem=>{setFailed(true);setMessage(safeFailure(problem));});
  }
  const account = item && (item.email || item.userId || item.id);
  const localRemove = item && onRemove && !item.removedAt;
  const blockedReason = localRemove && (pendingReason || (removalBlock && reasonText(removalBlock)));
  const acceptedSummary = item?.state === "accepted" && item.code === "remote_accepted" && !item.removedAt && !item.removalRequestedAt;
  const needsAttention = !acceptedSummary && item && ["danger", "warning"].includes(stateTone[item.state]) && !item.removedAt;
  return <DialogFrame busy={action.busy} onClose={onClose}>
    <section className="batch-dialog inventory-dialog stock-detail" role="dialog" aria-modal="true" aria-labelledby="inventory-item-title" aria-describedby={account ? "stock-account-name" : undefined}>
      <header className="dialog-header stock-detail-header">
        <div className="stock-detail-heading">
          <h2 id="inventory-item-title">凭证详情</h2>
          {account && <p id="stock-account-name" title={account}><bdi>{account}</bdi></p>}
        </div>
        <div className="stock-detail-tools">
          <button type="button" className="icon-button" aria-label="读取本地状态" title="读取本地状态" disabled={action.busy} onClick={details.reload}><RefreshCw size={16} aria-hidden="true"/><span className="sr-only">读取本地状态</span></button>
          <button type="button" className="icon-button" aria-label="关闭凭证详情" title="关闭" disabled={action.busy} onClick={onClose}><X size={17} aria-hidden="true"/><span className="sr-only">关闭</span></button>
        </div>
      </header>
      <div className="stock-detail-body">
        {item && <div className="stock-detail-state"><InventoryStateBadge state={item.state} item={item}>{acceptedSummary ? "远端已接受，健康与额度待核实" : undefined}</InventoryStateBadge><span className="stock-detail-source">{targetName(item.source)} 导入</span></div>}
        <Notice warning>{details.error}</Notice>
        {item ? <>
          {(recoverable || verifyAfterRecovery || (needsAttention && item.code)) && <div className="stock-detail-recovery">
            {needsAttention && item.code && <p><CircleAlert size={16} aria-hidden="true"/>{reasonText(item.code, item.target)}</p>}
            {recoverable && <button type="button" className="secondary-button" disabled={action.busy || !details.fresh || verifyAfterRecovery} onClick={recover}><RotateCcw size={14} aria-hidden="true"/>恢复本地记录</button>}
            {verifyAfterRecovery && <button type="button" className="secondary-button" disabled={action.busy} onClick={confirmReadback}>核对本地恢复结果</button>}
          </div>}
          <section className="stock-detail-section stock-overview">
            <h3>授权概览</h3>
            <Facts rows={[
              ["兼容目标", (item.compatible || []).map(targetName).join("、") || "待核实"],
              ["到期时间", <InventoryTime value={item.expiresAt} full/>],
              ["授权代际", item.generation == null ? null : "第 " + item.generation + " 代"],
              ["导入时间", <InventoryTime value={item.importedAt} full/>],
            ]}/>
            <Metadata label="导入批次与身份编号" rows={[
              ["库存编号", item.id], ["导入批次", item.batchId],
              ["批次位置", item.fileIndex && item.itemIndex ? "文件 " + item.fileIndex + " · 第 " + item.itemIndex + " 项" : null],
              ["来源引用", item.scopedReferences ? (item.useTargetSettings ? "使用目标服务配置" : "分组或代理需要映射") : "无待映射引用"],
              ["邮箱", item.email], ["用户", item.userId], ["工作区", item.workspace], ["OAuth client", item.clientId],
              ...(item.plan ? [["套餐", item.plan]] : []),
            ]}/>
          </section>
          <RemoteDetails item={item}/>
          <OperationHistory history={item.history}/>
        </> : <p className="stock-detail-empty" role="status">{details.error ? "详情待核实" : "正在读取库存详情…"}</p>}
      </div>
      <footer className="stock-detail-footer">
        <Notice warning={failed}>{message}</Notice>
        {downloadable && item.actions.currentUnconfirmed && <p className="stock-detail-hint">授权更新结果待核实。可下载本地最近保存的授权或原始导入材料。</p>}
        {blockedReason && <p className="stock-detail-hint" id="stock-remove-reason">{blockedReason}</p>}
        <div className="stock-detail-actions">
          {localRemove && <button type="button" className="secondary-button stock-remove" disabled={action.busy || !details.fresh || !!blockedReason} aria-describedby={blockedReason ? "stock-remove-reason" : undefined} onClick={() => onRemove(item)}><Trash2 size={15} aria-hidden="true"/>删除本地凭证</button>}
          {downloadable && <div className="stock-detail-downloads">
            <button type="button" className="secondary-button" disabled={action.busy} onClick={() => download("source")}><Download size={15} aria-hidden="true"/>下载原始导入材料</button>
            <button type="button" className="primary-button" disabled={action.busy} onClick={() => download("current")}><Download size={15} aria-hidden="true"/>{item.actions.currentUnconfirmed ? "下载最近保存的授权" : "下载本地当前授权"}</button>
          </div>}
        </div>
      </footer>
    </section>
  </DialogFrame>;
}
