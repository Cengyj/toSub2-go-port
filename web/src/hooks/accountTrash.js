import { useEffect, useMemo, useRef, useState } from "react";
import { parseNonzeroRFC3339 } from "../lib/accountExpiration.js";
import { apiFetch } from "../lib/console.js";
import { createPollingTask } from "../lib/polling.js";
import { assertSettingsReceipt, revisionedSettingsFailure } from "../lib/settingsOutcome.js";

export function validateTrashSettings(data) {
  assertSettingsReceipt(data);
  const value = data?.settings || data;
  if (!value || value.schemaVersion !== 1 || !Number.isSafeInteger(value.revision) || value.revision < 1
    || !Number.isInteger(value.retentionDays) || value.retentionDays < 0 || value.retentionDays > 3650) throw new Error("回收站配置响应不完整，请重新读取核实。");
  const persistenceWarning = value.persistenceWarning || data.persistenceWarning || "";
  return { schemaVersion: 1, revision: value.revision, retentionDays: value.retentionDays, persistenceWarning };
}
export function validateTrashList(data) {
  const object = value => value && typeof value === "object" && !Array.isArray(value);
  const jobIds = new Set();
  function invalidJob(job) {
    if (!object(job) || typeof job.id !== "string" || !job.id.trim() || jobIds.has(job.id)) return true;
    jobIds.add(job.id);
    return false;
  }
  if (!object(data) || !object(data.settings) || !Array.isArray(data.entries) || !object(data.status) || typeof data.status.running !== "boolean"
    || data.entries.some(entry => !object(entry) || typeof entry.id !== "string" || !entry.id || typeof entry.email !== "string"
      || !["trashed", "purging"].includes(entry.state) || typeof entry.deletedAt !== "string" || !Number.isFinite(Date.parse(entry.deletedAt))
      || !Number.isSafeInteger(entry.recordCount) || entry.recordCount < 1 || typeof entry.canRestore !== "boolean"
      || !Array.isArray(entry.jobs) || entry.jobs.length !== entry.recordCount || entry.jobs.some(invalidJob))
    || new Set(data.entries.map(entry => entry.id)).size !== data.entries.length) throw new Error("回收站列表响应不完整，保留上次读取内容。");
  return { entries: data.entries, status: data.status, settings: validateTrashSettings(data) };
}

// List and policy reads can finish in either order. Keep the server's dates
// for a matching policy. Otherwise project the latest confirmed duration from
// the original instant for display only. Go adds exactly 24 hours per day.
function trashDeadlines(list, days) {
  if (!list) return [];
  if (days === list.settings.retentionDays) return list.entries;
  return list.entries.map(entry => {
    const deleted = days && parseNonzeroRFC3339(entry.deletedAt);
    let expiresAt;
    if (deleted) {
      const deadline = new Date(deleted.getTime() + days * 86400000);
      // Adding whole days cannot change the original fractional seconds.
      const fraction = entry.deletedAt.match(/\.\d+/)?.[0] || "";
      if (deadline.getUTCFullYear() <= 9999) expiresAt = deadline.toISOString().slice(0, 19) + fraction + "Z";
    }
    return { ...entry, expiresAt };
  });
}

// Counts refer to email groups. Affected IDs refer to every historical job
// in those groups, so their number can exceed both the count and selection.
function confirmedTrashIds(action, count, affectedIds, completed, selected, entries) {
  if (!Number.isSafeInteger(count) || count < 0 || count > selected.length || completed && !count
    || !Array.isArray(affectedIds) || count > affectedIds.length || affectedIds.some(id => typeof id !== "string" || !id.trim())) return null;
  const remaining = new Set(affectedIds);
  if (remaining.size !== affectedIds.length) return null;
  if (!count) return remaining.size ? null : [];
  if (action === "move") {
    // A selected job brings its whole email history with it. Only remove
    // selected rows immediately. Directory readback reconciles the rest.
    const matched = selected.filter(id => remaining.has(id));
    // Each confirmed directory row represents exactly one email group.
    return matched.length === count && (!completed || count === selected.length) ? matched : null;
  }
  if (completed && count !== selected.length) return null;
  const pending = new Set(selected);
  // The service preserves the request order and stops at the first failed
  // purge. Its history IDs are sorted separately, so match the first count
  // groups as a set, regardless of their position in the displayed list.
  const committed = new Set(selected.slice(0, count));
  let groups = 0;
  for (const group of entries) {
    if (!pending.delete(group.id) || !committed.has(group.id)) continue;
    if (!group.jobs.every(job => remaining.delete(job.id))) return null;
    groups++;
  }
  return !pending.size && groups === count && !remaining.size ? affectedIds : null;
}

