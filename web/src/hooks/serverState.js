import { useEffect, useMemo, useRef, useState } from "react";
import { apiFetch, POLL_INTERVAL_MS, withMonitorSettings } from "../lib/console.js";
import { createPollingTask } from "../lib/polling.js";
import { inventoryStates, validItemId } from "../lib/inventory.js";
import { createLatestRead } from "../lib/latestRead.js";

const selectionStrings = ["id", "email", "createdAt", "lastOperationAt", "authorizationMethod", "status", "operationStatus", "totpWorkflowStatus"];
const selectionBooleans = ["canResume", "canDownload", "canRegenerate", "canRetry", "canForceRelogin", "canSetupTotp", "canResetTotp", "canAddPassword", "canCompleteTotp", "totpExportBlocked", "totpRecoveryPending", "totpCredentialInvalidated", "totpCompletionPending"];
const selectionFields = [...selectionStrings, "attempt", "accountVersion", ...selectionBooleans];
// Older directories omit this field. Once one row includes it, an
// unversioned off-page row cannot be treated as a legacy selection.
const validAccountVersion = (item, required) => item.accountVersion === undefined
  ? !required
  : typeof item.accountVersion === "string" && Boolean(item.accountVersion.trim());
const selectionTimestamp = value => /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value) && Number.isFinite(Date.parse(value));

const invalidSnapshot = message => { throw Object.assign(new Error(message), { outcome: "invalid_snapshot" }); };
const validCount = value => Number.isSafeInteger(value) && value >= 0;
const validAccountId = value => typeof value === "string" && /^[A-Za-z0-9_.-]{1,128}$/.test(value) && value !== "." && value !== "..";

function validateAccountSnapshot(data, page) {
  const object = value => value && typeof value === "object" && !Array.isArray(value);
  const records = value => Array.isArray(value) && value.every(item => object(item) && typeof item.id === "string" && item.id && typeof item.email === "string")
    && new Set(value.map(item => item.id)).size === value.length;
  const invalid = () => invalidSnapshot("账号列表响应不完整");
  if (!object(data) || !records(data.jobs)) invalid();
  // Older servers omit the marker and retain their full selection contract.
  // Compact responses must carry every identity and safety field, including
  // explicit false and zero values, before any part of the page is published.
  if (data.selectionMode !== undefined && data.selectionMode !== "compact") invalid();
  const selection = data.selection ?? data.jobs;
  const pagination = data.pagination ?? { page, pageSize: 20, total: data.jobs.length, totalPages: 1 };
  const stats = data.stats ?? { active: 0, queued: 0, completed: 0 };
  if ((selection !== data.jobs && !records(selection)) || !object(pagination) || !object(stats)
    || !["page", "pageSize", "totalPages"].every(key => validCount(pagination[key]) && pagination[key] > 0)
    || !validCount(pagination.total) || pagination.totalAll !== undefined && !validCount(pagination.totalAll)
    || !["active", "queued", "completed"].every(key => validCount(stats[key]))
    || stats.available !== undefined && !validCount(stats.available)) invalid();
  if (data.selectionMode === "compact") {
    // Older compact indexes omit loginMode. If the server includes it,
    // validate the string and its agreement with the corresponding row.
    const validMode = item => item.loginMode === undefined || typeof item.loginMode === "string";
    // The compact contract includes statistics. Legacy omission alone
    // may use the older defaults above. Never publish a spurious zero.
    const versioned = selection.some(item => item.accountVersion !== undefined);
    if (!object(data.stats) || !Array.isArray(data.selection) || !selection.every(item =>
      selectionStrings.every(key => typeof item[key] === "string") && validMode(item) && validAccountVersion(item, versioned)
      && selectionBooleans.every(key => typeof item[key] === "boolean")
      && item.status && ["chatgpt", "unsupported"].includes(item.authorizationMethod)
      && validCount(item.attempt) && selectionTimestamp(item.createdAt) && selectionTimestamp(item.lastOperationAt))) invalid();
    const start = (pagination.page - 1) * pagination.pageSize;
    const expectedRows = Math.min(pagination.pageSize, pagination.total - start);
    if (!object(data.pagination) || selection.length !== pagination.total
      || pagination.page > pagination.totalPages || pagination.totalPages !== Math.max(1, Math.ceil(pagination.total / pagination.pageSize))
      || data.jobs.length !== expectedRows || pagination.totalAll !== undefined && pagination.totalAll < pagination.total
      || !data.jobs.every((item, i) => {
        const selected = selection[start + i];
        return validMode(item) && (selected.loginMode === undefined || item.loginMode === selected.loginMode)
          && selectionFields.every(key => item[key] === selected[key]);
      })) invalid();
  }
  return { jobs: data.jobs, selection, pagination, stats };
}

