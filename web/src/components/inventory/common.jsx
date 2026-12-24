import React, { useState } from "react";
import { ChevronLeft, ChevronRight, Copy } from "lucide-react";
import { inconsistentCleanupRow, inventoryStates, reasonText, runInProgress } from "../../lib/inventory.js";
import { conflictingUploadSave } from "../../lib/replenishmentReceipt.js";
import { manualRunEnded, manualUploadProgress } from "../../lib/manualUploadReceipt.js";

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

export function UploadProgress({progress, items, total}) {
  const {savedIds, index, description} = progress;
  const item = items[index];
  return <div className="inventory-upload-progress" role="status" aria-atomic="true">
    <strong>{description}</strong>
    {index < total && <span>第 {index + 1} / {total} 条{item?.label && <> · <bdi>{item.label}</bdi></>}</span>}
    {savedIds.length > 0 && <span>已确认保存 {savedIds.length} / {total} 条</span>}
  </div>;
}

export function UploadResults({run, items = []}) {
  const {results, target} = run;
  if (!Array.isArray(results)) return <Notice warning>上传回执待核实</Notice>;
  if (run.action === "manual-upload" && runInProgress(run) && results.every(row => typeof row?.code === "string")) {
    return <UploadProgress progress={manualUploadProgress(run)} items={items} total={results.length}/>;
  }
  const labels = new Map(items.map(item => [item.id, item.label]));
  const runStates = {not_attempted:"未执行", checking:"正在复核", unconfirmed:"上传结果待核实", failed:"上传失败", rejected:"上传被拒绝", unsent:"尚未发送"};
  const outcomes = {saved:"上传成功", rejected:"上传被拒绝", not_sent:"尚未发送", unknown:"上传结果待核实"};
  return <>{target === "cpa" && run.accepted > 0 && !run.observation?.quotaComplete &&
    <Notice>额度待核实。{run.inspectionCode ? reasonText(run.inspectionCode,target) : "请在策略设置中刷新远端观察。"}</Notice>}
  <ul className="inventory-upload-results" aria-label="逐条上传结果">
    {results.map((row,index) => {
      if (typeof row?.id !== "string") return <li key={index}><strong>上传回执待核实</strong></li>;
      if (conflictingUploadSave(run,row,index)) return <li key={index}>
        <div><bdi>{row.id}</bdi><strong>上传回执待核实</strong></div>
        {row.httpStatus > 0 && <span>HTTP {row.httpStatus}</span>}
      </li>;
      const readback = row.outcome === "unknown" && row.operationId && row.operationId === run.uploadReadback?.operationId && row.id === run.uploadReadback.id;
      const state = readback ? "创建时未收到确认" : outcomes[row.outcome] || runStates[row.state] || inventoryStates[row.state] || "状态待核实";
      const oldCPAConflict = target === "cpa" && run.action === "manual-upload" && row.code === "identity_conflict" &&
        row.outcome === "not_sent" && manualRunEnded(run);
      const reason = oldCPAConflict ? "身份冲突，本次未发送。请核对 CPA 中同名邮箱文件的归属。" : reasonText(row.code,target);
      return <li key={row.id}>
        <div><bdi title={row.id}>{labels.get(row.id) || row.id}</bdi><strong>{state}</strong></div>
        {reason !== state && !readback && <span>{reason}</span>}
        {row.httpStatus > 0 && !reason.includes("HTTP " + row.httpStatus) && <span>HTTP {row.httpStatus}</span>}
      </li>;
    })}
  </ul></>;
}

