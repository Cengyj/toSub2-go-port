import { useEffect, useRef, useState } from "react";
import { apiFetch } from "../lib/console.js";
import { createPollingTask } from "../lib/polling.js";
import { createLatestRead } from "../lib/latestRead.js";

function matchesLogOwner(data, jobId, archiveId, recordVersion) {
  if (data.id !== undefined && data.id !== jobId) return false;
  // Legacy pages omit both owner fields. A typed receipt must belong to
  // exactly one route, even if the two histories happen to share a job ID.
  if (archiveId) return data.accountRecordVersion === undefined &&
    (data.archiveId === undefined || data.id === jobId && data.archiveId === archiveId);
  if (data.archiveId !== undefined) return false;
  if (data.accountRecordVersion === undefined) return recordVersion === undefined;
  return data.id === jobId && typeof data.accountRecordVersion === "string" && Boolean(data.accountRecordVersion.trim()) &&
    (recordVersion === undefined || data.accountRecordVersion === recordVersion);
}

export function validateLogPage(data, jobId, archiveId, recordVersion) {
  if (data && jobId && !matchesLogOwner(data, jobId, archiveId, recordVersion)) {
    throw new Error("日志所属账号或回收记录不一致，请刷新列表后重新打开。");
  }
  if (!data || data.error || data.uncertain === true || data.ok === false || typeof data.logs !== "string" || data.entries != null && !Array.isArray(data.entries)
    || data.hasMore !== undefined && typeof data.hasMore !== "boolean"
    || data.hasMore === true && (typeof data.nextBefore !== "string" || !data.nextBefore)) throw new Error("日志响应不完整，保留已读取内容。");
  return { logs: data.logs, entries: data.entries || [], hasMore: data.hasMore ?? null, nextBefore: data.nextBefore || "", warning: typeof data.warning === "string" ? data.warning : "" };
}
const emptyPage = key => ({ key, logs: "", entries: [], loaded: false, loading: true, loadingEarlier: false, error: "", warning: "", hasMore: null, nextBefore: "", historyLoaded: false, pollingPaused: false, updatedAt: null });

