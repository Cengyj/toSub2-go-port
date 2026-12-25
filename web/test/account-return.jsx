// Behavior only. The test server accepts exactly one move and one restore
// of a synthetic record. Discard responses only after it has acknowledged
// each commit. A dropped reply and a failed verification are independent.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import { applyDirectoryFilters, assertDirectoryType, openInventoryRecords } from "./unified-monitor-controls.js";

const native = window.fetch.bind(window);
const one = selector => document.querySelector(selector);
const all = selector => [...document.querySelectorAll(selector)];
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
const total = n => one(".nav-count")?.textContent.trim() === String(n);
const loaded = () => one('.accounts-section[aria-busy="false"]') && !one(".accounts-table-frame").inert;
const narrow = () => document.documentElement.scrollWidth <= window.innerWidth + 1;
let step = "mount", posts = 0, wrong = 0, summaries = 0, details = 0, historyReads = 0, monitorReads = 0, monitorSnapshot = null, loseRead = false;
const check = (ok, label) => { if (!ok) throw new Error(label); };
async function until(predicate, label) {
  step = label;
  parent.document.documentElement.dataset.inventoryCheck = label;
  for (let i=0; i<250; i++) {
    if (predicate()) return;
    await pause(20);
  }
  throw new Error(label);
}
function press(node, duplicate = false) {
  check(node && !node.disabled && !node.closest("[inert]"), "unavailable control");
  node.focus();
  node.click();
  if (duplicate) node.click();
}
async function go(page, label) {
  const menu = one(".mobile-menu-button");
  if (menu.getClientRects().length) {
    press(menu);
    await until(() => one(".mobile-nav-open") && one("#main-navigation").contains(document.activeElement), "drawer focus");
  }
  press(one('.nav-link[title="' + label + '"]'));
  await until(() => location.hash === "#"+page && !one(".mobile-nav-open") &&
    one(".nav-link.active")?.title === label, "navigation "+page);
}
function type(selector, text) {
  const el = one(selector);
  el.focus();
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(el, text);
  el.dispatchEvent(new Event("input", {bubbles:true}));
}
function chooseTarget(value) {
  const radio = one('[role="radiogroup"][aria-label="目标服务"] input[type="radio"][name="pool-monitor-target"][value="' + value + '"]');
  check(radio && !radio.matches(":disabled"), "unavailable monitor target");
  press(radio);
}
const selectedTarget = () => one('[role="radiogroup"][aria-label="目标服务"] input[type="radio"][name="pool-monitor-target"]:checked');
const currentPolicy = target => one('[aria-label="统一监控策略"][data-target="' + target + '"][data-fresh="true"]');
const uncertain = () => all(".global-notice.warning").some(item => item.textContent.includes("尚未确认") && item.textContent.includes("勿重复提交"));
const recent = () => one(".trash-row-actions .secondary-button");

window.fetch = async (path, options = {}) => {
  const url = new URL(path, location.href), method = options.method || "GET";
  if (url.origin !== location.origin || !url.pathname.startsWith("/api/")) {
    wrong++;
    throw new Error("external request");
  }
  const directoryQuery = method === "POST" && url.pathname === "/api/account-directory/query";
  if (method !== "GET" && !directoryQuery) {
    const expected = ["/api/account-trash/move", "/api/account-trash/restore"][posts];
    if (method !== "POST" || url.pathname !== expected) {
      wrong++;
      throw new Error("unexpected command");
    }
    ++posts;
    const response = await native(path, options);
    if (!response.ok || (await response.json()).outcome !== "completed") {
      wrong++;
      throw new Error("commit failed");
    }
    loseRead = true;
    throw new TypeError("synthetic lost reply");
  }
  if (url.pathname === "/api/account-directory/summary") summaries++;
  if (url.pathname === "/api/account-directory" || directoryQuery) details++;
  if (["/api/jobs","/api/jobs/query","/api/account-summary","/api/inventory/items"].includes(url.pathname)) {
    wrong++;
    throw new Error("duplicate domain list alongside the directory");
  }
  if (["/api/inventory/runs","/api/inventory/automatic-target"].includes(url.pathname)) {
    wrong++;
    throw new Error("legacy monitor read beside unified monitor");
  }
  if (url.pathname === "/api/pool-monitor/runs" && url.searchParams.get("target")==="sub2api" &&
      url.searchParams.get("operationId")==="" && url.searchParams.get("pageSize")==="15") historyReads++;
  if (loseRead && url.pathname === "/api/account-trash") {
    loseRead = false;
    throw new TypeError("synthetic failed readback");
  }
  const response = await native(path, options);
  if (url.pathname === "/api/pool-monitor") {
    const value = await response.clone().json();
    check(response.ok && value.editorVersion === 3 && value.version === 3 && Number.isSafeInteger(value.cpaRevision) &&
      ["sub2api","cpa"].every(target => value.automationPolicies?.[target] && value.inventoryPolicies?.[target]),
      "incomplete unified monitor response");
    monitorReads++;
    monitorSnapshot = {revision:value.revision,target:value.target,enabled:value.enabled,
      automationPolicies:value.automationPolicies,inventoryPolicies:value.inventoryPolicies};
  }
  return response;
};

