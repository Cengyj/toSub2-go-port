import React from "react";
import { ChevronDown, CircleAlert, FileText, Send, X } from "lucide-react";
import { DialogFrame } from "./ui.jsx";
import { normalizeUploadTarget, sub2UploadEffect, uploadTargetLabel } from "../lib/uploadTarget.js";
import "./account-upload.css";

export function UploadTargetPicker({ value = "sub2api", onChange, disabled = false, sub2apiAvailable = true, cpaAvailable = false,
  name = "workflow-upload-target", saved = true, descriptions = {}, connections, legend = <>推送目标 <span>二选一</span></> }) {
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
          <span className="upload-target-copy"><strong>{choice.label}{!choice.available ? "（不可用）" : ""}</strong>{descriptions[choice.value] && <span>{descriptions[choice.value]}</span>}</span>
          {connections && <span className="account-upload-status" data-ready={connections[choice.value].ready}>{connections[choice.value].status}</span>}
        </label>)}
      </div>
    </fieldset>
    {!saved && <p className="dialog-hint" role="status">推送目标仅本次有效，浏览器未能保存偏好。</p>}
  </div>;
}

export function ManualUploadDialog({ action, targets, problem, onTargetChange, onSubmit, onClose, onConfigure, onReloadCPA, cpaLoading }) {
  const targetName = uploadTargetLabel(action.target);
  const destination = targets[action.target];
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
          <UploadTargetPicker legend="上传至" value={action.target} onChange={onTargetChange} name="manual-upload-target"
            connections={targets} descriptions={{ sub2api: targets.sub2api.detail, cpa: targets.cpa.detail }}
            sub2apiAvailable={targets.sub2api.available} cpaAvailable={targets.cpa.available} />
          {problem ? <div className="account-upload-feedback">
            <p className="account-upload-problem" role="alert"><CircleAlert size={15} aria-hidden="true" />{problem}</p>
            {!destination.ready && <div className="account-upload-settings">
              {action.target === "cpa" && <button type="button" className="text-action" disabled={cpaLoading} onClick={onReloadCPA}>{cpaLoading ? "正在读取 CPA 配置…" : "读取 CPA 配置"}</button>}
              <button type="button" className="text-action" onClick={() => onConfigure(action.target)}>配置 {targetName}</button>
            </div>}
          </div> : <p className="account-upload-effect" aria-live="polite">
            <FileText size={14} aria-hidden="true" />
            {action.target === "cpa" ? "同名授权文件将替换，使用已配置的优先级和权重。" : sub2UploadEffect}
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