export function describeTrashReceipt(action, data, error, selected = [], entries = []) {
  const key = { move: "moved", restore: "restored", purge: "purged" }[action];
  const label = { move: "移入回收站", restore: "恢复", purge: "彻底删除" }[action];
  const completed = data?.outcome === "completed";
  // Only purge commits one group at a time. A non-final receipt can
  // acknowledge earlier purges only if at least one group is unresolved.
  const unfinishedPurge = action === "purge" && (data?.outcome === "partial" || data?.outcome === "unknown")
    && data.purged < selected.length;
  const pending = unfinishedPurge && data.purgePending === true;
  // Maintenance and a timeout waiting for the gate carry no group counts.
  // Neither can acknowledge a write or any affected history.
  const stopped = data?.outcome === "not_accepted" || data?.outcome === "failed";
  const valid = data && (stopped || completed || data.outcome === "partial" || data.outcome === "unknown")
    && (data.outcome !== "partial" || unfinishedPurge && (data.purged > 0 || pending))
    && (!stopped || (data[key] === undefined || data[key] === 0)
      && (data.affectedIds === undefined || Array.isArray(data.affectedIds) && !data.affectedIds.length))
    && ["moved", "restored", "purged", "deleted"].every(field => field === key || data[field] === undefined)
    && (data.ok === undefined || data.ok === completed)
    && (data.purgePending === undefined || data.purgePending === false || pending)
    && (!completed || !error && (data.error === undefined || data.error === ""))
    && (data.uncertain === undefined || typeof data.uncertain === "boolean");
  const ids = valid && (stopped ? [] : confirmedTrashIds(action, data[key], data.affectedIds, completed, selected, entries));
  const outcome = ids && data.uncertain !== true ? data.outcome : "unknown";
  const refused = outcome === "not_accepted";
  // Move/restore replace all groups together. If that write is uncertain
  // the visible count and IDs are provisional until the lists are re-read.
  // Purge counts only groups whose final removal already committed.
  const confirmed = outcome === "completed" || unfinishedPurge && (outcome === "partial" || data.outcome === "unknown");
  const count = ids && confirmed ? data[key] : 0;
  const detail = typeof data?.error === "string" ? data.error : error?.message || "";
  const message = outcome === "completed" ? "已" + label + " " + count + " 个账号。"
    : (count ? "已确认" + label + " " + count + " 个账号。其余" : "本次") + (outcome === "unknown" ? "操作结果尚未确认" : outcome === "partial" ? "操作未全部完成" : refused ? "操作未受理" : "操作未完成") + "，请核对当前列表，勿重复提交。" + (detail ? " " + detail : "");
  const purgePending = Boolean(ids && pending);
  const reminder = purgePending && !detail.includes("不可恢复") ? " 请核对回收站状态。已开始永久清理的记录不可恢复。" : "";
  return { action, outcome, count, affectedIds: count ? ids : [], purgePending, message: message + reminder, tone: outcome === "completed" ? "success" : "warning" };
}

