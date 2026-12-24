// Exercise the production App and Go handlers. Only delivery of an already
// accepted response is held, so neither import nor its receipt is simulated.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import {
  credentialStock, importShell, visibleImportPane, applyDirectoryFilters,
  assertDirectoryType, accountBulkActions, openAccountBulkMenu, closeAccountBulkMenu,
} from "./unified-monitor-controls.js";

const native = window.fetch.bind(window);
const one = selector => document.querySelector(selector);
const all = selector => [...document.querySelectorAll(selector)];
const button = (name, scope = document) => [...scope.querySelectorAll("button")].find(node =>
  node.textContent.trim() === name || node.getAttribute("aria-label") === name || node.title === name);
const rows = type => all('.accounts-table tbody tr[data-entry-type' + (type ? '="' + type + '"' : "") + "]");
const ready = () => credentialStock()?.getAttribute("aria-busy") === "false" && !one(".accounts-table-frame")?.inert;
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
const check = (ok, message) => { if (!ok) throw new Error(message); };
const accountEmail = "unified-import-account@example.invalid";
const credentialEmail = "unified-import-credential@example.invalid";
const password = "Synthetic-Unified-Password!";
const accountText = accountEmail + "----" + password;
const held = {}, writes = {account: 0, credential: 0};
let step = "mount";

window.fetch = async (path, options = {}) => {
  const url = new URL(path, location.href);
  check(url.origin === location.origin, "external request from isolated import fixture");
  const kind = options.method === "POST" &&
    ({"/api/jobs/batch": "account", "/api/inventory/imports": "credential"})[url.pathname];
  if (!kind) return native(path, options);
  writes[kind]++;
  const response = await native(path, options);
  const bytes = await response.text();
  if (writes[kind] !== 1) return new Response(bytes, {status: response.status, headers: response.headers});
  return new Promise(resolve => {
    held[kind] = () => resolve(new Response(bytes, {status: response.status, headers: response.headers}));
  });
};

async function until(test, label) {
  step = label;
  parent.document.documentElement.dataset.inventoryCheck = label;
  for (let n = 0; n < 300; n++) {
    const value = test();
    if (value) return value;
    await pause(20);
  }
  throw new Error(label);
}

function press(node) {
  check(node && !node.disabled && node.checkVisibility() && !node.closest("[inert]"), "unavailable control during " + step);
  node.focus();
  node.click();
}

function edit(node, value) {
  check(node, "missing field during " + step);
  const prototype = node instanceof HTMLSelectElement ? HTMLSelectElement.prototype :
    node instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(prototype, "value").set.call(node, value);
  node.dispatchEvent(new Event(node instanceof HTMLSelectElement ? "change" : "input", {bubbles: true}));
}

function checkShell() {
  const shell = importShell();
  check(shell && all('[role="dialog"]').filter(node => node.checkVisibility()).length === 1, "import opened multiple dialogs");
  check(!shell.querySelector("form form"), "credential lookup is nested in the account form");
  check(!shell.querySelector('.inventory-import-panel[role="dialog"]'), "embedded credential pane owns a second dialog");
  check(document.documentElement.scrollWidth <= innerWidth + 1, "import viewport overflow at " + innerWidth);
  return shell;
}

function checkDirectory() {
  check(all(".accounts-table").length === 1 && !one(".stock-table") && !one(".inventory-page"), "import returned to a separate inventory list");
  check(all('[aria-label="账号批量操作"]').length === 1 && accountBulkActions() &&
    !one('[aria-label="纯凭证批量操作"]') && !one(".quality-toolbar"), "import split the shared toolbar");
  check(document.documentElement.scrollWidth <= innerWidth + 1, "directory viewport overflow at " + innerWidth);
}

async function openImport() {
  press(button("批量导入", credentialStock()));
  await until(importShell, "shared import shell opens");
  return checkShell();
}

async function format(value) {
  const picker = importShell()?.querySelector('select[aria-label="导入格式"]');
  check(picker && !picker.disabled, "format unavailable during " + step);
  edit(picker, value);
  await until(() => picker.value === value && (value === "credential-json" ? visibleImportPane() :
    !visibleImportPane() && importShell()?.querySelector('form[aria-label="账号资料导入"]')?.checkVisibility()), "format " + value);
  checkShell();
  return picker;
}

