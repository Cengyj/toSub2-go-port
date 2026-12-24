import { apiFetch } from "./console.js";

// Go's net/url lowercases the scheme. Keep the authority and path exact,
// including explicit ports and the case of reverse-proxy prefixes.
export function connectionBaseAddress(value) {
  return value.trim().replace(/^https?:\/\//i, scheme => scheme.toLowerCase()).replace(/\/+$/, "");
}

// Local connection storage and application have the same response budget.
// A deadline ends the client's wait without implying rollback on the server.
export async function requestConnectionSettings(token, path, options, pending) {
  const controller = new AbortController();
  let timer;
  const deadline = new Promise((_, reject) => {
    timer = window.setTimeout(() => {
      const error = new Error("配置请求超时，请重新读取以核对结果。");
      error.outcome = "unknown";
      reject(error);
      controller.abort();
    }, 15000);
  });
  pending?.add(controller);
  try { return await Promise.race([apiFetch(token, path, { ...options, signal: controller.signal, cache: "no-store" }), deadline]); }
  finally { window.clearTimeout(timer); pending?.delete(controller); }
}

// Connection writers have several different 409s. Local policy PUTs use an
// untagged 409 only for stale revisions and can omit uncertain on failure.
export const settingsFailure = error => classifyFailure(error, false);
export const revisionedSettingsFailure = error => classifyFailure(error, true);

const refusalCodes = new Set(["SETTINGS_BUSY", "SETTINGS_CONFLICT", "SETTINGS_UNCERTAIN", "SETTINGS_INVALID", "SETTINGS_UNAVAILABLE", "SETTINGS_POLICY_MOVED", "MAINTENANCE_ACTIVE"]);
const unconfirmed = value => value?.outcome === "unknown" || value?.code === "SETTINGS_UNCERTAIN"
  || value?.uncertain !== undefined && value.uncertain !== false;

function classifyFailure(error, localPolicy) {
  const { code, outcome, uncertain } = error.data || {};
  if (unconfirmed(error) || unconfirmed(error.data) || unconfirmed(error.data?.settings)) return "unknown";
  if (error.status === 409 && (code === "SETTINGS_CONFLICT" || localPolicy && !code)) return "conflict";
  if (code === "MAINTENANCE_ACTIVE" && outcome === "not_accepted") return "refused";
  if (outcome === "failed" && (uncertain === false || localPolicy && uncertain === undefined)) return "refused";
  if (!error.status || error.status === 409 || error.status >= 500) return "unknown";
  return "refused";
}

// A successful HTTP status cannot override an explicit refusal or unknown
// result in the envelope or its configuration. Each API still verifies its
// own revision, contents and policy-specific persistence warnings.
export function assertSettingsReceipt(data) {
  for (const value of [data, data?.settings]) {
    if (value === undefined) continue;
    if (!value || typeof value !== "object" || Array.isArray(value)
      || refusalCodes.has(value.code) || unconfirmed(value)
      || value.persistenceWarning != null && typeof value.persistenceWarning !== "string"
      || value.ok !== undefined && value.ok !== true
      || value.settingsAvailable !== undefined && value.settingsAvailable !== true
      || value.outcome !== undefined && value.outcome !== "completed"
      || value.error) throw new Error("配置回执未确认，请重新读取核对。");
  }
  return data;
}
