import { useEffect, useRef, useState } from "react";
import { assertSettingsReceipt, connectionBaseAddress, requestConnectionSettings, settingsFailure } from "../lib/settingsOutcome.js";
import { ACCOUNT_PLAN_OPTIONS, normalizeExcludedPlanTypes } from "../lib/console.js";

const validMinutes = (value, minimum = 1) => Number.isInteger(value) && value >= minimum && value <= 1440;
const validPlans = value => Array.isArray(value) && value.every(plan => ACCOUNT_PLAN_OPTIONS.some(option => option.value === plan));

// The server accepts this management-root suffix as a shorthand. Compare
// against its already normalized address, without changing port or path case.
function cpaDestination(value) {
  return connectionBaseAddress(value).replace(/\/v0\/management$/, "").replace(/\/+$/, "");
}

export function validateCPASettings(data) {
  const priority = data?.priority === undefined ? 0 : data.priority, weight = data?.weight === undefined ? 1 : data.weight;
  const monitorEnabled = data?.monitorEnabled === undefined ? false : data.monitorEnabled;
  const excludedPlanTypes = data?.excludedPlanTypes === undefined ? [] : data.excludedPlanTypes;
  const intervalMinutes = data?.intervalMinutes === undefined ? 5 : data.intervalMinutes, cooldownMinutes = data?.cooldownMinutes === undefined ? 5 : data.cooldownMinutes;
  if (!data || typeof data.baseUrl !== "string" || typeof data.configured !== "boolean" || typeof data.hasApiKey !== "boolean"
    || data.configured && !data.hasApiKey || data.hasApiKey && !data.baseUrl.trim()
    || !data.configured && data.hasApiKey && !(typeof data.error === "string" && data.error.trim())
    || !Number.isInteger(priority) || priority < -2147483648 || priority > 2147483647
    || !Number.isInteger(weight) || weight < 0 || weight > 1000000
    || typeof monitorEnabled !== "boolean" || !validPlans(excludedPlanTypes) || !validMinutes(intervalMinutes) || !validMinutes(cooldownMinutes, 0)
    || !["plaintext", "memory_only"].includes(data.credentialPersistence) || !Number.isSafeInteger(data.revision) || data.revision < 0) throw new Error("CPA 配置响应不完整，请重新读取核实。");
  // Copy only public fields: a server regression must never put a returned key
  // into browser state, a form, or browser storage.
  return { baseUrl: data.baseUrl, priority, weight, monitorEnabled, excludedPlanTypes: normalizeExcludedPlanTypes(excludedPlanTypes), intervalMinutes, cooldownMinutes, configured: data.configured, hasApiKey: data.hasApiKey, credentialPersistence: data.credentialPersistence, revision: data.revision, error: typeof data.error === "string" ? data.error : "" };
}

function settingsDraft(settings) {
  return { baseUrl: settings?.baseUrl || "", adminApiKey: "", priority: String(settings?.priority ?? 0), weight: String(settings?.weight ?? 1) };
}

