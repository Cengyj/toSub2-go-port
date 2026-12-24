// Appended to the unmodified transport and data from inventory-browser.jsx.
// This is a work-count experiment. Wall-clock time is deliberately not sampled.
import { DEFAULT_QUALITY_SETTINGS } from "../src/lib/accountQuality.js";

const fixtureFetch = window.fetch;
const components = ["App", "InventoryPage", "InventoryWarehouse"];
const totals = {requests: 0, storageReads: 0}, phases = {}, requests = {};
for (const name of components) totals[name + "Render"] = totals[name + "Commit"] = 0;
let phase = "startup", errors = 0, writes = 0, pollsChecked = 0;
let app, snapshot, firstRows;
const timers = new Map(), targets = new Set();
const monitorMs = 5000, insightsMs = 30000;
const state = {timezone: "UTC", minutes: 17, failed: false, warning: false, uncertain: false};
window.addEventListener("error", () => { errors++; });
window.addEventListener("unhandledrejection", () => { errors++; });

window.__idle = {
  render(name) { totals[name + "Render"]++; },
  commit(name, value) {
    totals[name + "Commit"]++;
    if (name === "App") {
      const {sub2api, insights, accountTotal, connected, inventoryTarget, sms, mail, proxy, cpa, quality, trash} = value;
      targets.add(inventoryTarget);
      app = {
        ready: connected && cpa.loaded && !cpa.error && quality.settingsLoaded && !!trash.settings &&
          [sms, mail, proxy, sub2api].every(service => service.protection.loaded && service.protection.ready) &&
          insights.settingsLoaded && !insights.settingsError && !insights.settingsLoading,
        accountTotal, timezone: sub2api.settings.openaiRequestTimezone,
        enabled: sub2api.settings.monitorEnabled, excluded: sub2api.settings.excludedPlanTypes.join(","),
        failed: !!sub2api.monitorConnectionError, revision: insights.settings.revision,
        minutes: insights.settings.intervalMinutes, warning: !!insights.persistenceWarning,
        uncertain: insights.uncertain,
      };
    } else targets.add(value);
  },
  queue(run, delayMs, base) {
    const timer = {run, delayMs, base};
    if (timers.has(base)) errors++;
    timers.set(base, timer);
    return timer;
  },
  cancel(timer) {
    if (timer && timers.get(timer.base) === timer) timers.delete(timer.base);
  },
};

const getItem = Storage.prototype.getItem;
Storage.prototype.getItem = function(...args) {
  if (this === window.localStorage) totals.storageReads++;
  return getItem.apply(this, args);
};

window.fetch = async (raw, options = {}) => {
  const url = new URL(raw, location.href), method = (options.method || "GET").toUpperCase();
  totals.requests++;
  if (method !== "GET") writes++;
  const reply = (kind, data) => {
    requests[kind] = (requests[kind] || 0) + 1;
    return data;
  };
  const path = url.pathname;
  if (method !== "GET" || url.origin !== location.origin ||
      (path !== "/api/bootstrap" && new Headers(options.headers).get("x-console-token") !== "synthetic")) {
    errors++; throw new Error("unexpected transport");
  }
  switch (path) {
    case "/api/bootstrap":
      return reply("bootstrap", json({token: "synthetic", features: {
        credentialInventory: true, accountSummary: true, protectedIntegrationSettings: true,
        cpaUpload: true, sub2apiUpload: true, sub2apiMonitor: true,
        accountInsights: true, accountQuality: true, accountTrash: true,
      }}));
    case "/api/inventory/items": return reply("stock", fixtureFetch(raw, options));
    case "/api/account-summary": return reply("summary", json({total: 37, discoveryIncomplete: false}));
    case "/api/cpa/settings":
      return reply("cpa", json({revision: 1, configured: false, hasApiKey: false,
        baseUrl: "", credentialPersistence: "secure"}));
    case "/api/account-trash/settings":
      return reply("trash", json({schemaVersion: 1, revision: 1, retentionDays: 10}));
    case "/api/account-quality/settings": return reply("quality", json(DEFAULT_QUALITY_SETTINGS));
    case "/api/sub2api/monitor": {
      const time = new Date(Date.parse(fixedTime) + (requests.monitor || 0) * monitorMs);
      const result = {revision: 5, configured: true, enabled: true, running: false, intervalMinutes: 5,
        baseUrl: "https://monitor.synthetic.invalid", groupIds: [7], excludedPlanTypes: ["free", "plus"],
        openaiRequestTimezone: state.timezone, lastCheckAt: time.toISOString(),
        nextCheckAt: new Date(time.getTime() + 300000).toISOString(), lastError: null, lastResult: null};
      return reply("monitor", state.failed ? new Response('{"error":"synthetic"}', {status: 503}) : json(result));
    }
    case "/api/account-insights/settings":
      return reply("insights", json({schemaVersion: 1, revision: 7, enabled: true, automatic: true,
        intervalMinutes: state.minutes, includeResetCredits: false, excludedAccountIds: ["sample-1"],
        persistenceWarning: state.warning ? "synthetic" : ""}));
  }
  const scope = /^\/api\/integration-settings\/(sms|mail|proxy|sub2api)$/.exec(path)?.[1];
  if (scope) return reply(scope, json({version: 1, scope, config: null, revision: 1,
    credentialPersistence: "secure", verified: true, applied: false}));
  errors++; throw new Error("unexpected path");
};