// A directory row is a tagged reference to its original domain. Nothing in
// this read model grants an inventory item an account command capability.
export function validateAccountDirectory(data) {
  const object = value => value && typeof value === "object" && !Array.isArray(value);
  const fail = () => invalidSnapshot("账号与凭证目录响应不完整");
  const capabilities = ["canQuery", "canCheck", "canRefreshSubscription", "canEditExpiration"];
  const reasons = ["queryUnavailableReason", "checkUnavailableReason", "subscriptionRefreshUnavailableReason", "expirationEditUnavailableReason"];
  const observationFields = ["authorizationMethod", "authorizationRevision", "operationEvents", ...capabilities, ...reasons];
  const observations = item => capabilities.every(key => item[key] === undefined || typeof item[key] === "boolean")
    && reasons.every(key => item[key] === undefined || typeof item[key] === "string")
    && (item.authorizationMethod === undefined || item.authorizationMethod === "chatgpt")
    && (item.authorizationRevision === undefined || typeof item.authorizationRevision === "string" && Boolean(item.authorizationRevision.trim()))
    && (!capabilities.some(key => item[key] === true) || item.authorizationMethod === "chatgpt" && typeof item.authorizationRevision === "string" && Boolean(item.authorizationRevision.trim()));
  const versioned = Array.isArray(data?.selection) && data.selection.some(row => row?.account?.accountVersion !== undefined);
  const account = item => object(item) && validAccountVersion(item, versioned) && selectionStrings.every(key => typeof item[key] === "string") &&
    selectionBooleans.every(key => typeof item[key] === "boolean") && validAccountId(item.id) && item.status &&
    ["chatgpt", "unsupported"].includes(item.authorizationMethod) && validCount(item.attempt) &&
    selectionTimestamp(item.createdAt) && selectionTimestamp(item.lastOperationAt) &&
    (item.loginMode === undefined || typeof item.loginMode === "string");
  const credential = item => object(item) && validItemId(item.id) && typeof item.email === "string" &&
    validCount(item.revision) && item.revision > 0 && validCount(item.generation) && item.generation > 0 &&
    (item.operationEvents === undefined || validCount(item.operationEvents) && item.operationEvents > 0) &&
    Object.hasOwn(inventoryStates, item.state) && typeof item.workspace === "string" && (item.userId === undefined || typeof item.userId === "string") && selectionTimestamp(item.importedAt) &&
    object(item.actions) && ["upload", "repeatUpload", "download", "remove", "activate"].every(key => typeof item.actions[key] === "boolean") &&
    Array.isArray(item.compatible) && item.compatible.every(value => ["cpa", "sub2api"].includes(value)) &&
    typeof item.scopedReferences === "boolean" && typeof item.useTargetSettings === "boolean" &&
    ["currentUnconfirmed", "recover"].every(key => item.actions[key] === undefined || typeof item.actions[key] === "boolean") &&
    (item.actions.removeReason === undefined || typeof item.actions.removeReason === "string") &&
    (item.removalRequestedAt === undefined || selectionTimestamp(item.removalRequestedAt)) && observations(item);
  const row = value => object(value) && (value.type === "account"
    ? account(value.account) && value.id === "account:" + value.account.id && value.credential === undefined
    : value.type === "credential" && credential(value.credential) && value.id === "credential:" + value.credential.id && value.account === undefined);
  if (!object(data) || !["all", "accounts", "credentials"].includes(data.type) || data.selectionMode !== "typed" || !Array.isArray(data.items) || !Array.isArray(data.selection) ||
    !data.items.every(row) || !data.selection.every(row) || new Set(data.selection.map(value => value.id)).size !== data.selection.length) fail();
  const {pagination, stats, counts, sources} = data;
  if (!object(pagination) || !["page", "pageSize", "totalPages"].every(key => validCount(pagination[key]) && pagination[key] > 0) ||
    !validCount(pagination.total) || !validCount(pagination.totalAll) || pagination.totalAll < pagination.total ||
    data.total !== pagination.total || pagination.total !== data.selection.length || pagination.totalPages !== Math.max(1, Math.ceil(pagination.total / pagination.pageSize)) ||
    pagination.page > pagination.totalPages || !object(stats) || !["active", "queued", "completed", "available"].every(key => validCount(stats[key])) ||
    !object(counts) || !validCount(counts.total) || counts.total !== pagination.totalAll || !object(sources)) fail();
  for (const name of ["accounts", "credentials"]) {
    const source = sources[name];
    if (!object(source) || typeof source.included !== "boolean" ||
      (source.included ? source.available !== true || !validCount(counts[name]) : source.available !== null || counts[name] !== null)) fail();
  }
  if (counts.total !== (counts.accounts || 0) + (counts.credentials || 0) ||
    sources.accounts.included !== (data.type !== "credentials") || sources.credentials.included !== (data.type !== "accounts") ||
    data.selection.some(value => value.type === "account" ? !sources.accounts.included : !sources.credentials.included)) fail();
  const accountCount = data.selection.reduce((count, value) => count + (value.type === "account" ? 1 : 0), 0);
  if (accountCount > (counts.accounts || 0) || data.selection.length - accountCount > (counts.credentials || 0)) fail();
  if (sources.credentials.included) {
    if (!object(data.credentialCounts)) fail();
    let credentialCount = 0;
    const remaining = {...data.credentialCounts};
    for (const [state, count] of Object.entries(remaining)) {
      if (!Object.hasOwn(inventoryStates, state) || !validCount(count)) fail();
      credentialCount += count;
    }
    if (!Number.isSafeInteger(credentialCount) || credentialCount !== counts.credentials) fail();
    for (const entry of data.selection) {
      if (entry.type !== "credential") continue;
      if (!(remaining[entry.credential.state] > 0)) fail();
      remaining[entry.credential.state]--;
    }
  } else if (data.credentialCounts !== null) fail();
  const start = (pagination.page - 1) * pagination.pageSize;
  if (data.items.length !== Math.min(pagination.pageSize, pagination.total - start)) fail();
  data.items.forEach((value, i) => {
    const selected = data.selection[start + i];
    if (value.id !== selected.id || value.type !== selected.type) fail();
    const current = value[value.type], prior = selected[selected.type];
    if (value.type === "account") {
      if (!selectionFields.every(key => current[key] === prior[key]) || current.loginMode !== prior.loginMode) fail();
    } else if (["id", "email", "userId", "workspace", "revision", "generation", "state", "importedAt", "scopedReferences", "useTargetSettings", "removalRequestedAt", ...observationFields].some(key => current[key] !== prior[key]) ||
      ["upload", "repeatUpload", "download", "remove", "activate", "currentUnconfirmed", "recover", "removeReason"].some(key => current.actions[key] !== prior.actions[key]) ||
      JSON.stringify(current.compatible) !== JSON.stringify(prior.compatible)) fail();
  });
  if (data.discoveryIncomplete !== undefined && typeof data.discoveryIncomplete !== "boolean") fail();
  return {...data, jobs:data.items.filter(value => value.type === "account").map(value => value.account),
    accountSelection:data.selection.filter(value => value.type === "account").map(value => value.account),
    credentials:data.items.filter(value => value.type === "credential").map(value => value.credential),
    credentialSelection:data.selection.filter(value => value.type === "credential").map(value => value.credential)};
}

