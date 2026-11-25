import React from "react";
import { CircleAlert, Send, X } from "lucide-react";
import { DialogFrame } from "./ui.jsx";
import { normalizeUploadTarget, sub2UploadEffect, uploadTargetLabel } from "../lib/uploadTarget.js";

export function UploadTargetPicker({ value = "sub2api", onChange, disabled = false, sub2apiAvailable = true, cpaAvailable = false,
  name = "workflow-upload-target", saved = true, descriptions = {}, legend = <>推送目标 <span>二选一</span></> }) {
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
        </label>)}
      </div>
    </fieldset>
    {!saved && <p className="dialog-hint" role="status">推送目标仅本次有效，浏览器未能保存偏好。</p>}
  </div>;
}

export function ManualUploadDialog({ action, targets, problem, onTargetChange, onSubmit, onClose, onConfigure, onReloadCPA, cpaLoading }) {
  const targetName = uploadTargetLabel(action.target);
  return <DialogFrame onClose={onClose}>
    <form className="batch-dialog account-upload-dialog" role="dialog" aria-modal="true"
      aria-labelledby="manual-upload-title" aria-describedby="manual-upload-summary"
      onSubmit={event => { event.preventDefault(); if (!problem) onSubmit(); }}>
      <div className="dialog-header">
        <h2 id="manual-upload-title">选择上传目标</h2>
        <button type="button" className="icon-button" aria-label="关闭上传目标选择" onClick={onClose}><X size={18} /></button>
      </div>
      <div className="account-upload-body">
        <p id="manual-upload-summary">本次选择 {action.ids.length} 个账号</p>
        <UploadTargetPicker legend="目标服务" value={action.target} onChange={onTargetChange} name="manual-upload-target"
          sub2apiAvailable={targets.sub2api.available} cpaAvailable={targets.cpa.available}
          descriptions={{ sub2api: targets.sub2api.status, cpa: targets.cpa.status }} />
        <p className="account-upload-effect" aria-live="polite">
          {action.target === "cpa" ? "同名授权文件将替换，使用已配置的优先级和权重。" : sub2UploadEffect}
        </p>
        {problem && <p className="account-upload-problem" role="alert"><CircleAlert size={15} aria-hidden="true" />{problem}</p>}
        {!targets[action.target].ready && <div className="account-upload-settings">
          {action.target === "cpa" && <button type="button" className="secondary-button" disabled={cpaLoading} onClick={onReloadCPA}>{cpaLoading ? "正在读取 CPA 配置…" : "读取 CPA 配置"}</button>}
          <button type="button" className="text-action" onClick={() => onConfigure(action.target)}>配置 {targetName}</button>
        </div>}
      </div>
      <div className="dialog-footer">
        <button type="button" className="secondary-button" onClick={onClose}>取消</button>
        <button type="submit" className="primary-button" disabled={Boolean(problem)}><Send size={15} aria-hidden="true" />上传到 {targetName}</button>
      </div>
    </form>
  </DialogFrame>;
}
