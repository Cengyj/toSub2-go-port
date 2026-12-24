// Production App, native fetch, isolated Go endpoints and synthetic policies.
// Simulate transport loss and a competing browser using the same local handler.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import { selectedMonitorTarget as target, chooseMonitorTarget } from "./unified-monitor-controls.js";
history.replaceState(null, "", location.pathname + location.search + "#monitor");
localStorage.setItem("tosub2.console.theme", new URL(location.href).searchParams.get("theme"));
const nativeFetch = window.fetch.bind(window);
const trace = window.parent.unifiedMonitorTrace ||= {attempts:[], successes:[], phase:0};
let nextFault = "";
window.fetch = async (raw, options = {}) => {
  const url = new URL(raw, location.href), method = options.method || "GET";
  if (method !== "POST" || url.pathname !== "/api/pool-monitor") return nativeFetch(raw, options);
  trace.attempts.push(JSON.parse(options.body));
  const fault = nextFault; nextFault = "";
  if (fault === "failed" || fault === "conflict") return new Response(JSON.stringify({error:"synthetic rejected save", outcome:"failed", uncertain:false}),
    {status:fault === "conflict" ? 409 : 400, headers:{"Content-Type":"application/json"}});
  if (fault === "unsent") throw new Error("synthetic request lost before commit");
  if (fault === "competing") {
    // The original request never arrives. Another window saves the same
    // inventory values at the same revision but a different relogin rule.
    const other=JSON.parse(options.body);
    other.automationPolicy.cooldownMinutes=31;
    const committed=await nativeFetch(raw,{...options,body:JSON.stringify(other)});
    if (committed.ok) trace.successes.push(await committed.json());
    throw new Error("synthetic original request lost");
  }
  const response = await nativeFetch(raw, options);
  if (response.ok) trace.successes.push(await response.clone().json());
  if (fault === "lost") throw new Error("synthetic lost response after commit");
  return response;
};
createRoot(document.getElementById("root")).render(<ConfirmationProvider><App /></ConfirmationProvider>);

const one = selector => document.querySelector(selector);
const label = name => one('[aria-label="' + name + '"]');
const panel = () => one(".monitor-page");
const editorPanel = () => label("统一监控策略");
const field = name => one('.monitor-page [name="' + name + '"]');
const button = (text, parent=document) => [...parent.querySelectorAll("button")].find(node => node.getClientRects().length &&
  (node.textContent.trim() === text || node.getAttribute("aria-label") === text || node.title === text));
