import { useEffect, useRef, useState } from "react";
import { assertSettingsReceipt, revisionedSettingsFailure } from "../lib/settingsOutcome.js";
import { apiFetch } from "../lib/console.js";
import { createPollingTask } from "../lib/polling.js";
import { DEFAULT_QUALITY_SETTINGS, qualitySettingsPayload, validateQualitySettings, validateQualityList, validateQualityReceipt, qualityCanSubmit, qualityTargetsReady } from "../lib/accountQuality.js";
import { subjectAuthorizationKey, subjectAuthorizationRevisions, subjectSnapshots } from "../lib/accountSubject.js";

const idsOf = values => [...new Set((values || []).filter(value => typeof value === "string" && value))].sort();
const sameSettings = (a, b) => JSON.stringify(qualitySettingsPayload(a)) === JSON.stringify(qualitySettingsPayload(b));

export function useAccountQuality({ token, enabled = false, ids = [], selectedIds = [], subjects = [], isCurrent, detailId = "", active = false, context = "" }) {
  const identity = useRef({ token, enabled });
  if (identity.current.token !== token || identity.current.enabled !== enabled) identity.current = { token, enabled };
  const session = identity.current, published = useRef(session);
  const idsKey = idsOf([...ids, ...selectedIds, detailId]).join(",");
  const subjectKey = JSON.stringify(subjects.map(subjectAuthorizationKey).sort());
  const subjectsRef = useRef(null); subjectsRef.current = { subjects, isCurrent };
  const scopeRef = useRef({ session, active, context, idsKey, subjectKey });
  if (scopeRef.current.session !== session || scopeRef.current.active !== active || scopeRef.current.context !== context || scopeRef.current.idsKey !== idsKey || scopeRef.current.subjectKey !== subjectKey) scopeRef.current = { session, active, context, idsKey, subjectKey };
  const scope = scopeRef.current;
  const [settings, setSettings] = useState(() => ({ ...DEFAULT_QUALITY_SETTINGS }));
  const [draft, setDraft] = useState(() => ({ ...DEFAULT_QUALITY_SETTINGS }));
  const [settingsLoaded, setSettingsLoaded] = useState(false), [settingsLoading, setSettingsLoading] = useState(false), [settingsError, setSettingsError] = useState("");
  const [saving, setSaving] = useState(false), [uncertain, setUncertain] = useState(false), [settingsVerificationRequired, setSettingsVerificationRequired] = useState(false);
  const [snapshots, setSnapshots] = useState({}), [status, setStatus] = useState(null), [error, setError] = useState("");
  const [actionBusy, setActionBusy] = useState(""), [verificationRequired, setVerificationRequired] = useState(false);
  const mounted = useRef(true), authority = useRef(null), draftRef = useRef(draft), latest = useRef(null), requests = useRef(new Set());
  const writing = useRef(false), readingSettings = useRef(false), mutation = useRef(false), verify = useRef(false);
  const settingsVerify = useRef(false);
  const listVersion = useRef(0), settingsVersion = useRef(0), poll = useRef(null);
  draftRef.current = draft;
  const alive = () => mounted.current && identity.current === session && session.enabled;
  const visible = () => alive() && scopeRef.current === scope;
  const current = published.current === session;
  const dirty = current && settingsLoaded && !sameSettings(draft, settings);
  // Project once per render. All row buttons and retained callbacks must
  // consult the same current list, not rebuild the page from a past closure.
  const visibleSnapshots = current ? subjectSnapshots(subjects, snapshots) : {};
  latest.current = { settings, settingsLoaded, settingsLoading, verificationRequired, settingsVerificationRequired, uncertain, saving, actionBusy, status, error, snapshots: visibleSnapshots };

  async function request(path, options = {}, requestScope = null) {
    const controller = new AbortController(), pending = { controller, scope: requestScope };
    let timer;
    const deadline = new Promise((_, reject) => {
      pending.cancel = () => { controller.abort(); const failure = new Error("页面已离开，操作结果需重新核对。"); failure.outcome = "unknown"; reject(failure); };
      timer = window.setTimeout(() => { controller.abort(); const failure = new Error("请求超时，结果需重新核对。"); failure.outcome = "unknown"; reject(failure); }, 15000);
    });
    requests.current.add(pending);
    try { return await Promise.race([apiFetch(token, path, { ...options, signal: controller.signal }), deadline]); }
    finally { requests.current.delete(pending); window.clearTimeout(timer); }
  }
  function requireVerification(value) { verify.current = value; setVerificationRequired(value); }
  // Admission must change before React publishes the next render: a retained
  // save handler must not replay a write whose result is already unknown.
  function requireSettingsVerification(value) { settingsVerify.current = value; setSettingsVerificationRequired(value); }
  function adoptSettings(data, submitted = null, originalDraft = null) {
    const next = validateQualitySettings(assertSettingsReceipt(data)), previous = authority.current;
    if (previous && (next.revision < previous.revision || next.revision === previous.revision && !sameSettings(next, previous))) {
      throw new Error("配置版本或内容冲突，请重新读取核实。");
    }
    if (submitted && !sameSettings(next, { ...submitted, revision: submitted.revision + 1 })) {
      throw new Error("探针设置回执与提交的版本或内容不符。");
    }
    authority.current = next; setSettings(next); setSettingsLoaded(true);
    // Explicit reload discards the draft. A PUT only settles the edit it sent.
    draftRef.current = submitted && draftRef.current !== originalDraft ? { ...draftRef.current, revision: next.revision } : next;
    setDraft(draftRef.current);
    if (next.persistenceWarning) setUncertain(true);
    return next;
  }
  async function reloadSettings() {
    if (!alive() || !token || readingSettings.current || writing.current) return false;
    readingSettings.current = true; const version = ++settingsVersion.current;
    setSettingsLoading(true); setSettingsError("");
    try {
      let data;
      try {
        data = await request("/api/account-quality/settings", { cache: "no-store" });
      } catch (failure) {
        const response = failure.data;
        if (failure.status !== 503 || response?.settingsAvailable !== false || response.canResave !== true
          || typeof response.settings?.persistenceWarning !== "string" || !response.settings.persistenceWarning.trim()) throw failure;
        data = response.settings;
      }
      if (!alive() || version !== settingsVersion.current) return false;
      adoptSettings(data); requireSettingsVerification(false); return true;
    } catch (failure) { if (alive() && version === settingsVersion.current) { setSettingsError(failure.message); requireSettingsVerification(true); } return false; }
    finally { if (alive() && version === settingsVersion.current) { readingSettings.current = false; setSettingsLoading(false); } }
  }
  function adoptList(data, version) {
    if (!visible() || version !== listVersion.current || mutation.current) return;
    const next = validateQualityList(data);
    // Retire the previous eligibility immediately, including the interval
    // between the response and React publishing the replacement rows.
    latest.current.verificationRequired = true;
    setSnapshots(subjectSnapshots(subjectsRef.current.subjects, next.snapshots)); setStatus(next.status); setError(""); requireVerification(false);
    if (!next.status.settingsAvailable) { requireSettingsVerification(true); setSettingsError(next.status.lastError || "检测设置暂不可用，请重新读取核实。"); }
    // A settings revision changed in another browser must not silently replace
    // this browser's unsaved policy or continue using obsolete eligibility.
    if (authority.current && next.status.settingsRevision > authority.current.revision) { requireSettingsVerification(true); setSettingsError("检测配置已在其他页面更新，请重新读取核对。"); }
  }
  function listFailed(failure, version) {
    if (!visible() || version !== listVersion.current) return;
    const message = failure.message || "探针列表尚未核实，请重新读取。";
    latest.current.error = message;
    setError(message);
  }
  async function reload() {
    if (!visible() || !token || !active || mutation.current) return;
    ++listVersion.current;
    if (poll.current) { poll.current.refresh(); return; }
    const version = listVersion.current;
    try { adoptList(await request(`/api/account-quality?ids=${encodeURIComponent(idsKey)}`, { cache: "no-store" }, scope), version); }
    catch (failure) { listFailed(failure, version); }
  }
  async function saveSettings() {
    if (!alive() || !token || !authority.current || writing.current || readingSettings.current || mutation.current || settingsVerify.current) return false;
    const originalDraft = draftRef.current;
    let payload;
    try { payload = qualitySettingsPayload({ ...originalDraft, revision: authority.current.revision }); validateQualitySettings(payload); }
    catch (failure) { setSettingsError(failure.message); return false; }
    writing.current = true; ++settingsVersion.current; ++listVersion.current; setSaving(true); setSettingsError("");
    try {
      const data = await request("/api/account-quality/settings", { method: "PUT", body: JSON.stringify(payload) });
      if (!alive()) return false;
      const next = adoptSettings(data, payload, originalDraft); setUncertain(Boolean(next.persistenceWarning)); requireSettingsVerification(Boolean(next.persistenceWarning));
      return !next.persistenceWarning;
    } catch (failure) {
      if (alive()) {
        const outcome = revisionedSettingsFailure(failure);
        if (outcome === "unknown") setUncertain(true);
        requireSettingsVerification(outcome !== "refused" || failure.data?.settingsAvailable === false);
        setSettingsError(outcome === "unknown" ? "配置保存结果待核实，请重新读取核对后明确保存。未自动重试。" : failure.message);
      }
      return false;
    } finally { if (alive()) { writing.current = false; setSaving(false); void reload(); } }
  }
  function canAct(values) {
    return visible() && active && !readingSettings.current && !writing.current && !mutation.current && !verify.current && !settingsVerify.current
      && subjectsRef.current.isCurrent?.(values) !== false;
  }
  function canChooseModel(id) {
    return canAct([id]) && qualityTargetsReady(latest.current, latest.current.snapshots, [id]);
  }
  function canSubmit(values, options) {
    return canAct(values) && qualityCanSubmit(latest.current, latest.current.snapshots, values === null ? null : idsOf(values), options);
  }
  async function mutate(action, values, options) {
    const selected = values === null ? null : idsOf(values);
    if (!visible() || !active || !token || subjectsRef.current.isCurrent?.(selected, action) === false || mutation.current || writing.current || verify.current || action === "refresh" && !canSubmit(selected, options) || action === "cancel" && !selected?.length) return null;
    let target;
    if (action === "cancel") {
      const revisions = [], checks = [];
      const observed = options ?? visibleSnapshots;
      for (const id of selected) {
        const snapshot = observed[id];
        const checkId = snapshot?.flightCheckId || snapshot?.lastAttempt?.checkId;
        const revision = snapshot?.flightAuthorizationRevision || snapshot?.authorizationRevision;
        if (snapshot?.id !== id || typeof checkId !== "string" || !checkId.trim() || id.startsWith("credential:") && !revision) {
          throw new Error("当前探针回执尚未核实，请重新读取后取消。");
        }
        checks.push([id, checkId]);
        if (revision) revisions.push([id, revision]);
      }
      target = { ids: selected, checkIds: Object.fromEntries(checks), authorizationRevisions: revisions.length ? Object.fromEntries(revisions) : undefined };
    } else {
      target = selected === null ? { all: true } : { ids: selected, ...subjectAuthorizationRevisions(subjectsRef.current.subjects, selected) };
      if (options) target.options = options;
    }
    mutation.current = true; ++listVersion.current; setActionBusy(action); setError(""); requireVerification(true);
    try {
      const data = await request(`/api/account-quality/${action}`, { method: "POST", body: JSON.stringify(target) }, scope);
      if (!visible()) return null;
      if (action === "refresh") return validateQualityReceipt(data);
      if (!data || !Array.isArray(data.cancelled) || !Array.isArray(data.unchanged)) throw new Error("取消结果尚未确认，请核对检测状态。");
      return data;
    } catch (failure) {
      if (alive()) setError(failure.status === 409 ? failure.message : "操作结果待核实，未自动重试。" + failure.message);
      if (visible()) throw failure;
      return null;
    } finally {
      if (alive()) { mutation.current = false; setActionBusy(""); if (visible()) void reload(); }
    }
  }
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; for (const pending of requests.current) pending.cancel(); }; }, []);
  useEffect(() => {
    if (published.current !== session) {
      published.current = session; authority.current = null; writing.current = false; readingSettings.current = false; mutation.current = false; verify.current = false;
      ++listVersion.current; ++settingsVersion.current; draftRef.current = { ...DEFAULT_QUALITY_SETTINGS };
      setSettings({ ...DEFAULT_QUALITY_SETTINGS }); setDraft(draftRef.current); setSettingsLoaded(false); setSettingsLoading(false); setSettingsError(""); requireSettingsVerification(false);
      setSnapshots({}); setStatus(null); setError(""); setActionBusy(""); setVerificationRequired(false); setSaving(false); setUncertain(false);
    }
    if (enabled && token) void reloadSettings();
    return () => { for (const pending of requests.current) pending.cancel(); };
  }, [session]);
  useEffect(() => {
    if (!enabled || !token || !active) return;
    let readVersion = listVersion.current;
    const task = createPollingTask({ intervalMs: () => latest.current.status?.active || latest.current.status?.queued ? 1500 : 5000,
      request: async signal => { const version = readVersion = listVersion.current; return { data: await apiFetch(token, `/api/account-quality?ids=${encodeURIComponent(idsKey)}`, { signal, cache: "no-store" }), version }; },
      onData: ({ data, version }) => adoptList(data, version),
      // A read started before a mutation cannot replace its newer outcome,
      // especially the warning that an unconfirmed write needs verification.
      onError: failure => listFailed(failure, readVersion),
    });
    poll.current = task;
    return () => { task.stop(); if (poll.current === task) poll.current = null; ++listVersion.current; for (const pending of requests.current) if (pending.scope === scope) pending.cancel(); };
  }, [scope]);
  const resetDraft = () => { if (alive()) { const next = authority.current || { ...DEFAULT_QUALITY_SETTINGS }; draftRef.current = next; setDraft(next); } };
  const updateDraft = update => {
    if (!alive()) return;
    draftRef.current = typeof update === "function" ? update(draftRef.current) : update;
    setDraft(draftRef.current);
  };
  return { settings: current ? settings : { ...DEFAULT_QUALITY_SETTINGS }, draft: current ? draft : { ...DEFAULT_QUALITY_SETTINGS }, setDraft: updateDraft, settingsLoaded: current && settingsLoaded, settingsLoading, settingsError, saving, uncertain, settingsVerificationRequired, dirty,
    manualSession: session, subjectContext: id => subjectsRef.current.subjects.find(subject => subject.id === id),
    canAct, canChooseModel,
    modelsAPI: (id, options = {}) => { if (!alive() || scopeRef.current.subjectKey !== subjectKey) return Promise.reject(new Error("当前连接或授权已变化，请重新读取模型。"));
      if (subjectsRef.current.isCurrent?.([id], "models") === false) return Promise.reject(new Error("账号状态尚未核实，请先重新读取列表后查询模型。"));
      const revision = subjectAuthorizationRevisions(subjectsRef.current.subjects, [id]).authorizationRevisions?.[id];
      return apiFetch(token, `/api/account-quality/models?id=${encodeURIComponent(id)}${revision ? `&authorizationRevision=${encodeURIComponent(revision)}` : ""}`, options); },
    manualAPI: (suffix = "", options = {}) => { if (!alive()) return Promise.reject(new Error("当前连接已失效，请重新打开检测。")); return apiFetch(token, `/api/account-quality/manual${suffix}`, options); },
    snapshots: visibleSnapshots, status: current ? status : null, error, actionBusy, verificationRequired, reloadSettings, saveSettings, resetDraft, reload, canSubmit, submit: (values, options) => mutate("refresh", values, options), submitAll: () => mutate("refresh", null), cancel: (values, observations) => mutate("cancel", values, observations) };
}
