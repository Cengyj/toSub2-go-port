import React, { useEffect, useRef, useState } from "react";
import { Check, CircleAlert, Copy, KeyRound, LoaderCircle, Mail, RefreshCw, ShieldCheck, UserRound, X } from "lucide-react";
import { apiFetch } from "../lib/console.js";
import { PlanBadge } from "./PlanBadge.jsx";
import { DialogFrame, useConfirmation } from "./ui.jsx";
import { AccountExpirationEditor } from "./account-expiration.jsx";
import { getInsightExpirationJob } from "../lib/accountInsights.js";
import { sameAccountDetail, sameAccountRecord } from "../lib/accountSubject.js";
import { hasAccountExpirationMetadata } from "../lib/accountExpiration.js";
import "./account-actions.css";

function validateAccountInfo(value, job) {
  const object = item => item !== null && typeof item === "object" && !Array.isArray(item);
  const textFields = ["id", "email", "password", "totpSecret", "mailApiUrl", "mailRequestMethod", "mailRequestBody", "proxyUrl"];
  if (!object(value) || textFields.some(key => typeof value[key] !== "string")
    || !sameAccountRecord(value, job) || value.accountVersion !== job.accountVersion
    || !["local-store", "none"].includes(value.credentialSource)
    || value.totpStatus !== (value.totpSecret ? "saved" : "none")
    || !object(value.mailRequestHeaders) || Object.values(value.mailRequestHeaders).some(header => typeof header !== "string")
    || value.credentialSource === "none" && (["password", "totpSecret", "mailApiUrl", "mailRequestMethod", "mailRequestBody", "proxyUrl"].some(key => value[key] !== "") || Object.keys(value.mailRequestHeaders).length)) {
    throw new Error("账号资料响应不完整或与当前账号不一致，请重新读取。不能据此判断凭据是否已保存。");
  }
  return value;
}

function VisibilityIcon({ hidden }) {
  return <svg width={14} height={14} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={2} strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d="M2 12s3-7 10-7 10 7 10 7-3 7-10 7-10-7-10-7Z" /><circle cx="12" cy="12" r="3" />{hidden && <path d="m3 3 18 18" />}</svg>;
}

function AccountInfoField({ label, value, icon: Icon, secret = false, multiline = false, onCopyError }) {
  const [visible, setVisible] = useState(false);
  const [copied, setCopied] = useState(false);
  const copyTimer = useRef(null);
  const copyGeneration = useRef(0);
  useEffect(() => {
    copyGeneration.current += 1;
    setVisible(false);
    setCopied(false);
    return () => {
      copyGeneration.current += 1;
      clearTimeout(copyTimer.current);
    };
  }, [value]);
  const text = typeof value === "string" ? value : "";
  async function copy() {
    const generation = copyGeneration.current;
    try {
      await navigator.clipboard.writeText(text);
      if (generation !== copyGeneration.current) return;
      setCopied(true);
      clearTimeout(copyTimer.current);
      copyTimer.current = setTimeout(() => setCopied(false), 1800);
      onCopyError("");
    } catch {
      if (generation !== copyGeneration.current) return;
      onCopyError(`无法复制${label}，可显示内容后手动选择。`);
    }
  }
  return <div className={`account-info-field ${multiline ? "is-multiline" : ""}`}>
    <div className="account-info-field-heading"><span>{Icon && <Icon size={13} aria-hidden="true" />}{label}</span><div>
      {text && secret && <button type="button" className="icon-button" aria-label={`${visible ? "隐藏" : "显示"}${label}`} title={`${visible ? "隐藏" : "显示"}${label}`} onClick={() => setVisible(!visible)}><VisibilityIcon hidden={visible} /></button>}
      {text && <button type="button" className={`icon-button ${copied ? "copied" : ""}`} aria-label={`复制${label}`} title={copied ? "已复制" : `复制${label}`} onClick={copy}>{copied ? <Check size={14} /> : <Copy size={14} />}</button>}
    </div></div>
    <code className={!text ? "empty" : secret && !visible ? "is-masked" : ""}>{!text ? "未保存" : secret && !visible ? "••••••••••••" : text}</code>
    {copied && <span className="sr-only" role="status">{label}已复制</span>}
  </div>;
}

