// Opt-in browser acceptance. Only /capture reaches this loopback test server.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import { INVENTORY_TARGET_PREFERENCE_KEY } from "../src/lib/console.js";

const secret = "SYNTHETIC-PRIVATE-MATERIAL";
const fixedTime = "2026-11-24T01:00:00Z";
const json = value => new Response(JSON.stringify(value), {headers:{"Content-Type":"application/json","Cache-Control":"no-store"}});
const originalFetch = window.fetch.bind(window);
const one = selector => document.querySelector(selector);
const button = (label, parent = document) => [...(parent?.querySelectorAll("button") || [])].find(node =>
  node.textContent.trim() === label || node.getAttribute("aria-label") === label);
const byLabel = text => [...document.querySelectorAll("label")].find(node => node.textContent.startsWith(text))?.querySelector("input,select");
const stock = () => one('.inventory-page section[aria-label="库存"]');
const dialog = () => one('[role="dialog"]');
const delay = (ms = 20) => new Promise(resolve => setTimeout(resolve, ms));
function check(value, message) { if (!value) throw new Error(message); }
async function until(predicate, message, timeoutMs = 6000) {
  parent.document.documentElement.dataset.inventoryCheck = message;
  for (let waited = 0; waited < timeoutMs; waited += 20) { const value = predicate(); if (value) return value; await delay(); }
  throw new Error(message);
}
function inputValue(node, value) {
  const proto = node instanceof HTMLSelectElement ? HTMLSelectElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(proto,"value").set.call(node,value);
  node.dispatchEvent(new Event(node instanceof HTMLSelectElement ? "change" : "input",{bubbles:true}));
}
function hit(label, parent = document) {
  const node = button(label,parent);
  check(node && !node.disabled, "control unavailable: " + label);
  node.focus(); node.click();
  return node;
}
function downEscape() { document.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape",bubbles:true})); }
function checkTabs(current) {
  const tabs = [...one('.inventory-page [role="tablist"]').querySelectorAll('[role="tab"]')];
  check(tabs.map(tab => tab.textContent.trim()).join() === "库存,策略设置,运行记录", "inventory views missing or reordered");
  for (const tab of tabs) {
    const active = tab.textContent.trim() === current;
    const panel = document.getElementById(tab.getAttribute("aria-controls"));
    check(panel?.getAttribute("role") === "tabpanel" && panel.getAttribute("aria-labelledby") === tab.id,
      "tab does not name and control its panel");
    check(tab.getAttribute("aria-selected") === String(active) && tab.tabIndex === (active ? 0 : -1) &&
      !!panel.getClientRects().length === active, "tab selection, focus entry or panel visibility disagrees");
  }
  return tabs;
}
function quantityCards() {
  return [...stock().querySelectorAll('dl[aria-label="库存数量"] > div')];
}
function quantityValues() {
  return quantityCards().map(card => card.querySelector("dd")?.textContent).join(",");
}
function checkStockToolbar() {
  const search = stock().querySelector('input[type="search"][aria-label="搜索凭证"]');
  const submit = button("搜索凭证",stock());
  const field = search?.parentElement;
  const icon = submit?.querySelector("svg");
  check(field?.contains(submit) && icon && parseFloat(getComputedStyle(field).borderTopWidth) > 0 &&
    [submit,search].every(node => getComputedStyle(node).borderTopWidth === "0px"),
    "search icon and input should share one field border");
  const inputBounds = search.getBoundingClientRect();
  const iconBounds = icon.getBoundingClientRect();
  check(iconBounds.width > 0 && iconBounds.right <= inputBounds.left + 1, "search icon is not at the start of the field");
  const style = getComputedStyle(search);
  const text = document.createElement("canvas").getContext("2d");
  text.font = style.font;
  check(text.measureText(search.placeholder).width <= search.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight) + 1,
    "inventory search scope is clipped");
  return search;
}
function checkStockBatch(...enabled) {
  const group = stock().querySelector('[role="group"][aria-label="凭证批量操作"]');
  const labels = ["手动上传", "加入自动补充库存", "暂停所选", "删除所选"];
  const controls = labels.map(label => button(label, group));
  const boxes = separateVisibleBoxes([
    stock().querySelector(".stock-heading h2"), stock().querySelector('input[type="search"]').parentElement,
    stock().querySelector('[aria-controls="stock-filter-options"]'), button("读取本地状态",stock()), button("导入凭证",stock()),
    ...controls
  ], "inventory toolbar items are missing, overlapping or outside the viewport");
  if (innerWidth >= 1000) check(shareLine(boxes), "desktop inventory tools and batch actions should share one row");
  controls.forEach((control, index) => {
    check(control.disabled === !enabled.includes(labels[index]), "incorrect batch availability for " + labels[index]);
  });
}
function separateVisibleBoxes(nodes, message) {
  const boxes = nodes.map(node => node?.getBoundingClientRect());
  check(boxes.every((box, index) => box && box.width > 0 && box.height > 0 &&
    box.left >= -1 && box.right <= innerWidth + 1 &&
    boxes.slice(0, index).every(other => box.right <= other.left + 1 || box.left >= other.right - 1 ||
      box.bottom <= other.top + 1 || box.top >= other.bottom - 1)), message);
  return boxes;
}
function shareLine(boxes) {
  return Math.max(...boxes.map(box => box.top)) < Math.min(...boxes.map(box => box.bottom));
}
function checkHistoryToolbar() {
  const form = one('.rf-page [role="search"]');
  const search = byLabel("按操作编号查找");
  const submit = button("查找记录", form);
  const clear = button("清除筛选", form);
  const refresh = button("读取本地记录", form);
  check(search?.form === form && submit?.type === "submit" && submit.form === form && submit.querySelector("svg"),
    "history search icon does not submit its operation ID");
  const boxes = separateVisibleBoxes([byLabel("记录目标"), submit, search, clear, refresh],
    "history filters, search or refresh overlap or overflow");
  check(boxes[1].right <= boxes[2].left + 1 && (innerWidth < 1000 || shareLine(boxes)),
    "history toolbar lost its leading search icon or desktop alignment");
}
function checkHistoryRow(entry) {
  const row = entry.querySelector(".rf-row");
  const columns = [".rf-time", ".rf-target", ".rf-metrics", ".rf-status", ".rf-action", ".rf-chevron"];
  const cells = [...row.querySelectorAll(columns.join(","))];
  check(cells.length === columns.length && cells.every((cell, i) => cell.matches(columns[i])),
    "history reading order should be time, target, summary, result, action and disclosure");
  const boxes = separateVisibleBoxes(cells, "history timestamp, target, summary, result, action or disclosure overlaps");
  const bounds = row.getBoundingClientRect();
  check(boxes.every(box => box.top >= bounds.top - 1 && box.bottom <= bounds.bottom + 1) &&
    cells.slice(0, 5).every(cell => cell.scrollWidth <= cell.clientWidth + 1), "history row clipped its content");
  const metrics = cells[2];
  check(metrics.textContent.includes("4 条") && metrics.textContent.includes("72.5%"),
    "history row lost its measured count or final quota");
  separateVisibleBoxes([...metrics.querySelectorAll(".rf-metric")], "history summary values overlap or overflow");
  if (innerWidth < 1000) return;
  const headings = [...entry.closest("section").querySelector(".rf-columns").children];
  check(headings.slice(1).map(node => node.textContent).join(",") === "目标,运行摘要,结果,操作",
    "history column headings do not describe the row");
  const headingBoxes = headings.map(node => node.getBoundingClientRect());
  check(shareLine(boxes) && boxes.every((box, i) => i === 0 || boxes[i - 1].right <= box.left + 1) &&
    headingBoxes.every((box, i) => box.width > 0 && box.height > 0 &&
    boxes[i].left >= box.left - 1 && boxes[i].right <= (headingBoxes[i + 1]?.left ?? bounds.right) + 1),
    "desktop history values no longer line up beneath their column headings");
}
function moveFocus(key, expected) {
  const event = new KeyboardEvent("keydown", {key,bubbles:true,cancelable:true});
  document.activeElement.dispatchEvent(event);
  check(event.defaultPrevented && document.activeElement === expected, "tab keyboard focus did not move with " + key);
}
const targetSelect = () => byLabel("管理目标");
const scopeSelect = () => byLabel("统计数据来源");
const policySummary = () => one('[aria-label="已保存的补充策略"]');
const policyEditor = () => one('[aria-label="补充规则"]');
function checkTarget(label) {
  const select = targetSelect();
  check(select instanceof HTMLSelectElement && select.offsetWidth > 0 && select.closest(".inventory-policy-card"), "management target dropdown missing in policy");
  check([...select.options].map(choice => choice.textContent).join() === "CPA,Sub2API" && select.selectedOptions[0].textContent === label, "wrong management target selection");
}
function targetChoice(name) {
  const select = targetSelect();
  check(select && !select.disabled, "management target selector unavailable");
  select.focus();
  inputValue(select, name.toLowerCase());
}
function dropFiles(target, files) {
  const transfer = new DataTransfer();
  files.forEach(file => transfer.items.add(file));
  for (const type of ["dragenter", "dragover", "drop"]) {
    const event = new DragEvent(type, {bubbles:true, cancelable:true, dataTransfer:transfer});
    target.dispatchEvent(event);
    if (type === "drop") check(event.defaultPrevented, "file drop would navigate the browser");
  }
}
function syntheticAccount(n) {
  return {type:"oauth",platform:"openai",credentials:{
    email:"preview-" + n + "@example.invalid",chatgpt_user_id:"preview-" + n,chatgpt_account_id:"shared-workspace",
    client_id:"app_EMoamEEZ73f0CkXaXp7hrann",access_token:secret + "-access-" + n,refresh_token:secret + "-refresh-" + n,
  }};
}
function jsonFile(name, doc) {
  return new File([JSON.stringify(doc)], name, {type:"application/json"});
}
function queuedFile(name) {
  return [...(dialog()?.querySelectorAll('[aria-label="待导入文件"] li') || [])]
    .find(row => [...row.querySelectorAll("bdi")].some(node => node.textContent === name));
}
const queueSummary = () => dialog()?.querySelector('.inventory-import-queue [role="status"]')?.textContent || "";
function openFilePicker() {
  return dialog()?.querySelector('input[type="file"]:enabled');
}
const calls = [], mutations = [], downloads = [];
let automaticTarget = {target:"",revision:0};
const availableActions = {upload:true, remove:true, download:true, activate:true};
const usedActions = {...availableActions, repeatUpload:true, activate:false};
const items = Array.from({length:26},(_,n) => ({id:String(n+1).padStart(64,"0"),email:"identity-" + (n+1) + "@synthetic.invalid",state:"pending",actions:availableActions, source:"sub2api",batchId:"synthetic-initial",revision:1,scopedReferences:n === 0,compatible:["cpa","sub2api"], importedAt:fixedTime,userId:"user" + (n+1),workspace:"workspace",generation:1}));
items[0].email = "x".repeat(230) + "@synthetic.invalid";
const detailHistory = Array.from({length:32}, (_, n) => ({
  at: new Date(Date.parse(fixedTime) + n * 1000).toISOString(),
  state:"pending", operationId:"synthetic-operation-" + n, code:"PROVIDER_STATUS_123456",
}));
const uploadAt = "2026-11-24T02:00:00Z", problemAt = "2026-11-24T03:00:00Z", inspectionAt = "2026-11-24T04:00:00Z";
Object.assign(items[1], {state:"deleted", actions:usedActions, uploadedAt:uploadAt, uploadTimeSource:"confirmation",
  autoInspection:{state:"irrecoverable",reason:"terminal_renewal_and_current_401",observedAt:inspectionAt,lastProblemAt:problemAt},
  configVersion:JSON.rawJSON("1152921504606846971"), policyVersion:7,
  cleanupOperationId:"synthetic-cleanup", cleanupConfigVersion:JSON.rawJSON("1152921504606846973"), cleanupPolicyVersion:12});
Object.assign(items[2], {state:"needs_update", actions:{...availableActions, upload:false}});
Object.assign(items[3], {state:"accepted", actions:usedActions, uploadedAt:uploadAt, uploadTimeSource:"receipt",
  autoInspection:{state:"unavailable",reason:"inspection_read_failed"}});
items[4].scopedReferences = true;
items[24].email = "";
items[4].email = "manual-" + "x".repeat(200) + "@example.invalid";
const rowUploadItem = items[7];
const defaultPolicy = {quotaBasis:"sum",revision:1,enabled:false,countEnabled:true,quotaEnabled:true,targetCount:10,thresholdPercent:30,intervalMinutes:5,roundLimit:5,totalLimit:100,cooldownMinutes:5,refreshEnabled:false,cleanupEnabled:false,cleanupLimit:5,groupId:0};
const policies = {cpa:{...defaultPolicy,configRevision:"saved-cpa-old"}, sub2api:{...defaultPolicy,configRevision:"saved-sub2api-old"}};
let cpaAddressGeneration = 1;
const connection = target => {
  const suffix = target === "cpa" && cpaAddressGeneration > 1 ? "-v" + cpaAddressGeneration : "";
  return {configured:true, baseUrl:"https://" + target + suffix + ".synthetic.invalid",revision:"saved-"+target+suffix,
    ...(target === "sub2api" ? {sub2apiUpload:{groupIds:[7,8]}} : {})};
};
const runs = [], batches = new Map();
let sub2ObservationOverride = null;
let downloaded = "", copied = "", delayedTarget = "", releaseRead = null, showStarted = true;
let holdExecute = false, releaseExecute;
let releaseManual, manualUploadSignal, manualPostAt, manualReceipt, manualJournal;
let manualReadIssue = "";
const manualReads = [];
let rowReceipt, releaseRowPost, rowReceiptReads = 0;
let releaseFirstList;
const firstListRead = new Promise(resolve => { releaseFirstList = resolve; });
let holdList = false, releaseList, failList = false;
let incompleteStock = false, mixedHistory = false, releasePageRead;
let releaseLostImport;
let pendingImportId;
let releasePendingRead;
let partialReadback = true, incompleteObservation = false;
let delayHistoryTarget = "", releaseHistory, failHistory = false, holdEmptyHistory = false;
let hidden = false, online = true;
Object.defineProperty(document,"hidden",{configurable:true,get:()=>hidden});
Object.defineProperty(navigator,"onLine",{configurable:true,get:()=>online});
Object.defineProperty(navigator,"clipboard",{configurable:true,value:{writeText:async text=>{copied=text;}}});
const nativeClick = HTMLAnchorElement.prototype.click;
HTMLAnchorElement.prototype.click = function() {
  if (this.download) { check(this.href.startsWith("blob:"),"download lacked private blob"); downloaded = this.download; return; }
  return nativeClick.call(this);
};
const theme = new URL(location.href).searchParams.get("theme");
localStorage.setItem("tosub2.console.theme",theme);

