import React, { useState } from "react";
import { ChevronDown, ChevronLeft, ChevronRight, Copy } from "lucide-react";
import { actionNames, codeText, inventoryStates, reasonText, sourceScopes, targetName, timeText } from "../../lib/inventory.js";

export function Notice({ children, warning = false }) {
  return children ? <p role={warning ? "alert" : "status"} className={"inventory-notice" + (warning ? " warning" : "")}>{children}</p> : null;
}

export function Pager({page, pageSize, total, onPage, disabled = false}) {
  const pages = Number.isInteger(total) ? Math.max(1, Math.ceil(total / pageSize)) : null;
  return <div className="inventory-pager">
    <button className="icon-button" type="button" aria-label="上一页" disabled={disabled || page <= 1} onClick={() => onPage(page - 1)}><ChevronLeft size={16}/></button>
    <span>第 {page} 页{pages !== null && " / 共 " + pages + " 页"}</span>
    <button className="icon-button" type="button" aria-label="下一页" disabled={disabled || pages === null || page >= pages} onClick={() => onPage(page + 1)}><ChevronRight size={16}/></button>
  </div>;
}

export function CopyButton({value, children = "复制操作编号"}) {
  const [notice, setNotice] = useState("");
  async function copy() {
    try { await navigator.clipboard.writeText(value); setNotice("已复制"); }
    catch { setNotice("剪贴板不可用，请选择文本复制"); }
  }
  return <span className="inventory-copy"><button className="selection-text-button" type="button" disabled={!value} onClick={copy}><Copy size={13} aria-hidden="true"/>{children}</button>{notice && <span role="status">{notice}</span>}</span>;
}

export function UploadResults({results, items = []}) {
  const labels = new Map(items.map(item => [item.id, item.label]));
  const runStates = {not_attempted:"未执行", checking:"正在复核", unconfirmed:"上传结果待核实"};
  return <ul className="inventory-upload-results" aria-label="逐条上传结果">
    {results.map(row => {
      const state = runStates[row.state] || inventoryStates[row.state] || "状态待核实";
      const reason = reasonText(row.code);
      return <li key={row.id}>
        <div><bdi title={row.id}>{labels.get(row.id) || row.id}</bdi><strong>{state}</strong></div>
        {reason !== state && <span>{reason}</span>}
      </li>;
    })}
  </ul>;
}

export function RunDetail({run, showTarget = false}) {
  if (!run?.operationId) return <p className="inventory-muted">尚无运行记录</p>;
  const cleanup = ["cleanup","cleanup-preview","auto-cleanup"].includes(run.action);
  const counts = [
    ["计划", run.planned],
    ...(cleanup ? [["清理已派发",run.cleanupDispatched],["已清理",run.cleaned]] : [["实际派发",run.dispatched],["确认保存",run.accepted]]),
    ["待核实", run.pending],["未执行", run.remaining],
  ];
  return <details className="inventory-run">
    <summary className="inventory-run-summary">
      <span className="inventory-run-description"><strong>{showTarget && targetName(run.target) + " · "}{actionNames[run.action] || "巡检"}</strong>
        <span className="inventory-run-result">{reasonText(run.code)}{run.trigger && run.trigger !== run.code && " · " + reasonText(run.trigger)}</span></span>
      <time dateTime={run.at}>{timeText(run.at)}</time><ChevronDown size={16} aria-hidden="true"/>
    </summary>
    <dl className="inventory-compact-facts">{counts.map(([label, value]) => <div key={label} className={label === "待核实" && value > 0 ? "inventory-run-pending" : undefined}><dt>{label}</dt><dd>{value ?? "—"}</dd></div>)}</dl>
    <dl className="inventory-facts">
      <div><dt>操作编号</dt><dd>{run.operationId} <CopyButton value={run.operationId}/></dd></div>
      <div><dt>策略 / 配置版本</dt><dd>{run.policyRevision ?? "—"} / {run.configRevision || "—"}</dd></div>
      {run.observation && <div><dt>统计数据来源</dt><dd>{sourceScopes[run.observation.sourceScope || "all"] || "来源待核实"}</dd></div>}
      {run.observation && <div><dt>{run.observation.quotaBasis === "sum" ? "当时的合计剩余额度" : "当时的目标占比（旧规则）"}</dt>
        <dd>{run.observation.quotaComplete && Number.isFinite(run.observation.percent) ? run.observation.percent.toLocaleString("zh-CN", {maximumFractionDigits: 4}) + "%" : "待核实"}</dd></div>}
      <div><dt>结果码</dt><dd>{codeText(run.code) || "未取得"}</dd></div>
      {run.inspectionCode && <div><dt>巡检状态记录</dt><dd>{reasonText(run.inspectionCode)}</dd></div>}
      {run.finishedAt && <div><dt>完成时间</dt><dd>{timeText(run.finishedAt)}</dd></div>}
    </dl>
    {run.action === "manual-upload" && run.results?.length > 0 && <UploadResults results={run.results}/>}
    {run.claims?.length > 0 && <><h4>本轮领取</h4><ul>{run.claims.map(claim => <li key={claim.operationId}>
      库存 <code>{claim.id}</code> · 授权代际 {claim.generation}<br/>操作 <code>{claim.operationId}</code> <CopyButton value={claim.operationId}/>
    </li>)}</ul></>}
  </details>;
}