function AccountCredentialCopyButton({ value, onCopyError }) {
  const [copied, setCopied] = useState(false);
  const copyTimer = useRef(null);
  const copyGeneration = useRef(0);
  useEffect(() => {
    copyGeneration.current += 1;
    setCopied(false);
    return () => {
      copyGeneration.current += 1;
      clearTimeout(copyTimer.current);
    };
  }, [value]);
  async function copy() {
    const generation = copyGeneration.current;
    try {
      await navigator.clipboard.writeText(value);
      if (generation !== copyGeneration.current) return;
      setCopied(true);
      clearTimeout(copyTimer.current);
      copyTimer.current = setTimeout(() => setCopied(false), 1800);
      onCopyError("");
    } catch {
      if (generation !== copyGeneration.current) return;
      onCopyError("无法复制账号串，可逐项复制或显示后手动选择。");
    }
  }
  return <>
    <button type="button" className={`account-info-copy ${copied ? "copied" : ""}`} aria-label="复制账号串" title={copied ? "已复制" : "复制账号串（邮箱----密码----2FA 密钥）"} onClick={copy}>
      {copied ? <Check size={13} aria-hidden="true" /> : <Copy size={13} aria-hidden="true" />}{copied ? "已复制" : "复制账号串"}
    </button>
    {copied && <span className="sr-only" role="status">账号串已复制</span>}
  </>;
}

