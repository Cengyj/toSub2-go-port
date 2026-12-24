import { useEffect, useRef, useState } from "react";
import { SUB2API_UPLOAD_SETTINGS_KEY, apiFetch, isScopedSub2ApiKey, normalizeSub2ApiSettings, readSub2ApiSettings, sub2ApiKeyHelp, withMonitorSettings, writeLocalJson } from "../lib/console.js";
import { assertSettingsReceipt, connectionBaseAddress as baseAddress, requestConnectionSettings, settingsFailure } from "../lib/settingsOutcome.js";
import { SUB2_OPTIONS_TIMEOUT_MS } from "../lib/latestRead.js";
import { useLatestRead, useMonitorPolling } from "./serverState.js";
import { useProtectedIntegrationSettings } from "./protectedIntegrationSettings.js";

function validateMonitor(monitor) {
  if (!monitor || typeof monitor.enabled !== "boolean" || typeof monitor.configured !== "boolean" || typeof monitor.baseUrl !== "string"
    || monitor.groupIds !== null && (!Array.isArray(monitor.groupIds) || !monitor.groupIds.every(value => typeof value === "string" || Number.isSafeInteger(value)))
    || monitor.excludedPlanTypes !== null && (!Array.isArray(monitor.excludedPlanTypes) || !monitor.excludedPlanTypes.every(value => typeof value === "string"))
    || typeof monitor.openaiRequestTimezone !== "string") throw new Error("监控配置响应不完整，请重新核对。");
}

function validateMonitorRead(monitor) {
  validateMonitor(monitor);
  // publicMonitorState reports an unconfirmed runtime file as a disabled
  // connection with a diagnostic. This permits explicit repair, never an
  // assertion that the previous application succeeded.
  const repair = monitor.uncertain === true && !monitor.configured && typeof monitor.configurationError === "string" && monitor.configurationError.trim();
  if (repair) {
    const { uncertain, ...status } = monitor;
    assertSettingsReceipt(status);
  } else assertSettingsReceipt(monitor);
  if (monitor.persistenceWarning || monitor.configured && monitor.configurationError) throw new Error("监控配置状态不一致，请重新核对。");
}

// Match ParseGroupIDs on the submitted selection only. The runtime receipt
// must already contain the resulting distinct IDs in first-seen order.
function effectiveGroupIds(ids) {
  const groups = new Set();
  for (const id of ids) {
    if (!/^\+?\d+$/.test(id)) return null;
    const value = Number(id);
    if (!Number.isSafeInteger(value) || value <= 0) return null;
    groups.add(String(value));
  }
  return [...groups];
}