function laterCleanupVerification(run, row) {
  if (run.target !== "cpa" || row?.outcome !== "unknown" || row.operationId !== undefined && row.operationId !== run.operationId) return "";
  const {verificationCode} = row;
  if (verificationCode === "absence_confirmed") return "后续已核实远端文件不存在。";
  if (verificationCode === "delete_confirmed") return "后续已读到原删除回执。";
  if (["management_unauthorized", "management_forbidden", "management_locked", "management_denied", "delete_rejected"].includes(verificationCode)) {
    return "后续已核实删除被拒绝。" + reasonText(verificationCode);
  }
  // local_commit_pending can also mean the receipt itself could not be read.
  // It is not evidence that the original delete was unsent.
  if (["paused", "revision_changed", "policy_unreadable", "automatic_target_changed", "automatic_target_unreadable",
    "local_write_failed", "account_guard_blocked", "delete_unsent", "run_timeout"].includes(verificationCode)) {
    return "后续已核实未发送删除。" + reasonText(verificationCode);
  }
  return "";
}

export function CleanupResults({run}) {
  if (!Array.isArray(run.cleanupResults)) return <Notice warning>清理回执待核实，请按原操作编号重新读取。</Notice>;
  const outcomes = {deleted:"已删除", rejected:"删除被拒绝", unknown:"删除结果待核实", not_sent:"未发送删除", planned:"预计清理", retained:"已保留，未删除"};
  // Older receipts kept names only in their own observation. Never resolve a
  // deleted account against today's target or select an ambiguous historical ID.
  const observed = new Map();
  for (const record of (run.initialObservation || run.observation)?.records || []) {
    observed.set(record.remoteId, observed.has(record.remoteId) ? null : record);
  }
  return <>{run.cleanupResults.some(row => laterCleanupVerification(run,row)) && <Notice>清理统计为运行结束时的结果。</Notice>}
  <ul className="inventory-upload-results" aria-label="逐条清理结果">
    {run.cleanupResults.map((row,index) => {
      if (!row) return <li key={index}>清理回执待核实，请按原操作编号重新读取。</li>;
      const earlier = observed.get(row.remoteId);
      const identity = row.email || row.accountName || earlier?.email || earlier?.account?.email || earlier?.account?.name;
      const conflict = inconsistentCleanupRow(run,row);
      const verification = !conflict && laterCleanupVerification(run,row);
      const outcome = conflict ? "删除回执待核实" : row.code === "absence_confirmed" ? "已核实远端记录不存在"
        : row.code === "cleanup_limit_deferred" ? "本轮未处理" : outcomes[row.outcome] || "清理结果待核实";
      const reason = conflict ? "请按原操作编号核对远端记录，勿重复删除。"
        : row.outcome === "not_sent" && row.code === "delete_confirmed" ? "此前的操作已有删除回执，本轮未发送。"
        : row.outcome === "unknown" && row.verificationCode === "local_commit_pending"
        ? "本地核对记录暂不可读。请检查数据目录及其读取权限。"
        : row.code && reasonText(row.code,run.target);
      return <li key={row.remoteId + "/" + index} data-remote-id={row.remoteId}>
        <div><bdi>{identity || "远端账号 #" + row.remoteId}</bdi><strong>{verification ? "当时未收到删除确认" : outcome}</strong></div>
        {identity && <span>远端账号 #{row.remoteId}</span>}
        {row.upstreamStatus > 0 && <span>{row.upstreamStatus >= 400 ? "账号错误" : "账号上游"} HTTP {row.upstreamStatus}</span>}
        {run.target === "sub2api" && row.upstreamStatus === 401 && row.repairDecision === "local_absence" &&
          <span>筛选时确认本地既无账号也无纯凭证，已跳过重登。</span>}
        {(verification || reason) && reason !== outcome && <span>{verification || reason}</span>}
        {row.httpStatus > 0 && <span>{row.outcome === "not_sent" ? "发送前管理请求" : "删除接口"} HTTP {row.httpStatus}</span>}
        {row.operationId && row.operationId !== run.operationId && <span>原删除操作 <code>{row.operationId}</code><CopyButton value={row.operationId}/></span>}
        {row.outcome === "unknown" && !verification && !conflict && <span>请按原操作编号读取回执并在目标核对，不会自动重发删除。</span>}
      </li>;
    })}
  </ul></>;
}
