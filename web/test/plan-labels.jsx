import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import { credentialStock } from "./unified-monitor-controls.js";

const native = window.fetch.bind(window);
const one = (selector, scope = document) => scope?.querySelector(selector);
const rows = () => [...document.querySelectorAll(".accounts-table tr[data-entry-key]")];
const row = key => rows().find(node => node.dataset.entryKey === key);
const dialog = () => one(".rotation-dialog");
const button = (name, scope = dialog()) => [...(scope?.querySelectorAll("button") || [])].find(node => node.textContent.trim() === name);
const ready = () => credentialStock()?.getAttribute("aria-busy") === "false";
const check = (value, message) => { if (!value) throw new Error(message); };
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
const rotationWrites = [];
const existingExpirations = new Map();
let step = "mount", root, loseNextReceipt = false;
const testRecovery = innerWidth === 1440;
const testConflict = innerWidth === 390;
let competingDeadline = "";

window.fetch = async (path, options = {}) => {
  const url = new URL(path, location.href);
  check(url.origin === location.origin, "external request");
  check(!url.pathname.endsWith("/expiration"), "rotation used the separate expiration API");
  if (options.method === "POST" && url.pathname.endsWith("/rotation")) {
    const body = JSON.parse(options.body);
    const {rotationAt, timeZone, account, revision, generation} = body;
    check(typeof rotationAt === "string" && !("instant" in body) && !("expiresAt" in body) && !("manualExpiresAt" in body),
      "rotation write included expiry or client-only receipt metadata");
    if (url.pathname.startsWith("/api/jobs/")) {
      check(typeof account?.rotationAt === "string" && !("manualExpiresAt" in account) &&
        account.rotationAt === rotation("account:" + account.id), "account rotation lost its own baseline");
    } else {
      check(!account && Number.isSafeInteger(revision) && Number.isSafeInteger(generation), "credential rotation lost its version");
    }
    rotationWrites.push({rotationAt, timeZone, submitted: Date.now()});
    if (testConflict && rotationAt === "" && !competingDeadline) {
      competingDeadline = new Date(Date.now() + 72 * 3600000).toISOString();
      const changed = await native(path, {...options, body:JSON.stringify({...body, rotationAt:competingDeadline})});
      check(changed.ok, "second editor did not persist the new deadline");
    }
  }
  if (loseNextReceipt && options.method === "POST" && /\/(rotation|plan-degradation)$/.test(url.pathname)) {
    loseNextReceipt = false;
    const saved = await native(path, options);
    if (!saved.ok) return saved;
    return new Response(JSON.stringify({uncertain:true}), {status:503});
  }
  return native(path, options);
};

async function until(read, label) {
  parent.document.documentElement.dataset.inventoryCheck = step = label;
  for (let n = 0; n < 300; n++) {
    const value = read();
    if (value) return value;
    await pause(20);
  }
  throw new Error(label);
}

function press(node) {
  check(node?.checkVisibility() && !node.disabled && !node.closest("[inert]"), "control unavailable");
  node.focus({preventScroll:true});
  node.click();
}

async function edit(selector, value) {
  const field = await until(() => {
    const node = one(selector, dialog());
    return node?.checkVisibility() && !node.disabled && node;
  }, "edit " + selector);
  const select = field instanceof HTMLSelectElement;
  Object.getOwnPropertyDescriptor(select ? HTMLSelectElement.prototype : HTMLInputElement.prototype, "value").set.call(field, value);
  field.dispatchEvent(new Event(select ? "change" : "input", {bubbles:true}));
  await pause(0);
  check(one(selector, dialog())?.value === value, "draft rejected the chosen value");
}

