import React from "react";
import { ChevronDown, CircleAlert, Send, X } from "lucide-react";
import { DialogFrame } from "./ui.jsx";
import { normalizeUploadTarget, sub2UploadEffect, uploadTargetLabel } from "../lib/uploadTarget.js";
import "./account-upload.css";

export function UploadTargetPicker({ value = "sub2api", onChange, disabled = false, sub2apiAvailable = true, cpaAvailable = false,
  name = "workflow-upload-target", saved = true, descriptions = {} }) {
  const selected = normalizeUploadTarget(value);
  const choices = [
    { value: "sub2api", label: "Sub2API", available: sub2apiAvailable },
    { value: "cpa", label: "CPA", available: cpaAvailable },
  ];
  return <div className="upload-target-picker">
    <fieldset className="upload-target-fieldset" disabled={disabled}>
      <legend>推送目标 <span>二选一</span></legend>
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
  const destination = targets[action.target];
  const batch = action.ids.length > 1;
  const selection = batch ? `已选 ${action.ids.length} 个账号` : action.emails?.[0] || "已选 1 个账号";
  return <DialogFrame onClose={onClose}>
    <form className="batch-dialog account-upload-dialog" role="dialog" aria-modal="true"
      aria-labelledby="manual-upload-title" aria-describedby="manual-upload-summary"
      onSubmit={event => { event.preventDefault(); if (!problem) onSubmit(); }}>
      <div className="account-upload-content">
        <header className="dialog-header">
          <h2 id="manual-upload-title"><Send size={18} aria-hidden="true" />上传账号授权</h2>
          <button type="button" className="icon-button" aria-label="关闭上传目标选择" onClick={onClose}><X size={17} /></button>
        </header>
        <div className="account-upload-body">
          <span className="account-upload-label">账号</span>
          {batch ? <details className="account-upload-selection">
            <summary id="manual-upload-summary">{selection}<ChevronDown size={14} aria-hidden="true" /></summary>
            <ul>{action.ids.map((id, index) => <li key={id}><bdi>{action.emails?.[index] || "邮箱待核实"}</bdi></li>)}</ul>
          </details> : <bdi id="manual-upload-summary">{selection}</bdi>}
          <label className="account-upload-label" htmlFor="manual-upload-target">目标服务</label>
          <div className="account-upload-select">
            <select id="manual-upload-target" name="manual-upload-target" value={action.target} onChange={event => onTargetChange(event.target.value)}>
              {["sub2api", "cpa"].map(target => <option key={target} value={target} disabled={!targets[target].available}>{uploadTargetLabel(target)}</option>)}
            </select>
            <ChevronDown size={15} aria-hidden="true" />
          </div>
          <div className="account-upload-review" aria-live="polite">
            <span className="account-upload-label">上传参数</span>
            <div className="account-upload-meta">
              {destination.detail && <span>{destination.detail}</span>}
              <span className="account-upload-status" data-ready={destination.ready}>{destination.status}</span>
            </div>
            {problem ? <div className="account-upload-feedback">
              <p className="account-upload-problem" role="alert"><CircleAlert size={15} aria-hidden="true" />{problem}</p>
              {!destination.ready && <div className="account-upload-settings">
                {action.target === "cpa" && <button type="button" className="text-action" disabled={cpaLoading} onClick={onReloadCPA}>{cpaLoading ? "正在读取 CPA 配置…" : "读取 CPA 配置"}</button>}
                <button type="button" className="text-action" onClick={() => onConfigure(action.target)}>配置 {targetName}</button>
              </div>}
            </div> : <p className="account-upload-effect">
              {action.target === "cpa" ? "同名授权文件将替换，使用已配置的优先级和权重。" : sub2UploadEffect}
            </p>}
          </div>
        </div>
      </div>
      <div className="dialog-footer">
        <button type="button" className="secondary-button" onClick={onClose}>取消</button>
        <button type="submit" className="primary-button" disabled={Boolean(problem)}><Send size={15} aria-hidden="true" />上传到 {targetName}</button>
      </div>
    </form>
  </DialogFrame>;
}
