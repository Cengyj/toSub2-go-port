import React from "react";
import { FileText, LoaderCircle, LogIn, RotateCcw, Send, Trash2 } from "lucide-react";
import { ActionMenu } from "./ui.jsx";
import "./account-actions.css";

function RowAction({value, icon: Icon, className, label, accountLabel}) {
  if (!value) return null;
  const text = value.label || label;
  return <button type="button" className={`row-action-button ${className}${value.active ? " is-active" : ""}`}
    onClick={value.disabled ? undefined : value.onClick} disabled={Boolean(value.disabled)} title={value.title}
    aria-label={value.ariaLabel || `${text} ${accountLabel}`} aria-expanded={value.expanded}
    data-stock-details={value.details || undefined}>
    {value.spinning ? <LoaderCircle className="spin" size={14} aria-hidden="true"/> : <Icon size={14} aria-hidden="true"/>}<span>{text}</span>
  </button>;
}

// Presentation only: each domain supplies its own capabilities and callbacks.
// Disabled account operations on a credential never receive an event handler.
export function AccountRowActions({label, relogin, totp, remove, upload, logs, more = true, children}) {
  return <div className="row-action-stack">
    <div className="row-primary-actions" aria-label={`快捷操作 ${label}`}>
      <RowAction value={relogin} icon={LogIn} className="relogin" label="重登授权" accountLabel={label}/>
      <RowAction value={totp} icon={RotateCcw} className="row-totp-button" label="重置 2FA" accountLabel={label}/>
      <RowAction value={remove} icon={Trash2} className="row-delete-button" label="删除" accountLabel={label}/>
    </div>
    <div className="row-utility-actions">
      <RowAction value={upload} icon={Send} className="row-upload-button" label="上传" accountLabel={label}/>
      <RowAction value={logs} icon={FileText} className="row-logs-button" label="日志" accountLabel={label}/>
      {more && <ActionMenu label="更多" ariaLabel={`账号操作 ${label}`}>{children}</ActionMenu>}
    </div>
  </div>;
}