export function useCPASettings({ token, enabled }) {
  const identity = useRef(null), mounted = useRef(true);
  if (!identity.current || identity.current.token !== token || identity.current.enabled !== enabled) identity.current = { token, enabled, settings: null, draft: settingsDraft(), busy: false, uncertain: false, conflict: false, readFailed: false };
  const session = identity.current;
  const [view, setView] = useState({});
  const current = view.session === session ? view : {};
  const alive = () => mounted.current && identity.current === session;
  // Every edit creates a new draft, including a round trip to the original
  // values. A read may retain the draft while changing the reviewed server
  // version. Save and discard must still own both.
  const ownsDraft = () => alive() && !session.busy && current.settings === session.settings && current.draft === session.draft;
  function publish(values) { if (alive()) setView(previous => ({ ...(previous.session === session ? previous : {}), session, ...values })); }
  const request = options => requestConnectionSettings(token, "/api/cpa/settings", options);
  function adopt(data, submitted) {
    const settings = validateCPASettings(data);
    // A public GET can describe a disconnected destination needing repair.
    // Only that diagnostic is allowed alongside a valid read, never a
    // contradictory success or a failed/uncertain response envelope.
    const diagnostic = !submitted && !settings.configured && typeof data.error === "string";
    assertSettingsReceipt(diagnostic ? { ...data, error: "" } : data);
    const previous = session.settings;
    if (data.persistenceWarning || previous && (settings.revision < previous.revision
      || settings.revision === previous.revision && (settings.baseUrl !== previous.baseUrl || settings.priority !== previous.priority || settings.weight !== previous.weight))) {
      throw new Error("CPA 配置版本或内容无法核实，请重新读取。");
    }
    if (submitted) {
      // Match the server’s accepted management-root shorthand. A public
      // receipt can attest to the saved generation, never to the key value.
      const expectedBase = cpaDestination(submitted.baseUrl);
      if (settings.revision !== submitted.revision + 1 || settings.baseUrl !== expectedBase
        || settings.priority !== submitted.priority || settings.weight !== submitted.weight
        || settings.configured !== Boolean(expectedBase) || settings.hasApiKey !== Boolean(expectedBase)) {
        throw new Error("CPA 保存回执与提交不符，请读取当前配置。");
      }
    }
    const preserveDraft = !submitted && session.settings && draftChanged(session.draft, session.settings);
    const afterUnknown = session.uncertain;
    session.settings = settings;
    if (!preserveDraft) session.draft = settingsDraft(settings);
    // A validated read establishes the current revision even when startup
    // could not restore a key. Keep the diagnostic, but allow explicit repair.
    session.uncertain = false; session.conflict = false; session.readFailed = false;
    const review = preserveDraft && draftChanged(session.draft, settings);
    const notice = afterUnknown ? "已读取当前配置。管理密钥不会回显，无法据此确认具体密钥。"
      : review ? "已读取新版本，保留了当前草稿。请核对后再保存。" : "";
    publish({ settings, draft: session.draft, loaded: true, uncertain: false, conflict: false, readFailed: false, review, notice, error: settings.error });
  }
  async function reload() {
    if (!alive() || !token || !enabled || session.busy) return false;
    session.busy = true; publish({ loading: true, error: "", notice: "" });
    try {
      const data = await request({ cache: "no-store" });
      if (!alive()) return false;
      adopt(data); return true;
    } catch (error) { session.readFailed = true; publish({ readFailed: true, error: error.message }); return false; }
    finally { session.busy = false; publish({ loading: false }); }
  }
  function setDraft(update) {
    if (!alive() || session.busy) return;
    const next = typeof update === "function" ? update(session.draft) : update;
    session.draft = { baseUrl: String(next.baseUrl || ""), adminApiKey: String(next.adminApiKey || ""), priority: String(next.priority ?? session.draft.priority), weight: String(next.weight ?? session.draft.weight) };
    publish({ draft: session.draft, notice: "" });
  }
  function resetDraft() {
    if (!ownsDraft()) return;
    session.draft = settingsDraft(session.settings);
    publish({ draft: session.draft, notice: "", review: false });
  }
  function invalidateRevision(revision) {
    if (!alive() || session.settings?.revision !== revision || session.saving || session.uncertain) return;
    session.conflict = true;
    publish({ conflict: true, notice: "", error: "CPA 连接配置已变化或无法核实，请读取当前配置后核对。" });
  }
  async function save(event) {
    event?.preventDefault();
    if (!ownsDraft() || !token || !enabled || !session.settings || session.uncertain || session.conflict || session.readFailed) return false;
    const address = session.draft.baseUrl.trim(), adminApiKey = session.draft.adminApiKey.trim();
    const baseUrl = address.replace(/\/+$/, "");
    // A path without a host is invalid. Removing trailing slashes must
    // never turn that input into the empty-address disconnect command.
    if (address && (!/^https?:\/\/[^\s]+$/i.test(baseUrl) || /[?#]/.test(baseUrl))) { publish({ error: "请输入 http:// 或 https:// 开头的 CPA 管理地址，不含查询参数或片段。" }); return false; }
    if (baseUrl && !adminApiKey && (!session.settings.hasApiKey || cpaDestination(baseUrl) !== session.settings.baseUrl)) { publish({ error: "首次配置或更换 CPA 地址时，请填写管理密钥。" }); return false; }
    const priorityText = session.draft.priority.trim() || "0", weightText = session.draft.weight.trim() || "1";
    const priority = baseUrl ? Number(priorityText) : 0, weight = baseUrl ? Number(weightText) : 1;
    if (baseUrl && (!/^-?\d+$/.test(priorityText) || !Number.isInteger(priority) || priority < -2147483648 || priority > 2147483647)) { publish({ error: "CPA 优先级必须为 -2147483648 至 2147483647 的整数。" }); return false; }
    if (baseUrl && (!/^\d+$/.test(weightText) || !Number.isInteger(weight) || weight < 0 || weight > 1000000)) { publish({ error: "CPA 权重必须为 0 至 1000000 的整数。" }); return false; }
    session.busy = true; session.saving = true; publish({ saving: true, error: "", notice: "" });
    try {
      const submitted = { baseUrl, priority, weight, revision: session.settings.revision };
      const data = await request({ method: "POST", body: JSON.stringify({ ...submitted, adminApiKey: baseUrl ? adminApiKey : "" }) });
      if (!alive()) return false;
      adopt(data, submitted); publish({ notice: baseUrl ? "CPA 配置已保存。" : "CPA 配置已清除。" }); return true;
    } catch (error) {
      if (alive()) {
        const failure = settingsFailure(error);
        session.uncertain = failure === "unknown";
        session.conflict = failure === "conflict";
        // A refused write retains the in-memory draft. Once a write may
        // have committed, never retain or automatically re-submit its key.
        if (session.uncertain) session.draft = { ...session.draft, adminApiKey: "" };
        const message = session.uncertain ? "CPA 保存结果待核实，请点击“读取当前配置”核对后再保存，不会自动重试。"
          : session.conflict ? "CPA 配置版本已变化，本次未保存。请读取当前配置后核对草稿。" : error.message;
        publish({ draft: session.draft, uncertain: session.uncertain, conflict: session.conflict, error: message });
      }
      return false;
    } finally { session.busy = false; session.saving = false; publish({ saving: false }); }
  }
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);
  useEffect(() => { if (token && enabled) void reload(); }, [token, enabled]);
  const draft = current.draft || session.draft, settings = current.settings;
  return { ...current, draft, settings, loaded: Boolean(current.loaded), loading: Boolean(current.loading), saving: Boolean(current.saving), uncertain: Boolean(current.uncertain),
    configured: Boolean(current.loaded && settings?.configured && !settings.error && !current.uncertain && !current.conflict && !current.readFailed), dirty: draftChanged(draft, settings),
    setDraft, resetDraft, reload, save, invalidateRevision, isSaving: () => Boolean(session.saving) };
}

function draftChanged(draft, settings) {
  const saved = settingsDraft(settings);
  return Object.keys(saved).some(key => draft[key] !== saved[key]);
}
