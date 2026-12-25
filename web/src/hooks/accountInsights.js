import { useEffect, useRef, useState } from "react";
import { apiFetch } from "../lib/console.js";
import { createPollingTask } from "../lib/polling.js";
import { normalizeInsightSettings } from "../lib/accountInsights.js";
import { assertSettingsReceipt, revisionedSettingsFailure } from "../lib/settingsOutcome.js";
import { describeInsightRefreshControl, summarizeInsightRefreshTargets, insightRefreshIds, validateInsightRefreshReceipt, validateInsightRefreshStatus } from "../lib/insightRefresh.js";
import { indexSubjects, isCredentialSubject, matchesAccountVersion, sameObservationRevisions, subjectAuthorizationKey, subjectRefreshConditions, subjectSnapshots, validAuthorizationRevision } from "../lib/accountSubject.js";
import { validJobId } from "../lib/poolPipeline.js";

function completeInsightSettings(value) {
  return value?.schemaVersion === 1 && Number.isSafeInteger(value.revision) && value.revision >= 0
    && typeof value.enabled === "boolean" && typeof value.automatic === "boolean" && typeof value.includeResetCredits === "boolean"
    && Number.isInteger(value.intervalMinutes) && value.intervalMinutes >= 1 && value.intervalMinutes <= 1440
    && Array.isArray(value.excludedAccountIds) && value.excludedAccountIds.every(id => typeof id === "string" && id.trim());
}

// The service sorts and de-duplicates the exclusion set at commit. Other
// independent switches and the exact next revision must all match.
function confirmsInsightSettings(next, submitted) {
  const excluded = new Set(submitted.excludedAccountIds);
  return next.revision === submitted.revision + 1 && next.enabled === submitted.enabled && next.automatic === submitted.automatic
    && next.intervalMinutes === submitted.intervalMinutes && next.includeResetCredits === submitted.includeResetCredits
    && next.excludedAccountIds.length === excluded.size && next.excludedAccountIds.every(id => excluded.has(id));
}

