// Real App, Go handlers, subject providers and private inventory. The Go
// fixture replaces only the upstream HTTP transport with synthetic responses.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import { credentialStock, accountBulkActions, openAccountBulkMenu, closeAccountBulkMenu, assertDirectoryType, focusMenuTrigger, waitForMenuLayout } from "./unified-monitor-controls.js";

const native = window.fetch.bind(window);
const one = selector => document.querySelector(selector);
const all = selector => [...document.querySelectorAll(selector)];
const button = (name, scope = document) => [...scope.querySelectorAll("button")].find(node =>
  node.textContent.trim() === name || node.getAttribute("aria-label") === name || node.title === name);
const check = (value, message) => { if (!value) throw new Error(message); };
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
const ready = () => credentialStock()?.getAttribute("aria-busy") === "false";
const usageDialog = () => one('[role="dialog"][aria-labelledby="account-insight-title"]');
const qualityDialog = () => one('[role="dialog"][aria-labelledby="account-quality-title"]');
const measured = scope => [...(scope?.querySelectorAll("progress") || [])].map(node => Number(node.value));
const writes = {query: [], probe: [], subscription: [], expiration: []}, receipts = {query: [], probe: [], subscription: [], expiration: []}, held = {};
let step = "mount", root, ids, consoleToken;

window.fetch = async (path, options = {}) => {
  const url = new URL(path, location.href);
  check(url.origin === location.origin, "browser attempted an external request");
  // Keep the same per-process token that production App obtained from its
  // bootstrap. Additional fixture reads obey the normal handler boundary.
  const suppliedToken = new Headers(options.headers).get("x-console-token");
  if (suppliedToken) consoleToken = suppliedToken;
  const kind = options.method === "POST" && (url.pathname === "/api/account-insights/refresh" ? "query" :
    url.pathname === "/api/account-quality/refresh" ? "probe" : url.pathname.endsWith("/refresh-subscription") ? "subscription" :
      url.pathname.endsWith("/expiration") ? "expiration" : "");
  if (!kind) return native(path, options);
  writes[kind].push(JSON.parse(options.body));
  const response = await native(path, options);
  receipts[kind].push(await response.clone().json());
  if (writes[kind].length !== 1) return response;
  const bytes = await response.text();
  return new Promise(resolve => {
    held[kind] = () => resolve(new Response(bytes, {status: response.status, headers: response.headers}));
  });
};

async function until(read, label) {
  step = label;
  parent.document.documentElement.dataset.inventoryCheck = label;
  for (let n = 0; n < 450; n++) {
    const value = read();
    if (value) return value;
    await pause(20);
  }
  throw new Error(label);
}

async function state() {
  const response = await native("/fixture/counts");
  check(response.ok, "fixture observation state unavailable");
  return response.json();
}

async function control(action) {
  const response = await native("/api/test-fixture/observations", {method: "POST",
    headers: {"Content-Type": "application/json"}, body: JSON.stringify({action})});
  check(response.ok, "fixture control failed: " + action);
}

async function readObservation(path, label) {
  check(consoleToken, "production App has not obtained its console token");
  const response = await native(path, {headers: {"x-console-token": consoleToken}, cache: "no-store"});
  const data = await response.json();
  check(response.ok, label + ": HTTP " + response.status + " " + (data.code || data.error || ""));
  return data;
}

async function settled(kind) {
  await until(() => receipts[kind].length === writes[kind].length, kind + " admission receipt arrives");
  const path = kind === "query" ? "/api/account-insights/status" : "/api/account-quality/status";
  for (let n = 0; n < 200; n++) {
    const status = await readObservation(path, kind + " scheduler status unreadable");
    if (status.active === 0 && status.queued === 0) return;
    await pause(40);
  }
  throw new Error(kind + " scheduler did not settle");
}

async function retryBusySubject(subject, kind) {
  const current = await state();
  if (calls(current, subject, kind === "query" ? "usage" : "probe")) return;
  const path = kind === "query" ? "/api/account-insights/" + encodeURIComponent(subject) :
    "/api/account-quality?ids=" + encodeURIComponent(subject);
  const data = await readObservation(path, "skipped subject observation is unreadable");
  const snapshot = kind === "query" ? data : data.snapshots?.[subject];
  check(snapshot && /busy|正忙|占用|正在|暂缓/.test(JSON.stringify(snapshot)), "unexecuted mixed subject was silently dropped or merged");
  const dialog = kind === "query" ? await openUsage(subject) : await openQuality(subject);
  const label = kind === "query" ? "立即查询" : "开始检测";
  const action = await until(() => { const control = button(label, dialog); return control && !control.disabled && control; }, "explicit retry after same-email reservation is released");
  const previous = writes[kind].length;
  press(action);
  action.click();
  await settled(kind);
  check(writes[kind].length === previous + 1, "explicit busy retry duplicated admission");
  if (kind === "query") await closeUsage(); else await closeQuality();
}