export function useLatestRead(scopeKey, onLoading, timeoutMs = 10000) {
  const currentScope = useRef(null);
  if (!currentScope.current || currentScope.current.key !== scopeKey) currentScope.current = { key: scopeKey, active: true };
  const scope = currentScope.current;
  const gate = useMemo(() => createLatestRead({ onLoading, timeoutMs }), [onLoading, timeoutMs]);
  useEffect(() => {
    scope.active = true;
    return () => { scope.active = false; gate.cancel(); };
  }, [gate, scope]);
  return (request) => {
    if (currentScope.current !== scope || !scope.active) {
      const error = new Error("读取已取消");
      error.name = "AbortError";
      return Promise.reject(error);
    }
    return gate.run(request, () => currentScope.current === scope && scope.active);
  };
}

export function useAccountPolling({ token, page, emailFilter, summaryOnly = false, directory = false, directoryFilter = {}, setDirectory, setTotal, setJobs, setJobSelectionIndex, setPagination, setStats, setConnected, setPage, setConnectionError }) {
  const owner = useRef(null);
  const directoryTotals = useRef(null);
  if (!directoryTotals.current || directoryTotals.current.token !== token || directoryTotals.current.directory !== directory) {
    directoryTotals.current = {token, directory, accounts:null, credentials:null, initialized:false};
  }
  const totals = directoryTotals.current;
  const mergeDirectoryTotal = counts => {
    // A type filter reads one source. Null means unobserved, while an explicit
    // zero replaces its earlier count. Keep navigation on the same global
    // meaning across filters, without borrowing evidence from another token.
    for (const source of ["accounts", "credentials"]) {
      if (validCount(counts[source])) totals[source] = counts[source];
    }
    const total = totals.accounts + totals.credentials;
    return validCount(totals.accounts) && validCount(totals.credentials) && validCount(total) ? total : null;
  };
  const [verified, setVerified] = useState(null);
  const [readFailure, setReadFailure] = useState(false);
  const [discoveryIncomplete, setDiscoveryIncomplete] = useState(false);
  const filterKey = JSON.stringify([emailFilter, directory, directoryFilter]);
  if (!owner.current || owner.current.token !== token || owner.current.page !== page || owner.current.filterKey !== filterKey || owner.current.summaryOnly !== summaryOnly) {
    const unsupported = owner.current?.token === token && owner.current?.unsupported;
    if (owner.current) owner.current.active = false;
    // Changing consumers invalidates the former response before effect cleanup.
    // Never let a summary make a retained page look freshly verified.
    owner.current = { token, page, filterKey, emails: [...emailFilter], summaryOnly, directory, directoryFilter, unsupported, identity: {}, active: true, version: 0, polling: null };
  }
  const scope = owner.current;
  const current = () => owner.current === scope && scope.active;
  useEffect(() => {
    if (owner.current !== scope) return;
    if (directory && !totals.initialized) {
      totals.initialized = true;
      setTotal?.(null);
    }
    if (!token) return;
    scope.active = true;
    let requestedVersion = scope.version;
    const polling = createPollingTask({
      intervalMs: POLL_INTERVAL_MS,
      onSuspend: () => { if (current()) { if (directory) scope.version += 1; scope.verifiedVersion = null; setVerified(null); } },
      request: async (signal) => {
        if (!current()) throw new Error("读取已取消");
        const version = requestedVersion = scope.version;
        if (summaryOnly && !scope.unsupported) {
          try {
            const data = await apiFetch(token, directory ? "/api/account-directory/summary" : "/api/account-summary", { signal });
            return { data, version, summary: true };
          } catch (error) {
            // Only a missing capability may downgrade. A canceled read or
            // access refusal must never start a second discovery request.
            if (![404, 405].includes(error.status) || signal.aborted || !current() || version !== scope.version) throw error;
            scope.unsupported = true;
          }
        }
        if (directory) {
          const query = {type:"all", ...directoryFilter, page, pageSize:20};
          const data = await (scope.emails.length
            ? apiFetch(token, "/api/account-directory/query", {signal, readOnly:true, method:"POST", body:JSON.stringify({...query, emails:scope.emails})})
            : apiFetch(token, "/api/account-directory?" + new URLSearchParams(query), {signal}));
          return {data, version, directory:true};
        }
        const data = await (scope.emails.length
          ? apiFetch(token, "/api/jobs/query?selection=compact", { signal, readOnly: true, method: "POST", body: JSON.stringify({ page, emails: scope.emails }) })
          : apiFetch(token, "/api/jobs?selection=compact&page=" + page, { signal }));
        return { data, version };
      },
      onData: ({ data, version: readVersion, summary, directory: directoryRead }) => {
        if (!current() || readVersion !== scope.version) return;
        if (!data || typeof data !== "object" || Array.isArray(data)) invalidSnapshot(summary ? "账号总数响应不完整" : "账号列表响应不完整");
        if (data.discoveryIncomplete !== undefined && typeof data.discoveryIncomplete !== "boolean") invalidSnapshot("本地发现状态不完整");
        if (summary) {
          if (!validCount(data.total)) invalidSnapshot("账号总数响应不完整");
          if (directory && (data.type !== "all" || data.counts?.total !== data.total || !validCount(data.counts?.accounts) || !validCount(data.counts?.credentials) ||
            data.counts.accounts + data.counts.credentials !== data.total || data.sources?.accounts?.included !== true || data.sources?.credentials?.included !== true ||
            data.sources.accounts.available !== true || data.sources.credentials.available !== true)) invalidSnapshot("账号与凭证总数响应不完整");
          setTotal(directory ? mergeDirectoryTotal(data.counts) : data.total);
        } else {
          // Validate every field before publishing rows, capabilities or counts.
          const snapshot = directoryRead ? validateAccountDirectory(data) : validateAccountSnapshot(data, page);
          if (directoryRead && snapshot.type !== (directoryFilter.type || "all")) invalidSnapshot("账号与凭证目录类型不匹配");
          const total = directoryRead ? mergeDirectoryTotal(snapshot.counts) : snapshot.pagination.totalAll ?? snapshot.pagination.total;
          scope.loaded = true;
          setJobs(snapshot.jobs);
          setJobSelectionIndex(directoryRead ? snapshot.accountSelection : snapshot.selection);
          setDirectory?.(directoryRead ? snapshot : null);
          setPagination(snapshot.pagination);
          // An incomplete cancellation scope blocks only stop-all. A new
          // versioned directory cannot fall back to representative counts.
          const rows = directoryRead ? snapshot.accountSelection : snapshot.selection;
          const cancellation = data.cancellation === undefined && rows.some(row => row.accountVersion !== undefined)
            ? null : data.cancellation;
          setStats(cancellation === undefined ? snapshot.stats : { ...snapshot.stats, cancellation });
          setTotal?.(total);
          if (snapshot.pagination.page !== page) setPage(snapshot.pagination.page);
        }
        setDiscoveryIncomplete(data.discoveryIncomplete === true);
        scope.verifiedVersion = readVersion;
        setVerified(summaryOnly ? null : directoryRead ? {identity:scope.identity, version:readVersion} : scope.identity);
        setReadFailure(false);
        setConnected(true);
        setConnectionError("");
      },
      onError: (error, source) => {
        if (!current() || source !== "availability" && requestedVersion !== scope.version) return;
        if (directory) scope.version += 1;
        scope.verifiedVersion = null;
        setVerified(null);
        setReadFailure(source === "request" && (error.status !== undefined || error.outcome === "invalid_snapshot"));
        setConnectionError(error.message);
        setConnected(false);
      },
    });
    scope.polling = polling;
    return () => { scope.active = false; polling.stop(); if (scope.polling === polling) scope.polling = null; };
  }, [scope]);
  function invalidate() {
    if (!current()) return;
    scope.version += 1;
    if (directory) {
      // Inventory writes can advance a revision even after a definite remote
      // refusal. Revoke the old selection evidence before React renders or a
      // second action can reuse it; keep the rows and pending receipts visible.
      scope.verifiedVersion = null;
      setVerified(null);
    }
  }
  const refresh = () => { if (current()) { invalidate(); scope.polling?.refresh(); } };
  refresh.invalidate = invalidate;
  // Once the first verified rows arrive, dependent reads own their own
  // retry and command lifetimes across transient failures of the list.
  refresh.loaded = scope.loaded === true;
  refresh.discoveryIncomplete = discoveryIncomplete;
  Object.defineProperty(refresh, "verified", {get: () => current() && (directory
    ? verified?.identity === scope.identity && verified.version === scope.version && scope.verifiedVersion === scope.version
    : verified === scope.identity)});
  refresh.readFailure = readFailure;
  return refresh;
}