function layout() {
  check(document.documentElement.scrollWidth <= innerWidth + 1, "page overflow");
  const panel = dialog();
  if (panel) {
    const bounds = panel.getBoundingClientRect();
    check(bounds.left >= -1 && bounds.right <= innerWidth + 1 && panel.scrollWidth <= panel.clientWidth + 1, "rotation dialog overflow");
    return;
  }
  for (const entry of rows()) {
    const cell = one(".account-cell", entry);
    const pills = [...cell.querySelectorAll(".plan-badge, button.plan-lifetime, button.plan-degradation")];
    check(pills.length === 3 && pills[0].matches(".plan-badge") && pills[1].matches(".plan-degradation") && pills[2].matches(".plan-lifetime"), "plan label order changed");
    const capsule = one(".plan-capsule", cell);
    check(capsule?.children.length === 2 && capsule.contains(pills[1]) && capsule.contains(pills[2]) &&
      !capsule.contains(pills[0]), "both actions must share one capsule beside the original plan");
    const icon = one("svg.plan-spark", pills[1]);
    check(pills[1].children.length === 1 && !pills[1].textContent.trim() && icon?.checkVisibility() &&
      icon.getBoundingClientRect().width > 0 && one("path", icon), "degradation toggle was not a visible icon-only button");
    const bounds = cell.getBoundingClientRect();
    const boxes = pills.map(node => node.getBoundingClientRect());
    check(Math.abs(boxes[1].right - boxes[2].left) < 1 && boxes[1].top === boxes[2].top &&
      boxes[1].height === boxes[2].height, "capsule targets split or overlapped");
    check(boxes.every(box => box.width > 0 && box.left >= bounds.left - 1 && box.right <= bounds.right + 1), "plan label overflow");
    check(boxes.every((box, i) => boxes.slice(0,i).every(other => other.right <= box.left + 1 || other.bottom <= box.top + 1)), "overlapping plan labels");
  }
}

async function mount() {
  root = createRoot(one("#root"));
  root.render(<ConfirmationProvider><App/></ConfirmationProvider>);
  await until(() => ready() && rows().length === 5 && rows().every(entry => one("button.plan-lifetime:enabled", entry) && one("button.plan-degradation:enabled", entry)), "load both record types");
  layout();
  checkExpirations();
}

const rotation = key => one("button.plan-lifetime", row(key))?.dataset.rotationAt;
function matches(key, lifetime, degradation) {
  const when = rotation(key), degraded = degradation === "降智";
  const toggle = one("button.plan-degradation:enabled", row(key));
  const mark = one("svg.plan-spark", toggle);
  const symbol = one(degraded ? ".spark-arrow" : ".spark-companion", mark);
  return one("button.plan-lifetime:enabled", row(key))?.textContent.trim().startsWith(lifetime) &&
    (lifetime === "长效" ? when === "" : when?.endsWith("Z") && Number.isFinite(Date.parse(when))) &&
    toggle?.getAttribute("aria-pressed") === String(degraded) && toggle.getAttribute("aria-label")?.endsWith("当前" + degradation) &&
    !toggle.textContent.trim() && mark?.dataset.degraded === String(degraded) &&
    symbol?.getBoundingClientRect().width > 0 && symbol.getTotalLength() > 0 &&
    !one(degraded ? ".spark-companion" : ".spark-arrow", mark);
}
function checkExpirations() {
  for (const [key, {time, source}] of existingExpirations) {
    const cell = one(".expiration-cell", row(key));
    check(Date.parse(one("time", cell)?.dateTime) === Date.parse(time) && one(".expiration-source", cell)?.textContent === source,
      "rotation changed the " + source + " expiration or source");
  }
}
async function settled(key, lifetime, degradation) {
  await until(() => !dialog() && ready() && matches(key, lifetime, degradation), key.split(":")[0] + " " + lifetime + " " + degradation);
  checkExpirations();
}
async function open(key) {
  press(one("button.plan-lifetime", row(key)));
  await until(dialog, "open rotation dialog");
  layout();
}

async function checkDefaultHours() {
  const input = await until(() => one('input[type="number"]', dialog()), "show default hours");
  const preview = Date.parse(one(".rotation-preview time", dialog())?.dateTime);
  check(input.value === "5" && button("5 小时")?.getAttribute("aria-pressed") === "true" &&
    Math.abs(preview - Date.now() - 5 * 3600000) < 11000, "default duration or preview was not five hours");
}