const assert = (condition, message) => {if (!condition) throw new Error(message);};
const pause = () => new Promise(resolve => setTimeout(resolve, 20));
async function until(predicate, message) {
  for (let n=0;n<250;n++) { const value=predicate(); if(value) return value; await pause(); }
  throw new Error(message);
}
function reveal(node) {
  for (let parent=node?.parentElement;parent;parent=parent.parentElement) if(parent instanceof HTMLDetailsElement) parent.open=true;
  return node;
}
function edit(node, value) {
  reveal(node);
  assert(node && !node.disabled && !node.closest("fieldset:disabled") && !node.closest("[inert]"), "unavailable input");
  const select = node instanceof HTMLSelectElement;
  Object.getOwnPropertyDescriptor(select ? HTMLSelectElement.prototype : HTMLInputElement.prototype, "value").set.call(node,value);
  node.dispatchEvent(new Event(select ? "change" : "input", {bubbles:true}));
}
async function toggle(name, checked) {
  const node=await until(()=>field(name),"missing switch: " + name);reveal(node);
  assert(!node.disabled && !node.closest("fieldset:disabled"),"unavailable switch: " + name);
  if(node.checked!==checked) node.click();
  await until(()=>field(name)?.checked===checked,"switch did not update: " + name);
}
async function click(name, parent=document) {
  const node=await until(()=>{const node=button(name,parent); return node && !node.disabled && !node.closest("[inert]") && node;},"unavailable button: " + name);
  node.click();return node;
}
function layout() {
  assert(!field("reloginFirst"),"obsolete relogin order switch is visible");
  assert(document.documentElement.scrollWidth <= innerWidth+1,"horizontal overflow at " + innerWidth);
  assert(target().getBoundingClientRect().width>0 && !label("监控模式") && !label("管理目标"),"obsolete or duplicate strategy selector");
  assert(!button("保存策略",panel()) && panel().querySelectorAll('button[type="submit"]').length<=1,"duplicate strategy save action");
  assert(panel().querySelectorAll('[name="intervalMinutes"]').length===1 && !field("pool-monitor-interval"),"multiple inspection clocks");
}
async function choose(nextTarget) {
  const before=trace.attempts.length;
  await until(()=>target() && !target().disabled,"target not browsable");
  await chooseMonitorTarget(nextTarget);
  await until(()=>target()?.value===nextTarget && editorPanel()?.dataset.target===nextTarget && editorPanel()?.dataset.fresh==="true", "wrong or stale target view");
  assert(trace.attempts.length===before,"browsing submitted a policy");layout();
}
async function editor() {
  return until(()=>field("targetCount") && field("targetCount").getClientRects().length && field("targetCount"),"unified policy editor unavailable");
}
async function save() {
  const before=trace.attempts.length, accepted=trace.successes.length;
  const node=await click("保存并应用",panel());node.click();
  await until(()=>trace.successes.length===accepted+1 && !button("保存并应用",panel())?.textContent.includes("正在"),"save was not acknowledged");
  await pause();assert(trace.attempts.length===before+1,"double click duplicated save");
  const body=trace.attempts.at(-1);
  const fields=["version","revision","target","enabled","automationPolicy","inventoryPolicy"];
  if(body.target==="cpa"){
    fields.push("cpaRevision");
    assert(Number.isSafeInteger(body.cpaRevision)&&body.cpaRevision===trace.successes.at(-1).cpaRevision,"CPA save lacked its original connection revision");
  }
  assert(Object.keys(body).sort().join()===fields.sort().join()&&body.version===3,"save used obsolete or incomplete contract");
  return trace.successes.at(-1);
}
function savedTarget(value,name,count,cooldown,interval,source) {
  const automation=value.automationPolicies?.[name], policy=value.inventoryPolicies?.[name];
  assert(value.editorVersion===3 && value.version===3 && value.target===name && !value.enabled &&
    automation?.cooldownMinutes===cooldown && policy?.targetCount===count && policy.intervalMinutes===interval && policy.sourcePreference===source &&
    value.inventoryPolicyTarget===name && value.inventoryPolicy?.targetCount===count,"complete target save mismatch: " + name);
}
async function start() {
  await until(()=>target() && !target().disabled,"monitor unavailable");
  if(trace.phase===0) {
    await choose("sub2api");
    assert(field("intervalMinutes").value==="13" && (await editor()).value==="11","initial Sub2API policy missing");
    assert(!field("autoReloginEnabled").disabled && !panel().textContent.includes("受限接口不能核实账号身份"),"Sub2API repair was hard-coded as unavailable");
    await toggle("autoReloginEnabled",true);
    assert(field("cleanupEnabled").closest("label").textContent.includes("明确拒绝") && field("cleanupEnabled").closest("label").textContent.includes("同一 401") &&
      field("cleanupEnabled").closest("label").textContent.includes("不限来源") &&
      field("cleanupEnabled").closest("label").textContent.includes("既无账号也无纯凭证"),
      "cleanup rule omitted the 401 recheck");
    await toggle("cleanupEnabled",false);
    assert(!field("reloginFirst") && field("autoReloginEnabled").checked,"cleanup changed automatic relogin");
    await toggle("cleanupEnabled",true);
    edit(field("intervalMinutes"),"42");edit(field("pool-monitor-cooldown"),"31");edit(await editor(),"33");edit(field("sourcePreference"),"accounts_first");
    await choose("cpa");
    assert(field("intervalMinutes").value==="17" && field("pool-monitor-cooldown").value==="5" && (await editor()).value==="22","CPA inherited Sub2API draft");
    edit(field("intervalMinutes"),"43");edit(field("pool-monitor-cooldown"),"46");edit(await editor(),"44");edit(field("sourcePreference"),"credentials_first");
    await toggle("autoReloginEnabled",true);await toggle("autoReloginEnabled",false);
    assert(!field("reloginFirst") && !field("enabled").checked && !field("pool-monitor-enabled").checked,"independent switch edit changed another condition");
    await choose("sub2api");
    assert((await editor()).value==="33" && field("intervalMinutes").value==="42" && field("pool-monitor-cooldown").value==="31" && field("sourcePreference").value==="accounts_first","A-B-A lost Sub2API edits");
    await choose("cpa");
    assert((await editor()).value==="44" && field("pool-monitor-cooldown").value==="46" && trace.attempts.length===0,"browsing wrote or lost CPA draft");
    let saved=await save();savedTarget(saved,"cpa",44,46,43,"credentials_first");
    assert(!saved.automationPolicies.cpa.autoReloginEnabled && saved.automationPolicies.cpa.reloginFirst && !saved.inventoryPolicies.cpa.enabled && !saved.inventoryPolicies.cpa.cleanupEnabled,"saving coupled CPA conditions");
    await choose("sub2api");assert((await editor()).value==="33" && field("pool-monitor-cooldown").value==="31","CPA save destroyed Sub2API draft");
    saved=await save();savedTarget(saved,"sub2api",33,31,42,"accounts_first");
    assert(saved.automationPolicies.sub2api.autoReloginEnabled && saved.automationPolicies.sub2api.reloginFirst && !saved.enabled,"save lost relogin-first order or changed master switch");
    assert(saved.inventoryPolicies.sub2api.cleanupEnabled && saved.inventoryPolicies.sub2api.refreshEnabled && !saved.inventoryPolicies.sub2api.enabled,"Sub2API independent switches changed");
    await choose("cpa");await toggle("autoReloginEnabled",true);await toggle("enabled",true);
    saved=await save();savedTarget(saved,"cpa",44,46,43,"credentials_first");
    assert(saved.automationPolicies.cpa.autoReloginEnabled && saved.automationPolicies.cpa.reloginFirst && saved.inventoryPolicies.cpa.enabled && !saved.enabled,"saving forced the global master or lost independent switches");
    trace.phase=1;location.reload();return;
  }
  if(trace.phase===1) {
    await choose("cpa");assert((await editor()).value==="44" && field("pool-monitor-cooldown").value==="46" && field("autoReloginEnabled").checked && field("enabled").checked && !field("pool-monitor-enabled").checked,"page reload lost CPA saved conditions");
    await choose("sub2api");assert((await editor()).value==="33" && field("intervalMinutes").value==="42","other saved target policy missing");
    assert(field("autoReloginEnabled").checked && !field("reloginFirst"),"reload lost the effective Sub2API repair order");
    await toggle("cleanupEnabled",false);
    assert(!field("reloginFirst"),"cleanup restored the removed order switch");
    await toggle("cleanupEnabled",true);
    edit(await editor(),"55");nextFault="failed";const failureCount=trace.attempts.length;
    await click("保存并应用",panel());
    await until(()=>trace.attempts.length===failureCount+1 && panel().textContent.includes("synthetic rejected save"),"confirmed failure missing");
    assert(field("targetCount").value==="55","failed save lost draft");
    nextFault="conflict";await click("保存并应用",panel());
    await until(()=>trace.attempts.length===failureCount+2 && button("保存并应用",panel())?.disabled,"conflict did not block stale save");
    assert(field("targetCount").value==="55","conflict lost draft");
    await click("读取并核实",panel());
    await until(()=>!button("读取并核实",panel()) || !button("保存并应用",panel())?.disabled,"conflict readback did not settle");
    await choose("sub2api");
    nextFault="unsent";await click("保存并应用",panel());
    await until(()=>panel().textContent.includes("结果待核实"),"unconfirmed save was trusted");
    await click("读取并核实",panel());
    await until(()=>button("保存并应用",panel())?.matches(":enabled") && field("targetCount")?.matches(":enabled"),
      "unchanged full readback left an inventory-only save lock");
    assert(field("targetCount").value==="55" && !panel().textContent.includes("策略已保存并读回确认"),"uncommitted request lost the draft or claimed success");
    await toggle("cleanupEnabled",false);await toggle("cleanupEnabled",true);
    edit(field("pool-monitor-cooldown"),"32");nextFault="competing";
    await click("保存并应用",panel());
    await until(()=>panel().textContent.includes("结果待核实") && trace.successes.length===4,"competing save was not committed");
    await click("读取并核实",panel());
    await until(()=>button("放弃草稿",panel())?.matches(":enabled") && panel().textContent.includes("其他位置修改"),
      "conflicting readback did not retain the complete target draft");
    assert(field("pool-monitor-cooldown").value==="32" && field("targetCount").value==="55" &&
      !panel().textContent.includes("策略已保存并读回确认") && button("保存并应用",panel()).disabled,
      "an inventory-only match confirmed a different relogin policy");
    await click("放弃草稿",panel());
    await until(()=>field("pool-monitor-cooldown")?.value==="31" && field("targetCount")?.matches(":enabled"),
      "explicit discard did not adopt the competing policy");
    edit(await editor(),"66");nextFault="lost";const before=trace.attempts.length;
    await click("保存并应用",panel());
    await until(()=>panel().textContent.includes("结果待核实") && trace.successes.length===5,"lost successful response was not uncertain");
    assert(field("targetCount").value==="66" && button("保存并应用",panel()).disabled,"unknown write discarded draft or enabled replay");
    button("保存并应用",panel()).click();await choose("cpa");await choose("sub2api");
    assert(field("targetCount").value==="66" && trace.attempts.length===before+1,"target browsing lost unknown draft or replayed save");
    await click("读取并核实",panel());
    await until(()=>!panel().textContent.includes("保存结果待核实") && panel().textContent.includes("策略已保存并读回确认"),
      "readback failed to confirm full saved policy");
    assert(trace.attempts.length===before+1,"readback retried mutation");trace.phase=2;location.reload();return;
  }
  await choose("sub2api");assert((await editor()).value==="66" && field("pool-monitor-cooldown").value==="31" && field("sourcePreference").value==="accounts_first","unknown commit not restored");
  await choose("cpa");assert((await editor()).value==="44" && field("intervalMinutes").value==="43" && field("pool-monitor-cooldown").value==="46","other saved target changed");
  await click("账号管理");
  const navigation=await until(()=>button("放弃更改并离开") || !panel() && one(".accounts-section:not([hidden])"),"account directory navigation missing");
  if(navigation instanceof HTMLButtonElement) navigation.click();
  await until(()=>!panel() && one(".accounts-section:not([hidden])"),"directory navigation did not finish");
  assert(!one("#inventory-tab-policies") && !one("#inventory-tab-runs") && !one(".inventory-page") && !one('.nav-link[title="凭证管理"]') && !one(".rf-list"),"duplicate inventory page or strategy entry remains");
  assert(button("筛选账号") && button("批量导入") && one(".accounts-table") && !label("记录类型") && !one(".directory-filter"),"account toolbar or modal filter boundary changed");
  await click("号池监控");await choose("cpa");one("#pool-monitor-records-tab").click();
  await until(()=>panel() && one("#pool-monitor-records-tab")?.getAttribute("aria-selected")==="true" && label("按操作编号查找"),"unified history missing");
  assert(trace.attempts.length===8 && trace.successes.length===5,"unexpected write total");
  await click("策略配置");await choose("cpa");window.scrollTo(0,0);await new Promise(resolve=>requestAnimationFrame(resolve));layout();
  await nativeFetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
}
start().catch(error=>nativeFetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message})}));