// This hook only reads the local service cache. Upstream collection belongs to
// the server scheduler; the browser never derives its interval from settings.
export function useAccountInsights({ token, ids = [], selectedIds = [], subjects = [], isCurrent, active = false, monitorActive = false }) {
  const identity = useRef({ token, editVersion: 0 });
  if (identity.current.token !== token) identity.current = { token, editVersion: 0 };
  const session = identity.current, published = useRef(session);
  const renderedEdit = session.editVersion;
  const [settings, setSettings] = useState(normalizeInsightSettings);
  const [draft, setDraft] = useState(normalizeInsightSettings);
  const [settingsLoading, updateSettingsLoading] = useState(true);
  const [settingsLoaded, updateSettingsLoaded] = useState(false);
  const [settingsError, setSettingsError] = useState("");
  const [persistenceWarning, setPersistenceWarning] = useState("");
  const [uncertain, updateUncertain] = useState(false);
  const [verificationRequired, updateVerificationRequired] = useState(false);
  const [saving, setSaving] = useState(false);
  const [snapshots, setSnapshots] = useState({});
  const [summaryError, setSummaryError] = useState("");
  const [status, setStatus] = useState(null);
  const [statusError, setStatusError] = useState("");
  const [statusLoading, setStatusLoading] = useState(true);
  const [actionBusy, setActionBusy] = useState(false);
  const [refreshPending, setRefreshPending] = useState(false);
  const [revision, setRevision] = useState(0);
  const currentSettings = useRef(settings);
  const settingsAuthority = useRef({ loaded: false, loading: true, verificationRequired: false });
  const writePending = useRef(false);
  const readPending = useRef(false);
  const actionPending = useRef(false);
  const configVersion = useRef(0);
  const mounted = useRef(false);
  const requests = useRef(new Map());
  const summaryPoll = useRef(null);
  const statusPoll = useRef(null);
  const statusVersion = useRef(0);
  const statusAuthority = useRef({ data: null, known: false, loading: true, error: "", token: "", selectionKey: "" });
  const refreshOperation = useRef(null);
  const cachedSnapshots = useRef({});
  const snapshotAuthority = useRef({known:false});
  const currentView = useRef(null);
  const page = new Set(ids.filter(id => typeof id === "string" && id));
  const idsKey = JSON.stringify([...page]);
  const selection = insightRefreshIds(selectedIds);
  const selectionKey = JSON.stringify(selection);
  const subjectKey = JSON.stringify(subjects.map(subjectAuthorizationKey).sort());
  const index = indexSubjects(subjects);
  currentView.current = { token, session, selection, selectionKey, subjectKey, subjects: index, isCurrent };
  const current = published.current === session;
  // A token round trip is a new connection; old handlers and responses must
  // not adopt its settings or release its in-flight mutation guards.
  const alive = () => mounted.current && identity.current === session && published.current === session && Boolean(token);
  const statusActive = active || monitorActive || current && refreshPending;
  const dirty = current && settings !== draft && JSON.stringify(settings) !== JSON.stringify(draft);
  function setSettingsLoading(value) { settingsAuthority.current.loading = value; updateSettingsLoading(value); }
  function setSettingsLoaded(value) { settingsAuthority.current.loaded = value; updateSettingsLoaded(value); }
  function setUncertain(value) { settingsAuthority.current.uncertain = value; updateUncertain(value); }
  function editDraft(value) {
    if (!alive()) return;
    session.editVersion++;
    setDraft(value);
  }
  function settingsReadFailed(error) {
    settingsAuthority.current.readFailed = true;
    setSettingsError(error.message || "查询配置读取失败，请重新读取后再更改。");
  }
  function setVerificationRequired(value) { settingsAuthority.current.verificationRequired = value; updateVerificationRequired(value); }

  function adoptSettings(data, { resetDraft = false, submitted, exclusionOnly = false } = {}) {
    assertSettingsReceipt(data);
    const raw = data?.settings || data;
    if (!completeInsightSettings(raw)) {
      throw new Error("账号查询配置响应不完整，请重新读取核实。");
    }
    const next = normalizeInsightSettings(raw);
    const previous = currentSettings.current;
    const warning = raw.persistenceWarning || data.persistenceWarning || "";
    if (next.revision < previous.revision || submitted && !confirmsInsightSettings(next, submitted)) return false;
    const changed = next.revision !== previous.revision || JSON.stringify(next) !== JSON.stringify(previous);
    // After a failed disable the service can stop collection in memory
    // without advancing the durable revision. No other silent replacement
    // of a previously read revision is valid.
    if (changed && settingsAuthority.current.loaded && next.revision === previous.revision
      && !(warning && !next.enabled && JSON.stringify(next) === JSON.stringify({ ...previous, enabled: false }))) {
      throw new Error("同一版本的查询配置内容已变化，请重新读取核实。");
    }
    if (changed) {
      currentSettings.current = next;
      setSettings(next);
    }
    // A poll can observe the commit before its PUT receipt. Only that receipt
    // may advance a draft based on the submitted revision. Updating a row's
    // exclusion must not publish or discard edits in the settings form.
    const editedLater = renderedEdit !== session.editVersion;
    if (submitted || (resetDraft ? !editedLater : changed && !writePending.current)) {
      const accepted = changed ? next : previous;
      if (resetDraft) session.editVersion++;
      setDraft(current => {
        if (submitted) {
          if (current.revision !== submitted.revision) return current;
          if (editedLater || current !== draft || exclusionOnly && current !== previous) return { ...current, revision: accepted.revision, excludedAccountIds: accepted.excludedAccountIds };
          return accepted;
        }
        return resetDraft || current === previous || JSON.stringify(current) === JSON.stringify(previous) ? accepted : current;
      });
    }
    setSettingsLoaded(true);
    settingsAuthority.current.readFailed = false;
    setPersistenceWarning(warning);
    if (warning) setUncertain(true);
    return true;
  }
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; for (const cancel of requests.current.values()) cancel(); requests.current.clear(); };
  }, []);
  useEffect(() => {
    if (published.current !== session) {
      published.current = session;
      const defaults = normalizeInsightSettings();
      currentSettings.current = defaults;
      settingsAuthority.current.readFailed = false;
      cachedSnapshots.current = {};
      snapshotAuthority.current = {known:false};
      writePending.current = false; readPending.current = false; actionPending.current = false;
      refreshOperation.current = null;
      ++configVersion.current; ++statusVersion.current;
      statusAuthority.current = { data: null, known: false, loading: true, error: "", token: "", selectionKey: "" };
      setSettings(defaults); setDraft(defaults); setSettingsLoaded(false); setSettingsLoading(Boolean(token));
      setSettingsError(""); setPersistenceWarning(""); setUncertain(false); setVerificationRequired(false); setSaving(false);
      setSnapshots({}); setSummaryError(""); setStatus(null); setStatusError(""); setStatusLoading(Boolean(token));
      setActionBusy(false); setRefreshPending(false);
    }
    return () => { for (const cancel of requests.current.values()) cancel(); };
  }, [session]);
  useEffect(() => {
    if (!token) return;
    setSettingsLoading(true);
    let readVersion = configVersion.current, readSettings = currentSettings.current;
    const task = createPollingTask({
      intervalMs: 30000,
      request: async signal => {
        const version = readVersion = configVersion.current;
        readSettings = currentSettings.current;
        return { version, data: await apiFetch(token, "/api/account-insights/settings", { signal, cache: "no-store" }) };
      },
      onData: ({ version, data }) => {
        if (!alive() || version !== configVersion.current) return;
        // A read started during a PUT can arrive after its receipt. Only a
        // read started against the latest policy can invalidate that policy.
        if (!adoptSettings(data)) throw new Error("配置响应已过期，请重新读取核实。");
        setSettingsLoading(false);
        if (!settingsAuthority.current.verificationRequired) setSettingsError("");
      },
      onError: (error, source) => {
        if (!alive() || source !== "availability" && (readVersion !== configVersion.current || readSettings !== currentSettings.current)) return;
        setSettingsLoading(false); settingsReadFailed(error);
      },
    });
    return task.stop;
  }, [token]);
  useEffect(() => {
    if (!token || !active || !JSON.parse(idsKey).length) return;
    const requested = new Set(JSON.parse(idsKey));
    setSummaryError("");
    const task = createPollingTask({
      intervalMs: 5000,
      request: signal => apiFetch(token, `/api/account-insights?ids=${encodeURIComponent(JSON.parse(idsKey).join(","))}`, { signal, cache: "no-store" }),
      onData: data => { if (!alive() || currentView.current.subjectKey !== subjectKey) return; if (!data?.snapshots || typeof data.snapshots !== "object" || Array.isArray(data.snapshots)
        || Object.entries(data.snapshots).some(([id, snapshot]) => !snapshot || snapshot.id !== id || !requested.has(id))) throw new Error("账号查询摘要响应不完整，已保留最近一次结果。"); const next = subjectSnapshots(currentView.current.subjects, data.snapshots, {requireAuthorizationMethod:true}); cachedSnapshots.current = next; snapshotAuthority.current = {known:true, session, subjectKey, idsKey}; setSnapshots(next); setSummaryError(""); },
      onError: error => { if (alive() && currentView.current.subjectKey === subjectKey) { snapshotAuthority.current.known = false; setSummaryError(error.message); } },
    });
    summaryPoll.current = task;
    return () => { task.stop(); if (summaryPoll.current === task) { summaryPoll.current = null; snapshotAuthority.current.known = false; } };
  }, [token, active, idsKey, subjectKey]);
  useEffect(() => {
    if (!token || !statusActive) return;
    const view = currentView.current;
    statusVersion.current += 1;
    statusAuthority.current = { ...statusAuthority.current, known: false, loading: true, error: "" };
    setStatusLoading(true); setStatusError("");
    let readVersion = statusVersion.current;
    const task = createPollingTask({
      intervalMs: 5000,
      request: async signal => {
        const version = readVersion = statusVersion.current;
        return { version, data: await apiFetch(view.token, statusURL(view), { signal, cache: "no-store" }) };
      },
      onData: ({ version, data }) => adoptStatus(data, view, version),
      onError: error => rejectStatus(error, view, readVersion),
    });
    statusPoll.current = task;
    const invalidateHiddenStatus = () => {
      if (document.hidden && view.token === currentView.current.token && view.selectionKey === currentView.current.selectionKey) { snapshotAuthority.current.known = false; invalidateStatus(); }
    };
    // A tab can miss admissions made elsewhere while hidden. Retain its data,
    // but require the scheduler's normal resume GET before offering refresh.
    document.addEventListener("visibilitychange", invalidateHiddenStatus);
    return () => {
      document.removeEventListener("visibilitychange", invalidateHiddenStatus);
      task.stop(); if (statusPoll.current === task) statusPoll.current = null;
    };
  }, [token, statusActive, selectionKey, subjectKey]);

  function statusURL(view) {
    return "/api/account-insights/status" + (view.selection.length && view.selection.length <= 1000 ? `?ids=${encodeURIComponent(view.selection.join(","))}` : "");
  }
  function currentStatusRead(view, version) {
    return alive() && view.session === currentView.current.session && version === statusVersion.current && view.token === currentView.current.token && view.selectionKey === currentView.current.selectionKey && view.subjectKey === currentView.current.subjectKey;
  }
  function adoptStatus(data, view, version) {
    if (!currentStatusRead(view, version)) return;
    validateInsightRefreshStatus(data, view.selection.length <= 1000 ? view.selection.length : 0);
    statusAuthority.current = { data, known: true, loading: false, error: "", token: view.token, selectionKey: view.selectionKey, subjectKey: view.subjectKey };
    setStatus(data); setStatusLoading(false); setStatusError("");
    if (refreshOperation.current?.phase === "checking") {
      refreshOperation.current = null; setRefreshPending(false);
    }
  }
  function rejectStatus(error, view, version) {
    if (!currentStatusRead(view, version)) return;
    // A scope can fail before it has ever produced a successful snapshot. Its
    // error still belongs to this read, rather than the previous/empty scope.
    statusAuthority.current = { ...statusAuthority.current, known: false, loading: false, error: error.message, token: view.token, selectionKey: view.selectionKey, subjectKey: view.subjectKey };
    setStatusLoading(false); setStatusError(error.message);
  }
  function reloadStatus() {
    const view = currentView.current;
    if (!alive()) return;
    const version = invalidateStatus();
    if (statusPoll.current) { statusPoll.current.refresh(); return; }
    // Explicit verification outside the accounts/monitor views remains a local
    // cache GET. It neither submits work nor starts an independent retry loop.
    void request(statusURL(view), { cache: "no-store" }, view.token)
      .then(data => adoptStatus(data, view, version))
      .catch(error => rejectStatus(error, view, version));
  }
  function invalidateStatus() {
    const version = ++statusVersion.current;
    statusAuthority.current = { ...statusAuthority.current, known: false, loading: true, error: "" };
    setStatusLoading(true); setStatusError("");
    return version;
  }

  async function request(path, options = {}, requestToken = token) {
    const controller = new AbortController();
    let timer;
    const deadline = new Promise((_, reject) => {
      requests.current.set(controller, () => { controller.abort(); const error = new Error("读取已取消"); error.name = "AbortError"; reject(error); });
      timer = window.setTimeout(() => { controller.abort(); reject(new Error("请求超时，结果尚未确认，请重新读取核实。")); }, 15000);
    });
    try { return await Promise.race([apiFetch(requestToken, path, { ...options, signal: controller.signal }), deadline]); }
    finally { window.clearTimeout(timer); requests.current.delete(controller); }
  }
  function refreshCaches() {
    summaryPoll.current?.refresh(); if (statusPoll.current) reloadStatus();
    setRevision(value => value + 1);
  }
  async function reloadSettings() {
    if (!alive() || writePending.current || readPending.current || renderedEdit !== session.editVersion
      || settingsAuthority.current.loaded && settings !== currentSettings.current) return;
    readPending.current = true;
    configVersion.current += 1;
    setSettingsLoading(true); setSettingsError("");
    try {
      const data = await request("/api/account-insights/settings", { cache: "no-store" });
      if (!alive()) return;
      if (!adoptSettings(data, { resetDraft: true })) throw new Error("配置响应已过期，请重新读取核实。");
      setVerificationRequired(false);
    } catch (error) { if (alive()) settingsReadFailed(error); }
    finally { if (alive()) { readPending.current = false; setSettingsLoading(false); } }
  }
  async function saveSettings(value = draft, { exclusionOnly = false } = {}) {
    const policy = settingsAuthority.current;
    if (!alive() || writePending.current || readPending.current || settings !== currentSettings.current || policy.readFailed
      || policy.verificationRequired || policy.loading || !policy.loaded || !settingsLoaded
      || (exclusionOnly ? policy.uncertain : renderedEdit !== session.editVersion)) return false;
    const minutes = typeof value?.intervalMinutes === "string" ? Number(value.intervalMinutes) : value?.intervalMinutes;
    if (!Number.isInteger(minutes) || minutes < 1 || minutes > 1440) { setSettingsError("更新间隔须为 1–1440 的整数分钟。"); return false; }
    if (!completeInsightSettings({ ...value, intervalMinutes: minutes })) { setSettingsError("查询配置不完整，请核对全部设置后再保存。"); return false; }
    writePending.current = true; configVersion.current += 1;
    setSaving(true); setSettingsError("");
    try {
      const submitted = { ...normalizeInsightSettings(value), revision: value.revision };
      const data = await request("/api/account-insights/settings", { method: "PUT", body: JSON.stringify(submitted) });
      if (!alive()) return false;
      if (!adoptSettings(data, { submitted, exclusionOnly })) throw new Error("保存响应与提交的配置不一致，请重新读取核实。");
      const warning = data?.settings?.persistenceWarning || data?.persistenceWarning;
      setUncertain(Boolean(warning)); setVerificationRequired(Boolean(warning)); refreshCaches();
      return !warning;
    } catch (error) {
      if (alive()) {
        const warning = error.data?.settings?.persistenceWarning;
        const result = revisionedSettingsFailure(error);
        if (typeof warning === "string" && warning) {
          // A failed disable may still stop collection in memory. Reflect that
          // safe server state without claiming that the disk write succeeded.
          try { adoptSettings(error.data.settings); } catch { setPersistenceWarning(warning); setUncertain(true); }
        }
        setSettingsError(result === "conflict" ? "配置已被其他页面修改，请重新读取后确认更改。" : result === "unknown" ? "保存结果尚未确认，请重新读取配置核对，再明确保存。" : error.message);
        if (result === "unknown") setUncertain(true);
        if (result !== "refused") setVerificationRequired(true);
      }
      return false;
    } finally { if (alive()) { writePending.current = false; setSaving(false); } }
  }
  async function submit(ids) {
    if (!alive() || currentView.current.subjectKey !== subjectKey || currentView.current.isCurrent?.(ids) === false || actionPending.current || refreshOperation.current) return null;
    const requestedIds = insightRefreshIds(ids);
    if (!sameObservationRevisions(requestedIds, view.snapshots, cachedSnapshots.current)) return null;
    const requestedKey = JSON.stringify(requestedIds), selected = requestedKey === selectionKey;
    if (selected !== (requestedKey === currentView.current.selectionKey)) return null;
    if (selected && !sameObservationRevisions(requestedIds, view.status?.selectionAccounts || {}, statusAuthority.current.data?.selectionAccounts || {})) return null;
    const control = refreshControl(true, requestedIds);
    if (control.disabled) throw new Error(control.description);
    const conditions = subjectRefreshConditions(index, requestedIds, view.snapshots, selected ? view.status?.selectionAccounts : undefined);
    const operation = { phase: "submitting" };
    refreshOperation.current = operation; statusVersion.current += 1;
    actionPending.current = true; setActionBusy(true); setRefreshPending(true);
    try {
      const result = await request("/api/account-insights/refresh", { method: "POST", body: JSON.stringify({ ids: requestedIds, ...conditions }) });
      return alive() ? validateInsightRefreshReceipt(result, requestedIds) : null;
    } catch (error) {
      if (!alive()) return null;
      throw error;
    } finally {
      if (alive()) {
        actionPending.current = false;
        setActionBusy(false);
        if (refreshOperation.current === operation) {
          operation.phase = "checking";
          refreshCaches();
          // A pending refresh keeps the shared status effect active even if
          // the user navigates away. Do not race it with a second one-off GET.
          if (!statusPoll.current) invalidateStatus();
        }
      }
    }
  }
  async function cancel(id, snapshot) {
    if (!alive() || isCurrent?.([id], "cancel") === false || currentView.current.isCurrent?.([id], "cancel") === false || actionPending.current) return null;
    const authorizationRevision = snapshot?.flightAuthorizationRevision ?? snapshot?.authorizationRevision;
    const queryId = snapshot?.lastAttempt?.queryId;
    if (snapshot?.id !== id || !validJobId(queryId)
      || (id.startsWith("credential:") || authorizationRevision !== undefined) && !validAuthorizationRevision(id, authorizationRevision)) {
      throw new Error("当前查询回执尚未核实，请重新读取后取消。");
    }
    actionPending.current = true; setActionBusy(true);
    try {
      const result = await request(`/api/account-insights/queries/${encodeURIComponent(id)}/cancel`, { method: "POST", body: JSON.stringify({ authorizationRevision, queryId }) });
      if (!alive()) return null;
      if (typeof result?.cancelled !== "boolean") throw new Error("取消结果尚未确认，请核对最新查询状态。");
      return result;
    } catch (error) {
      if (!alive()) return null;
      throw error;
    } finally { if (alive()) { actionPending.current = false; setActionBusy(false); refreshCaches(); } }
  }
  const canAct = ids => alive() && currentView.current.subjectKey === subjectKey && currentView.current.isCurrent?.(ids) !== false;
  async function setAutomatic(id, enabled) {
    if (!canAct([id])) return false;
    const current = currentSettings.current;
    const ids = new Set(current.excludedAccountIds);
    if (enabled) ids.delete(id); else ids.add(id);
    return saveSettings({ ...current, excludedAccountIds: [...ids] }, { exclusionOnly: true });
  }
  function refreshControl(selected, requestedIds) {
    const view = currentView.current;
    const targetIds = requestedIds || view.selection;
    const authority = statusAuthority.current;
    const currentScope = current && authority.token === view.token && authority.selectionKey === view.selectionKey && authority.subjectKey === view.subjectKey;
    let known = authority.known && currentScope;
    let aggregate = selected ? authority.data?.selection : authority.data?.refresh;
    let statusLoading = !currentScope || authority.loading, statusError = currentScope ? authority.error : "";
    if (!selected && authority.data?.refreshAvailable === false) { known = false; aggregate = null; statusError = authority.data.lastError || "全量查询状态尚未核实"; }
    const selectionScope = selected && JSON.stringify(targetIds) === view.selectionKey;
    const evidence = snapshotAuthority.current;
    const summaryKnown = evidence.known && evidence.session === session && evidence.subjectKey === view.subjectKey && evidence.idsKey === idsKey;
    if (selected && !selectionScope) {
      // Row/detail actions may address a different scope from the selection.
      // Use only already-read account snapshots, never another scope's counts.
      const targets = summarizeInsightRefreshTargets(cachedSnapshots.current, targetIds);
      known = targets.known && summaryKnown;
      aggregate = targets.aggregate;
      statusLoading = !known;
      statusError = known ? "" : summaryError;
    }
    // A selection can be larger than the page. Only the scoped status knows
    // every selected grant; a visible row must also agree with its summary.
    if (selected && known) {
      const accounts = currentScope && authority.known ? authority.data?.selectionAccounts : undefined;
      for (const id of targetIds) {
        const subject = index.get(id);
        if (isCredentialSubject(subject)) {
          if (validAuthorizationRevision(id, subject.authorizationRevision)) continue;
          known = false;
          break;
        }
        const proof = accounts?.[id], snapshot = cachedSnapshots.current[id];
        if ((selectionScope || proof !== undefined) && !matchesAccountVersion(subject, proof)
          || (!selectionScope || page.has(id)) && (!summaryKnown || !matchesAccountVersion(subject, snapshot))
          || proof && snapshot && proof.authorizationRevision !== snapshot.authorizationRevision) {
          known = false;
          break;
        }
      }
    }
    return describeInsightRefreshControl({ selected, selectionCount: targetIds.length, token: view.token,
      configured: current && settingsAuthority.current.loaded,
      configurationPending: settingsAuthority.current.uncertain || settingsAuthority.current.loading || settingsAuthority.current.verificationRequired || writePending.current || readPending.current,
      online: typeof navigator === "undefined" || navigator.onLine !== false,
      statusKnown: known, statusLoading, statusError, aggregate,
      pending: refreshOperation.current?.phase, actionBusy: actionPending.current });
  }
  function canQuery(id, detail) {
    return matchesAccountVersion(index.get(id), detail)
      && detail.authorizationRevision === cachedSnapshots.current[id]?.authorizationRevision && !refreshControl(true, [id]).disabled;
  }
  const view = current ? { settings, draft, dirty, settingsLoading, settingsLoaded, settingsError, persistenceWarning, uncertain, verificationRequired, saving,
    snapshots: subjectSnapshots(index, snapshots, {requireAuthorizationMethod:true}), summaryError, status, statusError, statusLoading, actionBusy, refreshPending }
    : { settings: normalizeInsightSettings(), draft: normalizeInsightSettings(), dirty: false, settingsLoading: Boolean(token), settingsLoaded: false, settingsError: "", persistenceWarning: "", uncertain: false, verificationRequired: false, saving: false,
      snapshots: {}, summaryError: "", status: null, statusError: "", statusLoading: Boolean(token), actionBusy: false, refreshPending: false };
  return { ...view, settingsReadFailed: current && Boolean(settingsAuthority.current.readFailed), setDraft: editDraft, revision,
    canAct, canQuery,
    refreshSummary: refreshControl(false), selectedRefreshControl: refreshControl(true), reloadStatus,
    resetDraft: () => editDraft(currentSettings.current), reloadSettings, saveSettings, submit, cancel, setAutomatic };
}
