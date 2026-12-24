import React, { useEffect, useRef, useState } from "react";
import { Check, CircleAlert, LoaderCircle, RefreshCw } from "lucide-react";
import { apiFetch } from "../lib/console.js";
import { browserTimeZone, describeExpiration, expirationInputValue, hasAccountExpirationMetadata } from "../lib/accountExpiration.js";
import { sameAccountRecord } from "../lib/accountSubject.js";

async function saveAccountExpiration(token, record, expiresAt, timeZone, signal) {
  const { id, email, createdAt, manualExpiresAt } = record;
  const receipt = await apiFetch(token, `/api/jobs/${encodeURIComponent(id)}/expiration`, {
    method: "POST", signal, body: JSON.stringify({ expiresAt, timeZone, account: { id, email, createdAt, manualExpiresAt } }),
  });
  const saved = receipt.job;
  if (receipt.error || receipt.uncertain !== undefined && receipt.uncertain !== false ||
    receipt.ok !== undefined && receipt.ok !== true || receipt.outcome !== undefined && receipt.outcome !== "completed" ||
    !hasAccountExpirationMetadata(saved) || !sameAccountRecord(record, saved) ||
    (expiresAt ? expirationInputValue(saved.manualExpiresAt) !== expiresAt : saved.manualExpiresAt !== "")) {
    throw new Error("到期时间保存回执与提交不符，请重新读取。");
  }
  return saved;
}

export function AccountExpiration({ job, subject, onEdit, now }) {
  const record = subject || job;
  const expiration = describeExpiration(record, now);
  const timeZone = browserTimeZone();
  const title = expiration.dateTime ? `${expiration.label}${timeZone ? ` · ${timeZone}` : ""} · ${expiration.sourceLabel}到期时间` : "未填写手动时间，也未取得真实套餐到期时间";
  const content = <>
    {expiration.dateTime ? <time dateTime={expiration.dateTime}>{expiration.label}</time> : <span className="expiration-unknown">{expiration.label}</span>}
    <span className="expiration-detail"><span className="expiration-source">{expiration.sourceLabel}</span>{expiration.remaining && <span>{expiration.remaining}</span>}</span>
  </>;
  return onEdit
    ? <button type="button" className={`account-expiration is-${expiration.tone} is-editable`} title={`${title}；点击编辑`} aria-label={`编辑 ${record.email} 的到期时间`} onClick={onEdit}>{content}</button>
    : <div className={`account-expiration is-${expiration.tone}`} title={title}>{content}</div>;
}