function row(subject) {
  return all(".accounts-table tbody tr[data-entry-key]").find(node =>
    node.dataset.entryKey === (subject.startsWith("credential:") ? subject : "account:" + subject));
}

function press(node) {
  check(node && !node.disabled && node.checkVisibility() && !node.closest("[inert]"), "unavailable control during " + step);
  // A synchronous focus+click must not schedule a later auto-scroll that the
  // real menu correctly interprets as leaving its anchored position.
  node.focus({preventScroll: true});
  node.click();
}

function layout() {
  check(document.documentElement.scrollWidth <= innerWidth + 1, "observation viewport overflow at " + innerWidth);
  check(all(".accounts-table").length === 1 && all('[aria-label="账号批量操作"]').length === 1 &&
    !one(".stock-table") && !one(".quality-toolbar"), "observations split the shared directory or toolbar");
}

function calls(value, subject, kind) { return value.calls[subject]?.[kind] || 0; }
function total(value, kind) { return Object.values(value.calls).reduce((sum, entry) => sum + (kind ? entry[kind] || 0 : Object.values(entry).reduce((a, b) => a + b, 0)), 0); }
function businessCalls(value) { return total(value, "usage") + total(value, "probe") + total(value, "subscription") + total(value, "subscriptionFallback"); }
function outcome(subject) { return row(subject)?.querySelector(".quality-state-summary")?.dataset.currentOutcome; }

async function mount() {
  root = createRoot(one("#root"));
  root.render(<ConfirmationProvider><App/></ConfirmationProvider>);
  await until(() => ready() && ids && row(ids.first) && row(ids.second) && row(ids.account) && row(ids.expired), "typed observation directory loads");
  await assertDirectoryType("all");
  layout();
}

async function openUsage(subject) {
  const action = await until(() => row(subject)?.querySelector(".usage-cell button"), "usage detail entry " + subject.slice(0, 16));
  press(action);
  const dialog = await until(usageDialog, "usage detail opens");
  await until(() => !dialog.querySelector(".insight-loading"), "usage cache detail loads");
  layout();
  return dialog;
}

async function closeUsage() {
  press(button("关闭用量与状态", usageDialog()));
  await until(() => !usageDialog(), "usage detail closes");
}

async function openQuality(subject) {
  press(await until(() => row(subject)?.querySelector(".quality-cell button"), "probe detail entry"));
  const dialog = await until(qualityDialog, "probe detail opens");
  layout();
  return dialog;
}

async function closeQuality() {
  press(button("关闭推理探针", qualityDialog()));
  await until(() => !qualityDialog(), "probe detail closes");
}

function assertTargets(receipt) {
  const expected = [ids.account, ids.first, ids.second].sort();
  check(Array.isArray(receipt.ids) && JSON.stringify([...receipt.ids].sort()) === JSON.stringify(expected), "mixed operation dropped or conflated typed subjects");
  check(receipt.authorizationRevisions && expected.every(id =>
    typeof receipt.authorizationRevisions[id] === "string" && receipt.authorizationRevisions[id]), "mixed operation omitted an authorization revision");
  check(receipt.accountVersions && Object.keys(receipt.accountVersions).length === 1 &&
    typeof receipt.accountVersions[ids.account] === "string" && receipt.accountVersions[ids.account], "mixed operation omitted the account version or assigned one to a credential");
}

function assertReceiptTargets(receipt) {
  const targets = [...(receipt.accepted || []), ...(receipt.merged || []), ...(receipt.skipped || []).map(value => value.id)].sort();
  check(JSON.stringify(targets) === JSON.stringify([ids.account, ids.first, ids.second].sort()), "admission receipt merged or omitted a distinct typed subject");
}