async function run() {
  localStorage.setItem("tosub2.console.theme", new URL(location.href).searchParams.get("theme"));
  await mount();
  const credential = rows().find(entry => entry.dataset.credentialId && row("account:" + entry.dataset.credentialId));
  const accountKey = "account:" + credential.dataset.credentialId, itemKey = credential.dataset.entryKey;
  const peerKey = rows().find(entry => entry.dataset.credentialId && entry !== credential).dataset.entryKey;
  const originals = await native("/fixture/counts").then(response => response.json());
  const defaultRow = key => matches(key, "轮转", "不降智") && rotation(key) === originals.defaults[key];
  check(rows().every(entry => defaultRow(entry.dataset.entryKey)), "a new row did not rotate five hours from creation");
  existingExpirations.set(accountKey, {time:originals.manual, source:"手动"});
  existingExpirations.set(itemKey, {time:originals.subscription, source:"套餐"});
  checkExpirations();

  await open(accountKey);
  press(button("按小时"));
  await checkDefaultHours();
  await edit('input[type="number"]', "0");
  check(one('button[type="submit"]', dialog()).disabled, "accepted zero hours");
  await edit('input[type="number"]', "1.5");
  check(one('button[type="submit"]', dialog()).disabled, "accepted a fractional hour");
  await edit('input[type="number"]', "99999999");
  check(one('button[type="submit"]', dialog()).disabled && one("#rotation-warning", dialog()), "accepted an unrepresentable date");
  press(button("5 小时"));
  await until(() => one('input[type="number"]', dialog()).value === "5", "5 hour preset");
  press(one('button[aria-label="增加一小时"]', dialog()));
  await until(() => one('input[type="number"]', dialog()).value === "6", "hour stepper");
  const presetTime = one(".rotation-preview time", dialog()).textContent;
  press(button("指定时间"));
  await until(() => one('input[type="date"]', dialog()), "fine tune the preset");
  check(one(".rotation-preview time", dialog()).textContent === presetTime, "changing modes reset the preview");
  press(one(".rotation-days button:nth-child(2)", dialog()));
  await edit('select[aria-label="分钟"]', "17");
  const chosenTime = one(".rotation-preview time", dialog()).textContent;
  press(button("按小时"));
  await until(() => one('input[type="number"]', dialog())?.value === "6", "retain hours draft");
  press(button("1 小时"));
  await until(() => one('input[type="number"]', dialog()).value === "1", "change the relative draft");
  press(button("指定时间"));
  await until(() => one('select[aria-label="分钟"]', dialog())?.value === "17", "retain calendar draft");
  check(one(".rotation-preview time", dialog()).textContent === chosenTime, "relative edit overwrote an explicit calendar draft");
  press(button("取消"));
  await settled(accountKey, "轮转", "不降智");
  check(defaultRow(accountKey), "cancel restarted the default reminder");
  check(document.activeElement === one("button.plan-lifetime", row(accountKey)), "cancel lost focus");
  check(!rotationWrites.length, "cancelled draft was submitted");

  press(one("button.plan-degradation", row(accountKey)));
  await settled(accountKey, "轮转", "降智");
  check(rotation(accountKey) === originals.defaults[accountKey], "star toggle restarted the reminder");
  await until(() => document.activeElement === one("button.plan-degradation", row(accountKey)), "toggle focus restoration");
  await open(accountKey);
  press(button("按小时"));
  await edit('input[type="number"]', "7");
  layout();
  loseNextReceipt = testRecovery;
  press(one('button[type="submit"]', dialog()));
  if (testRecovery) {
    const retry = await until(() => ready() && button("按原值重存")?.matches(":enabled") && button("按原值重存"), "hour readback");
    check(one('button[type="submit"]', dialog()).disabled && !one(".rotation-preview, .rotation-note", dialog()) &&
      rotationWrites.length === 1, "unconfirmed write had a new live preview or was replayable");
    checkExpirations();
    await pause(300);
    press(retry);
  }
  await settled(accountKey, "轮转", "降智");
  await until(() => document.activeElement === one("button.plan-lifetime", row(accountKey)), "save focus restoration");
  const hours = rotationWrites[0];
  if (testRecovery) check(rotationWrites[1].rotationAt === hours.rotationAt, "retry moved the original reminder");
  check(hours?.rotationAt.endsWith("Z") && Math.abs(Date.parse(hours.rotationAt) - hours.submitted - 7 * 3600000) < 61000 &&
    Date.parse(rotation(accountKey)) === Date.parse(hours.rotationAt), "relative hours did not become a fixed UTC deadline");
  check(defaultRow(itemKey), "account edit leaked into matching credential");

  press(one('.select-cell input[type="checkbox"]', row(itemKey)));
  await until(() => one(".select-cell input", row(itemKey))?.checked, "select credential");
  await open(itemKey);
  check(dialog().textContent.includes("directory-workspace-00"), "same-email credential missing workspace");
  press(button("指定时间"));
  const target = new Date();
  const pastRotation = innerWidth === 320;
  target.setDate(target.getDate() + (pastRotation ? -10 : 10));
  target.setHours(9, 5, 0, 0);
  const date = [target.getFullYear(), target.getMonth() + 1, target.getDate()].map(n => String(n).padStart(2,"0")).join("-");
  await edit('input[type="date"]', date);
  await edit('select[aria-label="小时"]', "09");
  await edit('select[aria-label="分钟"]', "05");
  check(one(".rotation-preview", dialog()).textContent.includes("已到轮转时间") === pastRotation, "wrong local reminder preview");
  layout();
  press(one('button[type="submit"]', dialog()));
  await settled(itemKey, "轮转", "不降智");
  const lifetime = one("button.plan-lifetime", row(itemKey));
  check(lifetime.closest(".plan-capsule").dataset.due === String(pastRotation) && lifetime.title.includes("已到轮转时间") === pastRotation,
    "rotation reminder did not indicate a past deadline");
  const absolute = rotationWrites.at(-1);
  check(absolute?.rotationAt === date + "T09:05" && absolute.timeZone === Intl.DateTimeFormat().resolvedOptions().timeZone &&
    Date.parse(rotation(itemKey)) === target.getTime(), "wall time or browser time zone changed");
  loseNextReceipt = testRecovery;
  press(one("button.plan-degradation", row(itemKey)));
  if (testRecovery) {
    const retry = await until(() => ready() && button("按原值重存", row(itemKey))?.matches(":enabled") && button("按原值重存", row(itemKey)), "credential label readback");
    check(one("button.plan-degradation", row(itemKey)).disabled, "unknown label was reversible before review");
    press(retry);
  }
  await settled(itemKey, "轮转", "降智");
  check(one(".select-cell input", row(itemKey))?.checked, "display metadata edit cleared credential selection");

  root.unmount();
  await mount();
  check(matches(accountKey, "轮转", "降智") && matches(itemKey, "轮转", "降智") && defaultRow(peerKey) &&
    Date.parse(rotation(accountKey)) === Date.parse(hours.rotationAt) && Date.parse(rotation(itemKey)) === target.getTime(), "reload lost independent saved values");
  await open(accountKey);
  check(one('input[type="date"]', dialog())?.value && one('button[type="submit"]', dialog())?.disabled, "saved rotation was not prefilled");
  const savedTime = one(".rotation-preview time", dialog()).textContent;
  press(button("按小时"));
  await until(() => button("5 小时"), "show presets for saved date");
  press(button("指定时间"));
  await until(() => one('input[type="date"]', dialog()), "return to saved time");
  check(one(".rotation-preview time", dialog()).textContent === savedTime, "browsing presets replaced the saved time");
  press(button("按小时"));
  press(await until(() => button("5 小时"), "change saved rotation to a preset"));
  await until(() => one('input[type="number"]', dialog()).value === "5", "choose a replacement preset");
  const replacement = one(".rotation-preview time", dialog()).textContent;
  press(button("指定时间"));
  await until(() => one('input[type="date"]', dialog()), "fine tune replacement preset");
  check(one(".rotation-preview time", dialog()).textContent === replacement &&
    !one('button[type="submit"]', dialog()).disabled, "saved rotation prevented fine tuning a new preset");
  press(button("切换为长效"));
  if (testConflict) {
    const review = await until(() => ready() && button("核对最新值"), "review a concurrent change");
    check(button("切换为长效").disabled && one('button[type="submit"]', dialog()).disabled &&
      Date.parse(rotation(accountKey)) === Date.parse(competingDeadline), "stale clear overwrote the newer deadline");
    checkExpirations();
    press(review);
    await until(() => !button("切换为长效").disabled, "explicitly accept the new baseline");
    press(button("切换为长效"));
  }
  await settled(accountKey, "长效", "降智");
  check(rotationWrites.length === (testRecovery || testConflict ? 4 : 3) && rotationWrites.at(-1).rotationAt === "", "switch to long-term did not explicitly clear the deadline");
  await open(accountKey);
  await checkDefaultHours();
  press(button("取消"));
  await settled(accountKey, "长效", "降智");
  loseNextReceipt = innerWidth === 320;
  press(one("button.plan-degradation", row(accountKey)));
  if (innerWidth === 320) {
    const dismiss = await until(() => ready() && button("按原值重存", row(accountKey))?.matches(":enabled") &&
      button("结束核对", row(accountKey)), "review a lost icon receipt");
    press(dismiss);
    await until(() => document.activeElement === one("button.plan-degradation", row(accountKey)), "dismissal lost icon focus");
  }
  await settled(accountKey, "长效", "不降智");
  check(matches(itemKey, "轮转", "降智") && defaultRow(peerKey), "reverting account changed credential labels");
  if (innerWidth === 320) {
    await open(itemKey);
    press(button("切换为长效"));
    await settled(itemKey, "长效", "降智");
    root.unmount();
    await mount();
    check(matches(accountKey, "长效", "不降智") && matches(itemKey, "长效", "降智"), "rotation clears did not survive reload");
  }
  layout();
  root.unmount();
}

run().then(() => native("/capture", {method:"POST", body:JSON.stringify({ok:true})}),
  error => native("/capture", {method:"POST", body:JSON.stringify({ok:false, error:step + ": " + error.message})}));
