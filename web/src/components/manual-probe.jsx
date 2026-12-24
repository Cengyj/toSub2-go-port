import React, { useEffect, useRef, useState } from "react";
import { Activity, Ban, Check, CircleAlert, LoaderCircle, RefreshCw } from "lucide-react";
import { createPollingTask } from "../lib/polling.js";
import { qualityDate, qualityProbeBlock, validQualityOptions } from "../lib/accountQuality.js";
import { ProbeFailure } from "./probe-failure.jsx";
import { isRateLimited } from "../lib/accountHTTP.js";
import { pelicanOutput, validPelicanOutput } from "../lib/pelicanPreview.js";
import { PelicanPreview } from "./pelican-preview.jsx";
import { isCredentialSubject, subjectAuthorizationKey } from "../lib/accountSubject.js";

export function validateManualProbe(value, id) {
  if (!value || value.id !== id || value.task !== "pelican-svg" || !["idle", "running", "success", "failed", "cancelled"].includes(value.state)
    || value.state !== "idle" && (typeof value.requestId !== "string" || !value.requestId)
    || value.state === "success" && value.stale !== true && !validPelicanOutput(value)) throw new Error("手动检测状态不完整，请重新核对。");
  return value;
}

export function ManualProbePanel({ job: legacyJob, subject, quality, options = {}, onActivityChange }) {
  const target = subject || legacyJob;
  const identity = useRef({ id: target.id, session: quality.manualSession });
  if (identity.current.id !== target.id || identity.current.session !== quality.manualSession) identity.current = { id: target.id, session: quality.manualSession };
  const scope = identity.current;
  const [savedRecord, setRecord] = useState(null), [loaded, setLoaded] = useState(false), [error, setError] = useState("");
  const [busy, setBusy] = useState(""), [verify, setVerify] = useState(false), [clock, setClock] = useState(Date.now());
  const latest = useRef(quality), mounted = useRef(false), poll = useRef(null), writing = useRef(false), pending = useRef(null), epoch = useRef(0);
  const verification = useRef(false), currentRecord = useRef(null), attempt = useRef(null);
  const record = savedRecord?.scope === scope ? savedRecord.value : null;
  const credential = isCredentialSubject(target);
  const authorizationCurrent = !credential || record?.authorizationRevision === target.authorizationRevision && record?.stale !== true;
  function requireVerification(value) { verification.current = value; setVerify(value); }
  function adoptRecord(value) { currentRecord.current = { scope, value }; setRecord(currentRecord.current); }
  latest.current = quality;
  const activityListener = useRef(onActivityChange); activityListener.current = onActivityChange;
  useEffect(() => {
    mounted.current = true; ++epoch.current; writing.current = false; attempt.current = null; setBusy(""); adoptRecord(null); setLoaded(false); setError(""); requireVerification(false);
    let readGeneration = epoch.current;
    const task = createPollingTask({ intervalMs: 1500,
      request: async signal => {
        const generation = readGeneration = epoch.current, currentSubject = latest.current.subjectContext?.(target.id);
        const context = subjectAuthorizationKey(currentSubject), expected = attempt.current;
        const retained = currentRecord.current?.scope === scope ? currentRecord.current.value : null;
        const receipt = expected && !expected.rejected ? expected : retained?.state === "running" ? retained : null;
        const revision = receipt?.authorizationRevision || currentSubject?.authorizationRevision;
        if (credential && !revision) throw new Error("凭证授权版本尚未核实，请重新读取列表。");
        const query = new URLSearchParams({id:target.id});
        if (credential) query.set("authorizationRevision", revision);
        if (credential && receipt?.requestId) query.set("requestId", receipt.requestId);
        return { data: await latest.current.manualAPI(`?${query}`, { signal, cache: "no-store" }), generation, context };
      },
      onData: ({ data, generation, context }) => {
        if (writing.current || identity.current !== scope || generation !== epoch.current || context !== subjectAuthorizationKey(latest.current.subjectContext?.(target.id))) return;
        const next = validateManualProbe(data, target.id), expected = attempt.current;
        if (credential && (typeof next.authorizationRevision !== "string" || !next.authorizationRevision)) throw new Error("手动检测授权版本尚未核实，请重新读取。");
        if (expected && !expected.rejected && (next.requestId !== expected.requestId || next.state === "idle")) {
          setError("本次操作结果待核实，当前读取尚未确认对应请求。请继续核对，避免重复提交。");
          requireVerification(true);
          return;
        }
        if (expected && next.requestId === expected.requestId && next.state !== "idle") attempt.current = null;
        adoptRecord(next); setLoaded(true); requireVerification(false); setError(attempt.current?.rejected || ""); setClock(Date.now());
      },
      onError: failure => { if (writing.current || identity.current !== scope || readGeneration !== epoch.current) return; setError(failure.message); requireVerification(true); },
    });
    poll.current = task;
    return () => { mounted.current = false; ++epoch.current; task.stop(); pending.current?.abort(); poll.current = null; };
  }, [target.id, quality.manualSession]);
  const running = record?.state === "running", cooling = !running && Date.parse(record?.nextAllowedAt) > clock;
  const remainingSeconds = cooling ? Math.ceil((Date.parse(record.nextAllowedAt) - clock) / 1000) : 0;
  const selectedOptions = { model: typeof options.model === "string" ? options.model.trim() : "", reasoningEffort: typeof options.reasoningEffort === "string" ? options.reasoningEffort : "" };
  const blockedReason = qualityProbeBlock(quality)
    || (!validQualityOptions(selectedOptions) && "请选择模型与推理强度。")
    || ((credential && target.canCheck !== true || quality.canAct?.([target.id]) === false) && (target.checkUnavailableReason || "请先核实当前账号的授权状态。"));
  useEffect(() => { activityListener.current?.(Boolean(running || busy || verify)); }, [running, busy, verify]);
  const otherProbeBusy = quality.status?.active > 0 || quality.status?.queued > 0;
  const blocked = !loaded || Boolean(blockedReason) || running || cooling || Boolean(busy) || verify || otherProbeBusy;
  const admission = useRef(null);
  admission.current = { blocked, ...selectedOptions };
  async function act(action) {
    const observed = currentRecord.current?.scope === scope ? currentRecord.current.value : null;
    if (!mounted.current || identity.current !== scope || writing.current || !observed
      || action === "start" && (verification.current || latest.current.canAct?.([target.id]) === false)
      || action === "cancel" && attempt.current && !attempt.current.rejected
      || action === "start" && credential && subjectAuthorizationKey(latest.current.subjectContext?.(target.id)) !== subjectAuthorizationKey(target)
      || action === "start" && (blocked || admission.current.blocked || admission.current.model !== selectedOptions.model || admission.current.reasoningEffort !== selectedOptions.reasoningEffort
        || observed.state === "running" || Date.parse(observed.nextAllowedAt) > Date.now())
      || action === "cancel" && observed.state !== "running") return;
    writing.current = true; setBusy(action); setError(""); requireVerification(true);
    const generation = ++epoch.current, current = () => mounted.current && identity.current === scope && epoch.current === generation;
    const controller = new AbortController(); pending.current = controller;
    const timer = window.setTimeout(() => controller.abort(), 15000);
    try {
      const authorizationRevision = action === "cancel" ? observed.authorizationRevision : target.authorizationRevision;
      if (credential && (typeof authorizationRevision !== "string" || !authorizationRevision)) throw new Error("凭证授权版本尚未核实，请重新读取。");
      const body = { ...(action === "start" ? { id: target.id, task: "pelican-svg", requestId: crypto.randomUUID(), options: selectedOptions } : { id: target.id, requestId: observed.requestId }), ...(credential ? {authorizationRevision} : {}) };
      attempt.current = { scope, action, requestId: body.requestId, authorizationRevision, rejected: "" };
      const data = await latest.current.manualAPI(action === "cancel" ? "/cancel" : "", { method: "POST", body: JSON.stringify(body), signal: controller.signal });
      if (!current()) return;
      const next = validateManualProbe(data, target.id);
      if (next.requestId !== body.requestId || next.state === "idle" || credential && next.authorizationRevision !== authorizationRevision) throw new Error("回执与本次检测请求不一致。");
      attempt.current = null;
      adoptRecord(next); setLoaded(true); requireVerification(false); setClock(Date.now());
    } catch (failure) {
      if (current()) {
        // Only an explicit local API refusal establishes that admission failed.
        // A lost response or an older successful read cannot establish that.
        if (attempt.current && failure.status >= 400 && failure.status < 500 && ![408, 425].includes(failure.status) && typeof failure.data?.error === "string") {
          attempt.current.rejected = `本次请求未受理。${failure.message}`;
          setError(attempt.current.rejected);
        } else setError(`操作结果待核实。${failure.name === "AbortError" ? "请求已超时。" : failure.message}`);
      }
    } finally {
      window.clearTimeout(timer); if (pending.current === controller) pending.current = null;
      // Reads started before or during this write cannot settle its outcome.
      // Only the explicit readback below may release unknown-result protection.
      if (current()) { ++epoch.current; writing.current = false; setBusy(""); poll.current?.refresh(); void latest.current.reload(); }
    }
  }
  const labels = { idle: "等待检测", running: "正在绘制", success: "绘制完成", failed: isRateLimited(record?.httpStatus, record?.errorCode) ? "请求限流" : "检测失败", cancelled: "已取消" };
  const Icon = running ? LoaderCircle : record?.state === "success" ? Check : record?.state === "failed" ? CircleAlert : Activity;
  const submittedStart = attempt.current?.scope === scope && attempt.current.action === "start";
  const previousResult = submittedStart && record?.state === "success" && record.requestId !== attempt.current.requestId;
  const awaitingStart = submittedStart && !attempt.current.rejected;
  const showAdmission = busy === "start" || submittedStart;
  return <div className="manual-probe">
    <div className="probe-runbar"><p>视觉与指令遵循<span>不影响糖果题判定和上传策略</span></p><div><button type="button" className="primary-button" disabled={blocked} onClick={() => void act("start")}>{busy === "start" || running ? <LoaderCircle size={15} className="spin" /> : <Activity size={15} />}{running ? "正在绘制…" : "开始手动检测"}</button>{running && <button type="button" className="secondary-button" disabled={Boolean(busy) || Boolean(attempt.current && !attempt.current.rejected)} onClick={() => void act("cancel")}><Ban size={14} />取消</button>}</div></div>
    <div className="probe-result-area">
      {record && !authorizationCurrent && <p className="dialog-hint" role="status">授权已变化，此前检测仅作历史记录；旧授权生成的内容不作为当前结果展示。</p>}
      {cooling && <p className="dialog-hint" role="status">冷却中，还需 {remainingSeconds} 秒 · 下次可检测：{qualityDate(record.nextAllowedAt)}</p>}
      {!running && otherProbeBusy && <p className="dialog-hint" role="status">其他探针正在执行或排队，完成后可开始手动检测。</p>}
      {blockedReason && <p className="dialog-hint">{blockedReason}</p>}
      {(error || verify) && <div className="quality-warning" role="status"><span>{error || "正在核对检测状态…"}</span><button type="button" className="text-action" disabled={Boolean(busy)} onClick={() => poll.current?.refresh()}><RefreshCw size={13} />重新核对</button></div>}
      <div className={`manual-probe-canvas is-${showAdmission ? "pending" : record?.state || "idle"}`} aria-busy={running || busy === "start"}>
        {showAdmission ? <div className="manual-probe-placeholder" role="status"><Activity size={25} aria-hidden="true" /><strong>{busy === "start" ? "正在提交检测请求" : awaitingStart ? "本次检测结果待核实" : "本次请求未受理"}</strong><p>{awaitingStart ? "确认本次请求状态后展示生成结果。" : "核对原因后，可明确发起一次新检测。"}</p></div> : record?.state === "failed" ? <ProbeFailure message={record.message} code={record.errorCode} httpStatus={record.httpStatus} /> : record?.state === "success" && authorizationCurrent ? <PelicanPreview output={pelicanOutput(record)} /> : <div className="manual-probe-placeholder"><Icon size={25} className={running ? "spin" : undefined} aria-hidden="true" /><strong>{loaded ? authorizationCurrent ? labels[record?.state] : "历史检测记录" : "正在读取检测状态"}</strong><p>{record?.message || (running ? "正在生成鹈鹕骑自行车的 HTML 动画，通常约需 3 分钟，最长等待 5 分钟。" : "生成 SVG 绘制的 2D 动画，支持放大预览、查看源码和下载 HTML。通常约需 3 分钟。")}</p></div>}
      </div>
      {previousResult && authorizationCurrent && <div className="manual-probe-previous"><p className="dialog-hint">上次作品（不代表本次检测结果）</p><PelicanPreview output={pelicanOutput(record)} />{record.finishedAt && <div className="manual-probe-caption"><span>上次生成时间</span><time dateTime={record.finishedAt}>{qualityDate(record.finishedAt)}</time></div>}</div>}
      {!showAdmission && record?.finishedAt && <div className="manual-probe-caption"><span>{labels[record.state]}</span><time dateTime={record.finishedAt}>{qualityDate(record.finishedAt)}</time></div>}
    </div>
  </div>;
}