// Go drops an empty fragment. Keep the host, port and path exact, including
// case, just as we do when comparing the saved and applied connections.
function enteredAddress(value) {
  return String(value || "").trim().replace(/#$/, "");
}

function draftKey(settings, typed = false) {
  if (!settings.adminApiKey) return null;
  const target = baseAddress(enteredAddress(settings.baseUrl));
  // Only a freshly typed key can precede the first address. A stored key
  // without an address does not authorize reuse at an arbitrary destination.
  return { value: settings.adminApiKey, target: typed && !target ? null : target };
}

// Only these fields belong to the connection editor. The monitor switch
// and excluded plans can change independently during a PUT. Keep raw input
// for navigation, but compare the normalized submission for apply-only mode.
function connectionValues(value, normalized = false) {
  const fields = normalized ? normalizeSub2ApiSettings(value) : value;
  return JSON.stringify([
    normalized ? baseAddress(enteredAddress(fields.baseUrl)) : fields.baseUrl,
    normalized ? fields.adminApiKey.trim() : fields.adminApiKey,
    normalized ? effectiveGroupIds(fields.groupIds) ?? fields.groupIds : fields.groupIds,
    fields.proxyId, fields.concurrency, fields.loadFactor, fields.priority,
    fields.openaiRequestTimezone, fields.modelWhitelist, fields.codexFingerprintMode,
  ]);
}

// A protected application only selects a generation. The server reads its
// private values under the same lease that protects the local commit.
async function applyConnection(token, settings, protectedRevision) {
  const { monitorEnabled, excludedPlanTypes, ...config } = settings;
  const body = protectedRevision === undefined ? { config } : { protectedRevision };
  const monitor = await requestConnectionSettings(token, "/api/sub2api/monitor", { method: "POST", body: JSON.stringify(body) });
  assertSettingsReceipt(monitor);
  if (monitor.persistenceWarning) throw new Error("当前连接的持久化尚未确认，请重新核对。");
  if (protectedRevision !== undefined) {
    validateMonitor(monitor);
    const groups = (monitor.groupIds || []).map(String);
    const expected = effectiveGroupIds(settings.groupIds);
    if (monitor.protectedRevision !== protectedRevision || monitor.applied !== true || !monitor.configured || monitor.configurationError
      || baseAddress(monitor.baseUrl) !== baseAddress(settings.baseUrl) || monitor.openaiRequestTimezone !== settings.openaiRequestTimezone
      || !expected || groups.length !== expected.length || groups.some((id, index) => id !== expected[index])) {
      throw new Error("当前服务返回的连接与已保存配置不一致，请重新核对。");
    }
  }
  return monitor;
}

// Connection saves own their readback barrier and invalidate passive monitor
// reads before and after a write. Monitor policy is managed independently.
export function useSub2ApiSettings({ token, enabled, activePage, settingsTab, protectedStorage = false }) {
  const protection = useProtectedIntegrationSettings({ token, enabled: protectedStorage, scope: "sub2api", legacyKeys: [SUB2API_UPLOAD_SETTINGS_KEY] });
  const identity = useRef(null);
  if (!identity.current || identity.current.token !== token || identity.current.protectedStorage !== protectedStorage) identity.current = { token, protectedStorage, active: true, write: { current: false }, read: { current: false }, verify: { current: false } };
  const session = identity.current, current = () => identity.current === session && session.active;
  const [appliedCommit, setAppliedCommit] = useState(null);
  const [sub2apiSettings, setSub2apiSettings] = useState(readSub2ApiSettings);
  const [sub2apiSettingsDraft, updateSub2apiSettingsDraft] = useState(sub2apiSettings);
  const sub2apiDraft = useRef(sub2apiSettingsDraft);
  // Keep one key for this draft. Temporarily hide it during address edits
  // so returning to the same destination (including by typing) is lossless.
  const keyBinding = useRef(draftKey(sub2apiSettingsDraft));
  function replaceSub2Draft(next, binding = draftKey(next)) {
    if (!current()) return;
    keyBinding.current = binding;
    if (binding) {
      const matches = binding.target === null || binding.target === baseAddress(enteredAddress(next.baseUrl));
      const adminApiKey = matches ? binding.value : "";
      if (next.adminApiKey !== adminApiKey) next = { ...next, adminApiKey };
    }
    if (next.baseUrl !== sub2apiDraft.current.baseUrl || next.adminApiKey !== sub2apiDraft.current.adminApiKey) {
      setSub2apiGroups([]);
      setSub2apiGroupsLoaded(false);
      setSub2apiProxies([]);
      setSub2apiOptionsWarning("");
    }
    sub2apiDraft.current = next;
    updateSub2apiSettingsDraft(next);
  }
  function setSub2apiSettingsDraft(value) {
    if (!protection.markEdited()) return;
    const previous = sub2apiDraft.current;
    const next = typeof value === "function" ? value(previous) : value;
    replaceSub2Draft(next, next.adminApiKey === previous.adminApiKey ? keyBinding.current : draftKey(next, true));
  }
  const sub2apiKeyNotice = keyBinding.current && !sub2apiSettingsDraft.adminApiKey
    ? "后端地址已更改。请重新填写此地址的受限管理员 API Key 后再读取或保存。" : "";
  const previousSub2apiSettings = useRef(sub2apiSettings);
  const [sub2apiGroups, setSub2apiGroups] = useState([]);
  const [sub2apiGroupsLoaded, setSub2apiGroupsLoaded] = useState(false);
  const [sub2apiProxies, setSub2apiProxies] = useState([]);
  const [sub2apiOptionsWarning, setSub2apiOptionsWarning] = useState("");
  const [sub2apiSettingsOpen, setSub2apiSettingsOpen] = useState(false);
  const [sub2apiSettingsError, setSub2apiSettingsError] = useState("");
  const [sub2apiGroupsLoading, setSub2apiGroupsLoading] = useState(false);
  const [sub2apiSettingsSaving, setSub2apiSettingsSaving] = useState(false);
  const sub2apiSettingsWrite = session.write;
  const [sub2apiSettingsVerificationRequired, setSub2apiSettingsVerificationRequired] = useState(false);
  const applied = !protectedStorage || Boolean(protection.ready && protection.snapshot?.config && !sub2apiSettingsVerificationRequired
    && (protection.snapshot.applied || appliedCommit?.session === session && appliedCommit.snapshot === protection.snapshot));
  const applyPending = Boolean(protection.ready && protection.snapshot?.config && !applied && !sub2apiSettingsVerificationRequired && !sub2apiSettingsSaving);
  const applyOnly = applyPending && connectionValues(sub2apiSettingsDraft, true) === connectionValues(protection.snapshot.config, true);
  const savedConnection = useRef(false);
  savedConnection.current = Boolean(protection.snapshot?.config);
  const [sub2apiSettingsVerifying, setSub2apiSettingsVerifying] = useState(false);
  const sub2apiSettingsVerify = session.verify, sub2apiSettingsRead = session.read;
  function requireSub2ApiVerification(value) { sub2apiSettingsVerify.current = value; if (current()) setSub2apiSettingsVerificationRequired(value); }
  const sub2apiMonitorConfigVersion = useRef(0);
  // Completing a write or an explicit check retires the buttons that
  // preceded it, even when the protected revision itself did not change.
  const renderedVersion = sub2apiMonitorConfigVersion.current;
  const currentCommand = () => current() && protection.editorIsCurrent() && sub2apiMonitorConfigVersion.current === renderedVersion;
  // Only opening the editor needs the latest whole response. Changes
  // to the applied policy already flow through sub2apiSettings.
  const sub2apiMonitorStatus = useRef(null);
  function setSub2apiMonitorStatus(value) { sub2apiMonitorStatus.current = value; }
  function withCurrentPolicy(settings) {
    return { ...withMonitorSettings(settings, sub2apiMonitorStatus.current), openaiRequestTimezone: settings.openaiRequestTimezone };
  }
  const readSub2Options = useLatestRead(JSON.stringify([token, protection.editorVersion, sub2apiSettingsDraft.baseUrl, sub2apiSettingsDraft.adminApiKey, sub2apiSettingsOpen, activePage, settingsTab]), setSub2apiGroupsLoading, SUB2_OPTIONS_TIMEOUT_MS);
  const readMonitorSettings = useLatestRead(JSON.stringify([token, protection.editorVersion, sub2apiSettingsDraft, sub2apiSettingsOpen, activePage, settingsTab]), setSub2apiSettingsVerifying);
  const monitorConnectionError = useMonitorPolling({ token, enabled:enabled && activePage !== "monitor", version: sub2apiMonitorConfigVersion, setStatus: setSub2apiMonitorStatus, setSettings: setSub2apiSettings, savedConnection });
  useEffect(() => { session.active = true; setSub2apiSettingsSaving(false); setSub2apiSettingsVerificationRequired(false); return () => { session.active = false; }; }, [session]);
  useEffect(() => {
    if (!protection.adopted?.config) return;
    const next = withCurrentPolicy(normalizeSub2ApiSettings(protection.adopted.config));
    const previous = previousSub2apiSettings.current;
    previousSub2apiSettings.current = next;
    setSub2apiSettings(next);
    if (protection.canReplaceDraft(connectionValues(sub2apiDraft.current) === connectionValues(previous))) replaceSub2Draft(next);
    setAppliedCommit(null); setSub2apiSettingsError("");
  }, [protection.adopted]);
  useEffect(() => {
    const previous = previousSub2apiSettings.current;
    previousSub2apiSettings.current = sub2apiSettings;
    if (connectionValues(sub2apiDraft.current) === connectionValues(previous)) replaceSub2Draft(sub2apiSettings);
  }, [sub2apiSettings]);

  function openSub2ApiSettings() {
    if (!current() || !protection.changeEditor()) return;
    if (sub2apiSettingsVerify.current) { setSub2apiSettingsOpen(true); return; }
    const draft = savedConnection.current ? withCurrentPolicy(sub2apiSettings) : withMonitorSettings(sub2apiSettings, sub2apiMonitorStatus.current);
    replaceSub2Draft(draft);
    setSub2apiSettingsError("");
    setSub2apiSettingsOpen(true);
  }
  function closeSub2ApiSettings() {
    if (sub2apiSettingsOpen && protection.changeEditor()) setSub2apiSettingsOpen(false);
  }

  async function loadSub2ApiOptions() {
    if (!current() || !protection.editIsCurrent()) return;
    setSub2apiSettingsError("");
    setSub2apiOptionsWarning("");
    const config = draftConnection();
    if (!config) return;
    try {
      const data = await readSub2Options((signal) => apiFetch(token, "/api/sub2api/options", {
        signal,
        readOnly: true,
        method: "POST",
        body: JSON.stringify({ config }),
      }));
      if (!protection.editorIsCurrent()) return;
      setSub2apiGroups(Array.isArray(data.groups) ? data.groups : []);
      setSub2apiGroupsLoaded(Array.isArray(data.groups) && !data.groupWarning);
      setSub2apiProxies(Array.isArray(data.proxies) ? data.proxies : []);
      setSub2apiOptionsWarning([data.groupWarning, data.proxyWarning].filter(Boolean).join(" "));
    } catch (requestError) {
      if (requestError.name === "AbortError" || !protection.editorIsCurrent()) return;
      setSub2apiGroups([]);
      setSub2apiGroupsLoaded(false);
      setSub2apiProxies([]);
      setSub2apiSettingsError(requestError.message);
    }
  }

  function reportApplyFailure(error, snapshot = protection.snapshot) {
    if (!current() || protection.enabled && !protection.currentSnapshot(snapshot)) return;
    setAppliedCommit(null);
    const failure = settingsFailure(error);
    // Holding or parsing the saved document can fail before any runtime
    // update. The protected store owns that version's recovery.
    const code = error.data?.code;
    const refusedStorage = failure === "refused" && (code === "SETTINGS_INVALID" && error.status === 400
      || code === "SETTINGS_UNAVAILABLE" && error.status === 503);
    if (protection.enabled && (code === "SETTINGS_UNCERTAIN" || refusedStorage)) {
      protection.rejectStoredApplication(snapshot, code);
      setSub2apiSettingsError("");
      return;
    }
    if (protection.enabled && failure === "conflict") protection.invalidateRevision(snapshot);
    if (failure === "unknown") requireSub2ApiVerification(true);
    const stored = protection.enabled ? "已保存配置仍保留。" : "";
    setSub2apiSettingsError(stored + (failure === "unknown"
      ? "当前服务应用结果未确认，请先核对保存结果，不会自动重试。"
      : "当前服务未应用本次更改。" + error.message));
  }

  function draftConnection() {
    if (sub2apiDraft.current !== sub2apiSettingsDraft) return;
    // Check the original authority before use. A browser URL parser can
    // turn a missing authority into a different target or lose an empty user.
    const baseUrl = enteredAddress(sub2apiSettingsDraft.baseUrl);
    const adminApiKey = String(sub2apiSettingsDraft.adminApiKey || "").trim();
    const authority = /^https?:\/\/([^/]+)/i.exec(baseUrl)?.[1] || "";
    // IPv6 zone identifiers permit escapes that an ordinary host cannot use.
    const hostPort = authority.startsWith("[")
      ? /^\[[^:\[\]]*:[^\[\]]*\](?::\d*)?$/.test(authority)
      : /^[^:\[]*(?::\d*)?$/.test(authority) && !/%(?!25|[89a-f])/i.test(authority);
    if (!authority || /[ @\\]/.test(authority) || !hostPort
      || /[\x00-\x1f\x7f?#]|%(?![\da-f]{2})/i.test(baseUrl)) {
      setSub2apiSettingsError("请输入有效的 HTTP 或 HTTPS 后端地址，不能包含用户信息、查询参数或片段。");
      return;
    }
    const binding = keyBinding.current;
    if (binding && binding.target !== null && binding.target !== baseAddress(baseUrl)) return;
    if (!binding || !isScopedSub2ApiKey(adminApiKey)) {
      setSub2apiSettingsError(sub2ApiKeyHelp);
      return;
    }
    // When the key came first, bind on the first explicit use, before any
    // request. Neither a failed read nor a late save may change that choice.
    if (binding.target === null) binding.target = baseAddress(baseUrl);
    return { baseUrl: baseUrl.replace(/\/+$/, ""), adminApiKey };
  }

  async function saveSub2ApiSettings(event) {
    event.preventDefault();
    if (!currentCommand() || !protection.editIsCurrent() || applyOnly || sub2apiSettingsWrite.current || sub2apiSettingsRead.current || sub2apiSettingsVerify.current || protection.enabled && !protection.canSave) return;
    const connection = draftConnection();
    if (!connection) return;
    const nextSettings = {
      ...readSub2ApiSettings(sub2apiSettingsDraft),
      ...connection,
    };
    // apiKey was the older name for this credential. It must not survive
    // a replacement as an extension or reach the key-free browser copy.
    delete nextSettings.apiKey;
    sub2apiSettingsWrite.current = true;
    setSub2apiSettingsSaving(true);
    sub2apiMonitorConfigVersion.current += 1;
    let stored;
    try {
      if (protection.enabled) {
        stored = await protection.save(nextSettings);
        if (!stored || !current()) return;
        const saved = withCurrentPolicy(nextSettings);
        previousSub2apiSettings.current = saved;
        setSub2apiSettings(saved); setAppliedCommit(null);
        if (protection.editIsCurrent()) replaceSub2Draft(saved);
        // The protected PUT has already verified this exact revision and
        // content. The server also compares every effective option with
        // its durable runtime connection before reporting applied=true.
        if (stored.applied) { setSub2apiSettingsError(""); return; }
      }
      const monitor = await applyConnection(token, nextSettings, stored?.revision);
      if (!current() || protection.enabled && !protection.currentSnapshot(stored)) return;
      requireSub2ApiVerification(false);
      setAppliedCommit({ session, snapshot: stored });
      const savedSettings = withMonitorSettings(nextSettings, monitor);
      const persisted = protection.enabled || writeLocalJson(SUB2API_UPLOAD_SETTINGS_KEY, { ...savedSettings, adminApiKey: "" });
      const draftUnchanged = protection.editIsCurrent();
      // This explicit save settles its draft below. Do not let passive sync
      // mistake a later edit back to the previous settings for a pristine draft.
      previousSub2apiSettings.current = savedSettings;
      setSub2apiSettings(savedSettings);
      if (draftUnchanged) replaceSub2Draft(savedSettings);
      setSub2apiMonitorStatus(monitor);
      if (!persisted) {
        setSub2apiSettingsError("号池配置已在本地服务生效，但浏览器未能保存上传偏好。请检查站点存储权限并重新保存。");
        return;
      }
      if (!protection.enabled && draftUnchanged) closeSub2ApiSettings();
      setSub2apiSettingsError("");
    } catch (requestError) {
      reportApplyFailure(requestError, stored);
    } finally {
      sub2apiSettingsWrite.current = false;
      if (current()) { sub2apiMonitorConfigVersion.current += 1; setSub2apiSettingsSaving(false); }
    }
  }

  async function verifySub2ApiSettings() {
    if (!currentCommand() || !sub2apiSettingsVerify.current || sub2apiSettingsWrite.current || sub2apiSettingsRead.current) return;
    sub2apiSettingsRead.current = true;
    sub2apiMonitorConfigVersion.current += 1;
    try {
      const monitor = await readMonitorSettings(signal => apiFetch(token, "/api/sub2api/monitor", { signal, cache: "no-store" }));
      if (!current()) return;
      validateMonitorRead(monitor);
      setSub2apiMonitorStatus(monitor);
      if (!protection.enabled) {
        const sameBackend = baseAddress(enteredAddress(sub2apiSettingsDraft.baseUrl)) === baseAddress(monitor.baseUrl);
        replaceSub2Draft({ ...withMonitorSettings(sub2apiSettingsDraft, monitor), baseUrl: monitor.baseUrl,
          groupIds: (monitor.groupIds || []).map(String), adminApiKey: sameBackend ? sub2apiSettingsDraft.adminApiKey : "" });
      }
      requireSub2ApiVerification(false);
      setSub2apiSettingsError(protection.enabled ? "已读取当前监控配置，持久化仍未确认。已保留草稿，请核对后选择应用已保存配置或明确保存。"
        : "已读取当前监控配置，持久化仍未确认。请核对配置与管理员 Key 后明确保存。");
    } catch (requestError) {
      if (current() && requestError.name !== "AbortError") setSub2apiSettingsError(requestError.message);
    } finally {
      if (current()) sub2apiMonitorConfigVersion.current += 1;
      sub2apiSettingsRead.current = false;
    }
  }

  async function applySaved() {
    if (!currentCommand() || !applyPending || sub2apiSettingsWrite.current || sub2apiSettingsRead.current || sub2apiSettingsVerify.current || !protection.isReady()) return;
    sub2apiSettingsWrite.current = true; setSub2apiSettingsSaving(true); sub2apiMonitorConfigVersion.current += 1;
    try {
      const next = normalizeSub2ApiSettings(protection.snapshot.config);
      if (!isScopedSub2ApiKey(next.adminApiKey)) { setSub2apiSettingsError(sub2ApiKeyHelp); return; }
      const protectedRevision = protection.snapshot.revision;
      const monitor = await applyConnection(token, next, protectedRevision);
      if (!current() || !protection.currentSnapshot(protection.snapshot)) return;
      const saved = withMonitorSettings(next, monitor);
      previousSub2apiSettings.current = saved; setSub2apiSettings(saved); setSub2apiMonitorStatus(monitor); setAppliedCommit({ session, snapshot: protection.snapshot }); setSub2apiSettingsError("");
    } catch (error) {
      reportApplyFailure(error);
    } finally { sub2apiSettingsWrite.current = false; if (current()) { sub2apiMonitorConfigVersion.current += 1; setSub2apiSettingsSaving(false); } }
  }

  function setSub2ApiGroupChecked(groupId, checked) {
    setSub2apiSettingsDraft((current) => {
      const selected = new Set(current.groupIds);
      if (checked) selected.add(String(groupId));
      else selected.delete(String(groupId));
      return { ...current, groupIds: [...selected] };
    });
  }

  function clear() {
    if (!protection.changeEditor()) return;
    const next = normalizeSub2ApiSettings({});
    setSub2apiSettings(next); replaceSub2Draft(next); setSub2apiSettingsOpen(false); setSub2apiSettingsError(""); setSub2apiGroups([]); setSub2apiProxies([]);
    setSub2apiGroupsLoaded(false);
  }
  const draftValues = connectionValues(sub2apiSettingsDraft);
  return {
    settings: sub2apiSettings, isOpen: sub2apiSettingsOpen, open: openSub2ApiSettings, close: closeSub2ApiSettings, clear,
    // Passive reads update saved settings before the draft synchronization
    // effect runs. A draft matching that prior baseline is still pristine.
    dirty: draftValues !== connectionValues(sub2apiSettings) && draftValues !== connectionValues(previousSub2apiSettings.current),
    saving: sub2apiSettingsSaving || protection.saving, isSaving: () => sub2apiSettingsWrite.current || protection.isWriting(), protection, applied, applyPending,
    ready: protection.ready && !sub2apiSettingsVerificationRequired, verificationRequired: sub2apiSettingsVerificationRequired, monitorConnectionError,
    editor: { saveSub2ApiSettings, sub2apiSettingsDraft, setSub2apiSettingsDraft, sub2apiGroups, sub2apiGroupsLoaded, setSub2ApiGroupChecked, sub2apiProxies, sub2apiSettingsError, sub2apiKeyNotice, sub2apiOptionsWarning, loadSub2ApiOptions, sub2apiGroupsLoading, token, sub2apiSettingsSaving, sub2apiSettingsVerificationRequired, sub2apiSettingsVerifying, verifySub2ApiSettings, protection, applied, applyOnly, applySaved },
  };
}