export function AccountInfoDialog({ job, token, onClose, onExpirationSaved, insightSnapshot, recordChanged = false }) {
  const confirm = useConfirmation();
  const [privateInfo, setInfo] = useState(null);
  const info = recordChanged || privateInfo?.accountVersion !== job.accountVersion ? null : privateInfo;
  const [error, setError] = useState("");
  const [copyError, setCopyError] = useState("");
  const [loading, setLoading] = useState(true);
  const [revision, setRevision] = useState(0);
  const [metadata, setMetadata] = useState(job);
  const [metadataRevision, setMetadataRevision] = useState(0);
  const [metadataError, setMetadataError] = useState("");
  const [metadataLoading, setMetadataLoading] = useState(true);
  const [expirationDirty, setExpirationDirty] = useState(false);
  const [expirationSaving, setExpirationSaving] = useState(false);
  const [expirationUncertain, setExpirationUncertain] = useState(false);
  const saving = useRef(false);
  const request = useRef(null);
  const closed = useRef(false);
  useEffect(() => {
    if (recordChanged) {
      setLoading(false);
      setInfo(null);
      setMetadataError("账号记录已变化，请关闭后从当前列表重新打开。");
      return;
    }
    let active = true;
    const controller = new AbortController();
    request.current = controller;
    const timeout = setTimeout(() => controller.abort(), 10000);
    setInfo(null);
    setError("");
    setCopyError("");
    setLoading(true);
    setMetadataError("");
    setMetadataLoading(true);
    void (async () => {
      try {
        const current = await apiFetch(token, `/api/jobs/${encodeURIComponent(job.id)}`, { signal: controller.signal, cache: "no-store" });
        if (!hasAccountExpirationMetadata(current) || !sameAccountDetail(current, job)) {
          throw new Error("账号记录已变化或到期资料不完整，请重新读取。");
        }
        if (active && !closed.current) {
          setMetadata(current);
          setMetadataRevision((value) => value + 1);
          setExpirationDirty(false);
          onExpirationSaved?.(current);
        }
      } catch (requestError) {
        clearTimeout(timeout);
        if (active && !closed.current) {
          setMetadataError(requestError.name === "AbortError" ? "读取到期资料超时，请重试。" : requestError.message);
          setLoading(false);
        }
        return;
      } finally {
        if (active && !closed.current) setMetadataLoading(false);
      }
      if (!active || closed.current) return;
      try {
        const data = await apiFetch(token, `/api/jobs/${encodeURIComponent(job.id)}/account-info`, {
          signal: controller.signal, cache: "no-store",
          headers: { "X-Account-Created-At": job.createdAt, ...(job.accountVersion ? { "X-Account-Version": job.accountVersion } : {}) },
        });
        if (active && !closed.current) setInfo(validateAccountInfo(data, job));
      } catch (requestError) {
        if (active && !closed.current) setError(requestError.name === "AbortError" ? "读取账号信息超时，请重试。" : requestError.message);
      } finally {
        clearTimeout(timeout);
        if (active && !closed.current) setLoading(false);
      }
    })();
    return () => { active = false; clearTimeout(timeout); controller.abort(); };
  }, [job.id, job.email, job.createdAt, job.accountVersion, token, revision, recordChanged]);

  async function discardExpiration() {
    return !expirationDirty || await confirm("到期时间的修改尚未保存，确认放弃本次修改吗？", {title: "放弃未保存的到期时间？", confirmLabel: "放弃更改"});
  }
  async function refresh() {
    if (recordChanged || saving.current || (!expirationUncertain && !await discardExpiration())) return;
    setRevision((value) => value + 1);
  }
  async function close() {
    if (saving.current || !await discardExpiration()) return;
    closed.current = true;
    request.current?.abort();
    setInfo(null);
    setError("");
    setCopyError("");
    onClose();
  }
  const mailHeaders = info && info.mailRequestHeaders && Object.keys(info.mailRequestHeaders).length ? JSON.stringify(info.mailRequestHeaders, null, 2) : "";
  const hasMailSettings = Boolean(info?.mailApiUrl || info?.mailRequestBody || mailHeaders);
  const accountCredential = info ? [info.email, info.password, info.totpSecret].map(value => typeof value === "string" ? value : "").join("----") : "";
  return <DialogFrame onClose={close} busy={expirationSaving}>
    <section className="batch-dialog account-info-dialog" role="dialog" aria-modal="true" aria-labelledby="account-info-title">
      <div className="dialog-header">
        <div className="account-dialog-heading"><span className="account-dialog-icon" aria-hidden="true"><UserRound size={21} /></span><div><h2 id="account-info-title">账号信息</h2><p>{job.email}</p></div></div>
        <button type="button" className="icon-button" onClick={close} disabled={expirationSaving} aria-label="关闭账号信息"><X size={18} /></button>
      </div>
      <div className="account-info-meta"><PlanBadge value={job.planType} /><span><ShieldCheck size={13} aria-hidden="true" />当前保存的资料</span><div className="account-info-meta-actions">{info && <AccountCredentialCopyButton value={accountCredential} onCopyError={setCopyError} />}<button type="button" className="account-info-refresh" onClick={refresh} disabled={recordChanged || loading || expirationSaving}><RefreshCw size={13} className={loading ? "spin" : ""} />刷新</button></div></div>
      {metadataError && <p className="dialog-error" role="alert"><CircleAlert size={14} />到期资料未能刷新：{metadataError}</p>}
      {expirationUncertain && <p className="expiration-verification-notice" role="status">上次保存的持久化结果尚未确认。重新读取仅显示服务当前记录，不代表已确认磁盘保存成功；核对后可明确重新保存。</p>}
      <AccountExpirationEditor key={metadataRevision} job={getInsightExpirationJob(metadata, insightSnapshot)} token={token} refreshing={recordChanged || metadataLoading || !!metadataError} allowUnchangedSave={expirationUncertain} onRefresh={refresh} onUncertainChange={setExpirationUncertain} onDirtyChange={setExpirationDirty} onBusyChange={(value) => { saving.current = value; setExpirationSaving(value); }} onSaved={(updatedJob) => {
        setMetadata(updatedJob);
        onExpirationSaved?.(updatedJob);
      }} />
      {loading ? <div className="account-info-loading" role="status"><LoaderCircle size={21} className="spin" />正在读取账号信息…</div> : error ? <div className="account-info-error" role="alert"><CircleAlert size={18} /><p>{error}</p><button type="button" className="secondary-button" onClick={refresh} disabled={expirationSaving}>重新读取</button></div> : info && <>
        <div className="account-info-grid">
          <AccountInfoField label="邮箱" icon={Mail} value={info.email} onCopyError={setCopyError} />
          <AccountInfoField label="密码" icon={KeyRound} value={info.password} secret onCopyError={setCopyError} />
          <AccountInfoField label="2FA 密钥" icon={ShieldCheck} value={info.totpSecret} secret onCopyError={setCopyError} />
          {hasMailSettings && <AccountInfoField label="邮箱收码 API" icon={Mail} value={info.mailApiUrl} secret onCopyError={setCopyError} />}
        </div>
        {(info.proxyUrl || hasMailSettings) && <details className="account-info-extra"><summary>代理与收码配置</summary><div className="account-info-extra-fields">
          {info.proxyUrl && <AccountInfoField label="账号代理" value={info.proxyUrl} secret onCopyError={setCopyError} />}
          {hasMailSettings && <AccountInfoField label="收码请求方法" value={info.mailRequestMethod || "GET"} onCopyError={setCopyError} />}
          {info.mailRequestBody && <AccountInfoField label="收码请求正文" value={info.mailRequestBody} secret multiline onCopyError={setCopyError} />}
          {mailHeaders && <AccountInfoField label="收码请求头" value={mailHeaders} secret multiline onCopyError={setCopyError} />}
        </div></details>}
        <p className="account-info-note"><ShieldCheck size={14} aria-hidden="true" /><span>2FA 重置成功后，此处与「导出原始信息」均使用新密钥。密码与密钥默认隐藏，关闭窗口后清空本次读取内容。</span></p>
      </>}
      {copyError && <p className="dialog-error" role="alert"><CircleAlert size={16} />{copyError}</p>}
      <div className="dialog-actions"><button type="button" className="secondary-button" onClick={close} disabled={expirationSaving}>关闭</button></div>
    </section>
  </DialogFrame>;
}
