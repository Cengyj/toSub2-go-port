import { useEffect, useRef, useState } from "react";
import { apiFetch } from "../lib/console.js";
import { createPollingTask } from "../lib/polling.js";
import { assertSettingsReceipt, revisionedSettingsFailure } from "../lib/settingsOutcome.js";

const count = value => Number.isSafeInteger(value) && value >= 0;
const jobCounts = ["queued", "running", "queries", "accountChanges"];
const serviceCounts = ["activeRequests", "insights", "probes", "sms"];

export function validateMaintenanceStatus(value, previous) {
  // Schema 1 gained inventory, then pipeline. A connection that has
  // reported a counter must keep reporting it, including when it is zero.
  if (!value || value.schema !== 1 || !count(value.revision) || typeof value.enabled !== "boolean" || typeof value.uncertain !== "boolean"
    || typeof value.drained !== "boolean" || value.drainUnavailable !== undefined && typeof value.drainUnavailable !== "boolean"
    || typeof value.recycleRunning !== "boolean" || !value.jobs || typeof value.jobs.drained !== "boolean"
    || typeof value.jobs.admissionPaused !== "boolean" || !jobCounts.every(key => count(value.jobs[key]))
    || !serviceCounts.every(key => count(value[key]))
    || (value.inventory !== undefined || previous?.inventory !== undefined || value.pipeline !== undefined) && !count(value.inventory)
    || (value.pipeline !== undefined || previous?.pipeline !== undefined) && !count(value.pipeline)) throw new Error("维护状态响应不完整，请重新核实。");
  // The exclusive lease is server-owned. Zero local counters can never
  // establish a drain on their own, but any positive count disproves one.
  if (value.error || ["MAINTENANCE_CONFLICT", "MAINTENANCE_UNAVAILABLE", "MAINTENANCE_UNCERTAIN", "MAINTENANCE_ACTIVE"].includes(value.code)
    || value.ok !== undefined && value.ok !== true || value.outcome !== undefined && value.outcome !== "completed"
    || value.jobs.admissionPaused !== value.enabled || value.uncertain && !value.enabled
    || value.drainUnavailable && (!value.enabled || value.drained)
    || value.enabled && !value.uncertain && value.revision === 0
    || value.jobs.drained && jobCounts.some(key => value.jobs[key] !== 0)
    || value.drained && (!value.enabled || value.uncertain || !value.jobs.drained || value.recycleRunning
      || value.inventory || value.pipeline || serviceCounts.some(key => value[key] !== 0))) throw new Error("维护状态未确认，请重新读取核实。");
  if (previous && (value.revision < previous.revision ||
    value.revision === previous.revision && !value.uncertain && !previous.uncertain && value.enabled !== previous.enabled)) throw new Error("维护状态版本已过期，请重新核实。");
  return value;
}

export function useMaintenance({ token, enabled = false, active = false }) {
  const identity = useRef(null);
  if (!identity.current || identity.current.token !== token || identity.current.enabled !== enabled) identity.current = { token, enabled, alive: true, status: null, writing: false, reading: false, required: false, version: 0 };
  const session = identity.current, alive = () => identity.current === session && session.alive;
  const [view, setView] = useState({});
  const current = view.session === session ? view : {};
  const publish = update => { if (alive()) setView(old => ({ ...(old.session === session ? old : {}), session, ...update })); };
  function accept(data, submitted) {
    const next = validateMaintenanceStatus(data, session.status);
    if (submitted) {
      assertSettingsReceipt(next);
      if (next.enabled !== submitted.enabled || next.revision !== submitted.revision + 1) throw new Error("维护修改回执与提交内容不一致。");
    }
    session.status = next; session.verified = true;
    publish({ status: next, loaded: true, error: "" });
  }
  function rejectRead(error) {
    session.verified = false;
    publish({ error: error.message });
  }
  async function request(options = {}) {
    // Explicit reads and writes are mutually exclusive within this session.
    const controller = new AbortController();
    let timer;
    const deadline = new Promise((_, reject) => {
      session.cancel = () => { controller.abort(); reject(new Error("维护连接已更换")); };
      timer = window.setTimeout(() => { controller.abort(); reject(new Error("维护请求超时，请明确读取核实。页面不会自动重试修改。")); }, 15000);
    });
    try { return await Promise.race([apiFetch(token, "/api/maintenance", { ...options, signal: controller.signal, cache: "no-store" }), deadline]); }
    finally { window.clearTimeout(timer); session.cancel = null; }
  }
  async function reload() {
    if (!alive() || !token || !enabled || session.writing || session.reading) return false;
    session.reading = true; session.version += 1; publish({ loading: true });
    try { const data = await request(); if (!alive()) return false; accept(data); session.required = false; return true; }
    catch (error) { rejectRead(error); return false; }
    finally { session.reading = false; session.version += 1; publish({ loading: false }); }
  }
  const renderVersion = session.version;
  const canChange = () => alive() && Boolean(token && enabled && active && session.verified && !session.writing && !session.reading && !session.required
    && current.status && current.status === session.status && renderVersion === session.version);
  async function change(nextEnabled) {
    if (!canChange() || typeof nextEnabled !== "boolean") return false;
    const submitted = { enabled: nextEnabled, revision: current.status.revision };
    session.writing = true; session.version += 1; publish({ saving: true, error: "" });
    try {
      const data = await request({ method: "POST", body: JSON.stringify(submitted) });
      if (!alive()) return false;
      accept(data, submitted);
      return true;
    } catch (error) {
      if (alive()) {
        session.required = true;
        const conflict = error.status === 409 && error.data?.code === "MAINTENANCE_CONFLICT" && error.data.outcome === "failed"
          && revisionedSettingsFailure(error) !== "unknown";
        publish({ error: conflict ? "维护配置已变化，本次操作未应用，请重新读取核实。" : "维护修改未确认，新操作可能仍被暂停。请先读取核实，页面不会自动重试。" });
      }
      return false;
    } finally { session.writing = false; if (alive()) { session.version += 1; publish({ saving: false }); } }
  }
  useEffect(() => { session.alive = true; return () => { session.alive = false; session.cancel?.(); }; }, [session]);
  useEffect(() => {
    if (!enabled || !token || !active) return;
    let readVersion = session.version;
    const polling = createPollingTask({ intervalMs: 3000,
      request: async signal => { const version = readVersion = session.version; return { version, data: await apiFetch(token, "/api/maintenance", { signal, cache: "no-store" }) }; },
      onData: ({ version, data }) => { if (alive() && version === session.version && !session.writing && !session.reading) accept(data); },
      onError: (error, source) => { if (alive() && (source === "availability" || readVersion === session.version) && !session.writing && !session.reading) rejectRead(error); },
      onSuspend: () => { session.verified = false; publish({}); },
    });
    return () => { polling.stop(); session.verified = false; };
  }, [session, active]);
  return { ...current, enabled, saving: Boolean(current.saving), loading: Boolean(current.loading), verificationRequired: session.required, canChange: canChange(), change, reload, isSaving: () => session.writing };
}
