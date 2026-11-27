import React, { useState } from "react";
import { ChevronLeft, ChevronRight, Copy } from "lucide-react";
import { inventoryStates, reasonText } from "../../lib/inventory.js";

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

export function CopyButton({value, children = "复制操作编号", iconOnly = false}) {
  const [notice, setNotice] = useState("");
  async function copy() {
    try { await navigator.clipboard.writeText(value); setNotice("已复制"); }
    catch { setNotice("剪贴板不可用，请选择文本复制"); }
  }
  return <span className="inventory-copy"><button className="selection-text-button" type="button" disabled={!value} onClick={copy} title={iconOnly ? children : undefined}>
    <Copy size={13} aria-hidden="true"/><span className={iconOnly ? "sr-only" : undefined}>{children}</span>
  </button>{notice && <span role="status">{notice}</span>}</span>;
}

export function UploadResults({results, items = [], target}) {
  const labels = new Map(items.map(item => [item.id, item.label]));
  const runStates = {not_attempted:"未执行", checking:"正在复核", unconfirmed:"上传结果待核实", failed:"上传失败", rejected:"上传被拒绝", unsent:"尚未发送"};
  const outcomes = {saved:"上传成功", rejected:"上传被拒绝", not_sent:"尚未发送", unknown:"上传结果待核实"};
  return <ul className="inventory-upload-results" aria-label="逐条上传结果">
    {results.map(row => {
      const state = outcomes[row.outcome] || runStates[row.state] || inventoryStates[row.state] || "状态待核实";
      const reason = reasonText(row.code,target);
      return <li key={row.id}>
        <div><bdi title={row.id}>{labels.get(row.id) || row.id}</bdi><strong>{state}</strong></div>
        {reason !== state && <span>{reason}</span>}
        {row.httpStatus > 0 && !reason.includes("HTTP " + row.httpStatus) && <span>HTTP {row.httpStatus}</span>}
      </li>;
    })}
  </ul>;
}