export function AccountExpirationEditor({ job, subject, token, saveExpiration, initialDraft, onDraftChange, onSaved, onBusyChange, onDirtyChange, onUncertainChange, onRefresh, refreshing = false, allowUnchangedSave = false }) {
  const record = subject || job;
  const initial = expirationInputValue(record.manualExpiresAt);
  const [draft, setDraft] = useState(() => typeof initialDraft === "string" ? initialDraft : initial);
  const draftSource = useRef({id:record.id, initial});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [needsRefresh, setNeedsRefresh] = useState(false);
  const [now, setNow] = useState(Date.now);
  const pending = useRef(null);
  const latest = useRef(null);
  latest.current = {record, refreshing, draft};
  const verificationRequired = useRef(false);
  const mounted = useRef(false);
  const dirty = draft !== initial;
  const timeZone = browserTimeZone();
  useEffect(() => {
    if (draftSource.current.id === record.id && draftSource.current.initial === initial) return;
    draftSource.current = {id:record.id, initial};
    setDraft(initial);
    onDraftChange?.(initial);
  }, [record.id, initial]);
  useEffect(() => { onDraftChange?.(draft); }, [draft, onDraftChange]);
  useEffect(() => { onDirtyChange?.(dirty); }, [dirty, onDirtyChange]);
  useEffect(() => {
    mounted.current = true;
    const timer = setInterval(() => setNow(Date.now()), 60000);
    return () => { mounted.current = false; clearInterval(timer); pending.current?.abort(); };
  }, []);

  async function save(value) {
    if (!mounted.current || pending.current || verificationRequired.current || refreshing) return;
    // Inventory has its own version check and recovery message in saveExpiration.
    if (!saveExpiration && (latest.current.refreshing || !hasAccountExpirationMetadata(record) || !sameAccountRecord(record, latest.current.record) ||
      record.manualExpiresAt !== latest.current.record.manualExpiresAt || draft !== latest.current.draft)) {
      setError("账号或到期时间已变化，请重新读取。");
      return;
    }
    if (value && !timeZone) { setError("无法识别当前浏览器时区，请刷新页面后重试。"); return; }
    const controller = new AbortController();
    pending.current = controller;
    setBusy(true);
    onBusyChange?.(true);
    setError("");
    setNotice("");
    const timeout = setTimeout(() => controller.abort(), 10000);
    try {
      if (record.type === "credential" && !saveExpiration) throw new Error("凭证到期时间保存接口不可用，请重新读取。");
      const updated = saveExpiration
        ? await saveExpiration({expiresAt: value, timeZone, signal: controller.signal})
        : await saveAccountExpiration(token, record, value, timeZone, controller.signal);
      if (!mounted.current) return;
      if (!updated || updated.id !== record.id || !saveExpiration && (latest.current.refreshing || !sameAccountRecord(record, latest.current.record))) {
        throw new Error("保存结果未能确认，请刷新账号信息核实。");
      }
      onSaved(updated);
      onDirtyChange?.(false);
      onUncertainChange?.(false);
      const savedDraft = expirationInputValue(updated.manualExpiresAt);
      setDraft(savedDraft);
      onDraftChange?.(savedDraft);
      setNotice(value ? "到期时间已保存。" : "已清除手动时间，将使用套餐到期时间；没有套餐时间时显示未知。");
    } catch (requestError) {
      if (!mounted.current) return;
      const unknown = !requestError.status || requestError.status >= 500 || requestError.outcome === "unknown" ||
        requestError.data?.outcome === "unknown" || requestError.data?.uncertain === true;
      const changed = requestError.status === 409 && requestError.data?.code === "ACCOUNT_SELECTION_CHANGED";
      verificationRequired.current = unknown || changed;
      setNeedsRefresh(unknown || changed);
      if (unknown) onUncertainChange?.(true);
      setError(unknown ? "保存结果尚未确认，请先刷新账号信息核实，再决定是否重新保存。" : requestError.message);
    } finally {
      clearTimeout(timeout);
      pending.current = null;
      if (mounted.current) { setBusy(false); onBusyChange?.(false); }
    }
  }

  return <form className="account-expiration-editor" aria-label="账号到期时间" onSubmit={(event) => { event.preventDefault(); if (dirty || allowUnchangedSave) void save(draft); }}>
    <div className="expiration-editor-heading"><strong>到期时间</strong><AccountExpiration subject={record} now={now} /></div>
    <label htmlFor="account-manual-expiration">手动到期时间</label>
    <input id="account-manual-expiration" type="datetime-local" step="60" value={draft} onChange={(event) => { setDraft(event.target.value); onDraftChange?.(event.target.value); onDirtyChange?.(event.target.value !== initial); setNotice(""); }} disabled={busy || needsRefresh || refreshing} aria-describedby="account-expiration-help" />
    <p id="account-expiration-help">按浏览器时区{timeZone ? ` ${timeZone}` : "（暂未识别）"}显示和保存。手动值优先，清除后回退真实套餐时间；不会使用 Token 到期时间，也不会自动停用或删除账号。</p>
    {error && <p className="dialog-error" role="alert"><CircleAlert size={14} />{error}</p>}
    {needsRefresh && onRefresh && <button type="button" className="secondary-button expiration-refresh" disabled={busy || refreshing} onClick={onRefresh}><RefreshCw size={14} className={refreshing ? "spin" : ""} />重新读取到期时间</button>}
    {notice && <p className="expiration-save-notice" role="status"><Check size={14} />{notice}</p>}
    <div className="expiration-editor-actions">
      <button type="button" className="text-action" disabled={busy || needsRefresh || refreshing || !initial} onClick={() => void save("")}>清除手动时间</button>
      <button type="button" className="secondary-button" disabled={busy || needsRefresh || refreshing || !dirty} onClick={() => { setDraft(initial); onDraftChange?.(initial); onDirtyChange?.(false); setError(""); setNotice(""); }}>放弃更改</button>
      <button type="submit" className="primary-button" disabled={busy || needsRefresh || refreshing || (!dirty && !allowUnchangedSave)}>{busy ? <LoaderCircle size={14} className="spin" /> : <Check size={14} />}保存到期时间</button>
    </div>
  </form>;
}