// For GETs that ignore cancellation, releaseRead simulates a cached/late
// completion. All uploaded JSON is synthetic and preserves its integer spelling.
window.fetch = async (raw, options = {}) => {
  const u = new URL(raw,location.href), method = options.method || "GET";
  if (u.pathname === "/api/bootstrap") return json({token:"synthetic",features:{credentialInventory:true}});
  if (u.pathname === "/api/jobs") return json({jobs:[],pagination:{total:0,page:1,pageSize:20,totalPages:1},selection:[]});
  if (!u.pathname.startsWith("/api/inventory/")) {
    check(u.origin === location.origin && u.pathname.startsWith("/api/") && method === "GET","unexpected system request");
    return json({});
  }
  const path = u.pathname.slice("/api/inventory/".length);
  check(options.headers["X-Console-Token"] === "synthetic" && options.cache === "no-store","missing private request boundary");
  calls.push(method + " " + path);
  if (method !== "GET") mutations.push(method + " " + path);
  if (path === "automatic-target") {
    if (method === "PUT") {
      const selected=JSON.parse(options.body);
      check(["cpa","sub2api"].includes(selected.target) && selected.revision===automaticTarget.revision,"stale automatic target");
      automaticTarget={target:selected.target,revision:selected.revision+1};
    }
    return json(automaticTarget);
  }
  if (path === "items") {
    await firstListRead;
    if (failList) { failList=false; return new Response(null,{status:503}); }
    if (incompleteStock) { incompleteStock=false; return json({items:[],page:1,pageSize:25,total:26,counts:{}}); }
    if (holdList) {
      holdList = false;
      await new Promise(resolve => { releaseList = resolve; });
    }
    const page=Number(u.searchParams.get("page")), state=u.searchParams.get("state");
    const filtered=items.filter(item => item.email.includes(u.searchParams.get("q") || "") && (!state || item.state===state));
    const counts = {}; items.forEach(item=>{counts[item.state]=(counts[item.state]||0)+1;});
    return json({items:filtered.slice((page-1)*25,page*25),total:filtered.length,counts,page,pageSize:25});
  }
  if (path.startsWith("items/")) {
    const item=items.find(item => item.id===path.split("/")[1]);
    if (path.endsWith("/download")) {
      downloads.push({version:u.searchParams.get("version"),format:u.searchParams.get("format")});
      return json({access_token:secret});
    }
    return json({...item, history:item.id === items[0].id ? detailHistory : []});
  }
  if (path==="imports" && method==="POST") {
    const form = options.body, id = form.get("operationId"), files = form.getAll("files");
    if (files.length===1) {
      check(files[0].name==="fixture1.json" && (await files[0].text()).includes(secret),"resume lost the original file");
      if (!pendingImportId) {
        check(!batches.has(id),"explicit next batch reused a settled batch ID");
        pendingImportId=id;
        const batch={id,status:"pending",results:[{fileIndex:1,itemIndex:0,status:"save_pending",code:"inventory_commit_uncertain"}]};
        batches.set(id,batch);
        return json(batch);
      }
      check(id===pendingImportId,"pending local save continued under a new batch ID");
      const batch={id,status:"complete",results:[{fileIndex:1,itemIndex:1,id:items[0].id,status:"saved"},
        {fileIndex:1,itemIndex:2,id:items[1].id,status:"duplicate",code:"duplicate"}]};
      batches.set(id,batch);
      return json(batch);
    }
    check(files.length===2 && (await files[0].text()).includes("9007199254740993") && (await files[1].text()).includes(secret),"import changed original file bytes");
    batches.set(id,{id,status:"partial",results:[{fileIndex:1,itemIndex:1,id:items[0].id,status:"duplicate",code:"duplicate"},
      {fileIndex:1,itemIndex:2,id:items[1].id,status:"duplicate",code:"duplicate"},
      {fileIndex:2,itemIndex:1,status:"rejected",code:"invalid_client"}]});
    await new Promise(resolve=>{releaseLostImport=resolve;});
    throw new DOMException(secret, "AbortError");
  }
  if (path.startsWith("imports/")) {
    const batch = batches.get(path.split("/")[1]);
    // Both files and the status still agree. Only the original array length
    // can prove the first file lost its final ordinal.
    if (partialReadback) { partialReadback = false; return json({...batch, results:[batch.results[0],batch.results.at(-1)]}); }
    if (batch?.id===pendingImportId) await new Promise(resolve=>{releasePendingRead=resolve;});
    return json(batch);
  }
  if (path==="activation" && method==="POST") {
    const {ids,enabled}=JSON.parse(options.body);
    check(enabled && ids.length===2 && ids[0].useTargetSettings && !ids[1].useTargetSettings && ids[1].id===items.at(-1).id,"cross-page selection/mapping not bound");
    const results=ids.map((pick,index)=>{
      const item=items.find(item=>item.id===pick.id);
      check(pick.revision===item.revision && pick.expectedState===item.state,"selection lost its original version or state");
      item.revision++;item.state="available";
      // A competing tab enabled the second item first. Its current state
      // alone must not be credited to the request under test.
      return {...item,code:index ? "REVISION_CONFLICT" : "ENABLED_BY_USER"};
    });
    return json({results});
  }
  if (path.startsWith("targets/")) {
    const [,target,action]=path.split("/"), config=connection(target);
    if (method==="GET") {
      const observation = {at:fixedTime,sourceScope:policies[target].sourceScope,complete:true,observedRecords:11,countComplete:true,quotaComplete:true,quotaBasis:"sum",normal:11,percent:110,capacity:1.1,abnormal:0,unknown:0,plans:{plus:11},reason:"satisfied",records:[]};
      const response=json({policy:policies[target],connection:config,observation:target==="sub2api" ? sub2ObservationOverride ?? observation : observation,lastRun:runs.findLast(row=>row.target===target)});
      if (delayedTarget===target) {
        delayedTarget="";
        const failure=await new Promise(resolve=>{releaseRead=resolve;});
        if (failure===503) return new Response(null,{status:503});
      }
      return response;
    }
    const payload=JSON.parse(options.body);
    check(payload.configRevision===config.revision,"old target configuration");
    if (action==="policy") {
      check(payload.revision===policies[target].revision,"stale policy save");
      check(!Object.hasOwn(payload,"groupId") && !Object.hasOwn(payload,"groupIds"),"saving a policy resubmitted service-owned groups");
      policies[target]={...payload,revision:payload.revision+1};
      return json(policies[target]);
    }
    check((action==="manual-upload" || payload.policyRevision===policies[target].revision) && !!payload.operationId,"operation not bound to versions");
    // A policy edit can land after a manual selection was confirmed.
    const receipt={operationId:payload.operationId,target,action,policyRevision:action==="manual-upload" ? ++policies[target].revision : payload.policyRevision,configRevision:payload.configRevision,at:fixedTime,finishedAt:fixedTime,code:action==="execute"?"verification_pending":"plan_ready",planned:1,dispatched:action==="execute"?1:0,accepted:0,pending:action==="execute"?1:0,cleaned:0,remaining:0};
    if (action === "manual-upload") {
      if (target === "sub2api") {
        const [pick] = payload.ids;
        check(payload.ids.length === 1 && pick.id === rowUploadItem.id && pick.revision === rowUploadItem.revision &&
          pick.expectedState === rowUploadItem.state && pick.useTargetSettings === false, "row upload included other selections or sent a stale revision or state");
        Object.assign(rowUploadItem, {state:"verified",actions:usedActions,target,revision:rowUploadItem.revision+1});
        Object.assign(receipt, {code:"manual_upload_complete",dispatched:1,accepted:1,results:[{id:pick.id,state:"verified",code:"remote_verified"}]});
        rowReceipt = receipt;
        runs.push(receipt);
        if (innerWidth >= 600) await new Promise(resolve => { releaseRowPost = resolve; });
        return json(receipt);
      }
      const selected = [items.at(-1),items[4]];
      check(target === "cpa" && cpaAddressGeneration === 2 && payload.ids.length === selected.length &&
        payload.ids.every((pick,index) => pick.id === selected[index].id && pick.revision === selected[index].revision &&
          pick.useTargetSettings === (index === 1) && pick.expectedState === selected[index].state &&
          Object.keys(pick).sort().join() === "expectedState,id,revision,useTargetSettings"),
        "manual request lost selection order, revisions, reviewed connection or mapping");
      Object.assign(receipt,{code:"manual_upload_partial",planned:2,dispatched:1,accepted:1,pending:1,remaining:1,results:[
        {id:selected[0].id,state:"quota_pending",outcome:"saved",code:"remote_quota_pending"},
        innerWidth < 600 ? {id:selected[1].id,state:"paused",outcome:"not_sent",code:"quality_probe_http_402"} :
          {id:selected[1].id,state:"available",outcome:"not_sent",code:"cpa_filename_conflict"},
      ]});
      Object.assign(selected[0],{state:"quota_pending", actions:usedActions, target, revision:selected[0].revision+1});
      manualReceipt = receipt;
      manualJournal = {...receipt,code:"started",finishedAt:undefined,results:[receipt.results[0],
        {id:selected[1].id,state:"claimed",outcome:"not_sent",code:"quality_probe_started"}]};
      runs.push({...receipt,operationId:"conflicting-cpa-manual",code:"manual_upload_complete"},
        {...receipt,operationId:"earlier-cpa-manual",dispatched:0,accepted:0,pending:0,remaining:2,results:[
        {id:selected[0].id,state:"not_attempted",code:"revision_conflict"},
        {id:selected[1].id,state:"available",outcome:"not_sent",code:"identity_conflict"},
      ]},manualJournal);
      manualPostAt = performance.now();
      manualUploadSignal = options.signal;
      await new Promise(resolve => { releaseManual=resolve; });
      if (innerWidth < 600) throw new Error(secret);
      return json(receipt);
    }
    if (action === "observe") {
      receipt.code = incompleteObservation ? "range_incomplete" : "satisfied";
      receipt.observation = {complete:!incompleteObservation,reason:receipt.code};
      incompleteObservation = false;
    }
    runs.push(receipt);
    if (action==="execute") {
      if (holdExecute) { holdExecute=false; await new Promise(resolve=>{releaseExecute=resolve;}); }
      throw new Error(secret);
    }
    return json(receipt);
  }
  if (path==="runs") {
    const target = u.searchParams.get("target");
    let values=runs.filter(row=>(!target || row.target===target) && (!u.searchParams.get("operationId") || row.operationId===u.searchParams.get("operationId")));
    if (values[0]?.action==="manual-upload" && u.searchParams.get("operationId")) {
      if (values[0] === rowReceipt) rowReceiptReads++;
      else if (values[0]===manualJournal && manualJournal.code==="started") {
        const read = {target,id:u.searchParams.get("operationId"),signal:options.signal,at:performance.now()};
        manualReads.push(read);
        if (manualReadIssue === "unavailable") return new Response(null,{status:503});
        if (manualReadIssue === "incomplete") values = [{...manualReceipt,results:manualReceipt.results.slice(0,1)}];
        else values = [await new Promise(reply => { read.reply=reply; })];
      }
    } else if (showStarted && u.searchParams.get("operationId")) { showStarted=false; values=values.map(row=>({...row,finishedAt:undefined,code:"started"})); }
    const page=Number(u.searchParams.get("page") || 1), size=Number(u.searchParams.get("pageSize") || 15);
    if (mixedHistory) { mixedHistory=false; values=[{...values[0],target:"cpa"},...values.slice(1)]; }
    const response = json({items:values.slice((page-1)*size,page*size),total:values.length});
    if ((delayHistoryTarget && delayHistoryTarget === target) || holdEmptyHistory) {
      holdEmptyHistory = false;
      delayHistoryTarget = "";
      await new Promise(resolve => { releaseHistory=resolve; });
    }
    if (failHistory) {
      if (page===2) await new Promise(resolve=>{ releasePageRead=resolve; });
      failHistory=false;
      throw new Error(secret);
    }
    return response;
  }
  throw new Error("unknown inventory path");
};

