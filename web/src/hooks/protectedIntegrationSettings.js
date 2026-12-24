import { useEffect, useRef, useState } from "react";
import { assertSettingsReceipt, requestConnectionSettings, settingsFailure } from "../lib/settingsOutcome.js";

function canonical(value) {
  if (Array.isArray(value)) return value.map(canonical);
  if (value && typeof value === "object") return Object.fromEntries(Object.keys(value).sort().map(key => [key, canonical(value[key])]));
  return value;
}
const equal = (left, right) => JSON.stringify(canonical(left)) === JSON.stringify(canonical(right));

function readLegacyKeys(keys) {
  try { return keys.some(key => Boolean(window.localStorage.getItem(key)?.trim())); }
  catch { return false; }
}

export function validateProtectedSettings(value, scope) {
  assertSettingsReceipt(value);
  if (!value || value.persistenceWarning || value.version !== 1 || value.scope !== scope || !Number.isSafeInteger(value.revision) || value.revision < 0
    || (value.revision === 0) !== (value.config === null)
    || value.config !== null && (typeof value.config !== "object" || Array.isArray(value.config))
    || value.credentialPersistence !== "plaintext" || typeof value.verified !== "boolean" || typeof value.applied !== "boolean") {
    throw new Error("配置响应不完整，请重新读取。");
  }
  return value;
}