function observed() {
  return app?.ready && app.accountTotal === 37 && app.enabled && app.excluded === "free,plus" &&
    app.timezone === state.timezone && app.failed === state.failed && app.revision === 7 &&
    app.minutes === state.minutes && app.warning === state.warning && app.uncertain === state.uncertain;
}
function stockCheck() {
  const rows = [...stock().querySelectorAll("tbody tr")];
  const identities = rows.map(row => row.cells[1].textContent);
  if (!firstRows) firstRows = identities;
  check(location.hash === "#inventory" && stock().getClientRects().length && rows.length === 25 &&
    quantityValues() === "23,0,2,1" && identities[0] === items[0].email &&
    identities.every((email, i) => firstRows[i] === email), "stock");
  check(targets.size === 1 && targets.has("cpa") && one(".nav-count")?.textContent === "37" &&
    one(".connection-status.connected") && !one(".global-notice.warning"), "shell");
  check(!errors && !writes && !mutations.length && calls.length === 1, "transport");
}
function record() {
  const row = phases[phase] ||= {};
  for (const [key, value] of Object.entries(totals)) row[key] = (row[key] || 0) + value - (snapshot?.[key] || 0);
  snapshot = {...totals};
}
async function settle() {
  // A completed request need not commit. Require its rescheduled timer AND
  // several quiet task turns, including passive saved-settings draft sync.
  await until(() => observed() && timers.has(monitorMs) && timers.has(insightsMs), "consumer");
  let quiet = 0;
  for (let i = 0; i < 50 && quiet < 5; ++i) {
    const before = JSON.stringify(totals);
    await delay(20);
    quiet = before === JSON.stringify(totals) ? quiet + 1 : 0;
  }
  check(quiet === 5 && observed(), "settlement");
  stockCheck();
}
async function step(label, kind, changes = {}) {
  phase = label;
  const ms = kind === "monitor" ? monitorMs : insightsMs;
  const timer = timers.get(ms), before = requests[kind];
  check(timer && timer.delayMs === (kind === "monitor" && state.failed ? 2 * ms : ms), "timer");
  Object.assign(state, changes);
  timers.delete(ms);
  await timer.run();
  await settle();
  check(requests[kind] === before + 1 && totals.requests === snapshot.requests + 1, "single poll");
  pollsChecked++;
  record();
}

async function runIdle() {
  localStorage.getItem("idle-instrumentation-check");
  check(totals.storageReads === 1 && location.hash === "#inventory", "storage");
  totals.storageReads = 0;
  createRoot(one("#root")).render(React.createElement(ConfirmationProvider, null, React.createElement(App)));
  await until(() => stock() && requests.stock === 1, "stock admission");
  releaseFirstList();
  await until(() => stock()?.querySelectorAll("tbody tr").length === 25, "stock rows");
  await settle();
  check(components.every(name => totals[name + "Commit"] > 0) && totals.storageReads > 0, "instrumentation");
  record();
  for (let i = 1; i <= 12; ++i) {
    await step("monitorSame", "monitor");
    if (i % 6 === 0) await step("insightsSame", "insights");
  }
  await step("monitorChange", "monitor", {timezone: "Asia/Tokyo"});
  await step("insightsChange", "insights", {minutes: 41});
  await step("monitorWarning", "monitor", {failed: true});
  await step("monitorRecovery", "monitor", {failed: false});
  await step("insightsWarning", "insights", {warning: true, uncertain: true});
  // A successful passive re-read clears the warning text but cannot confirm a write.
  await step("insightsRecovery", "insights", {warning: false});
  const data = {phases, total: totals, requests,
    assertions: {stockRows: firstRows.length, target: [...targets][0], writes, errors, pollsChecked,
      stableStock: true, warningRecovery: true},
    consumer: {accountTotal: app.accountTotal, timezone: app.timezone, revision: app.revision,
      intervalMinutes: app.minutes, warningCleared: !app.warning && !app.failed, uncertainPreserved: app.uncertain}};
  const saved = await originalFetch("/idle", {method: "POST", body: JSON.stringify(data)});
  check(saved.status === 204, "receipt");
}
const terminal = receipt => originalFetch("/capture", {method: "POST", body: JSON.stringify(receipt)});
runIdle().then(() => terminal({ok: true}), () => terminal({ok: false, error: "idle-" + phase}));
