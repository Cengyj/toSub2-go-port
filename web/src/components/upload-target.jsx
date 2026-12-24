import React, { useState } from "react";
import { ChevronDown, CircleAlert, Download, FileText, Send, X } from "lucide-react";
import { DialogFrame } from "./ui.jsx";
import { cpaUploadEffect, normalizeUploadTarget, sub2UploadEffect, uploadTargetLabel } from "../lib/uploadTarget.js";
import "./account-upload.css";

export function UploadTargetPicker({ value = "sub2api", onChange, disabled = false, sub2apiAvailable = true, cpaAvailable = false,
  name = "workflow-upload-target", legend = <>推送目标 <span>二选一</span></>, saved = true }) {
  const selected = normalizeUploadTarget(value);
  const choices = [
    { value: "sub2api", label: "Sub2API", available: sub2apiAvailable },
    { value: "cpa", label: "CPA", available: cpaAvailable },
  ];
  return <div className="upload-target-picker">
    <fieldset className="upload-target-fieldset" disabled={disabled}>
      <legend>{legend}</legend>
      <div className="upload-target-options">
        {choices.map(choice => <label key={choice.value} className={`upload-target-choice${selected === choice.value ? " is-selected" : ""}${!choice.available || disabled ? " is-disabled" : ""}`}>
          <input type="radio" name={name} value={choice.value} checked={selected === choice.value} disabled={disabled || !choice.available} onChange={event => { if (event.target.checked) onChange(choice.value); }} />
          <span className="upload-target-copy"><strong>{choice.label}{!choice.available ? "（不可用）" : ""}</strong></span>
        </label>)}
      </div>
    </fieldset>
    {!saved && <p className="dialog-hint" role="status">推送目标仅本次有效，浏览器未能保存偏好。</p>}
  </div>;
}

export function DownloadFormatDialog({ title = "下载授权文件", summary, count = 1, cpaAvailable = true,
  initialFormat = "sub2api", problem, onSubmit, onClose }) {
  const [format, setFormat] = useState(initialFormat);
  const allowed = !problem && count > 0 && (format === "sub2api" || cpaAvailable);
  return <DialogFrame onClose={onClose}>
    <form className="batch-dialog account-upload-dialog" role="dialog" aria-modal="true"
      aria-labelledby="credential-download-title" aria-describedby="credential-download-summary"
      onSubmit={event => { event.preventDefault(); if (allowed) onSubmit(format); }}>
      <div className="account-upload-content">
        <header className="dialog-header">
          <button type="button" className="icon-button account-upload-close" aria-label="关闭下载格式选择" onClick={onClose}><X size={17} /></button>
          <h2 id="credential-download-title">{title}</h2>
          <bdi id="credential-download-summary">{summary}</bdi>
        </header>
        <div className="account-upload-body">
          <UploadTargetPicker value={format} onChange={setFormat} name="credential-download-format"
            legend="凭证格式" cpaAvailable={cpaAvailable} />
          {(problem || count === 0) && <p className="account-upload-problem" role="alert">{problem || "所选账号暂无可下载的授权。"}</p>}
          {(format === "cpa" || !cpaAvailable) && <p className="account-upload-config">CPA 格式仅支持已保存的 ChatGPT / Codex 授权。</p>}
          {count > 1 && <p className="account-upload-config">每个账号的 JSON 文件按邮箱命名，打包为 ZIP 下载。</p>}
        </div>
      </div>
      <div className="dialog-footer">
        <button type="button" className="secondary-button" onClick={onClose}>取消</button>
        <button type="submit" className="primary-button" disabled={!allowed}><Download size={15} aria-hidden="true" />下载 {uploadTargetLabel(format)} 凭证</button>
      </div>
    </form>
  </DialogFrame>;
}

export function ManualUploadDialog({ action, targets, problem, onTargetChange, onSubmit, onClose, onConfigure, onReloadCPA, cpaLoading }) {
  const targetName = uploadTargetLabel(action.target);
  const destination = targets[action.target];
  const configNote = destination.ready ? destination.detail : destination.status;
  const batch = action.ids.length > 1;
  const selection = batch ? `已选 ${action.ids.length} 个账号` : action.emails?.[0] || "已选 1 个账号";
  return <DialogFrame onClose={onClose}>
    <form className="batch-dialog account-upload-dialog" role="dialog" aria-modal="true"
      aria-labelledby="manual-upload-title" aria-describedby="manual-upload-summary"
      onSubmit={event => { event.preventDefault(); if (!problem) onSubmit(); }}>
      <div className="account-upload-content">
        <header className="dialog-header">
          <button type="button" className="icon-button account-upload-close" aria-label="关闭上传目标选择" onClick={onClose}><X size={17} /></button>
          <h2 id="manual-upload-title">上传账号授权</h2>
          {batch ? <details className="account-upload-selection">
            <summary id="manual-upload-summary">{selection}<ChevronDown size={14} aria-hidden="true" /></summary>
            <ul>{action.ids.map((id, index) => <li key={id}><bdi>{action.emails?.[index] || "邮箱待核实"}</bdi></li>)}</ul>
          </details> : <bdi id="manual-upload-summary">{selection}</bdi>}
        </header>
        <div className="account-upload-body">
          <UploadTargetPicker value={action.target} onChange={onTargetChange} name="manual-upload-target"
            sub2apiAvailable={targets.sub2api.available} cpaAvailable={targets.cpa.available} />
          {configNote && <p className="account-upload-config" aria-live="polite">{configNote}</p>}
          {problem ? <div className="account-upload-feedback">
            <p className="account-upload-problem" role="alert"><CircleAlert size={15} aria-hidden="true" />{problem}</p>
            {!destination.ready && <div className="account-upload-settings">
              {action.target === "cpa" && <button type="button" className="text-action" disabled={cpaLoading} onClick={onReloadCPA}>{cpaLoading ? "正在读取 CPA 配置…" : "读取 CPA 配置"}</button>}
              <button type="button" className="text-action" onClick={() => onConfigure(action.target)}>配置 {targetName}</button>
            </div>}
          </div> : <p className="account-upload-effect" aria-live="polite">
            <FileText size={14} aria-hidden="true" />
            {action.target === "cpa" ? cpaUploadEffect : sub2UploadEffect}
          </p>}
        </div>
      </div>
      <div className="dialog-footer">
        <button type="button" className="secondary-button" onClick={onClose}>取消</button>
        <button type="submit" className="primary-button" disabled={Boolean(problem)}><Send size={15} aria-hidden="true" />上传到 {targetName}</button>
      </div>
    </form>
  </DialogFrame>;
}