export function useMonitorPolling({ token, enabled, version, setStatus, setSettings, savedConnection }) {
  const [error, setError] = useState("");
  useEffect(() => {
    if (!token || !enabled) return;
    let readVersion = version.current;
    const polling = createPollingTask({
      intervalMs: 5000,
      request: async (signal) => {
        const revision = readVersion = version.current;
        const data = await apiFetch(token, "/api/sub2api/monitor", { signal });
        return { revision, data };
      },
      onData: ({ revision, data }) => {
        if (revision !== version.current) return;
        setStatus(data);
        setSettings(current => {
          // Connection fields come from one saved generation. Older running
          // monitors can still supply the independently owned policy flags.
          const next = withMonitorSettings(current, data);
          if (savedConnection?.current) next.openaiRequestTimezone = current.openaiRequestTimezone;
          const plans = next.excludedPlanTypes;
          return next.monitorEnabled === current.monitorEnabled &&
            next.openaiRequestTimezone === current.openaiRequestTimezone &&
            plans.length === current.excludedPlanTypes?.length &&
            plans.every((plan, i) => plan === current.excludedPlanTypes[i]) ? current : next;
        });
        setError("");
      },
      onError: (error) => { if (readVersion === version.current) setError(error.message); },
    });
    return polling.stop;
  }, [token, enabled]);
  return error;
}