async function run() {
  localStorage.setItem("tosub2.console.theme", new URL(location.href).searchParams.get("theme"));
  history.replaceState(null, "", "#accounts");
  const initial = await state();
  check(total(initial) === 0 && initial.metadataIntact, "isolated fixture baseline invalid before mount: " +
    JSON.stringify({calls: initial.calls, metadataIntact: initial.metadataIntact}));
  ids = initial.ids;
  check(ids.first === "credential:" + ids.account && ids.second !== ids.first, "fixture has no cross-domain raw ID collision");
  await mount();
  check(row(ids.first).textContent.includes("directory-shared@example.invalid") &&
    row(ids.second).textContent.includes("directory-shared@example.invalid") && row(ids.account).textContent.includes("directory-shared@example.invalid"), "fixture lost the same-email distinct grants");
  for (const subject of [ids.first, ids.second, ids.denied, ids.expired]) {
    for (const selector of [".row-primary-actions .relogin", ".row-totp-button"]) {
      const action = row(subject).querySelector(selector);
      check(action?.disabled, "credential enabled login or 2FA");
      action.click();
    }
  }
  const rowMenuTrigger = button("更多", row(ids.first));
  await focusMenuTrigger(rowMenuTrigger);
  rowMenuTrigger.click();
  const rowMenu = await until(() => one('.floating-action-menu[aria-label^="账号操作 "]'), "credential row capability menu opens");
  await waitForMenuLayout();
  check(rowMenu.isConnected && rowMenuTrigger.getAttribute("aria-expanded") === "true", "credential row menu closed before interaction");
  for (const label of ["开始授权", "重新授权", "设置 2FA", "添加密码"]) {
    const action = button(label, rowMenu);
    check(action?.disabled, "credential enabled account-only command " + label);
    action.click();
  }
  rowMenu.dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true}));
  await until(() => !one('.floating-action-menu[aria-label^="账号操作 "]'), "credential row capability menu closes");
  const cold = await state();
  check(total(cold) === 0 && cold.metadataIntact, "mount initiated an observation or changed inventory material: " +
    JSON.stringify({calls: cold.calls, metadataIntact: cold.metadataIntact, forbidden: cold.forbidden, jobRequests: cold.jobRequests}));
  let dialog = await openUsage(ids.first);
  check(!measured(dialog).length && total(await state()) === 0, "cache detail queried upstream or invented measured usage");
  await until(() => button("立即查询", dialog) && !button("立即查询", dialog).disabled, "usable credential allows an explicit query");
  await closeUsage();

  // Each same-email grant and the raw-ID-colliding account remain a separate
  // selected subject. The real transport returns distinct percentages.
  for (const subject of [ids.first, ids.second, ids.account]) press(row(subject).querySelector('input[type="checkbox"]'));
  await until(() => one(".selection-count strong")?.textContent === "3", "mixed observation selection");
  const refresh = await until(() => {
    const action = button("刷新所选账号用量", accountBulkActions()) || button("刷新所选用量", accountBulkActions());
    return action && !action.disabled && action;
  }, "mixed selected usage action enabled");
  press(refresh);
  refresh.click();
  await until(() => held.query, "real mixed query receipt held");
  check(writes.query.length === 1, "double click submitted a second mixed query");
  assertTargets(writes.query[0]);
  assertReceiptTargets(receipts.query[0]);
  held.query();
  await settled("query");
  // The production same-email reservation may explicitly skip a concurrent
  // grant. Complete only those skipped targets with a separate user action;
  // never allow the browser or scheduler to replay them automatically.
  for (const subject of [ids.first, ids.second, ids.account]) await retryBusySubject(subject, "query");
  await until(() => measured(row(ids.first)?.querySelector(".usage-cell")).includes(31) &&
    measured(row(ids.second)?.querySelector(".usage-cell")).includes(73) &&
    measured(row(ids.account)?.querySelector(".usage-cell")).includes(9), "distinct grants render their own measured percentages");
  let current = await state();
  check([ids.first, ids.second, ids.account].every(id => calls(current, id, "usage") === 1) && current.metadataIntact,
    "mixed query duplicated upstream work or changed inventory generation, state or token expiry");

  const beforeCatalog = businessCalls(current);
  dialog = await openQuality(ids.first);
  await until(() => button("开始检测", dialog) && !button("开始检测", dialog).disabled, "credential probe model catalog loads");
  current = await state();
  check(calls(current, ids.first, "models") === 1 && businessCalls(current) === beforeCatalog,
    "opening probe detail did not separate model discovery from explicit business work");
  await closeQuality();
  const more = await openAccountBulkMenu();
  const selectedProbe = await until(() => {
    const action = button("所选账号探针", more);
    return action && !action.disabled && action;
  }, "mixed selected probe action enabled");
  press(selectedProbe);
  selectedProbe.click();
  await until(() => held.probe, "real mixed probe receipt held");
  check(writes.probe.length === 1, "double click submitted a second mixed probe");
  assertTargets(writes.probe[0]);
  assertReceiptTargets(receipts.probe[0]);
  held.probe();
  if (one('.floating-action-menu[aria-label="打开其他批量操作菜单"]')) await closeAccountBulkMenu();
  await settled("probe");
  for (const subject of [ids.first, ids.second, ids.account]) await retryBusySubject(subject, "probe");
  await until(() => outcome(ids.first) === "passed" && outcome(ids.second) === "incorrect" && outcome(ids.account) === "passed", "mixed probe results stay attached to their own grants");
  current = await state();
  check([ids.first, ids.second, ids.account].every(id => calls(current, id, "probe") === 1) && current.metadataIntact,
    "mixed probe duplicated inference or changed inventory state");
  press(button("清除选择", credentialStock()));
  await until(() => !one(".selection-count strong") || one(".selection-count strong").textContent === "0", "mixed selection clears");

  // Subscription metadata uses the credential route. Its revision must not
  // invalidate the same grant's already measured usage or probe observations.
  await control("plan");
  const plan = await until(() => {
    const action = row(ids.first)?.querySelector('button[aria-label^="刷新套餐 "]');
    return action && !action.disabled && action;
  }, "credential plan refresh enabled");
  press(plan);
  plan.click();
  await until(() => held.subscription, "real subscription metadata response held");
  check(writes.subscription.length === 1 && Number.isInteger(writes.subscription[0].revision) && Number.isInteger(writes.subscription[0].generation), "plan refresh omitted its inventory scope or duplicated submission");
  held.subscription();
  await until(() => row(ids.first)?.querySelector('button[aria-label^="刷新套餐 "]')?.getAttribute("aria-label").includes("Pro"), "credential plan badge adopts confirmed metadata");
  current = await state();
  check(current.plan === "pro" && current.metadataIntact && calls(current, ids.first, "subscription") === 2 &&
    measured(row(ids.first).querySelector(".usage-cell")).includes(31) && outcome(ids.first) === "passed",
    "metadata update changed token expiry, inventory membership or authorization-scoped observations");

  const beforeExpiration = businessCalls(current);
  press(row(ids.first).querySelector('.expiration-cell button[aria-label^="编辑 "]'));
  const itemDetail = await until(() => one('[role="dialog"][aria-labelledby="inventory-item-title"]'), "credential expiration opens original details");
  const expiryInput = await until(() => {
    const input = itemDetail.querySelector("#account-manual-expiration");
    return input && !input.disabled && input;
  }, "credential expiration editor loads");
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(expiryInput, "2032-05-06T07:08");
  expiryInput.dispatchEvent(new Event("input", {bubbles: true}));
  const saveExpiry = await until(() => { const action = button("保存到期时间", itemDetail); return action && !action.disabled && action; }, "manual expiration draft enables save");
  press(saveExpiry);
  saveExpiry.click();
  await until(() => held.expiration, "real expiration metadata response held");
  check(writes.expiration.length === 1 && Number.isInteger(writes.expiration[0].revision) && Number.isInteger(writes.expiration[0].generation), "expiration save lost scope or repeated");
  held.expiration();
  await until(() => itemDetail.textContent.includes("到期时间已保存") && !button("关闭", itemDetail)?.disabled, "manual expiration save confirmed");
  press(button("关闭", itemDetail) || button("关闭窗口", itemDetail));
  await until(() => !one('[role="dialog"][aria-labelledby="inventory-item-title"]') && row(ids.first)?.querySelector(".expiration-cell time"), "manual expiration returned to shared row");
  current = await state();
  check(current.manualExpiresAt && Date.parse(row(ids.first).querySelector(".expiration-cell time").dateTime) === Date.parse(current.manualExpiresAt) &&
    businessCalls(current) === beforeExpiration && current.metadataIntact &&
    measured(row(ids.first).querySelector(".usage-cell")).includes(31) && outcome(ids.first) === "passed",
    "manual expiration changed the grant, token expiry, inventory state or observation identity");
  const savedManualExpiration = current.manualExpiresAt;

  // Expired material still exposes read-only history/details. It cannot submit
  // new work or acquire a transport, and never falls back to authentication.
  const expiredBefore = total(current);
  dialog = await openUsage(ids.expired);
  await until(() => button("立即查询", dialog)?.disabled && dialog.textContent.includes("过期"), "expired credential explains disabled query");
  check(!measured(dialog).length, "expired unmeasured credential fabricated zero usage");
  button("立即查询", dialog).click();
  await closeUsage();
  dialog = await openQuality(ids.expired);
  await until(() => button("开始检测", dialog)?.disabled && /过期|不可|没有可用/.test(dialog.textContent), "expired credential preserves read-only probe detail");
  button("开始检测", dialog).click();
  await closeQuality();
  check(total(await state()) === expiredBefore, "expired credential reached upstream");

  const completedQueries = writes.query.length, completedProbes = writes.probe.length;
  dialog = await openUsage(ids.denied);
  const deniedQuery = await until(() => { const action = button("立即查询", dialog); return action && !action.disabled && action; }, "rejected credential allows one explicit observation");
  press(deniedQuery);
  deniedQuery.click();
  await until(() => dialog.textContent.includes("HTTP 401"), "upstream query rejection remains visible");
  check(!measured(dialog).length && writes.query.length === completedQueries + 1, "401 query replayed or acquired another subject's quota");
  await closeUsage();
  dialog = await openQuality(ids.denied);
  const deniedProbe = await until(() => { const action = button("开始检测", dialog); return action && !action.disabled && action; }, "rejected credential model discovery completes");
  press(deniedProbe);
  deniedProbe.click();
  await until(() => dialog.textContent.includes("HTTP 401") && !dialog.querySelector('.probe-candy-result[aria-busy="true"]'), "upstream probe rejection remains visible");
  await closeQuality();
  current = await state();
  check(writes.probe.length === completedProbes + 1 && calls(current, ids.denied, "usage") === 1 && calls(current, ids.denied, "probe") === 1 &&
    calls(current, ids.denied, "subscription") === 1 && calls(current, ids.denied, "subscriptionFallback") === 1 &&
    current.forbidden === 0 && current.jobRequests === 0 && current.unexpectedWrites === 0 && current.metadataIntact,
    "401 observation retried, logged in, refreshed a token or changed local authorization: " +
    JSON.stringify({calls: current.calls[ids.denied], probes: writes.probe.length - completedProbes,
      forbidden: current.forbidden, jobRequests: current.jobRequests, unexpectedWrites: current.unexpectedWrites, metadataIntact: current.metadataIntact}));
  const completedCalls = businessCalls(current);

  root.unmount();
  await control("restart");
  await mount();
  await until(() => measured(row(ids.first).querySelector(".usage-cell")).includes(31) &&
    measured(row(ids.second).querySelector(".usage-cell")).includes(73) && outcome(ids.first) === "passed" && outcome(ids.second) === "incorrect", "server restart reloads persisted typed observations");
  dialog = await openUsage(ids.first);
  await until(() => measured(dialog).includes(31), "reopened usage detail reads persisted cache");
  await closeUsage();
  dialog = await openQuality(ids.second);
  await until(() => dialog.textContent.includes("答案不符"), "reopened probe detail reads recorded outcome");
  await closeQuality();
  current = await state();
  check(current.restarts === 1 && current.manualExpiresAt === savedManualExpiration && businessCalls(current) === completedCalls && current.metadataIntact, "restart or history viewing lost metadata or replayed observations");

  // The repository must advance generation under the same typed ID. Old
  // completed observations cannot become current measurements of the new grant.
  const priorGeneration = current.generation;
  root.unmount();
  await control("generation");
  await mount();
  await until(() => row(ids.first)?.querySelector(".usage-cell button") && row(ids.first)?.querySelector(".quality-state-summary"), "replacement generation exposes observation details");
  check(!measured(row(ids.first).querySelector(".usage-cell")).length && !["passed", "incorrect"].includes(outcome(ids.first)), "old observations were assigned to the replacement grant");
  dialog = await openUsage(ids.first);
  check(!measured(dialog).length, "old detail cache backfilled the replacement generation");
  await closeUsage();
  current = await state();
  check(current.replacements === 1 && current.generation === priorGeneration + 1 && businessCalls(current) === completedCalls && current.metadataIntact,
    "generation replacement changed identity, reexecuted observations or mutated inventory beyond the replacement");
  check(current.accounts === initial.accounts && current.credentials === initial.credentials &&
    current.forbidden === 0 && current.jobRequests === 0 && current.unexpectedWrites === 0, "credential observations created Job state or crossed an unrelated API boundary");
  const stored = JSON.stringify({...localStorage, ...sessionStorage});
  for (const secret of ["synthetic-directory-access-", "synthetic-directory-refresh-", "synthetic-observation-access-", "synthetic-observation-refresh-", "synthetic-observation-account"]) {
    check(!stored.includes(secret), "observation UI stored private authorization material");
  }
  layout();
  root.unmount();
}

run().then(() => native("/capture", {method: "POST", body: JSON.stringify({ok: true})}),
  error => native("/capture", {method: "POST", body: JSON.stringify({ok: false, error: (step + ": " + error.message).slice(0, 1500)})}));
