import React from "react";
import { FileText, Send, Trash2 } from "lucide-react";
import { inventoryRemovalBlocked, inventoryStates, reasonText } from "../../lib/inventory.js";
import "../account-actions.css";

export function StockRowActions({item, busy, fresh, pendingReason, canUpload, onUpload, onRemove, onDetails}) {
  const label = item.email || item.userId || item.id;
  const blocked = busy ? "请等待当前操作完成" : !fresh ? "请先读取最新库存状态" : pendingReason;
  let uploadReason = blocked;
  if (!uploadReason && item.removalRequestedAt) uploadReason = "本地删除待完成";
  if (!uploadReason && !canUpload) uploadReason = inventoryStates[item.state] || "请先核对凭证状态";
  const removalBlock = inventoryRemovalBlocked(item);
  const removeReason = blocked || (removalBlock && reasonText(removalBlock));
  return <div className="row-action-stack stock-row-tools" role="group" aria-label={"凭证操作 " + label}>
    <button type="button" className="row-action-button row-upload-button" aria-haspopup="dialog" aria-label={"上传凭证 " + label}
      title={uploadReason || "选择目标并上传这条凭证"} disabled={!!uploadReason} onClick={onUpload}>
      <Send size={14} aria-hidden="true"/><span>上传</span>
    </button>
    <button type="button" className="row-action-button" aria-haspopup="dialog" aria-label={"查看凭证详情 " + label}
      data-stock-details title="查看凭证详情与历史" disabled={busy} onClick={onDetails}>
      <FileText size={14} aria-hidden="true"/><span>详情</span>
    </button>
    <button type="button" className="row-action-button row-delete-button" aria-haspopup="dialog" aria-label={"删除本地凭证 " + label}
      title={removeReason || "删除这条凭证的本地授权材料"} disabled={!!removeReason} onClick={onRemove}>
      <Trash2 size={14} aria-hidden="true"/><span>删除</span>
    </button>
  </div>;
}