function credentialFile() {
  return new File([JSON.stringify({
    type: "codex", client_id: "app_EMoamEEZ73f0CkXaXp7hrann", email: credentialEmail,
    chatgpt_user_id: "unified-import-user", account_id: "unified-import-workspace",
    access_token: "synthetic-unified-access", refresh_token: "synthetic-unified-refresh",
    expired: "2099-01-01T00:00:00Z",
  })], "unified-credential.json", {type: "application/json"});
}

async function queueCredential() {
  const pane = visibleImportPane(), input = pane?.querySelector('input[type="file"]');
  check(input && !input.disabled, "credential file picker unavailable");
  const transfer = new DataTransfer();
  transfer.items.add(credentialFile());
  input.files = transfer.files;
  input.dispatchEvent(new Event("change", {bubbles: true}));
  return await until(() => {
    const submit = button("导入 1 个账号", pane);
    return pane.querySelectorAll('[aria-label="待导入文件"] li').length === 1 && submit && !submit.disabled && submit;
  }, "credential preview counts one account");
}

async function counts() {
  const response = await native("/fixture/counts");
  check(response.ok, "fixture state could not be read");
  return response.json();
}

async function run() {
  localStorage.setItem("tosub2.console.theme", new URL(location.href).searchParams.get("theme"));
  sessionStorage.removeItem("tosub2.account-directory-type");
  history.replaceState(null, "", "#accounts");
  const root = createRoot(one("#root"));
  root.render(<ConfirmationProvider><App/></ConfirmationProvider>);
  await until(() => ready() && rows("account").length === 1, "initial unified directory");
  await assertDirectoryType("all");
  check(rows().length === 1, "unexpected initial credential");
  checkDirectory();

  // Successful account imports must also escape an old credential/search filter.
  await applyDirectoryFilters({type: "credentials", q: "unmatched-before-account-import"});
  await until(() => ready() && rows().length === 0, "old credential filter applied");
  let shell = await openImport();
  await format("account");
  edit(shell.querySelector("#batch-input"), accountText);
  await until(() => shell.querySelector("#batch-input").value === accountText, "account draft entered");
  await format("credential-json");
  const oldPane = visibleImportPane(), hiddenCredentialSubmit = await queueCredential();
  await format("account");
  check(shell.querySelector("#batch-input").value === accountText, "format switch discarded the account draft");
  // Inactive panes omit their file picker while retaining selection state.
  // The review stage and restored queue below verify that state, rather than
  // requiring hidden controls to remain in the DOM.
  check(oldPane.isConnected && oldPane.hidden && oldPane.dataset.stage === "review", "format switch discarded the queued credential");
  hiddenCredentialSubmit.click();
  await pause(20);
  check(writes.credential === 0 && (await counts()).credentialImports === 0, "hidden credential pane submitted a batch");
  await format("credential-json");
  const restoredCredentialSubmit = button("导入 1 个账号", oldPane);
  check(visibleImportPane() === oldPane && oldPane.querySelectorAll('[aria-label="待导入文件"] li').length === 1 &&
    oldPane.querySelector(".inventory-import-file-name")?.textContent === "unified-credential.json" &&
    restoredCredentialSubmit && !restoredCredentialSubmit.disabled, "same import scope did not restore its file queue");
  await format("account");

  const accountForm = shell.querySelector('form[aria-label="账号资料导入"]');
  const accountSubmit = accountForm.querySelector('button[type="submit"]');
  press(accountSubmit);
  accountSubmit.click();
  await until(() => held.account && shell.querySelector('select[aria-label="导入格式"]')?.disabled, "account receipt held after durable submission");
  check(writes.account === 1, "account double click replayed import");
  const accountPicker = shell.querySelector('select[aria-label="导入格式"]');
  edit(accountPicker, "credential-json");
  await until(() => accountPicker.value === "account" && !visibleImportPane(), "pending account import rejects programmatic format switch");
  hiddenCredentialSubmit.click();
  checkShell();
  const accountAccepted = await counts();
  check(accountAccepted.accountImports === 1 && accountAccepted.accounts === 2 && accountAccepted.credentials === 0 &&
    accountAccepted.credentialImports === 0, "held account response did not preserve the real write boundary");
  held.account();
  await until(() => !importShell() && ready() && rows("account").length === 2, "account receipt closes shell and reveals imported records");
  await assertDirectoryType("all");
  check(rows().length === 2 && rows().some(row => row.textContent.includes(accountEmail)), "account import retained the old filter");

  shell = await openImport();
  await format("credential-json");
  check(visibleImportPane() !== oldPane && !visibleImportPane().querySelector('[aria-label="待导入文件"] li'), "new import scope inherited a previous file queue");
  press(button("关闭", visibleImportPane()));
  await until(() => !importShell(), "empty new scope closes");

  // A credential import must reveal both types after an account/search filter.
  await applyDirectoryFilters({type: "accounts", q: accountEmail});
  await until(() => ready() && rows().length === 1, "old account filter applied");
  shell = await openImport();
  await format("account");
  edit(shell.querySelector("#batch-input"), "must-not-import@example.invalid----" + password);
  await pause(0);
  const hiddenAccountForm = shell.querySelector('form[aria-label="账号资料导入"]');
  await format("credential-json");
  const credentialSubmit = await queueCredential();
  press(credentialSubmit);
  credentialSubmit.click();
  await until(() => held.credential && visibleImportPane()?.dataset.stage === "saving" &&
    shell.querySelector('select[aria-label="导入格式"]')?.disabled, "credential receipt held after durable submission");
  check(writes.credential === 1, "credential double click replayed import");
  const credentialPicker = shell.querySelector('select[aria-label="导入格式"]');
  edit(credentialPicker, "account");
  await until(() => credentialPicker.value === "credential-json" && visibleImportPane()?.dataset.stage === "saving", "pending credential import rejects programmatic format switch");
  hiddenAccountForm.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true}));
  checkShell();
  const credentialAccepted = await counts();
  check(credentialAccepted.accountImports === 1 && credentialAccepted.credentialImports === 1 &&
    credentialAccepted.accounts === 2 && credentialAccepted.credentials === 1, "hidden account form submitted or credential import created a Job");
  held.credential();
  await until(() => !importShell() && !visibleImportPane() && ready() && rows("account").length === 2 &&
    rows("credential").length === 1, "credential receipt reveals both types in one list");
  await assertDirectoryType("all");
  checkDirectory();
  const credential = rows("credential")[0];
  check(credential.textContent.includes(credentialEmail), "imported credential is missing");
  for (const row of rows()) {
    check([...row.querySelectorAll(".row-primary-actions button")].map(node => node.textContent.trim()).join(",") === "重登授权,重置 2FA,删除" &&
      [...row.querySelectorAll(".row-utility-actions button")].map(node => node.textContent.trim()).join(",") === "上传,日志,更多", "mixed rows use different action layouts");
  }
  for (const selector of [".row-primary-actions .relogin", ".row-totp-button"]) {
    const action = credential.querySelector(selector);
    check(action?.disabled, "credential account-only control is missing or enabled");
    action.click();
  }
  check(credential.querySelector(".operation-type-cell")?.textContent.trim() === "—", "credential acquired an account operation type");
  await until(() => one('.nav-link[title="账号管理"] .nav-count')?.textContent.trim() === "3", "navigation count includes both record types");
  const more = await openAccountBulkMenu();
  for (const name of ["全部账号探针", "所选账号探针", "探针设置"]) check(button(name, more), "shared menu lost " + name);
  await closeAccountBulkMenu();
  press(credential.querySelector(".row-logs-button"));
  const detail = await until(() => one('[role="dialog"][aria-labelledby="inventory-item-title"]'), "credential logs opens original detail");
  check(button("下载原始导入材料", detail) && button("下载本地当前授权", detail), "credential detail lost its downloads");
  press(button("关闭", detail) || button("关闭窗口", detail));
  await until(() => !one('[role="dialog"][aria-labelledby="inventory-item-title"]'), "credential detail closes");

  const stored = JSON.stringify({...localStorage, ...sessionStorage});
  for (const material of [password, "synthetic-unified-access", "synthetic-unified-refresh"]) {
    check(!stored.includes(material), "private import material entered browser storage");
  }
  check(!sessionStorage.getItem("tosub2.inventory.pending-import"), "successful credential receipt remained pending");
  const final = await counts();
  check(writes.account === 1 && writes.credential === 1 && final.accountImports === 1 && final.credentialImports === 1 &&
    final.unexpectedWrites === 0 && final.legacyLists === 0 && final.jobItemRequests === 0 &&
    final.accounts === 2 && final.credentials === 1, "unified import crossed a write, list, or domain boundary");
  root.unmount();
}

run().then(() => native("/capture", {method: "POST", body: JSON.stringify({ok: true})}),
  error => native("/capture", {method: "POST", body: JSON.stringify({ok: false, error: (step + ": " + error.message).slice(0, 1500)})}));