function mount() {
  const root = createRoot(one("#root"));
  root.render(<ConfirmationProvider><App/></ConfirmationProvider>);
  return root;
}
async function confirm(label) {
  await until(() => one("#confirmation-title")?.textContent === label && one('[role="dialog"]').contains(document.activeElement), "confirm focus");
  press(one('[role="dialog"] .primary-button'), true);
}
async function run() {
  const theme = new URL(location.href).searchParams.get("theme");
  localStorage.setItem("tosub2.console.theme", theme);
  history.replaceState(null, "", "#accounts");
  let root = mount();
  await until(() => loaded() && total(45), "first directory page");
  await assertDirectoryType("all");
  check(all(".accounts-table").length===1 && !one(".stock-table") && !one('.nav-link[title="凭证管理"]'),
    "duplicate table or inventory navigation");
  const move = () => one("button.delete-button.bulk-button");
  press(one('[data-entry-type="account"] input[type="checkbox"]'));
  await until(() => move() && !move().disabled, "select for move");
  press(move(),true);
  await confirm("移入回收站");
  await until(() => uncertain() && !loseRead && total(44), "move lost response");
  check(posts===1 && move().disabled, "move replay or missing interlock");
  await go("trash","回收站");
  await until(() => recent() && !recent().disabled && total(44), "verify move");
  check(all("tr[data-trash-id]").length===1 && narrow(), "trash membership or overflow");
  type(".trash-search input", "absent@example.test");
  await until(() => !recent(), "trash empty filter");
  type(".trash-search input", "");
  await until(() => recent() && !recent().disabled, "trash restore available");
  press(recent(),true);
  await confirm("恢复账号");
  await until(() => posts===2 && uncertain() && !loseRead && total(45) && recent()?.disabled, "restore lost response");
  check(!one(".global-notice.success"), "unverified result marked successful");
  await until(() => one(".trash-page .global-notice.warning") && !one(".trash-list .card-header button")?.disabled, "failed read kept previous list");
  press(one(".trash-list .card-header button"));
  await until(() => !recent() && one(".trash-empty")?.textContent.includes("回收站为空"), "recheck without resubmitting");
  const before=details;
  for (const [page,label,selector] of [["settings","服务配置",".configuration-page"],["monitor","号池监控",".monitor-page"]]) {
    const prior=summaries;
    await go(page,label);
    await until(() => one(selector)?.getClientRects().length && summaries>prior && total(45), "summary "+page);
    check(narrow() && details===before, "hidden detail or page overflow");
  }
  await go("accounts","账号管理");
  await until(() => loaded() && total(45),"directory return");
  await applyDirectoryFilters({type:"credentials"});
  await until(() => loaded() && total(45) && !one('[data-entry-type="account"]') && !one('[data-entry-type="credential"]'),
    "credential filter mixed account rows");
  check(narrow() && !one(".stock-table") && !one("#inventory-tab-runs") && !one(".rf-page"),
    "credential filter overflow or duplicate policy/history entry");
  await applyDirectoryFilters({type:"accounts"});
  await until(() => loaded() && total(45) && all('[data-entry-type="account"]').length===20,"account filter did not restore account rows");
  const beforeMonitorDetails = details;
  await go("monitor","号池监控");
  await openInventoryRecords("sub2api");
  check(!one('select[aria-label="监控模式"]') && !one('select[aria-label="记录目标"]') && !one('select[aria-label="目标服务"]') &&
    all('[role="radiogroup"][aria-label="目标服务"]').length===1 &&
    all('[role="radiogroup"][aria-label="目标服务"] input[type="radio"][name="pool-monitor-target"]').length===2 &&
    selectedTarget()?.value==="sub2api", "unified history target mismatch or duplicate selector");
  const config=one("#pool-monitor-config-tab"), records=one("#pool-monitor-records-tab");
  records.focus();
  records.dispatchEvent(new KeyboardEvent("keydown", {key:"ArrowRight",bubbles:true}));
  await until(() => document.activeElement===config && config.getAttribute("aria-selected")==="true", "monitor keyboard order");
  await until(() => currentPolicy("sub2api") && one(".policy-guide") && monitorSnapshot, "unified policy default");
  check(narrow(), "policy overflow");
  const applied = JSON.stringify(monitorSnapshot);
  const appliedSummary = one("#monitor-target-help > span").textContent;
  chooseTarget("cpa");
  await until(() => selectedTarget()?.value==="cpa" && currentPolicy("cpa") && one("#monitor-target-help").textContent.includes("未应用的草稿"), "browse CPA without applying");
  check(posts===2 && JSON.stringify(monitorSnapshot)===applied && one("#monitor-target-help > span").textContent===appliedSummary && narrow(),
    "target browsing applied a policy, changed saved settings or overflowed");
  chooseTarget("sub2api");
  await until(() => selectedTarget()?.value==="sub2api" && currentPolicy("sub2api") && !one("#monitor-target-help").textContent.includes("未应用的草稿"), "return to saved target");
  check(posts===2 && JSON.stringify(monitorSnapshot)===applied && details===beforeMonitorDetails,
    "target return wrote settings or read hidden account details");
  config.focus();
  config.dispatchEvent(new KeyboardEvent("keydown", {key:"End",bubbles:true}));
  await until(() => document.activeElement===records && records.getAttribute("aria-selected")==="true", "monitor keyboard last tab");
  records.dispatchEvent(new KeyboardEvent("keydown", {key:"Home",bubbles:true}));
  await until(() => document.activeElement===config && config.getAttribute("aria-selected")==="true", "monitor keyboard first tab");
  config.dispatchEvent(new KeyboardEvent("keydown", {key:"ArrowRight",bubbles:true}));
  await until(() => document.activeElement===records && records.getAttribute("aria-selected")==="true" &&
    historyReads>0 && all(".rf-row").length===15, "target history and keyboard wrap");
  press(one(".rf-row"));
  await until(() => one(".rf-item--open"), "expand run");
  check(narrow(), "expanded run overflow");
  type(".rf-filter input", "local-00000000");
  await until(() => one('.rf-filter [aria-label="清除筛选"]'), "run draft");
  press(one('.rf-filter button[type="submit"]'));
  await until(() => all(".rf-row").length===1 && one(".rf-item")?.dataset.operationId==="local-00000000", "run filter");
  press(one('.rf-filter [aria-label="清除筛选"]'));
  await until(() => all(".rf-row").length===15 && document.activeElement===one(".rf-filter input"), "reset run filter");
  check(details===beforeMonitorDetails && monitorReads>0 && posts===2, "monitor history read hidden details or submitted a command");
  root.unmount();
  history.replaceState(null, "", "#accounts");
  root=mount();
  await until(() => loaded() && total(45) && all('[data-entry-type="account"]').length===20, "reload after lost reply");
  await assertDirectoryType("all");
  await pause(2200);
  check(posts===2 && wrong===0 && document.documentElement.dataset.theme===theme, "duplicate, unexpected request or theme change");
  root.unmount();
}
const finish = (ok,error="") => native("/capture",{method:"POST",body:JSON.stringify({ok,error})});
run().then(()=>finish(true),err=>finish(false,step+" / "+(err.message.length<70?err.message:"failed")));