// This is a local persistence boundary, not an integration workflow. It never
// contacts a provider or applies mail/monitor configuration to the process.
export function useProtectedIntegrationSettings({ token, enabled, scope, legacyKeys }) {
  const identity = useRef(null), mounted = useRef(true);
  if (!identity.current || identity.current.token !== token || identity.current.enabled !== enabled || identity.current.scope !== scope) {
    identity.current = { token, enabled, scope, busy: false, writing: false, snapshot: null, readFailed: false, conflict: false, uncertain: false, verificationRequired: false, migrationRequired: enabled && readLegacyKeys(legacyKeys), submitted: null, adopted: null, generation: 0, editVersion: 0 };
  }
  const session = identity.current;
  const [view, setView] = useState({});
  const pending = useRef(new Set());
  const alive = () => mounted.current && identity.current === session;
  const current = view.session === session ? view : {};
  const adopted = current.adopted || session.adopted;
  // The draft can return to exactly its previous value while a request is
  // in flight. Only edits that predate the user's choice may be replaced.
  function markEdited() { if (alive()) session.editVersion++; }
  function canReplaceDraft(pristine) {
    return alive() && adopted === session.adopted && adopted?.editVersion === session.editVersion
      && (adopted.confirmed || pristine);
  }
  const publish = update => { if (alive()) {
    if (Object.prototype.hasOwnProperty.call(update, "conflict")) session.conflict = update.conflict;
    setView(old => ({ ...(old.session === session ? old : {}), session, ...update }));
  } };
  const isReady = () => alive() && (!enabled || Boolean(session.snapshot && session.snapshot === current.snapshot && !session.readFailed && !session.conflict && !session.uncertain && !session.busy));
  const path = `/api/integration-settings/${scope}`;

  async function request(suffix = "", options = {}) {
    return validateProtectedSettings(await requestConnectionSettings(token, path + suffix, options, pending.current), scope);
  }
  function accept(snapshot) {
    if (session.snapshot && (snapshot.revision < session.snapshot.revision || snapshot.revision === session.snapshot.revision && !equal(snapshot.config, session.snapshot.config))) throw new Error("配置版本已变化，请重新读取。");
    session.snapshot = snapshot; session.readFailed = false;
    publish({ loaded: true, snapshot, error: "" });
    return snapshot;
  }
  function cleanupLegacy() {
    try {
      for (const key of legacyKeys) window.localStorage.removeItem(key);
      session.migrationRequired = false;
      return "";
    } catch {
      session.migrationRequired = true;
      return "配置已保存。浏览器旧副本仍在，可在浏览器中清理本站存储。";
    }
  }
  function adoptConfirmed(snapshot, decision) {
    if (snapshot.verified !== true) throw new Error("服务端尚未确认本地存储读回，已保留浏览器原配置。");
    accept(snapshot);
    const warning = cleanupLegacy();
    session.verificationRequired = false; session.uncertain = false; session.submitted = null;
    if (decision) session.adopted = { config: snapshot.config, generation: ++session.generation, applied: snapshot.applied, confirmed: true, ...decision };
    publish({ adopted: session.adopted, conflict: false, error: "", notice: warning || "配置已保存。" });
    return snapshot;
  }
  async function reload() {
    if (!alive() || !enabled || !token || session.busy || session.verificationRequired) return null;
    const editVersion = session.editVersion;
    session.busy = true; publish({ loading: true, error: "", notice: "" });
    try {
      const data = await request();
      if (!alive()) return null;
      const previous = session.snapshot;
      accept(data);
      // Use the saved service configuration even on browsers with an older copy.
      // Explicit saves own the removal of the old copy.
      if (data.config && !session.uncertain && !session.conflict && (!previous || previous.revision !== data.revision || !session.adopted)) {
        session.adopted = { config: data.config, generation: ++session.generation, applied: data.applied, confirmed: false, explicit: false, editVersion };
        publish({ adopted: session.adopted });
      }
      return data;
    } catch (error) { session.readFailed = true; publish({ error: error.message }); return null; }
    finally { session.busy = false; publish({ loading: false }); }
  }
  const canSave = () => alive() && Boolean(enabled && token && session.snapshot && session.snapshot === current.snapshot
    && !session.busy && !session.readFailed && !session.verificationRequired);
  async function save(config) {
    if (!canSave()) return null;
    const revision = session.snapshot.revision;
    session.busy = true; session.writing = true; session.submitted = { revision: revision + 1, config, editVersion: session.editVersion }; publish({ saving: true, error: "", notice: "" });
    try {
      const data = await request("", { method: "PUT", body: JSON.stringify({ revision, config }) });
      if (!alive()) return null;
      if (data.revision !== revision + 1 || !equal(data.config, config)) throw new Error("已保存配置的版本或内容与提交不符，已保留浏览器原配置。");
      return adoptConfirmed(data);
    } catch (error) {
      if (alive()) {
        const result = settingsFailure(error);
        session.uncertain = result === "unknown";
        session.verificationRequired = result !== "refused";
        if (!session.uncertain) session.submitted = null;
        if (result === "conflict") {
          publish({ conflict: true, error: "服务端配置已变化，本次未保存。请先读取核对，再选择使用服务端版本或保存当前草稿。" });
        } else if (session.uncertain) {
          publish({ conflict: false, error: "配置保存结果待核实。请先核对保存结果，不会自动重试。" });
        } else {
          publish({ error: error.message });
        }
      }
      return null;
    } finally { session.busy = false; session.writing = false; publish({ saving: false }); }
  }
  function invalidateRevision() {
    if (!alive()) return;
    session.uncertain = false; session.verificationRequired = true;
    session.submitted = null;
    publish({ conflict: true, error: "配置已被其他操作更新，请读取最新版本后再保存。" });
  }
  async function confirmStored(adoptServer = false) {
    if (!alive() || !enabled || !token || session.busy || session.snapshot !== current.snapshot
      || !(adoptServer ? session.conflict : session.verificationRequired)) return null;
    // A readback acknowledges the original submission. Choosing the server
    // version is a separate decision made when that button was pressed.
    const editVersion = adoptServer ? session.editVersion : session.submitted?.editVersion;
    session.busy = true; session.writing = true; publish({ loading: true, error: "", notice: "" });
    try {
      const snapshot = await request();
      if (!alive()) return null;
      accept(snapshot);
      if (snapshot.config === null) {
        session.verificationRequired = false; session.uncertain = false; session.submitted = null;
        publish({ conflict: false, error: "服务端尚无此配置，浏览器原配置仍保留；核对后可明确保存。" });
        return null;
      }
      // Equal content at the old revision (or at a later revision) does not
      // prove this PUT committed. An explicit server choice remains possible.
      const expected = session.submitted;
      if (!adoptServer && (session.conflict || !expected || snapshot.revision !== expected.revision || !equal(snapshot.config, expected.config))) {
        session.verificationRequired = false; session.uncertain = false; session.submitted = null;
        publish({ conflict: true, error: "服务端当前配置与上次提交不同，或无法确认是同一次保存。已保留草稿，请选择使用服务端版本或明确保存当前草稿。" });
        return null;
      }
      const data = await request("/confirm", { method: "POST", readOnly: true, body: JSON.stringify({ revision: snapshot.revision }) });
      if (!alive()) return null;
      if (!equal(data.config, snapshot.config) || data.revision !== snapshot.revision) throw new Error("已保存配置确认与读取内容不同，浏览器原配置仍保留。");
      return adoptConfirmed(data, { explicit: adoptServer, editVersion });
    } catch (error) {
      if (alive()) {
        session.verificationRequired = true;
        if (settingsFailure(error) === "conflict") session.conflict = true;
        session.uncertain = !session.conflict;
        publish({ conflict: session.conflict, error: error.message });
      }
      return null;
    }
    finally { session.busy = false; session.writing = false; publish({ loading: false }); }
  }
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; for (const controller of pending.current) controller.abort(); }; }, []);
  useEffect(() => { if (enabled && token) void reload(); return () => { for (const controller of pending.current) controller.abort(); }; }, [session]);
  return {
    ...current, context: session, enabled: Boolean(enabled), loaded: Boolean(current.loaded), saving: Boolean(current.saving), loading: Boolean(current.loading),
    migrationRequired: session.migrationRequired, uncertain: session.uncertain, adopted, markEdited, canReplaceDraft,
    ready: isReady(), verificationRequired: session.verificationRequired, canSave: canSave(),
    isBusy: () => session.busy, isWriting: () => session.writing, isReady, save, reload, invalidateRevision, confirm: () => confirmStored(false), adoptServer: () => confirmStored(true),
  };
}