async function run() {
  const renderApp = () => {
    const root = createRoot(one("#root"));
    root.render(<ConfirmationProvider><App/></ConfirmationProvider>);
    return root;
  };
  const root = renderApp();
  await until(()=>stock()?.querySelector('dl[aria-label="库存数量"]'),"quantity cards missing");
  const cards = quantityCards();
  check(cards.map(card => card.querySelector("dt")?.textContent).join(",") === "待启用,可领取,已使用,待核实",
    "quantity card labels missing or reordered");
  check(quantityValues() === "—,—,—,—", "unread inventory reported known quantities");
  const cardBounds = cards.map(card => card.getBoundingClientRect());
  const columns = new Set(cardBounds.map(rect => rect.left)).size;
  const rows = new Set(cardBounds.map(rect => rect.top)).size;
  check(cardBounds.every(rect => rect.width > 0 && rect.height > 0) &&
    (innerWidth < 600 ? columns === 2 && rows === 2 : columns === 4 && rows === 1), "quantity card arrangement");
  releaseFirstList();
  await until(()=>stock()?.querySelector("tbody tr"),"inventory route not mounted");
  check(!document.body.innerText.includes("账号列表响应不完整"),"inventory fixture served an incomplete account page");
  check(quantityValues() === "23,0,2,1", "incorrect full-inventory quantities or overlapping state groups");
  const search = checkStockToolbar();
  checkStockBatch();
  const headers = [...stock().querySelectorAll("thead th")].map(cell=>cell.textContent);
  check(headers.join("|")==="|邮箱|导入时间|上传时间|最近发现问题时间|自动巡检状态|库存状态|操作","incorrect inventory columns");
  for (const cell of stock().querySelectorAll("thead th:not(:first-child)")) {
    if (!cell.getClientRects().length) continue;
    const label = document.createRange();
    label.selectNodeContents(cell);
    check(label.getBoundingClientRect().right <= cell.getBoundingClientRect().right + 1,
      "inventory header text extends into an adjacent column");
  }
  const cells = (row,label) => stock().querySelectorAll("tbody tr")[row].cells[headers.indexOf(label)];
  check(cells(0,"邮箱").textContent === items[0].email && cells(24,"邮箱").textContent === "—",
    "email column must show only the address or an empty-value marker");
  check(cells(0,"库存状态").classList.contains("stock-state") && cells(0,"操作").querySelector("button"),
    "inventory status and row actions do not match their column headings");
  const timestamp = (row,label) => cells(row,label).querySelector("time")?.dateTime;
  check(!timestamp(0,"上传时间") && !timestamp(0,"最近发现问题时间") && cells(0,"自动巡检状态").textContent==="无巡检记录","unobserved item was given upload or health evidence");
  check(timestamp(1,"导入时间")===fixedTime && timestamp(1,"上传时间")===uploadAt && timestamp(1,"最近发现问题时间")===problemAt &&
    cells(1,"上传时间").textContent.includes("核实时间") && cells(1,"自动巡检状态").textContent==="已确认不可恢复","upload, problem discovery and inspection were mixed up");
  check(timestamp(3,"上传时间")===uploadAt && !cells(3,"上传时间").textContent.includes("核实时间") &&
    !timestamp(3,"最近发现问题时间") && cells(3,"自动巡检状态").textContent==="巡检记录不可读","unreadable inspection record fabricated a failure time");
  const evidenceCells = ["上传时间","最近发现问题时间","自动巡检状态"].map(label=>cells(1,label));
  const bounds = evidenceCells.map(cell=>cell.getBoundingClientRect());
  check(bounds.every(box=>box.width>0 && box.height>0 && box.right<=innerWidth+1) &&
    (innerWidth<600 ? bounds[0].bottom<=bounds[1].top && bounds[1].bottom<=bounds[2].top :
      bounds[0].right<=bounds[1].left+1 && bounds[1].right<=bounds[2].left+1),"inspection cells overlap or spill outside the inventory");
  check(one('[data-test-legacy-inventory-components]'),"standalone component host missing");
  const [stockTab, policyTab, runsTab] = checkTabs("库存");
  check(!targetSelect() && !scopeSelect(),"stock exposes target-specific policy controls");
  check(![...one(".inventory-page").querySelectorAll("h1,h2,h3,dt")].some(node => ["凭证管理","需要更新"].includes(node.textContent.trim())),
    "duplicate heading or static status heading still displayed");
  check(document.documentElement.dataset.theme===theme && document.documentElement.scrollWidth<=innerWidth+1,"initial theme or width");
  check(mutations.length===0,"opening inventory mutated state");
  stockTab.focus();
  moveFocus("ArrowLeft",runsTab);
  moveFocus("ArrowRight",stockTab);
  moveFocus("ArrowRight",policyTab);
  moveFocus("End",runsTab);
  moveFocus("Home",stockTab);
  checkTabs("库存");
  check(!calls.some(call => call.includes("targets/") || call === "GET runs"), "moving tab focus read another view");
  inputValue(search,items[6].email);
  hit("搜索凭证",stock());
  await until(()=>stock().querySelectorAll("tbody tr").length === 1 && stock().querySelector("tbody tr").textContent.includes(items[6].email),
    "submitting the search icon did not filter the inventory");
  hit("重置",stock());
  await until(()=>stock().querySelectorAll("tbody tr").length === 25,"clearing the search did not restore the inventory");
  check(document.activeElement===search,"resetting inventory filters lost keyboard focus");
  inputValue(search,"missing@example.invalid");
  hit("搜索凭证",stock());
  await until(()=>!stock().querySelector("tbody") && quantityValues()==="23,0,2,1","empty query lost full inventory counts");
  holdList=true; releaseList=null;
  hit("读取本地状态",stock());
  await until(()=>releaseList,"empty stock refresh did not start");
  check(stock().querySelector(".stock-empty")?.textContent.includes("正在读取库存") &&
    !stock().textContent.includes("当前筛选下没有凭证"),"old empty stock reported during reread");
  releaseList(); releaseList=null;
  await until(()=>stock().textContent.includes("当前筛选下没有凭证"),"verified empty stock was not restored");
  failList=true;
  hit("读取本地状态",stock());
  await until(()=>button("重新读取",stock()),"empty query failure did not offer a retry");
  check(stock().textContent.includes("上次读取") && quantityValues()==="23,0,2,1","stale totals looked current after an empty query");
  hit("重置",stock());
  await until(()=>stock().querySelectorAll("tbody tr").length===25,"reset after read failure unavailable");
  failList=true;
  hit("下一页",stock());
  await until(()=>button("重新读取",stock()),"second page failure did not offer a retry");
  check(button("上一页",stock()) && !button("上一页",stock()).disabled && button("下一页",stock()).disabled &&
    !stock().querySelector("tbody") && quantityValues()==="—,—,—,—","failed stock page trapped navigation or retained old scope");
  hit("上一页",stock());
  await until(()=>stock().querySelectorAll("tbody tr").length===25,"previous stock page did not load after a failure");
  incompleteStock=true;
  hit("读取本地状态",stock());
  await until(()=>stock().textContent.includes("列表内容或分页信息待核实") || !stock().querySelector("tbody"),
    "invalid inventory page did not settle");
  check(stock().textContent.includes("上次读取") && stock().querySelectorAll("tbody tr").length===25 &&
    quantityValues()==="23,0,2,1" && stock().querySelector("tbody input").disabled,
    "incomplete inventory page replaced the prior list or allowed selection");
  hit("读取本地状态",stock());
  await until(()=>!stock().querySelector("tbody input")?.disabled && !stock().textContent.includes("分页信息待核实"),
    "valid inventory after damaged page not restored");
  const selectPending = stock().querySelectorAll("tbody input")[6];
  const selectNeedsUpdate = stock().querySelectorAll("tbody input")[2];
  selectPending.click();
  await until(()=>stock().textContent.includes("跨页已选 1 条"),"single credential selection missing");
  checkStockBatch("手动上传","加入自动补充库存","删除所选");
  checkStockToolbar();
  selectNeedsUpdate.click();
  await until(()=>stock().textContent.includes("跨页已选 2 条"),"mixed credential selection missing");
  checkStockBatch("删除所选");
  hit("清除选择",stock());
  await until(()=>!selectPending.checked && !selectNeedsUpdate.checked,"clear did not remove both selections");
  checkStockBatch();
  // Applying a new scope with a cross-page selection must not carry hidden
  // credentials into the next batch dialog. A cancelled dialog writes nothing.
  stock().querySelector("tbody input").click();
  hit("下一页",stock());
  await until(()=>stock().textContent.includes(items.at(-1).email),"last item missing before filtering");
  stock().querySelector("tbody input").click();
  await until(()=>stock().textContent.includes("跨页已选 2 条"),"cross-page picks missing before filtering");
  checkStockBatch("手动上传","删除所选");
  const more=stock().querySelector('[aria-controls="stock-filter-options"]');
  check(more.offsetWidth && !byLabel("库存状态").offsetWidth,"advanced filters should start collapsed");
  more.click();
  await until(()=>byLabel("库存状态")?.offsetWidth,"advanced filters did not open");
  const states=byLabel("库存状态");
  for (const [state,count] of [["",26],["pending",23],["needs_update",1],["available",0]]) {
    const option=[...states.options].find(item => item.value===state);
    check(option?.textContent.endsWith("（"+count+"）"),"inaccurate full-inventory count for "+state);
  }
  inputValue(states,"needs_update");
  hit("筛选",stock());
  await until(()=>more.getAttribute("aria-label").includes("（1）") && more.querySelector(".stock-filter-count")?.offsetWidth && stock().querySelectorAll("tbody tr").length===1,"advanced filter not applied");
  check(more.getAttribute("aria-expanded")==="false" && document.activeElement===more,"applying filters did not collapse or return focus");
  check(stock().querySelector("tbody tr").textContent.includes(items[2].email) && stock().querySelector("tbody tr").textContent.includes("需要更新授权"),"filtered item or its actual state missing");
  check(!stock().querySelector("tbody input").checked, "filtered result inherited earlier picks");
  checkStockBatch();
  stock().querySelector("tbody input").click();
  hit("删除所选",stock());
  await until(()=>dialog()?.querySelector(".inventory-removal-items bdi")?.textContent === items[2].email,"filtered selection named the wrong credential");
  check(dialog().querySelectorAll(".inventory-removal-items li").length === 1,"filtered batch retained hidden picks");
  downEscape(); await until(()=>!dialog(),"filtered removal preview did not close");
  check(!document.body.innerText.includes("账号列表响应不完整"),"inventory fixture served an incomplete account page");
  check(quantityValues() === "23,0,2,1", "quantity cards followed list filtering");
  check(!calls.some(call=>call.includes("targets/")) && mutations.length===0,"filtering the shared inventory touched a target");
  hit("重置",stock()); await until(()=>stock().querySelectorAll("tbody tr").length===25,"filter reset did not restore the inventory");

  const cpa = {type:"codex", ...syntheticAccount(3).credentials};
  const firstFile = jsonFile("fixture1.json", {exported_at:"2026-11-25T02:22:00Z",proxies:[],accounts:[
    {...syntheticAccount(1), extra:{number:JSON.rawJSON("9007199254740993")}}, syntheticAccount(2),
  ]});
  const secondFile = jsonFile("fixture2.json", cpa);
  const foreign = [{type:"apikey",platform:"openai"}, {type:"apikey",platform:"openai"}, {type:"oauth",platform:"anthropic"}];
  const arrayFile = jsonFile("mixed.json", [cpa, syntheticAccount(4), ...foreign, {unsupported:{access_token:secret}}]);
  const foreignFile = jsonFile("other-accounts.json", {type:"sub2api-data",version:1,accounts:foreign});
  const otherFile = new File(["invalid " + secret], "unreadable.json", {type:"application/json"});
  const emptyFile = jsonFile("empty.json", []);
  const unknownFile = jsonFile("version.json", {type:"sub2api-data",version:2,accounts:[syntheticAccount(1)]});
  const readsBeforeDrop = calls.length;
  dropFiles(stock(), [firstFile, secondFile, arrayFile, otherFile, emptyFile, foreignFile, unknownFile]);
  await until(()=>queueSummary().includes("2 个文件无法统计"),"dropped files did not finish counting");
  for (const [file,expected] of [[firstFile,"2 个账号"],[secondFile,"1 个账号"],[arrayFile,"2 个账号"],
    [emptyFile,"0 个账号"],[foreignFile,"0 个账号"],[otherFile,"无法统计"],[unknownFile,"无法统计"]]) {
    check(queuedFile(file.name)?.textContent.includes(expected),"wrong preview for " + file.name);
  }
  check(queuedFile(arrayFile.name).textContent.includes("1 项格式未识别"), "mixed array hides unsupported items");
  check(queueSummary().includes("已识别 5 个账号") && queueSummary().includes("1 项格式未识别"), "partial estimate presented as complete");
  check(button("导入凭证（已识别 5 个账号）",dialog())?.disabled === false, "partial-count action omitted the qualifying label or blocked submission");
  for (const file of [firstFile,secondFile,arrayFile,emptyFile,foreignFile]) hit("移除 "+file.name,dialog());
  await until(()=>button("导入凭证（数量待核实）",dialog())?.disabled === false,"unknown-only action presented an account count or blocked submission");
  check(calls.length===readsBeforeDrop,"preview issued an inventory request before saving");
  check(mutations.length===0 && !dialog().textContent.includes(secret),"drop submitted or exposed queued content");
  hit("关闭",dialog());
  await until(()=>!dialog(),"discard dropped files");
  const importTrigger=hit("导入凭证");
  await until(()=>dialog(),"import dialog missing");
  check(button("选择凭证文件",dialog()) && !button("追加文件",dialog()) &&
    !dialog().textContent.includes(firstFile.name),"empty import retained the abandoned queue");
  dropFiles(dialog(), [emptyFile]);
  await until(()=>button("导入 0 个账号",dialog())?.disabled === false && queueSummary().includes("共 0 个账号"),"known-empty batch did not preserve its zero count and server receipt action");
  hit("移除 "+emptyFile.name,dialog());
  await until(()=>document.activeElement===button("选择凭证文件",dialog()) && !queuedFile(emptyFile.name),
    "removing the last file did not restore the empty file picker and keyboard focus");
  const fileInput=dialog().querySelector('[type="file"]'), transfer=new DataTransfer();
  transfer.items.add(firstFile);
  transfer.items.add(jsonFile("remove.json", [cpa, syntheticAccount(4)]));
  fileInput.files=transfer.files; fileInput.dispatchEvent(new Event("change",{bubbles:true}));
  await until(()=>button("导入 4 个账号",dialog())?.disabled === false,"native selection did not total the accounts in both files");
  await until(()=>queueSummary().includes("共 4 个账号"),"file picker did not display batch account count");
  check(button("追加文件",dialog()) && !button("选择凭证文件",dialog()),"file list did not replace the empty drop area");
  // Pause this file read so both views can be checked before the preview finishes.
  const readFile = FileReader.prototype.readAsArrayBuffer;
  let finishRead;
  FileReader.prototype.readAsArrayBuffer = function(file) {
    finishRead = () => readFile.call(this,file);
  };
  try {
    dropFiles(dialog(),[secondFile,new File(["text"],"invalid.txt",{type:"text/plain"})]);
    await until(()=>finishRead && button("正在统计账号…",dialog())?.disabled && queueSummary().includes("1 个文件统计中"),"pending preview left a stale account total on the import button");
  } finally {
    FileReader.prototype.readAsArrayBuffer = readFile;
    finishRead?.();
  }
  await until(()=>button("导入 5 个账号",dialog()) && dialog().querySelector('[role=alert]')?.textContent.includes("invalid.txt"),"mixed drop did not update the account count and explain the rejected file");
  await until(()=>queueSummary().includes("共 5 个账号"),"appending a file did not increase account count");
  hit("移除 remove.json",dialog());
  await until(()=>button("导入 3 个账号",dialog()) && !dialog().querySelector('[aria-label="移除 remove.json"]'),"removing a file did not subtract its two accounts from the action");
  check(queueSummary().includes("共 3 个账号"),"removal did not update the batch account count");
  check(document.activeElement===button("移除 "+secondFile.name,dialog()),"removing a middle row lost keyboard focus");
  check(mutations.length===0 && !dialog().textContent.includes(secret),"editing queue submitted private data");
  check(dialog().scrollWidth<=dialog().clientWidth+1,"import dialog overflows viewport");
  const importSubmit = button("导入 3 个账号",dialog());
  importSubmit.click(); importSubmit.click();
  await until(()=>releaseLostImport && dialog()?.textContent.includes("正在保存凭证"),"save-in-progress state missing");
  check(button("关闭",dialog())?.disabled && !openFilePicker(),"in-flight save left an active file picker or dismiss action");
  downEscape();
  dropFiles(dialog(),[secondFile]);
  check(dialog() && !queuedFile(secondFile.name) && mutations.join()==="POST imports","saving allowed dismissal, extra files or a second request");
  releaseLostImport();
  await until(()=>dialog()?.textContent.includes("提交结果待核实"),"lost import response was not quarantined");
  check(batches.has(dialog().querySelector(".inventory-import-batch-id code")?.textContent),
    "rapid import submission replaced the admitted batch's recovery identifier");
  const savedImport=JSON.parse(sessionStorage.getItem("tosub2.inventory.pending-import"));
  check(Object.keys(savedImport).sort().join()==="count,entries,id" && savedImport.count===2 && savedImport.entries.join()==="2,1",
    "pending import lost file coverage or retained private content");
  check(!document.body.textContent.includes(secret) && fileInput.files.length===0,"import secret retained after submit");
  dropFiles(dialog(), [secondFile]);
  check(!openFilePicker() && !button("继续导入",dialog()) && !queuedFile(secondFile.name) && mutations.join()==="POST imports",
    "a drop during receipt recovery staged another import");
  hit("读取批次回执");
  await until(()=>dialog()?.textContent.includes("逐项回执不完整"),"partial JSON reply marked the import complete");
  check(!openFilePicker() && !dialog()?.querySelector(".inventory-batch") &&
    !button("结束查询",dialog()) && !button("开始新批次",dialog()) &&
    sessionStorage.getItem("tosub2.inventory.pending-import")===JSON.stringify(savedImport),
    "incomplete read unlocked a fresh import or discarded its original coverage");
  hit("读取批次回执");
  await until(()=>dialog()?.textContent.includes("本批没有新增凭证"),"readback counted duplicates as new material");
  const resultList=dialog().querySelector('[aria-label="逐项导入回执"]');
  check(resultList?.closest("details")?.open && resultList.children.length===3 &&
    [...resultList.children].map(row=>row.querySelector("div")?.textContent || "").join(",").startsWith("重复导入,重复导入,已拒绝"),
    "mixed receipt did not show its two duplicates and one rejection");
  check(mutations.join()==="POST imports","import replay or remote action");
  hit("复制批次编号",dialog()); await until(()=>batches.has(copied),"batch copy");
  dropFiles(dialog(), [secondFile]);
  check(!openFilePicker() && !queuedFile(secondFile.name),"an incidental drop replaced a completed receipt");
  hit("继续导入",dialog());
  await until(()=>openFilePicker() && button("选择凭证文件",dialog()),"explicit next batch did not restore file selection");
  check(!dialog().querySelector(".inventory-batch") && !queuedFile(firstFile.name) &&
    mutations.join()==="POST imports","continuing retained old material or submitted a second import");
  dropFiles(dialog(),[firstFile]);
  await until(()=>queuedFile(firstFile.name)?.textContent.includes("2 个账号"),"could not preview the next batch");
  hit("导入 2 个账号",dialog());
  await until(()=>dialog()?.textContent.includes("批次待核实") && openFilePicker(),"pending local save did not offer original-file recovery");
  check(!button("继续导入",dialog()) && !queuedFile(firstFile.name) && mutations.length===2,"pending batch was treated as final or replayed");
  hit("读取批次回执",dialog());
  await until(()=>releasePendingRead && dialog()?.textContent.includes("正在核对批次回执"),"pending batch lookup did not use its original operation ID");
  check(!openFilePicker() && mutations.length===2,"receipt lookup allowed modifying the pending batch");
  releasePendingRead();
  await until(()=>dialog()?.textContent.includes("批次待核实") && openFilePicker(),"verified pending result did not re-enable original-file recovery");
  dropFiles(dialog(),[secondFile]);
  await until(()=>button("继续导入 1 个账号",dialog()),"single item retry unavailable");
  hit("继续导入 1 个账号",dialog());
  await until(()=>dialog()?.textContent.includes("文件条目数与原批次不同"),"mismatched retry reached submission");
  check(mutations.length===2,"mismatched retry posted a different file");
  hit("移除 "+secondFile.name,dialog());
  await until(()=>!queuedFile(secondFile.name),"could not replace the wrong retry file");
  dropFiles(dialog(),[firstFile]);
  await until(()=>queuedFile(firstFile.name)?.textContent.includes("2 个账号"),"original file could not be reselected");
  check(mutations.length===2 && !button("导入 2 个账号",dialog()),"reselecting pending material silently started a new batch");
  hit("继续导入 2 个账号",dialog());
  await until(()=>!dialog(),"successful import continuation did not close automatically");
  check(stock().textContent.includes("新增 1 条，1 条已在库存中"),"completed import did not distinguish new and duplicate credentials");
  check(mutations.length===3 && !stock().textContent.includes(pendingImportId) && !stock().textContent.includes("最近导入批次") &&
    !document.body.textContent.includes(secret),"local continuation repeated a save or exposed material or its batch ID");
  await until(()=>document.activeElement===importTrigger && !one('input[type=file]'),"closed dialog retained material or lost focus");

  // Looking up a complete batch starts with a summary. Opening the original
  // receipt must restore all ordinals without another read or a repeated save.
  const archiveId="historical-import";
  batches.set(archiveId,{id:archiveId,status:"complete",results:Array.from({length:2000},(_,index) => ({
    fileIndex:1,itemIndex:index+1,id:items[0].id,status:"duplicate",code:index ? "DUPLICATE_GRANT" : "REMOVED_GRANT_RETAINED",
  }))});
  hit("导入凭证",stock());
  await until(()=>dialog(),"historical import lookup did not open");
  hit("核对导入批次",dialog());
  const lookup=await until(()=>dialog().querySelector("#inventory-import-lookup-form input")?.offsetWidth &&
    dialog().querySelector("#inventory-import-lookup-form input"),"batch ID field missing");
  const malformedId="incomplete-history";
  batches.set(malformedId,{id:malformedId,status:"complete",results:[]});
  inputValue(lookup,malformedId);
  await until(()=>!button("读取批次回执",dialog()).disabled,"batch lookup unavailable");
  hit("读取批次回执",dialog());
  await until(()=>dialog()?.textContent.includes("逐项回执不完整"),"malformed history shown as complete");
  const retryLookup=dialog().querySelector("#inventory-import-lookup-form input");
  check(retryLookup?.offsetWidth && retryLookup.value===malformedId && openFilePicker() &&
    !sessionStorage.getItem("tosub2.inventory.pending-import") && !button("核对导入回执",stock()) && mutations.length===3,
    "read-only history lookup created a pending import or blocked another batch");
  // A valid historical pending result may be followed by an incomplete
  // response. Exiting that lookup must not authorize resubmission.
  batches.set(malformedId,{id:malformedId,status:"pending",results:[{fileIndex:1,itemIndex:1,status:"save_pending"}]});
  hit("读取批次回执",dialog());
  await until(()=>dialog()?.textContent.includes("批次待核实") && openFilePicker(),"valid pending history not displayed");
  const historyKey="tosub2.inventory.pending-import";
  const storedLookup=JSON.parse(sessionStorage.getItem(historyKey));
  check(storedLookup?.id===malformedId && storedLookup.count===0,"lookup recorded a fictitious submission");
  batches.set(malformedId,{id:malformedId,status:"complete",results:[]});
  hit("读取批次回执",dialog());
  await until(()=>dialog()?.textContent.includes("逐项回执不完整"),"pending history verified from incomplete response");
  check(!openFilePicker() && button("结束查询",dialog()) && mutations.length===3 &&
    sessionStorage.getItem(historyKey)===JSON.stringify(storedLookup),"pending history stranded the lookup or allowed a write");
  hit("关闭",dialog());
  await until(()=>!dialog() && button("核对导入回执",stock()),"closing dropped the historical lookup");
  hit("核对导入回执",stock());
  await until(()=>dialog()?.querySelector(".inventory-import-batch-id code")?.textContent===malformedId,"original lookup lost after reopen");
  hit("结束查询",dialog());
  const corrected=await until(()=>dialog()?.querySelector("#inventory-import-lookup-form input"),"historical batch ID could not be corrected");
  await until(()=>document.activeElement===corrected && openFilePicker(),"history exit did not restore editable focus");
  check(corrected.value===malformedId && !sessionStorage.getItem(historyKey) && mutations.length===3,"lookup exit changed a submission");
  batches.delete(malformedId);
  inputValue(corrected,archiveId);
  await until(()=>corrected.value===archiveId && !dialog().textContent.includes("逐项回执不完整"),"historical batch ID could not be corrected");
  hit("读取批次回执",dialog());
  const archived=await until(()=>dialog()?.querySelector(".inventory-import-receipt-rows"),"completed history not readable");
  check(!archived.open && archived.querySelector("summary").textContent.includes("2000") && !archived.querySelector("li"),
    "closed import receipt built hidden rows");
  archived.querySelector("summary").click();
  await until(()=>archived.querySelectorAll("li").length===2000,"expanded import receipt missed rows");
  check(archived.querySelector("li:first-child").textContent.includes("本地材料已删除") &&
    [...archived.querySelectorAll("li")].every((row,i)=>row.querySelector("span").textContent.includes("第 "+(i+1)+" 项")),
    "historical import lost a tombstone or changed ordinal order");
  archived.querySelector("summary").click();
  await until(()=>!archived.querySelector("li"),"closed import receipt retained hidden rows");
  check(mutations.length===3 && calls.filter(path=>path.endsWith("imports/"+archiveId)).length===1,
    "reading the archived batch repeated a write or requested its rows again");
  hit("关闭",dialog());
  await until(()=>!dialog(),"historical import did not close");
  batches.delete(archiveId);

  const first=stock().querySelector("tbody tr"), detail=hit("详情",first);
  const historySelector = "details.stock-history-disclosure";
  const history = await until(()=>dialog()?.querySelector(historySelector),"history control missing");
  const historyToggle = history.querySelector(":scope > summary");
  check(!history.open && historyToggle?.innerText.includes("操作历史") &&
    historyToggle.innerText.includes(String(detailHistory.length)) && !history.innerText.includes("PROVIDER_STATUS_123456") &&
    history.textContent.includes(detailHistory.at(-1).operationId),
    "detail did not open with a collapsed history count");
  const detailBody = dialog().querySelector(".stock-detail-body");
  const metadata = detailBody.querySelector(".stock-identifiers");
  metadata.querySelector("summary").click();
  check(metadata.open && metadata.textContent.includes(items[0].id), "full inventory ID missing from detail disclosure");
  historyToggle.click();
  const eventRows = [...history.querySelectorAll(".stock-history li")];
  check(history.open && eventRows.length === detailHistory.length && eventRows.every((row, index) =>
    row.querySelector("time")?.dateTime === detailHistory[detailHistory.length - 1 - index].at),
    "expanded history missed records or displayed them out of order");
  const eventDetails = eventRows[0].querySelector("details");
  check(eventDetails && !eventDetails.open, "operation identifiers should start collapsed");
  eventDetails.querySelector("summary").click();
  check(eventDetails.open && eventDetails.innerText.includes(detailHistory.at(-1).operationId) &&
    eventDetails.innerText.includes("PROVIDER_STATUS_123456") && !dialog().textContent.includes(secret),
    "event readout omitted the operation ID or result code, or exposed material");
  const footer = dialog().querySelector(".stock-detail-footer");
  const footerTop = footer.getBoundingClientRect().top;
  detailBody.scrollTop = detailBody.scrollHeight;
  check(detailBody.scrollTop > 0 && Math.abs(footer.getBoundingClientRect().top - footerTop) < 1 &&
    detailBody.scrollWidth <= detailBody.clientWidth + 1, "long detail overflowed or moved the footer");
  for (const name of ["删除本地凭证", "下载原始导入材料", "下载本地当前授权"]) {
    const control = button(name, footer);
    const box = control?.getBoundingClientRect();
    check(box && !control.disabled && box.bottom <= innerHeight && box.left >= 0 && box.right <= innerWidth &&
      control.contains(document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2)), "detail action unreachable: " + name);
  }
  // When no local actions remain available, the last native disclosure is
  // the keyboard boundary. Its hidden copy button must stay out of reach.
  footer.inert = true;
  const lastSummary = eventRows.at(-1).querySelector("summary");
  const firstControl = dialog().querySelector('[aria-label="读取本地状态"]');
  lastSummary.focus();
  for (const [shiftKey, expected] of [[false, firstControl], [true, lastSummary]]) {
    const tab = new KeyboardEvent("keydown",{key:"Tab",shiftKey,bubbles:true,cancelable:true});
    document.activeElement.dispatchEvent(tab);
    check(tab.defaultPrevented && document.activeElement === expected, "history keyboard boundary skipped a native disclosure");
  }
  footer.inert = false;
  historyToggle.click();
  check(!history.open && !history.innerText.includes(detailHistory.at(-1).operationId), "collapsing history left event data visible");
  historyToggle.click();
  check(eventDetails.open && eventDetails.innerText.includes(detailHistory.at(-1).operationId),
    "reopening history lost an expanded entry");
  const copyEvent = hit("复制操作编号",eventDetails);
  await until(()=>copied===detailHistory.at(-1).operationId,"history copied the wrong ID");
  const previous = detailHistory.at(-1);
  detailHistory.push({...previous,at:new Date(Date.parse(previous.at)+1000).toISOString(),operationId:"next-history-operation"});
  dialog().querySelector('[aria-label="读取本地状态"]').click();
  await until(()=>history.querySelectorAll(".stock-history li").length===detailHistory.length,"appended history entry not visible");
  check(eventDetails.open && history.querySelector(".stock-history li:nth-child(2) details")===eventDetails &&
    eventDetails.innerText.includes(previous.operationId) && document.activeElement===copyEvent,
    "refresh migrated an expanded history event or lost keyboard focus");
  detailHistory.pop();
  hit("下载原始导入材料",dialog()); await until(()=>downloaded === items[0].email + ".json","original filename did not match its email");
  check(downloads.length === 1 && downloads[0].version === "source" && !downloads[0].format,"original material was converted");
  await until(()=>!button("关闭",dialog()).disabled,"download remained busy");
  const downloadPicker = () => document.querySelector('input[name="credential-download-format"]')?.closest("form");
  hit("下载本地当前授权",dialog());
  let picker = await until(downloadPicker,"current download did not offer a format");
  check(downloads.length === 1 && picker.querySelector("legend").textContent.includes("凭证格式"),"opening the format chooser sent a download");
  hit("取消",picker);
  await until(()=>!downloadPicker(),"download cancellation left the format chooser open");
  for (const [format,label] of [["cpa","CPA"],["sub2api","Sub2API"]]) {
    downloaded = "";
    hit("下载本地当前授权",dialog());
    picker = await until(downloadPicker,"current download did not reopen");
    picker.querySelector('input[value="' + format + '"]').click();
    await until(()=>button("下载 " + label + " 凭证",picker),"chosen format not shown");
    hit("下载 " + label + " 凭证",picker);
    await until(()=>downloaded === items[0].email + ".json","formatted credential filename did not match its email");
    check(downloads.at(-1).version === "current" && downloads.at(-1).format === format,"incorrect current credential format");
  }
  check(downloads.length === 3,"download repeated or cancellation exported credentials");
  downEscape(); await until(()=>!dialog(),"details did not close"); check(document.activeElement===detail,"detail focus lost");
  hit("详情",first);
  const reopenedHistory = await until(()=>dialog()?.querySelector(historySelector),"history missing on reopening the item");
  check(!reopenedHistory.open, "reopening the item left the previous history expanded");
  downEscape(); await until(()=>!dialog(),"reopened item did not close");
  hit("详情",stock().querySelectorAll("tbody tr")[1]);
  const version = label => [...(dialog()?.querySelectorAll("dt") || [])].find(node => node.textContent===label)?.nextElementSibling?.textContent;
  await until(()=>version("清理配置版本"),"cleanup versions missing");
  check(!dialog().querySelector(historySelector) && !dialog().querySelector(".stock-history li"), "empty history offered an expansion");
  check(version("清理配置版本")==="1152921504606846973" && version("派发配置版本")==="1152921504606846971" &&
    version("清理策略版本")==="12" && version("派发策略版本")==="7","cleanup versions rounded or taken from upload");
  check(version("兼容目标")==="CPA、Sub2API" && version("自动巡检状态")==="已确认不可恢复" &&
    version("状态原因").includes("不可恢复") && version("上传时间").includes("核实时间") &&
    dialog().querySelector('time[datetime="'+inspectionAt+'"]') && dialog().querySelector('time[datetime="'+problemAt+'"]'),
    "detail omitted original target compatibility or automatic inspection evidence");
  downEscape(); await until(()=>!dialog(),"cleanup details did not close");
  first.querySelector('input[type=checkbox]').click();
  await until(()=>byLabel("派发时忽略"),"source mapping control missing");
  check(button("加入自动补充库存").disabled,"unresolved mapping could activate");
  stock().querySelector('[aria-label="下一页"]').click();
  await until(()=>stock().textContent.includes(items.at(-1).email),"second page not current");
  stock().querySelector('tbody input').click();
  await until(()=>stock().textContent.includes("跨页已选 2 条"),"selection lost between pages"); byLabel("派发时忽略").click();
  await until(()=>!button("加入自动补充库存").disabled,"explicit mapping did not enable");
  hit("加入自动补充库存");
  await until(()=>stock().textContent.includes("已读取 2 条回执"),"activation receipt missing");
  const activationNotice=stock().querySelector(".inventory-notice[role=alert]")?.textContent;
  check(activationNotice?.includes("1 条已改为") && activationNotice.includes("1 条未按本次请求变更"),
    "a matching current state hid a rejected activation");
  await until(()=>quantityValues() === "21,2,2,1", "quantity cards did not reflect cross-page activation");

  const writesBeforeManual = mutations.length;
  stock().querySelector("tbody input").click();
  hit("上一页",stock());
  const staleRow = await until(()=>[...stock().querySelectorAll("tbody tr")].find(tr=>tr.textContent.includes(items[5].email)),"first page did not return");
  staleRow.querySelector("input").click();
  await until(()=>stock().textContent.includes("跨页已选 2 条"),"selection was not recorded before the change");
  Object.assign(items[5], {revision:items[5].revision+1, state:"accepted", target:"cpa"});
  hit("读取本地状态",stock());
  await until(()=>!staleRow.querySelector("input").checked &&
    stock().textContent.includes("跨页已选 1 条"),"a changed credential stayed selected or the other page lost its selection");
  const namedRow = await until(()=>[...stock().querySelectorAll("tbody tr")].find(tr=>tr.textContent.includes(items[4].email)),"manual selection did not change pages");
  namedRow.querySelector("input").click();
  await until(()=>stock().textContent.includes("跨页已选 2 条"),"manual batch lost off-page selection");
  const manualTrigger = hit("手动上传",stock());
  const uploadButton = () => button("上传 2 条凭证",dialog());
  const destination = () => dialog().querySelector("select");
  const mapping = () => dialog().querySelector(".inventory-mapping input");
  await until(()=>dialog()?.textContent.includes("cpa.synthetic.invalid") && mapping(),"saved target address or mapping missing");
  check(uploadButton().disabled && !mapping().checked, "unconfirmed source mapping enabled a manual send");
  delayedTarget="sub2api";
  inputValue(destination(),"sub2api");
  const releaseOtherTarget = await until(()=>releaseRead,"other target read was not held");
  releaseRead=null;
  delayedTarget="cpa";
  inputValue(destination(),"cpa");
  const releaseReturnedTarget = await until(()=>releaseRead,"returned target did not re-read its configuration");
  mapping().click();
  check(uploadButton().disabled && !dialog().textContent.includes("cpa.synthetic.invalid"),"switching back used the former address while the current read was pending");
  releaseReturnedTarget(); releaseOtherTarget(); releaseRead=null;
  await until(()=>!uploadButton().disabled,"fresh returned target did not enable upload");
  downEscape();
  await until(()=>!dialog() && document.activeElement === manualTrigger,"manual cancellation lost selection focus");
  delayedTarget="cpa";
  hit("手动上传",stock());
  await until(()=>releaseRead && destination(),"manual target status request was not held");
  inputValue(destination(),"sub2api");
  await until(()=>dialog().textContent.includes("sub2api.synthetic.invalid"),"manual destination did not switch");
  releaseRead(); releaseRead=null;
  await delay();
  check(!dialog().textContent.includes("cpa.synthetic.invalid") && destination().value === "sub2api","late saved CPA address replaced selected target");
  mapping().click(); await until(()=>!uploadButton().disabled,"explicit source mapping did not enable upload");
  inputValue(destination(),"cpa");
  await until(()=>dialog().textContent.includes("cpa.synthetic.invalid") && !mapping().checked,"mapping consent leaked into another destination");
  mapping().click();
  await until(()=>!uploadButton().disabled,"current CPA binding unavailable");
  cpaAddressGeneration++;
  window.dispatchEvent(new Event("online"));
  await until(()=>button("读取最新配置",dialog()) && uploadButton().disabled,"reconfigured target enabled an unreviewed destination");
  check(dialog().querySelector(".inventory-upload-address").textContent.includes("cpa.synthetic.invalid"),"displayed target silently replaced");
  hit("读取最新配置",dialog());
  await until(()=>dialog().textContent.includes("cpa-v2.synthetic.invalid") && !mapping().checked && uploadButton().disabled,"new target address did not reset source mapping");
  mapping().click(); await until(()=>!uploadButton().disabled,"reviewed address unavailable");
  dialog().querySelector(".inventory-upload-selection summary").click();
  check(dialog().textContent.includes(items.at(-1).email) && dialog().textContent.includes(items[4].email) &&
    dialog().scrollWidth === dialog().clientWidth && document.documentElement.scrollWidth <= innerWidth+1, "selected identities missing or manual dialog overflows");
  check(mutations.length === writesBeforeManual, "reviewing upload target performed a mutation");
  hit("上传 2 条凭证",dialog());
  await until(()=>releaseManual && button("关闭手动上传",dialog())?.disabled, "manual dispatch did not lock during the request");
  downEscape(); check(!!dialog() && !button("核对上传回执",dialog()), "active dispatch was misreported or dismissed");
  const manualId=dialog().querySelector(".inventory-upload-operation code").textContent;
  const pendingManual = () => JSON.parse(sessionStorage.getItem("tosub2.inventory.pending-uploads"))?.some(
    record => record.id === manualId && record.target === "cpa");
  const nextManualRead = async (index,message) => {
    const read = await until(()=>manualReads[index]?.reply && manualReads[index],message);
    check(read.id === manualId && read.target === "cpa","receipt lookup changed the operation or target");
    return read;
  };
  const progress = () => dialog()?.querySelector(".inventory-upload-progress");
  const checkCurrentRead = () => check(!!button("结束等待",dialog()) && button("运行记录").disabled &&
    !dialog().querySelector('[aria-label="逐条上传结果"]') && pendingManual(),
    "late reply changed the receipt or released a newer request");
  const firstRead = await nextManualRead(0,"slow submission did not look up the original receipt automatically");
  check(firstRead.at-manualPostAt >= 900,"a fast POST would have triggered an unnecessary receipt lookup");
  firstRead.reply(manualJournal);
  await until(()=>progress()?.textContent.includes("正在进行上传前模型检查") && progress().textContent.includes("已确认保存 1 / 2 条") &&
    progress().textContent.includes("第 2 / 2 条") && progress().textContent.includes(items[4].email),
    "automatic read did not name the active selection, model check and confirmed count");
  checkCurrentRead();
  const oldRead = await nextManualRead(1,"started receipt did not continue reading automatically");
  hit("结束等待",dialog());
  await until(()=>button("核对上传回执",dialog()) && !button("运行记录").disabled &&
    dialog().querySelector('[role="alert"]')?.textContent.includes("待核实"),"ending a pending request did not unlock navigation and offer receipt recovery");
  check(pendingManual() && !dialog().querySelector('[aria-label="逐条上传结果"]') && mutations.length === writesBeforeManual + 1,
    "ending the wait settled or replayed an unconfirmed upload");
  check(!manualUploadSignal?.aborted,"ending the wait cancelled the server-side upload");
  check(oldRead.signal?.aborted,"ending a receipt lookup left its GET running");
  hit("复制操作编号",dialog()); await until(()=>copied===manualId,"manual operation ID copy failed");
  hit("关闭",dialog()); await until(()=>!dialog() && button("查看上传回执",stock()),"manual recovery entry missing");
  hit("运行记录"); await until(()=>one('[aria-label="全部目标巡检记录"] .rf-item'),"missing manual run history");
  const manualHistory = id => one('.rf-item[data-operation-id="'+id+'"]');
  const conflict = manualHistory("conflicting-cpa-manual");
  conflict.querySelector(".rf-row").click();
  await until(()=>conflict.querySelector(".rf-body")?.textContent.includes("存在冲突"),"conflicting manual history did not retain recovery guidance");
  check(conflict.querySelector(".rf-status").textContent.includes("待核实") && !conflict.textContent.includes("上传成功") &&
    !conflict.textContent.includes("已保存") && conflict.querySelector("code")?.textContent === "conflicting-cpa-manual",
    "conflicting manual history confirmed a delivery or lost the operation ID");
  runs.splice(runs.findIndex(row=>row.operationId==="conflicting-cpa-manual"),1);
  manualHistory(manualId).querySelector(".rf-row").click();
  await until(()=>manualHistory(manualId)?.querySelector(".inventory-upload-progress")?.textContent.includes("正在进行上传前模型检查"),
    "running history did not show the same model check as the dialog");
  const oldHistory = manualHistory("earlier-cpa-manual");
  oldHistory.querySelector(".rf-row").click();
  const historicalRows = () => oldHistory.querySelector('[aria-label="逐条上传结果"]');
  await until(()=>historicalRows()?.children.length===2,"older terminal receipt missing from history");
  releaseManual(); await delay();
  check(historicalRows().children[0].textContent.includes("未执行") && historicalRows().children[0].textContent.includes("库存版本已变化") &&
    ["身份冲突","未发送","同名邮箱文件"].every(text=>historicalRows().children[1].textContent.includes(text)) &&
    pendingManual() && !button("库存").disabled, "late POST replaced older history or lost the historical reasons");
  hit("库存"); await until(()=>button("查看上传回执",stock()),"manual recovery lost across tabs");
  hit("查看上传回执",stock());
  const reopened = await nextManualRead(2,"viewing a pending receipt did not start reading automatically");
  oldRead.reply(manualReceipt);
  await delay(); checkCurrentRead();
  manualReadIssue = innerWidth < 600 ? "unavailable" : "incomplete";
  reopened.reply(manualJournal);
  await until(()=>progress()?.textContent.includes("已确认保存 1 / 2 条"),"reopened receipt did not follow current progress");
  const beforeIssues = manualReads.length;
  await until(()=>button("核对上传回执",dialog()) && !button("运行记录").disabled &&
    !dialog().querySelector('[aria-label="逐条上传结果"]') && dialog().querySelector('[role="alert"]'),
    "repeated receipt read failures did not release the lock for explicit recovery",10000);
  const alert = dialog().querySelector('[role="alert"]').textContent;
  check(manualReads.length === beforeIssues + 3 && pendingManual() &&
    (manualReadIssue !== "incomplete" || alert.includes("逐条回执尚不完整")),
    "incomplete reads finalized the batch or kept retrying without limit");
  manualReadIssue = "";
  const retryIndex = manualReads.length;
  hit("核对上传回执",dialog());
  const retry = await nextManualRead(retryIndex,"explicit recovery did not read the same operation");
  retry.reply(manualJournal);
  const terminal = await nextManualRead(retryIndex+1,"started recovery did not follow through to a terminal receipt");
  Object.assign(manualJournal,manualReceipt);
  terminal.reply(manualJournal);
  const manualResults=await until(()=>dialog()?.querySelector('[aria-label="逐条上传结果"]'),"could not recover all named upload results");
  const unsentReason = innerWidth < 600 ? ["尚未发送","HTTP 402"] : ["尚未发送","CPA","同名文件","未发送"];
  check(manualResults.children.length === 2 && manualResults.children[0].textContent.includes(items.at(-1).email) &&
    manualResults.children[0].textContent.includes("上传成功") && manualResults.children[0].textContent.includes("等待额度窗口更新") &&
    manualResults.children[1].textContent.includes(items[4].email) &&
    unsentReason.every(text => manualResults.children[1].textContent.includes(text)) && !button("核对上传回执",dialog()),
    "manual outcomes not presented per selected identity");
  hit("关闭",dialog()); await until(()=>!dialog() && document.activeElement===button("导入凭证",stock()),"settled upload lost keyboard focus");
  check(mutations.length === writesBeforeManual + 1 && !button("查看上传回执",stock()), "manual recovery replayed the POST or retained unresolved state");

  delayedTarget="cpa";
  hit("策略设置"); await until(()=>releaseRead,"first target read was not issued");
  checkTarget("CPA");
  const beforePolicyBrowse=mutations.length;
  const initialPreference=localStorage.getItem(INVENTORY_TARGET_PREFERENCE_KEY);
  targetChoice("Sub2API");
  await until(()=>one(".inventory-connection")?.textContent.includes("sub2api.synthetic"),"new target missing");
  checkTarget("Sub2API");
  const pools = one('[aria-label="服务配置号池"]');
  check(pools?.textContent.includes("#7") && pools.textContent.includes("#8") && !pools.querySelector("input,select"),"saved groups were editable or missing from policy");
  check(document.activeElement === targetSelect(), "policy target switch lost keyboard focus");
  check(mutations.length===beforePolicyBrowse && !automaticTarget.target &&
    localStorage.getItem(INVENTORY_TARGET_PREFERENCE_KEY)===initialPreference,"browsing persisted a new scheduled or manual target");
  check(button("编辑策略")?.getAttribute("aria-expanded")==="false" && policyEditor()?.id===button("编辑策略")?.getAttribute("aria-controls") && !policyEditor().getClientRects().length &&
    policySummary()?.textContent.includes("不限来源"), "saved strategy should be readable before entering edit mode");
  releaseRead(); await delay(); check(!one(".inventory-connection").textContent.includes(connection("cpa").baseUrl),"old target read overwrote new");
  check(one(".inventory-page").textContent.includes("110%"),"capacity incorrectly clamped");
  const readCount = () => one('[aria-label="OAuth 凭证统计"] dt')?.nextElementSibling?.textContent;
  sub2ObservationOverride = {at:fixedTime,complete:false,reason:"management_denied"};
  hit("读取本地状态");
  await until(()=>readCount()==="待核实" && one(".inventory-observation")?.textContent.includes("目标拒绝管理请求"),"denied account list appeared empty");
  const observedRows = Array.from({length:27},(_,i)=>({remoteId:String(i+1),state:"unknown",inScope:true,observedAt:fixedTime}));
  sub2ObservationOverride = {at:fixedTime,complete:false,countBasis:"visible_oauth_records",observedRecords:2,
    reason:"observation_stale",records:observedRows.slice(0,2)};
  hit("读取本地状态");
  await until(()=>readCount()==="2 条" && one('[aria-label="OAuth 凭证统计"]').textContent.includes("上次观察值"),"expired observation appeared fresh");
  const staleMessage = "观察已过期，请重新刷新远端观察";
  const observationCard = one(".inventory-observation");
  const context = observationCard.querySelector("header .observation-context");
  const warning = context.querySelector(".observation-stale");
  check(warning?.textContent===staleMessage && observationCard.innerText.split(staleMessage).length===2 && warning.getBoundingClientRect().width>0,
    "stale observation warning should appear once beside the timestamp in the observation header");
  if (innerWidth>=1200) check(shareLine([context.querySelector("time").getBoundingClientRect(),warning.getBoundingClientRect()]),
    "desktop observation timestamp and stale warning are on different lines");
  const staleAccounts = observationCard.querySelector('[aria-label="OAuth 账号明细"]');
  check(staleAccounts?.querySelectorAll("details > summary").length===2 && !staleAccounts.innerText.includes("OAuth 账号明细") &&
    !/共\s*2\s*条/.test(staleAccounts.innerText) && !button("查看全部",staleAccounts),
    "two observed accounts should follow the column labels without a repeated heading, count or expand-all button");
  sub2ObservationOverride = {at:fixedTime,complete:true,observedRecords:0,normal:0,abnormal:0,unknown:0,percent:0,countComplete:true,quotaComplete:true,reason:"count_low"};
  hit("读取本地状态"); await until(()=>readCount()==="0 条","empty scoped OAuth list was presented as unreadable");
  check(!observationCard.innerText.includes(staleMessage),"fresh observation retained a stale warning");
  sub2ObservationOverride = {at:fixedTime,complete:true,observedRecords:27,countComplete:false,quotaComplete:false,
    normal:0,abnormal:0,unknown:27,reason:"count_incomplete",records:observedRows};
  hit("读取本地状态");
  const accounts=await until(()=>one('[aria-label="OAuth 账号明细"]'),"observation did not show the account list");
  const accountLabels=()=>[...accounts.querySelectorAll("details > summary")].filter(node=>node.offsetWidth>0).map(node=>node.querySelector("bdi").textContent);
  await until(()=>accountLabels().length===5,"initial observation did not show the first five accounts");
  check(accountLabels()[0]==="账号 #1" && accountLabels()[4]==="账号 #5","initial account range was incorrect");
  const historical=accounts.querySelector("details");
  check(historical.querySelector("summary").innerText.includes("未记录") && !historical.querySelector("summary").innerText.includes("已启用"),
    "a historical Sub2API record without account settings was shown as enabled");
  historical.querySelector("summary").click();
  const oldFact=label=>[...historical.querySelectorAll("dt")].find(node=>node.textContent===label)?.nextElementSibling?.textContent;
  check(oldFact("授权健康")==="未核实" && !historical.innerText.includes("未分组"),"missing historical grant or group information was inferred");
  historical.querySelector("summary").click();
  const beforeBrowsing=mutations.length;
  hit("查看全部",accounts);
  await until(()=>accountLabels().length===25,"expanded observation did not show its full first page");
  hit("下一页",accounts);
  await until(()=>accountLabels().join(",")==="账号 #26,账号 #27","observed accounts on the second page were incorrect");
  hit("只看前 5 条",accounts);
  await until(()=>accountLabels().length===5 && accountLabels()[0]==="账号 #1","collapse retained a later page");
  check(mutations.length===beforeBrowsing,"expanding or paging the observation contacted the remote");
  sub2ObservationOverride = null;
  hit("读取本地状态"); await until(()=>readCount()==="11 条","fresh OAuth count did not replace previous snapshot");
  const quantity = () => document.querySelector('input[name="targetCount"]');
  const beforeEditing=mutations.length;
  hit("编辑策略");
  await until(()=>button("收起编辑")?.getAttribute("aria-expanded")==="true" && scopeSelect()?.offsetWidth>0 && quantity()?.offsetWidth>0,
    "opening the strategy editor did not reveal its source and threshold controls");
  check(scopeSelect()?.value === "all" && one(".inventory-observation-header").textContent.includes("不限来源"),"legacy policy or observation did not default to all sources");
  inputValue(scopeSelect(),"project");
  inputValue(quantity(),"15"); await until(()=>!button("保存策略").disabled,"policy remains pristine");
  check(one(".inventory-observation-header").textContent.includes("不限来源"),"unsaved source draft relabeled historical data");
  hit("收起编辑");
  await until(()=>!policyEditor()?.getClientRects().length && policySummary()?.textContent.includes("有未保存的修改"),"collapsed editor lost its unsaved feedback");
  check(policySummary().textContent.includes("不限来源") && !policySummary().textContent.includes("仅当前项目上传") && button("执行补充").disabled,
    "closing a draft changed the saved scope or allowed dispatch");
  hit("编辑策略");
  await until(()=>quantity()?.offsetWidth>0 && quantity().value==="15" && scopeSelect().value==="project","reopening did not restore the draft");
  check(mutations.length===beforeEditing,"opening, editing or closing a draft sent a mutation");
  checkTabs("策略设置");
  targetChoice("CPA");
  await until(()=>quantity()?.value==="10" && policySummary()?.querySelector("h3")?.textContent.includes("CPA"),
    "browsing another target lost access to the saved policy");
  check(!dialog() && one("#policy-target-hint")?.textContent.includes("已保留 Sub2API 草稿"),"target browse discarded a hidden draft");
  targetChoice("Sub2API");
  await until(()=>quantity()?.value==="15" && scopeSelect()?.value==="project","returning to the original target discarded the draft");
  checkTarget("Sub2API");
  check(localStorage.getItem(INVENTORY_TARGET_PREFERENCE_KEY)===initialPreference && !automaticTarget.target && mutations.length===beforeEditing,
    "changing views with a draft touched local preferences or the server");
  check(!button("保存策略").disabled, "the retained draft was not editable");
  policyTab.focus();
  moveFocus("ArrowRight",runsTab);
  check(!dialog() && quantity().value === "15", "focus navigation interrupted the policy draft");
  runsTab.click();
  await until(()=>dialog() || runsTab.getAttribute("aria-selected") === "true","tab switch produced neither dialog nor view");
  check(dialog()?.textContent.includes("放弃并切换"),"tab switched before dirty draft confirmation");
  hit("取消", dialog());
  await until(()=>!dialog() && document.activeElement === policyTab, "cancelled tab switch lost active-tab focus");
  checkTabs("策略设置");
  check(quantity().value === "15" && !button("保存策略").disabled, "cancelled tab switch lost the edited value");
  policies.sub2api.revision++; policies.sub2api.targetCount=12;
  hit("读取本地状态"); await until(()=>one(".inventory-page").textContent.includes("草稿已保留"),"stale draft conflict lost");
  check(quantity().value==="15" && button("保存策略").disabled,"polling overwrote draft or allowed stale save");
  hit("放弃草稿"); await until(()=>quantity().value==="12" && scopeSelect().value==="all","discard did not adopt durable version");
  inputValue(scopeSelect(),"project");
  inputValue(quantity(),"14"); await until(()=>!button("保存策略").disabled,"save not available");
  const beforeSave=calls.length;
  delayedTarget="sub2api"; releaseRead=null;
  hit("保存策略");
  await until(()=>releaseRead && button("核对本地回执"),"saved policy did not request confirmation");
  check(button("核对本地回执").disabled && button("读取本地状态").disabled &&
    !one(".inventory-page").textContent.includes("策略已保存并读回确认"),"in-flight readback offered duplicate requests or claimed success");
  button("核对本地回执").click();
  await delay();
  check(calls.slice(beforeSave).filter(path=>path.includes("targets/")).join()==="PUT targets/sub2api/policy,GET targets/sub2api",
    "saved policy issued duplicate reads or writes");
  releaseRead(503);
  await until(()=>one(".inventory-page").textContent.includes("HTTP 503"),
    "local status read failure disappeared");
  check(policyEditor().textContent.includes("策略回读失败") && !policyEditor().textContent.includes("正在读回") &&
    !button("核对本地回执").disabled && button("保存策略").disabled,"failed policy readback still claimed progress");
  hit("收起编辑");
  await until(()=>policySummary().innerText.includes("策略回读失败") && !policySummary().innerText.includes("正在读回"),
    "collapsed policy summary hid the failure");
  hit("编辑策略");
  await until(()=>policyEditor().offsetWidth && button("核对本地回执"),"retry lost the editor");
  hit("核对本地回执");
  await until(()=>one(".inventory-page").textContent.includes("策略已保存并读回确认"),"save not read back");
  check(calls.slice(beforeSave).filter(path=>path.includes("targets/")).join()==="PUT targets/sub2api/policy,GET targets/sub2api,GET targets/sub2api",
    "retrying readback resubmitted the policy or repeated its GET");
  check(policies.sub2api.sourceScope === "project" && one(".inventory-observation-header").textContent.includes("仅当前项目上传"),"source scope was not committed or labeled");
  targetChoice("CPA");
  await until(()=>one(".inventory-connection")?.textContent.includes(connection("cpa").baseUrl) && policySummary()?.textContent.includes("不限来源"),"Sub2API scope leaked into CPA");
  hit("预览补充计划"); await until(()=>button("查看本次记录") && runs.at(-1)?.target==="cpa","CPA preview did not offer its history");
  targetChoice("Sub2API");
  await until(()=>one(".inventory-connection")?.textContent.includes("sub2api.synthetic") && policySummary()?.textContent.includes("仅当前项目上传"),"Sub2API scope lost on target switch");
  check(!byLabel("本次补充预览") && !button("查看本次记录"),"switching to Sub2API carried over the CPA preview");

  const previewSubmit = button("预览补充计划"), prematureExecute = button("执行补充");
  previewSubmit.click(); prematureExecute.click();
  await until(()=>button("查看本次记录") && runs.at(-1)?.target==="sub2api","preview did not offer its history");
  check(!mutations.some(path=>path.endsWith("/execute")),"preview dispatched");
  hit("编辑策略");
  await until(()=>scopeSelect()?.offsetWidth>0,"cannot check scope during dispatch");
  const beforeExecute = mutations.length, executeSubmit = button("执行补充"), prematurePreview = button("预览补充计划");
  holdExecute=true; executeSubmit.click(); prematurePreview.click();
  await until(()=>releaseExecute,"execution did not start");
  check(mutations.slice(beforeExecute).join()==="POST targets/sub2api/execute", "execution admitted a concurrent policy command");
  const executingId = runs.at(-1).operationId, executingRevision = policies.sub2api.revision;
  const executingScope = policies.sub2api.sourceScope, executingWrites = mutations.length;
  check(!targetSelect().matches(":disabled") && !scopeSelect().matches(":disabled") &&
    button("取消本轮执行") && !button("取消本轮执行").disabled,
    "execution blocked target selection, local draft editing, or cancellation");
  inputValue(scopeSelect(),"all");
  await until(()=>scopeSelect().value==="all" && button("放弃草稿"),"could not edit a draft during execution");
  check(button("保存策略").disabled && button("执行补充").disabled,"an in-flight execution allowed saving its draft or replaying");
  policyEditor().querySelector("form").dispatchEvent(new Event("submit",{bubbles:true,cancelable:true}));
  await delay();
  check(mutations.length===executingWrites && policies.sub2api.revision===executingRevision &&
    policies.sub2api.sourceScope===executingScope && runs.at(-1).operationId===executingId &&
    runs.at(-1).policyRevision===executingRevision,"editing or submitting a draft changed the in-flight operation");
  hit("放弃草稿");
  await until(()=>scopeSelect().value===executingScope && !button("放弃草稿"),"discarding the draft lost the saved execution scope");
  releaseExecute(); await until(()=>button("核对本地回执"),"run response loss not isolated");
  check(button("执行补充").disabled && one(".policy-pending-id code")?.textContent===executingId &&
    !document.body.textContent.includes(secret),"run replay, lost operation number, or transport diagnostic");
  hit("运行记录"); await until(()=>one('[aria-label="全部目标巡检记录"] .rf-item'),"record missing");
  check(!targetSelect() && !scopeSelect(),"run history exposes target-specific policy controls");
  const targets = [...document.querySelectorAll(".rf-item .rf-target")].map(node=>node.textContent);
  check(targets.includes("CPA") && targets.includes("Sub2API"), "combined run history did not identify both targets");
  hit("策略设置"); await until(()=>button("核对本地回执"),"unverified run forgotten across views");
  hit("核对本地回执"); await until(()=>one(".inventory-page").textContent.includes("操作已受理，等待最终回执"),"ongoing receipt treated as final");
  check(button("执行补充").disabled,"ongoing receipt released mutation");
  await until(()=>!button("核对本地回执").disabled,"receipt read stuck"); hit("核对本地回执");
  await until(()=>one(".inventory-page").textContent.includes("已核对本次操作回执"),"run verification failed");
  check(mutations.filter(path=>path.endsWith("/execute")).length===1,"unconfirmed execution was retried");

  // Both a failed and a successful new observation keep the interrupted
  // execution available by its original ID.
  await until(()=>!button("执行补充").disabled,"new explicit run unavailable");
  hit("执行补充"); await until(()=>button("核对本地回执"),"interrupted run not pending");
  const interruptedId=runs.at(-1).operationId;
  Object.assign(runs.at(-1), {code:"interrupted_check_receipts",finishedAt:undefined});
  hit("核对本地回执"); await until(()=>one(".inventory-page").textContent.includes("运行中断") && button("结束核对"),"interrupt not recognized");
  incompleteObservation=true;
  await until(()=>!button("刷新远端观察").disabled,"observation unavailable");
  hit("刷新远端观察"); await until(()=>one(".inventory-page").textContent.includes("观察未完成。统计范围未完整读取"),"incomplete remote observation was not reported");
  check(button("执行补充").disabled && one(".policy-pending-id code")?.textContent===interruptedId,"failed observation cleared the interrupted execution");
  hit("查看本次记录"); await until(()=>one(".rf-body")?.dataset.operationId===interruptedId,"unresolved operation did not open its original receipt");
  check(one(".rf-item")?.dataset.action==="execute","the original receipt is not the interrupted execution");
  hit("策略设置"); await until(()=>button("核对本地回执"),"viewing the interrupted execution lost its recovery state");
  await until(()=>!button("刷新远端观察").disabled,"read-only retry unavailable");
  hit("刷新远端观察"); await until(()=>one(".inventory-page").textContent.includes("已刷新远端观察"),"new observation did not finish");
  check(button("执行补充").disabled && one(".policy-pending-id code")?.textContent===interruptedId && button("结束核对"),
    "zero pending in a new observation discarded the interrupted execution");
  check(mutations.filter(path=>path.endsWith("/execute")).length===2,"an interrupted write was retried");
  hit("查看本次记录"); await until(()=>one(".rf-body")?.dataset.operationId===interruptedId,"reconciliation did not retain its originating operation");
  check(one(".rf-item")?.dataset.action==="execute" && document.querySelectorAll(".rf-item").length===1,
    "new observation opened unrelated history");
  hit("策略设置"); await until(()=>policySummary(),"return to policy from history failed");
  check(!button("查看本次记录") && !byLabel("本次补充预览") && !one('[aria-label="最近操作回执"]'),"returning to settings resurrected an old receipt");
  Object.assign(runs.find(row=>row.operationId===interruptedId),{code:"satisfied",finishedAt:fixedTime});
  hit("核对本地回执");
  await until(()=>!one(".policy-pending-id") && !button("执行补充").disabled && one(".inventory-page").textContent.includes("已核对本次操作回执"),
    "the original final receipt did not release the interrupted execution");
  check(mutations.filter(path=>path.endsWith("/execute")).length===2,"local receipt lookup repeated the interrupted execution");
  hit("运行记录"); await until(()=>one('[aria-label="全部目标巡检记录"] .rf-item'),"run search not mounted");
  check(byLabel("按操作编号查找").value==="" && byLabel("记录目标").value==="","ordinary history navigation retained the shortcut's filters");
  const overviewCounts = () => [...one('[aria-label="记录概览"]').querySelectorAll("dd strong")].map(node => node.textContent);
  inputValue(byLabel("按操作编号查找"),"missing-fixture-receipt");
  hit("查找记录"); await until(()=>one(".inventory-page").textContent.includes("未找到此操作编号"),"receipt lookup did not scope to ID");
  check(overviewCounts().join(",")==="0,0,0","completed empty history lookup did not report three known zero counts");
  holdEmptyHistory=true; releaseHistory=null;
  hit("读取本地记录");
  await until(()=>releaseHistory,"empty history refresh did not start");
  check(one(".rf-empty").textContent.includes("正在读取记录") && !one(".rf-page").textContent.includes("未找到此操作编号") &&
    overviewCounts().join(",")==="—,—,—","old empty history reported during reread");
  releaseHistory(); releaseHistory=null;
  await until(()=>one(".rf-empty")?.textContent.includes("未找到此操作编号"),"empty history did not settle");
  failHistory=true;
  hit("读取本地记录");
  await until(()=>one(".rf-empty")?.textContent.includes("本页巡检记录待核实"),"failed empty history looked complete");
  check(overviewCounts().join(",")==="—,—,—","failed empty refresh showed known zero counts");
  const runID = runs.at(-1).operationId;
  inputValue(byLabel("按操作编号查找"),runID);
  hit("查找记录"); await until(()=>one(".rf-item")?.dataset.operationId===runID,"saved operation ID not searchable");
  check(document.querySelectorAll(".rf-item").length===1,"operation search returned unrelated runs");
  check(one('.rf-heading [role="status"][aria-atomic="true"]')?.textContent.includes("共 1 条，第 1–1 条") &&
    !one(".rf-item .rf-row").hasAttribute("aria-controls"),"missing history result announcement or dangling detail relation");
  checkHistoryToolbar();
  const historyWrites=mutations.length;
  const historyRows=()=>[...document.querySelectorAll(".rf-page .rf-item")];
  const historyDetail=()=>one(".rf-body");
  const selectedEntry=()=>historyRows().find(entry=>entry.querySelector(".rf-row").getAttribute("aria-expanded")==="true");
  async function openHistory(entry) {
    const toggle=entry.querySelector(".rf-row");
    toggle.focus(); if (toggle.getAttribute("aria-expanded")!=="true") toggle.click();
    await until(()=>historyDetail()?.dataset.operationId===entry.dataset.operationId && historyDetail().getClientRects().length,"history detail not visible after expansion");
    const detail = historyDetail();
    check(toggle instanceof HTMLButtonElement && toggle.type==="button" && selectedEntry()===entry &&
      document.getElementById(toggle.getAttribute("aria-controls"))===detail && detail.getAttribute("role")==="region" &&
      detail.getAttribute("aria-labelledby")===toggle.id && document.querySelectorAll(".rf-body").length===1,
      "history accordion does not control one accessible detail");
    return detail;
  }
  hit("清除筛选");
  await until(()=>historyRows().length===runs.length,"clearing receipt lookup did not restore history");
  check(document.activeElement===byLabel("按操作编号查找"),"clearing receipt lookup lost input focus");
  const runTarget=byLabel("记录目标");
  check(runTarget && runTarget.value==="","record target filter unavailable");
  delayHistoryTarget="cpa";
  inputValue(runTarget,"cpa");
  await until(()=>releaseHistory,"history reply was not delayed");
  check(!historyDetail(),"previous filter detail remained while a new scope was loading");
  check(overviewCounts().join(",")==="—,—,—","loading overview omitted a quantity or invented zero counts");
  inputValue(runTarget,"sub2api");
  await until(()=>historyRows().length===runs.filter(row=>row.target==="sub2api").length,"history target did not filter on server");
  releaseHistory(); await delay();
  check(historyRows().every(row=>row.querySelector(".rf-target")?.textContent==="Sub2API") &&
    !selectedEntry() && !historyDetail(),
    "late history reply replaced selected target or its detail");
  // Keep the last good rows explicitly marked stale during a manual retry.
  // Both reload buttons and resubmitting the same filter share one GET.
  const historyPage = one(".rf-page");
  const readsBeforeRetry = calls.filter(call => call === "GET runs").length;
  const oldRows = historyRows().map(row => row.dataset.operationId).join();
  const expandedBeforeRetry = await openHistory(historyRows()[0]);
  failHistory = true;
  hit("读取本地记录",historyPage);
  await until(()=>button("重新读取",historyPage),"failed refresh did not offer retry");
  delayHistoryTarget = "sub2api";
  releaseHistory = null;
  hit("重新读取",historyPage);
  await until(()=>releaseHistory && one('.rf-list[aria-busy="true"]'),"retry did not report progress");
  check(one('.rf-page [role="alert"]').textContent.includes("上次读取") &&
    historyRows().map(row => row.dataset.operationId).join()===oldRows &&
    button("读取本地记录",historyPage).disabled && button("重新读取",historyPage).disabled,
    "retry lost the stale warning, existing rows, or refresh guard");
  button("读取本地记录",historyPage).click();
  button("查找记录",historyPage).click();
  await delay();
  check(calls.filter(call => call === "GET runs").length===readsBeforeRetry+2, "retry started a redundant history read");
  check(historyDetail()===expandedBeforeRetry && expandedBeforeRetry.getClientRects().length,
    "resubmitting the same search during a retry discarded the open detail");
  releaseHistory();
  await until(()=>!one('.rf-page [role="alert"]') && !button("读取本地记录",historyPage).disabled,
    "history retry did not settle");
  mixedHistory=true;
  hit("读取本地记录",historyPage);
  await until(()=>historyPage.textContent.includes("列表内容或分页信息待核实") || one(".rf-list .rf-target")?.textContent==="CPA",
    "wrong-target history did not settle");
  check(historyPage.textContent.includes("上次读取") && historyRows().every(row=>row.querySelector(".rf-target")?.textContent==="Sub2API") &&
    historyDetail()===expandedBeforeRetry,"wrong target replaced the open history or its receipt");
  hit("读取本地记录",historyPage);
  await until(()=>!one('.rf-page [role="alert"]') && !button("读取本地记录",historyPage).disabled,
    "history could not recover after a target mismatch");
  const originalRunCount=runs.length;
  const firstHistory={...runs.at(-1),target:"sub2api",action:"automatic",code:"running",at:new Date(2026,10,24,12,30,0).toISOString(),
    dispatched:0,accepted:0,pending:0,remaining:0,finishedAt:undefined,observation:undefined,claims:[],
    operationId:"ab19".repeat(8),configRevision:"9a8b7c6d".repeat(8),policyRevision:23,
    policySnapshot:{...defaultPolicy,roundLimit:1,totalLimit:100,cooldownMinutes:1}};
  runs.unshift(firstHistory, ...Array.from({length:18},(_,index)=>({...firstHistory,operationId:"fixture-history-page-"+index,code:"satisfied",finishedAt:fixedTime})));
  const observation = {at:fixedTime, complete:true, countBasis:"visible_oauth_records", observedRecords:4,
    countComplete:true, quotaComplete:true, quotaBasis:"sum", percent:72.5};
  Object.assign(runs[1], {action:"observe",code:"verification_pending",pending:2,
    observation:{...observation, complete:false, countComplete:false, quotaComplete:false, observedRecords:2}});
  const claims = [1, 2].map(n => ({id:String(n).repeat(64),operationId:("de" + n).repeat(12),generation:n}));
  Object.assign(runs[2], {action:"execute", planned:2, dispatched:2, accepted:2, claims, observation});
  Object.assign(runs[14], {at:"2026-02-30T00:00:00Z",finishedAt:"2026-02-30T01:00:00Z"});
  Object.assign(runs[17], {code:"running", finishedAt:undefined});
  inputValue(runTarget,"");
  await until(()=>historyRows().length===15 && !button("下一页").disabled,"run pagination missing");
  const badTime = historyRows()[14];
  // Even a long pending status must not break the target name, and the two
  // paging controls should remain together on the smallest supported panel.
  const targetText = document.createRange();
  targetText.selectNodeContents(badTime.querySelector(".rf-target"));
  check(targetText.getClientRects().length === 1, "target name split across lines");
  const pageButtons = [...historyPage.querySelectorAll(".rf-footer .inventory-pager button")];
  check(pageButtons.length === 2 && shareLine(pageButtons.map(b=>b.getBoundingClientRect())), "history page controls split across lines");
  check(badTime.querySelector(".rf-time").textContent==="—" && !badTime.querySelector(".rf-time").title &&
    badTime.querySelector(".rf-status").textContent==="完成时间待核实","invalid time became a successful history entry");
  const unverifiedTime = await openHistory(badTime);
  check(unverifiedTime.textContent.includes("操作结果待核实") && unverifiedTime.textContent.includes(runs[14].operationId) &&
    !unverifiedTime.textContent.includes("已达标"),"invalid completion appeared successful in details");
  badTime.querySelector(".rf-row").click();
  await until(()=>!historyDetail(),"could not close unverifiable history entry");
  Object.assign(runs[14], {at:firstHistory.at,finishedAt:fixedTime});
  check(overviewCounts().join(",")===[String(runs.length),"1","2"].join(","),
    "history overview mixed the server total with page-scoped status counts");
  checkHistoryRow(historyRows()[2]);
  check(historyRows()[0].querySelector(".rf-status").textContent==="运行中","active run marked as needing verification");
  const historyTime=historyRows()[0].querySelector(".rf-time");
  check(/^\d{2}:\d{2}:\d{2}$/.test(historyTime.textContent) && historyTime.getAttribute("datetime")===firstHistory.at &&
    one(".rf-day")?.textContent.includes("2026年11月24日"),"grouped history lost its date or repeated it in every timestamp");
  check(!historyRows()[0].querySelector(".rf-metrics").textContent.includes("保存"),"unstarted dispatch displayed a misleading saved-zero outcome");
  check(!selectedEntry() && !historyDetail(),"history expanded a record without an explicit selection");
  await openHistory(historyRows()[0]);
  historyDetail().querySelector(".rf-diagnostics summary").click();
  const insertedHistory={...firstHistory,at:new Date(2026,10,25,0,1,0).toISOString(),operationId:"fixture-history-newest",code:"satisfied",finishedAt:fixedTime};
  runs.unshift(insertedHistory);
  hit("读取本地记录");
  await until(()=>historyRows()[0]?.dataset.operationId===insertedHistory.operationId,"new history entry did not arrive");
  check(selectedEntry()?.dataset.operationId===firstHistory.operationId && historyDetail()?.dataset.operationId===firstHistory.operationId,
    "a newer record replaced the expanded detail during refresh");
  check(historyDetail().querySelector(".rf-diagnostics").open,"a new day group reset expanded diagnostics");
  runs.shift();hit("读取本地记录");
  await until(()=>historyRows()[0]?.dataset.operationId===firstHistory.operationId,"fixture history order did not restore");
  // Simulate a local day change for this row while leaving its identity
  // and its peers intact. The day sections must split and merge again.
  const activeHistory = selectedEntry();
  const copyHistory = hit("复制操作编号",historyDetail().querySelector(".rf-diagnostics"));
  const originalAt = firstHistory.at;
  for (const [stamp,label] of [[insertedHistory.at,"2026年11月25日"],[originalAt,"2026年11月24日"]]) {
    firstHistory.at=stamp;
    button("读取本地记录").click();
    await until(()=>selectedEntry()?.closest("section")?.getAttribute("aria-label")===label,"active operation did not change day");
    check(selectedEntry()===activeHistory && document.activeElement===copyHistory &&
      historyDetail().querySelector(".rf-diagnostics").open && copied===firstHistory.operationId,
      "moving between day sections lost the expanded diagnostics or keyboard focus");
  }
  // Keep keyboard navigation on the same adjacent operation as days regroup.
  const secondID = historyRows()[1].dataset.operationId;
  historyRows()[1].querySelector(".rf-row").focus();
  for (const stamp of [insertedHistory.at,originalAt]) {
    firstHistory.at=stamp;
    button("读取本地记录").click();
    await until(()=>selectedEntry()?.querySelector(".rf-time")?.dateTime===stamp,"active record date did not refresh");
    check(historyRows()[1].dataset.operationId===secondID && document.activeElement===historyRows()[1].querySelector(".rf-row")
      && historyDetail().querySelector(".rf-diagnostics").open,"regrouping lost the adjacent operation or its focus");
  }
  await openHistory(historyRows()[0]);
  const collapse=historyRows()[0].querySelector(".rf-row");
  collapse.click(); await until(()=>!historyDetail(),"history row did not collapse");
  check(document.activeElement===collapse && historyRows()[0].getClientRects().length,"collapse lost focus or hid the list");
  await openHistory(historyRows()[0]);
  historyDetail().querySelector(".rf-diagnostics summary").click();
  firstHistory.code="satisfied"; firstHistory.finishedAt=fixedTime;
  hit("读取本地记录");
  await until(()=>historyRows()[0].querySelector(".rf-status").textContent==="条件已达标","running receipt did not update");
  check(selectedEntry()?.dataset.operationId===firstHistory.operationId && historyDetail()?.dataset.operationId===firstHistory.operationId &&
    historyDetail().querySelector(".rf-diagnostics").open,"record refresh changed selection or closed the diagnostics");
  check(!historyRows()[0].querySelector(".rf-metrics").textContent.includes("保存") && historyDetail().querySelector('[aria-label="执行结果"]').textContent.includes("确认保存0"),
    "no-dispatch completion lost its detailed zero count or restored list noise");
  const diagnostics = historyDetail().querySelector(".rf-diagnostics");
  const diagnosticField = label => [...diagnostics.querySelectorAll("dt")].find(term => term.textContent === label)?.nextElementSibling;
  const groups = [...diagnostics.querySelectorAll("section")];
  check(groups.map(section => section.querySelector("h4")?.textContent).join(",") === "运行信息,策略配置",
    "run metadata and applied settings are missing their groups");
  const groupBounds = separateVisibleBoxes(groups,"run information and configuration overlap");
  check(innerWidth >= 1000 ? shareLine(groupBounds) : groupBounds[0].bottom <= groupBounds[1].top + 1,
    "diagnostic groups do not reflow with the available width");
  check(diagnosticField("策略版本")?.textContent === "23" && diagnosticField("配置版本")?.querySelector("code")?.textContent === firstHistory.configRevision &&
    diagnosticField("单轮派发上限")?.textContent === "1 条" && diagnosticField("远端总量上限")?.textContent === "100 条" &&
    diagnosticField("冷却时间")?.textContent === "1 分钟" && !diagnostics.querySelector('[aria-label="领取凭证明细"]'),
    "run details mixed configuration fields or showed an empty claim list");
  separateVisibleBoxes([...diagnostics.querySelectorAll("dt, dd")],"diagnostic labels and values overlap or overflow");
  hit("复制操作编号",diagnostics);
  await until(()=>copied===firstHistory.operationId,"history copy did not use operation ID");
  hit("复制配置版本",diagnostics);
  await until(()=>copied===firstHistory.configRevision,"copy did not preserve the complete configuration digest");

  await openHistory(historyRows()[2]);
  const claimDetails = historyDetail().querySelector(".rf-diagnostics");
  check(!claimDetails.open && claimDetails.textContent.includes(claims[0].operationId),
    "collapsed diagnostics lost the claim identifiers or stayed open across runs");
  claimDetails.querySelector("summary").click();
  const claimList = claimDetails.querySelector('[aria-label="领取凭证明细"]');
  const claimRows = [...claimList.querySelectorAll("tbody tr")];
  check(claimRows.length===claims.length && claimRows.every((row,index) => {
    const claim = claims[index];
    return row.cells[0].querySelector("code")?.textContent===claim.id && row.cells[1].querySelector("code")?.textContent===claim.operationId &&
      row.cells[2].textContent===String(claim.generation);
  }),"claimed credential rows do not match the original IDs and generations");
  for (const row of claimRows) separateVisibleBoxes([...row.cells],"claimed credential fields overlap or overflow");
  check(claimList.scrollWidth <= claimList.clientWidth+1 &&
    claimRows.every(row => [...row.cells].every(cell => cell.getBoundingClientRect().height < 60)),
    "claim list inherited the full account table's width or row height");
  hit("复制库存编号",claimRows[1]);
  await until(()=>copied===claims[1].id,"claim copy did not preserve the selected inventory ID");
  hit("复制操作编号",claimRows[1]);
  await until(()=>copied===claims[1].operationId,"claim copy used the run or another credential's operation ID");
  check(document.documentElement.scrollWidth<=innerWidth+1,"expanded claim details overflow the viewport");
  const anotherEntry=historyRows()[1], anotherID=anotherEntry.dataset.operationId;
  await openHistory(anotherEntry);
  check(historyDetail().querySelector(".rf-pending-count")?.textContent==="待核实操作 2 条" &&
    !historyDetail().querySelector('[aria-label="执行结果"]'),"read-only observation hid pending operations or invented dispatch counts");
  const partialCount = historyDetail().querySelector('[data-metric="count"] td');
  check(partialCount?.querySelector("span")?.textContent==="已读 2 条" && partialCount.textContent.includes("范围待核实") &&
    !historyDetail().querySelector('[data-metric="records"]'), "partial OAuth history duplicated or confirmed an incomplete count");
  historyDetail().querySelector(".rf-diagnostics summary").click();
  const callsBeforeSelectionReload=calls.length;
  hit("读取本地记录");
  await until(()=>calls.length>callsBeforeSelectionReload && !one('.rf-list').matches('[aria-busy="true"]') && !button("下一页").disabled,"history refresh did not finish");
  check(selectedEntry()?.dataset.operationId===anotherID && historyDetail()?.dataset.operationId===anotherID &&
    historyDetail().querySelector(".rf-diagnostics").open,"refresh reset a non-first selection or its expanded diagnostics");
  failHistory=true; hit("下一页");
  await until(()=>releasePageRead,"missing second page request");
  check(historyPage.textContent.includes("正在核对条数") && !historyPage.textContent.includes("本页暂无记录"),
    "loading history page reported no rows");
  releasePageRead();
  await until(()=>one('.rf-page [role="alert"]'),"failed history page did not show error");
  check(!button("上一页").disabled && button("下一页").disabled && !historyDetail() &&
    historyPage.textContent.includes("本页结果待核实") && !historyPage.textContent.includes("本页暂无记录"),
    "failed history page trapped navigation, claimed zero rows or retained stale detail");
  hit("上一页"); await until(()=>historyRows().length===15 && !button("下一页").disabled,"could not leave failed page");
  hit("下一页");
  await until(()=>historyRows().length===runs.length-15 && !button("上一页").disabled,"second history page missing");
  inputValue(runTarget,"cpa");
  await until(()=>historyRows().length===runs.filter(row=>row.target==="cpa").length,"target change did not reset page");
  check(button("上一页").disabled && historyRows().every(row=>row.querySelector(".rf-target")?.textContent==="CPA") &&
    !selectedEntry() && !historyDetail(),"target filter kept old pagination, selection, or mobile detail state");
  runs.splice(0,runs.length-originalRunCount);
  inputValue(runTarget,"");
  await until(()=>historyRows().length===originalRunCount,"history did not restore after paging");
  check(document.documentElement.scrollWidth<=innerWidth+1,"run history overflows viewport");
  check(mutations.length===historyWrites,"history reads repeated a remote operation");
  hit("策略设置"); await until(()=>one('[aria-label="远端观察"] dl') && button("刷新远端观察") && !button("刷新远端观察").disabled,"policy page did not remount");

  if (theme==="dark") { online=false; window.dispatchEvent(new Event("offline")); }
  else { hidden=true; document.dispatchEvent(new Event("visibilitychange")); }
  const total=calls.length;
  parent.document.documentElement.dataset.inventoryCheck = "waiting for hidden/offline polling interval";
  await delay(10100); check(calls.length===total, "unavailable tab kept inventory polling");
  online=true; hidden=false; document.dispatchEvent(new Event("visibilitychange")); window.dispatchEvent(new Event("online")); await until(()=>calls.length>total,"availability failed to resume reads");
  check(mutations.filter(path=>path.endsWith("/execute")).length===2,"polling performed a remote operation");
  check(!JSON.stringify({...localStorage,...sessionStorage}).includes(secret) && !document.body.textContent.includes(secret),"secret disclosed in DOM or browser storage");
  check(document.documentElement.scrollWidth<=innerWidth+1,"policy page overflows mobile viewport");
  const writes = mutations.length;
  root.unmount();
  renderApp();
  await until(()=>stock()?.querySelector("tbody tr"), "shared inventory did not remount");
  check(!targetSelect(),"restoring inventory shows a policy selector");
  hit("策略设置"); await until(()=>policySummary(),"the policy view did not reload");
  checkTarget("CPA");
  check(!automaticTarget.target && localStorage.getItem(INVENTORY_TARGET_PREFERENCE_KEY)===initialPreference,
    "the browsing target crossed a reload or changed the manual preference");
  targetChoice("Sub2API");
  await until(()=>policySummary()?.textContent.includes("仅当前项目上传"),"saved target source lost after reload");
  checkTarget("Sub2API");
  check(mutations.length===writes, "restoring the selected management target wrote to the server");

  hit("库存");
  const unrelated = await until(()=>button("上传凭证 " + items[6].email,stock())?.closest("tr"), "row actions missing after returning to stock");
  unrelated.querySelector("input").click();
  const trigger = hit("上传凭证 " + rowUploadItem.email,stock());
  const singleSend = () => button("上传 1 条凭证",dialog());
  await until(()=>dialog()?.querySelector("select"), "manual target not available");
  check(destination().value==="cpa","viewing a policy changed the default manual destination");
  inputValue(destination(),"sub2api");
  await until(()=>singleSend() && !singleSend().disabled, "direct upload unavailable for pending row");
  const identities = [...dialog().querySelectorAll(".inventory-upload-selection li bdi")].map(node=>node.textContent);
  check(identities.length === 1 && identities[0] === rowUploadItem.email && destination().value === "sub2api" &&
    dialog().querySelector(".inventory-upload-address strong").textContent === connection("sub2api").baseUrl,
    "direct upload did not isolate the row or show its saved destination");
  downEscape();
  await until(()=>!dialog() && document.activeElement===trigger, "cancelling direct upload lost row focus");
  check(mutations.length === writes && unrelated.querySelector("input").checked, "cancelled row upload wrote data or cleared another selection");
  hit("上传凭证 " + rowUploadItem.email,stock());
  await until(()=>dialog()?.querySelector("select"),"manual target did not reopen");
  inputValue(destination(),"sub2api");
  await until(()=>singleSend() && !singleSend().disabled, "direct upload failed to reopen");
  holdList = true;
  hit("上传 1 条凭证",dialog());
  await until(()=>releaseList && dialog()?.querySelector(".inventory-upload-summary")?.textContent.includes("确认保存 1 条"), "named single upload receipt missing");
  if (innerWidth >= 600) {
    check(releaseRowPost && rowReceiptReads === 1,"slow row upload did not settle directly from the local receipt");
    releaseRowPost();
  } else {
    check(rowReceiptReads === 0,"fast row upload unexpectedly started receipt polling");
  }
  hit("关闭",dialog());
  await until(()=>!dialog(), "completed direct upload dialog did not close");
  check(button("上传凭证 " + rowUploadItem.email,stock()).disabled, "held list read did not disable stale row action");
  releaseList();
  await until(()=>!dialog() && document.activeElement === button("上传凭证 " + rowUploadItem.email,stock()), "completed direct upload lost row focus");
  check(mutations.slice(writes).join() === "POST targets/sub2api/manual-upload" && !trigger.disabled && unrelated.querySelector("input").checked &&
    stock().textContent.includes("跨页已选 1 条"), "row upload lost deliberate retry, affected a different selection or repeated a write");
}
run().then(()=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:true})}),error=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:String(error.message).slice(0,120)})}));