export function useAccountTrash({ token, enabled = false, active = false, onMutationStart, onMutation }) {
  const identity = useRef({ token, enabled });
  if (identity.current.token !== token || identity.current.enabled !== enabled) identity.current = { token, enabled };
  const session = identity.current, published = useRef(session), currentSession = published.current === session;
  const [list, setList] = useState(null);
  const status = list?.status ?? null;
  const [loaded, setLoaded] = useState(false), [loading, setLoading] = useState(false), [error, setError] = useState("");
  const [notice, setNotice] = useState(null), [actionBusy, setActionBusy] = useState("");
  const [verificationRequired, setVerificationRequired] = useState(false);
  const [settings, setSettings] = useState(null), [retentionDraft, publishDraft] = useState("0");
  const entries = useMemo(() => trashDeadlines(list, settings?.retentionDays), [list, settings?.retentionDays]);
  const [settingsLoading, setSettingsLoading] = useState(false), [settingsError, setSettingsError] = useState("");
  const [settingsReadFailed, setSettingsReadFailed] = useState(false);
  const [saving, setSaving] = useState(false), [uncertain, setUncertain] = useState(false);
  const persistenceUnconfirmed = Boolean(settings?.persistenceWarning);
  const authority = useRef(null), draftRef = useRef(retentionDraft), mounted = useRef(true), calls = useRef(new Set()), listPoll = useRef(null);
  const mutation = useRef(false), settingsWrite = useRef(false), settingsRead = useRef(false), verify = useRef(false);
  const settingsUncertain = useRef(false), readFailed = useRef(false);
  const edit = useRef(0), renderedEdit = edit.current;
  const listVersion = useRef(0), settingsVersion = useRef(0), latest = useRef(null);
  draftRef.current = retentionDraft;
  latest.current = { token, enabled, onMutationStart, onMutation };
  const dirty = Boolean(settings) && String(settings.retentionDays) !== retentionDraft;
  // Object identity also rejects responses after token A → B → A or a feature
  // disable/re-enable cycle. Token string equality alone cannot isolate them.
  const alive = () => mounted.current && identity.current === session && session.enabled;
  function setRetentionDraft(value) {
    if (!alive() || published.current !== session || value === draftRef.current) return;
    edit.current += 1;
    draftRef.current = value;
    publishDraft(value);
  }
  const requireVerification = value => { verify.current = value; setVerificationRequired(value); };
  const requireSettingsVerification = value => { settingsUncertain.current = value; setUncertain(value); };
  function policyReadError(message) {
    readFailed.current = Boolean(message);
    setSettingsReadFailed(readFailed.current);
    setSettingsError(message);
  }
  async function request(path, options = {}) {
    const controller = new AbortController();
    let timer;
    let cancel;
    const timeout = new Promise((_, reject) => {
      cancel = () => { controller.abort(); const failure = new Error("请求已取消"); failure.name = "AbortError"; reject(failure); };
      timer = window.setTimeout(() => { controller.abort(); const failure = new Error("请求超时，请重新读取核实结果。"); failure.outcome = "unknown"; reject(failure); }, 40000);
    });
    calls.current.add(cancel);
    try { return await Promise.race([apiFetch(token, path, { ...options, signal: controller.signal }), timeout]); }
    finally { window.clearTimeout(timer); calls.current.delete(cancel); }
  }
  function adoptSettings(data, reset) {
    const next = validateTrashSettings(data), previous = authority.current;
    if (previous && next.revision < previous.revision) return false;
    if (previous && next.revision === previous.revision && next.retentionDays !== previous.retentionDays) {
      policyReadError("同一版本的保留天数不一致，请重新读取配置核实。");
      return false;
    }
    authority.current = next; setSettings(next);
    // Passive reads refresh a pristine draft. A save response can only
    // replace its submitted draft, even if the user typed the old value.
    if (reset ?? (!previous || draftRef.current === String(previous.retentionDays))) { draftRef.current = String(next.retentionDays); publishDraft(draftRef.current); }
    return true;
  }
  function adoptList(data) {
    const next = validateTrashList(data);
    if (!settingsWrite.current) adoptSettings(next.settings, settingsUncertain.current ? false : undefined);
    setList(next); setLoaded(true); setLoading(false); setError(""); requireVerification(false);
  }
  async function reloadList() {
    if (!alive() || published.current !== session || !token || mutation.current) return;
    listVersion.current += 1;
    if (listPoll.current) { listPoll.current.refresh(); return; }
    const version = listVersion.current;
    setLoading(true);
    try { const data = await request("/api/account-trash", { cache: "no-store" }); if (alive() && version === listVersion.current) adoptList(data); }
    catch (failure) { if (alive() && version === listVersion.current) { setLoading(false); setError(failure.message); } }
  }
  async function reloadSettings() {
    if (!alive() || published.current !== session || !token || settingsRead.current || settingsWrite.current) return;
    settingsRead.current = true;
    const version = ++settingsVersion.current, startedEdit = edit.current;
    setSettingsLoading(true); setSettingsError("");
    try {
      const data = await request("/api/account-trash/settings", { cache: "no-store" });
      if (alive() && version === settingsVersion.current) {
        if (!adoptSettings(data, edit.current === startedEdit)) throw new Error("配置响应已过期或与当前版本不一致，请重新读取。");
        policyReadError("");
        requireSettingsVerification(false);
      }
    } catch (failure) { if (alive() && version === settingsVersion.current) policyReadError(failure.message || "读取保留策略失败，请重新读取。"); }
    finally { if (alive()) { settingsRead.current = false; setSettingsLoading(false); } }
  }
  async function saveSettings(expected = {}) {
    if (!alive() || published.current !== session || !token || !authority.current || settingsWrite.current || settingsRead.current || readFailed.current || settingsUncertain.current || mutation.current || verify.current) return false;
    if (expected.revision !== undefined && (expected.revision !== authority.current.revision || expected.draft !== draftRef.current || renderedEdit !== edit.current)) { setSettingsError("配置或草稿已变化，请核对后重新保存。"); return false; }
    const submitted = draftRef.current, submittedEdit = edit.current, days = Number(submitted), previous = authority.current;
    if (!/^[0-9]+$/.test(draftRef.current) || !Number.isInteger(days) || days < 0 || days > 3650) { setSettingsError("保留天数须为 0–3650 的整数；0 表示关闭自动清理。"); return false; }
    settingsWrite.current = true; settingsVersion.current += 1; listVersion.current += 1;
    setSaving(true); setSettingsError("");
    try {
      const data = await request("/api/account-trash/settings", { method: "PUT", body: JSON.stringify({ schemaVersion: 1, revision: previous.revision, retentionDays: days }) });
      if (!alive()) return false;
      // An unchanged, confirmed policy is a no-op. A re-confirmation after
      // a durability warning always writes a new generation.
      const expectedRevision = previous.revision + (days === previous.retentionDays && !previous.persistenceWarning ? 0 : 1);
      const saved = validateTrashSettings(data);
      if (saved.revision !== expectedRevision || saved.retentionDays !== days
        || !adoptSettings(saved, !saved.persistenceWarning && submittedEdit === edit.current)) throw new Error("保存响应与提交的保留策略不一致，请重新读取核实。");
      if (saved.persistenceWarning) { requireSettingsVerification(true); return false; }
      requireSettingsVerification(false); return true;
    } catch (failure) {
      if (alive()) {
        const result = revisionedSettingsFailure(failure);
        // A lost response can follow a successful repair. Only the current
        // response or a fresh read can establish that cleanup remains paused.
        if (result !== "refused" && previous.persistenceWarning) setSettings({ ...previous, persistenceWarning: "" });
        if (failure.data?.settings) {
          const { settings, persistenceWarning } = failure.data;
          try { adoptSettings({ settings, persistenceWarning }, false); } catch { /* Retain the previously validated policy. */ }
        }
        requireSettingsVerification(result !== "refused");
        setSettingsError(result === "conflict" ? "配置已被其他页面修改，请重新读取后确认更改。" : result === "unknown" ? "保存结果尚未确认，请重新读取配置核实，再明确保存。" : failure.message);
      }
      return false;
    } finally { if (alive()) { settingsWrite.current = false; setSaving(false); void reloadList(); } }
  }
  async function mutate(action, ids, accounts) {
    if (!alive() || published.current !== session || !token || mutation.current || settingsWrite.current || verify.current || !["move", "restore", "purge"].includes(action)) return null;
    if (!Array.isArray(ids) || !ids.length) return null;
    const selected = [...new Set(ids)];
    if (selected.some(id => typeof id !== "string" || !id.trim())) return null;
    if (action === "move") {
      const remaining = new Set(selected);
      if (ids.length !== selected.length || !Array.isArray(accounts) || accounts.length !== selected.length ||
        accounts.some(row => !remaining.delete(row?.id) || typeof row.email !== "string" || !row.email.trim() ||
          typeof row.createdAt !== "string" || !Number.isFinite(Date.parse(row.createdAt))) || remaining.size) {
        setError("账号身份不完整，请刷新列表后再确认移入回收站。");
        return null;
      }
    }
    mutation.current = true; listVersion.current += 1; setActionBusy(action); setNotice(null); setError("");
    latest.current.onMutationStart?.();
    let receipt;
    try {
      const data = await request("/api/account-trash/" + action, { method: "POST", body: JSON.stringify({ ids: selected, ...(action === "move" ? { accounts } : {}), ...(action === "purge" ? { confirmPermanent: true } : {}) }) });
      receipt = describeTrashReceipt(action, data, null, selected, entries);
    } catch (failure) { receipt = describeTrashReceipt(action, failure.data, failure, selected, entries); }
    finally {
      if (alive()) {
        mutation.current = false;
        setActionBusy(""); requireVerification(true); setNotice(receipt);
        latest.current.onMutation?.(receipt); void reloadList();
      }
    }
    return receipt;
  }
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; for (const cancel of calls.current) cancel(); }; }, []);
  useEffect(() => {
    if (published.current !== session) {
      published.current = session;
      authority.current = null; draftRef.current = "0";
      mutation.current = false; settingsWrite.current = false; settingsRead.current = false; verify.current = false;
      listVersion.current += 1; settingsVersion.current += 1;
      setList(null); setLoaded(false); setLoading(false); setError("");
      setNotice(null); setActionBusy(""); setVerificationRequired(false);
      setSettings(null); publishDraft("0"); setSettingsLoading(false); policyReadError("");
      setSaving(false); requireSettingsVerification(false);
    }
    if (token && enabled) void reloadSettings();
    return () => { for (const cancel of calls.current) cancel(); };
  }, [session]);
  useEffect(() => {
    if (!token || !enabled || !active) return;
    listVersion.current += 1;
    let requestVersion = listVersion.current;
    const polling = createPollingTask({
      intervalMs: 5000,
      request: async signal => { requestVersion = listVersion.current; return { version: requestVersion, data: await apiFetch(token, "/api/account-trash", { signal, cache: "no-store" }) }; },
      onStart: () => { if (alive()) setLoading(true); },
      onData: ({ version, data }) => { if (alive() && version === listVersion.current && !mutation.current) adoptList(data); },
      onError: failure => { if (alive() && requestVersion === listVersion.current) { setLoading(false); setError(failure.message); } },
    });
    listPoll.current = polling;
    return () => { polling.stop(); if (listPoll.current === polling) listPoll.current = null; };
  }, [token, enabled, active]);
  const view = currentSession ? { entries, status, loaded, loading, error, notice, actionBusy, verificationRequired, settings, retentionDraft, settingsLoading, settingsError, settingsReadFailed, saving, uncertain, persistenceUnconfirmed, dirty }
    : { entries: [], status: null, loaded: false, loading: false, error: "", notice: null, actionBusy: "", verificationRequired: false, settings: null, retentionDraft: "0", settingsLoading: false, settingsError: "", settingsReadFailed: false, saving: false, uncertain: false, persistenceUnconfirmed: false, dirty: false };
  return { ...view, setRetentionDraft,
    reloadList, reloadSettings, saveSettings, mutate, clearNotice: () => setNotice(null), resetDraft: () => { setRetentionDraft(String(authority.current?.retentionDays ?? 0)); if (!readFailed.current) setSettingsError(""); } };
}