export function useJobLogPages({ token, jobId, archiveId = "", job, active = true }) {
  // An account operation, including live progress, may advance independently
  // of the record whose history is open. Older rows lack an opaque version.
  const recordVersion = archiveId ? undefined : job?.accountRecordVersion;
  const key = JSON.stringify([token, archiveId, jobId, recordVersion, job?.createdAt, job?.email?.trim().toLowerCase()]);
  const identity = useRef(null);
  if (identity.current?.key !== key || identity.current.active !== active) identity.current = { key, active };
  const scope = identity.current;
  const [state, setState] = useState(() => emptyPage(key)), [revision, setRevision] = useState(0);
  const current = state.key === key ? state : emptyPage(key);
  const stateRef = useRef(current), jobRef = useRef(job), poll = useRef(null), earlier = useRef(null), olderPending = useRef(false), generation = useRef(0);
  stateRef.current = current; jobRef.current = job;
  const path = archiveId ? "/api/account-trash/" + encodeURIComponent(archiveId) + "/logs?jobId=" + encodeURIComponent(jobId) : "/api/jobs/" + encodeURIComponent(jobId) + "/logs";
  const ownsPage = () => identity.current === scope;
  const isCurrent = () => ownsPage() && active && Boolean(earlier.current);
  function read(path, signal) {
    if (signal.aborted || !isCurrent()) throw Object.assign(new Error("日志读取已取消"), { name: "AbortError" });
    if (job?.id !== undefined && job.id !== jobId ||
      recordVersion !== undefined && (typeof recordVersion !== "string" || !recordVersion.trim())) throw new Error("日志所属账号版本无效，请重新读取列表。");
    return apiFetch(token, path, { signal, cache: "no-store", headers: recordVersion ? { "X-Account-Record-Version": recordVersion } : {} });
  }
  useEffect(() => {
    const version = ++generation.current;
    olderPending.current = false;
    if (!active) return;
    if (stateRef.current.key !== key) stateRef.current = emptyPage(key);
    // Earlier pages deliberately pause the live tail. Navigation must keep
    // those rows and their cursor until the reader explicitly returns to live.
    const paused = stateRef.current.pollingPaused;
    setState(old => old.key === key ? { ...old, loading: !paused, loadingEarlier: false } : emptyPage(key));
    const gate = createLatestRead({ onLoading: value => { if (version === generation.current) setState(old => old.key === key ? { ...old, loadingEarlier: value } : old); } });
    earlier.current = gate;
    const onData = data => {
      if (version !== generation.current || !isCurrent()) return;
      const page = validateLogPage(data, jobId, archiveId, recordVersion);
      const next = { ...emptyPage(key), ...page, loaded: true, loading: false, updatedAt: new Date() };
      stateRef.current = next; setState(next);
    };
    const onError = failure => { if (version === generation.current) setState(old => old.key === key ? { ...old, loading: false, error: failure.message || "日志读取失败" } : old); };
    let stop;
    if (paused) {
      stop = () => {};
    } else if (archiveId) {
      const first = createLatestRead({ onLoading: value => { if (version === generation.current) setState(old => old.key === key ? { ...old, loading: value } : old); } });
      first.run(signal => read(path, signal), () => version === generation.current && isCurrent()).then(onData).catch(failure => { if (failure.name !== "AbortError") onError(failure); });
      stop = first.cancel;
    } else {
      const task = createPollingTask({ intervalMs: () => ["imported", "completed", "succeeded", "failed", "canceled", "interrupted", "resume_available", "reauth_required"].includes(jobRef.current?.operationStatus || jobRef.current?.status) ? 5000 : 1800,
        onStart: () => setState(old => old.key === key ? { ...old, loading: true } : old),
        request: signal => read(path, signal), onData, onError });
      poll.current = task; stop = task.stop;
    }
    return () => { generation.current += 1; stop(); gate.cancel(); if (earlier.current === gate) earlier.current = null; poll.current = null; };
  }, [scope, revision]);
  async function loadEarlier() {
    const saved = stateRef.current, version = generation.current;
    if (!isCurrent() || saved.key !== key || !saved.hasMore || !saved.nextBefore || olderPending.current || saved.loading) return;
    olderPending.current = true;
    const pollingPaused = Boolean(poll.current) || saved.pollingPaused;
    poll.current?.stop(); poll.current = null;
    stateRef.current = { ...saved, pollingPaused };
    setState(old => old.key === key ? { ...old, pollingPaused } : old);
    try {
      const data = await earlier.current.run(signal => read(path + (path.includes("?") ? "&" : "?") + "before=" + encodeURIComponent(saved.nextBefore), signal), () => generation.current === version && isCurrent());
      if (generation.current !== version || !isCurrent()) return;
      const page = validateLogPage(data, jobId, archiveId, recordVersion);
      if (page.hasMore && page.nextBefore === saved.nextBefore) throw new Error("日志分页未前进，已停止重复读取。");
      const next = { ...saved, ...page, logs: [page.logs, saved.logs].filter(Boolean).join(String.fromCharCode(10)), entries: [...page.entries, ...saved.entries], warning: [...new Set([page.warning, saved.warning].filter(Boolean))].join("；"), loading: false, loadingEarlier: false, error: "", historyLoaded: true, pollingPaused, updatedAt: new Date() };
      stateRef.current = next; setState(next);
    } catch (failure) { if (generation.current === version && isCurrent() && failure.name !== "AbortError") setState(old => ({ ...old, loadingEarlier: false, error: failure.message || "更早日志读取失败" })); }
    finally { if (generation.current === version) olderPending.current = false; }
  }
  function refresh() {
    if (!isCurrent()) return;
    generation.current += 1;
    poll.current?.stop();
    earlier.current?.cancel();
    setState(old => ({ ...old, pollingPaused: false }));
    setRevision(value => value + 1);
  }
  return { ...current, loadEarlier, refresh, ownsPage };
}
