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
async function until(predicate, message) {
  for (let i = 0; i < 300; i++) { const value = predicate(); if (value) return value; await delay(); }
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
  check(tabs.map(tab => tab.textContent.trim()).join() === "库存,补充策略,运行记录", "inventory views missing or reordered");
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
const calls = [], mutations = [];
const items = Array.from({length:26},(_,n) => ({id:String(n+1).padStart(64,"0"),email:"identity-" + (n+1) + "@synthetic.invalid",state:"pending", source:"sub2api",batchId:"synthetic-initial",revision:1,scopedReferences:n === 0,compatible:["cpa","sub2api"], importedAt:fixedTime,userId:"user" + (n+1),workspace:"workspace",generation:1}));
items[0].email = "x".repeat(230) + "@synthetic.invalid";
const uploadAt = "2026-11-24T02:00:00Z", problemAt = "2026-11-24T03:00:00Z", inspectionAt = "2026-11-24T04:00:00Z";
Object.assign(items[1], {state:"deleted", uploadedAt:uploadAt, uploadTimeSource:"confirmation",
  autoInspection:{state:"irrecoverable",reason:"terminal_renewal_and_current_401",observedAt:inspectionAt,lastProblemAt:problemAt},
  configVersion:JSON.rawJSON("1152921504606846971"), policyVersion:7,
  cleanupOperationId:"synthetic-cleanup", cleanupConfigVersion:JSON.rawJSON("1152921504606846973"), cleanupPolicyVersion:12});
items[2].state = "needs_update";
Object.assign(items[3], {state:"accepted", uploadedAt:uploadAt, uploadTimeSource:"receipt",
  autoInspection:{state:"unavailable",reason:"inspection_read_failed"}});
items[4].scopedReferences = true;
items[4].email = "manual-" + "x".repeat(200) + "@example.invalid";
const rowUploadItem = items[7];
const defaultPolicy = {quotaBasis:"sum",revision:1,enabled:false,countEnabled:true,quotaEnabled:true,targetCount:10,thresholdPercent:30,intervalMinutes:5,roundLimit:5,totalLimit:100,cooldownMinutes:5,refreshEnabled:false,cleanupEnabled:false,cleanupLimit:5,groupId:0};
const policies = {cpa:{...defaultPolicy}, sub2api:{...defaultPolicy}};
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
let releaseManual, manualReads = 0;
let releaseFirstList;
const firstListRead = new Promise(resolve => { releaseFirstList = resolve; });
let releaseLostImport;
let pendingImportId;
let releasePendingRead;
let partialReadback = true, brokenReconciliation = false;
let delayHistoryTarget = "", releaseHistory, failHistory = false;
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
  if (u.pathname === "/api/jobs") return json({jobs:[],pagination:{total:0,page:1},selection:[]});
  if (!u.pathname.startsWith("/api/inventory/")) {
    check(u.origin === location.origin && u.pathname.startsWith("/api/") && method === "GET","unexpected system request");
    return json({});
  }
  const path = u.pathname.slice("/api/inventory/".length);
  check(options.headers["X-Console-Token"] === "synthetic" && options.cache === "no-store","missing private request boundary");
  calls.push(method + " " + path);
  if (method !== "GET") mutations.push(method + " " + path);
  if (path === "items") {
    await firstListRead;
    const page=Number(u.searchParams.get("page")), state=u.searchParams.get("state");
    const filtered=items.filter(item => item.email.includes(u.searchParams.get("q") || "") && (!state || item.state===state));
    const counts = {}; items.forEach(item=>{counts[item.state]=(counts[item.state]||0)+1;});
    return json({items:filtered.slice((page-1)*25,page*25),total:filtered.length,counts,page,pageSize:25});
  }
  if (path.startsWith("items/")) {
    const item=items.find(item => item.id===path.split("/")[1]);
    return path.endsWith("/download") ? json({access_token:secret}) : json({...item, history:[{at:fixedTime,state:"pending",operationId:"synthetic-operation",code:secret}]});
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
        {fileIndex:1,itemIndex:2,id:items[1].id,status:"saved"}]};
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
    if (partialReadback) { partialReadback = false; return json({...batch, results:batch.results.slice(0,1)}); }
    if (batch?.id===pendingImportId) await new Promise(resolve=>{releasePendingRead=resolve;});
    return json(batch);
  }
  if (path==="activation" && method==="POST") {
    const {ids,enabled}=JSON.parse(options.body);
    check(enabled && ids.length===2 && ids[0].useTargetSettings && !ids[1].useTargetSettings && ids[1].id===items.at(-1).id,"cross-page selection/mapping not bound");
    const results=ids.map(pick=>{const item=items.find(item=>item.id===pick.id);check(pick.revision===item.revision,"selection lacked revision");item.revision++;item.state="available";return item;});
    return json({results});
  }
  if (path.startsWith("targets/")) {
    const [,target,action]=path.split("/"), config=connection(target);
    if (method==="GET") {
      const observation = {at:fixedTime,sourceScope:policies[target].sourceScope,complete:true,observedRecords:11,countComplete:true,quotaComplete:true,quotaBasis:"sum",normal:11,percent:110,capacity:1.1,abnormal:0,unknown:0,plans:{plus:11},reason:"satisfied",records:[]};
      const response=json({policy:policies[target],connection:config,observation:target==="sub2api" ? sub2ObservationOverride ?? observation : observation,lastRun:runs.findLast(row=>row.target===target)});
      if (delayedTarget===target) {delayedTarget=""; await new Promise(resolve=>{releaseRead=resolve;});}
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
    check(payload.policyRevision===policies[target].revision && !!payload.operationId,"operation not bound to versions");
    const receipt={operationId:payload.operationId,target,action,policyRevision:payload.policyRevision,configRevision:payload.configRevision,at:fixedTime,finishedAt:fixedTime,code:action==="execute"?"verification_pending":"plan_ready",planned:1,dispatched:action==="execute"?1:0,accepted:0,pending:action==="execute"?1:0,cleaned:0,remaining:0};
    if (action === "manual-upload") {
      if (target === "sub2api") {
        const [pick] = payload.ids;
        check(payload.ids.length === 1 && pick.id === rowUploadItem.id && pick.revision === rowUploadItem.revision &&
          pick.useTargetSettings === false, "row upload included other selections or sent a stale revision");
        Object.assign(rowUploadItem, {state:"verified",target,revision:rowUploadItem.revision+1});
        Object.assign(receipt, {code:"manual_upload_complete",dispatched:1,accepted:1,results:[{id:pick.id,state:"verified",code:"remote_verified"}]});
        runs.push(receipt);
        return json(receipt);
      }
      const selected = [items.at(-1),items[4]];
      check(target === "cpa" && cpaAddressGeneration === 2 && payload.ids.length === selected.length &&
        payload.ids.every((pick,index) => pick.id === selected[index].id && pick.revision === selected[index].revision &&
          pick.useTargetSettings === (index === 1) && Object.keys(pick).sort().join() === "id,revision,useTargetSettings"),
        "manual request lost selection order, revisions, reviewed connection or mapping");
      Object.assign(receipt,{code:"manual_upload_partial",planned:2,dispatched:1,accepted:1,pending:1,remaining:1,results:[
        {id:selected[0].id,state:"quota_pending",code:"remote_quota_pending"},
        {id:selected[1].id,state:"not_attempted",code:"revision_conflict"},
      ]});
      Object.assign(selected[0],{state:"quota_pending", target, revision:selected[0].revision+1});
      runs.push(receipt);
      await new Promise(resolve => { releaseManual=resolve; });
      throw new Error(secret);
    }
    if (action === "observe") {
      receipt.observation = {complete:true,reason:"satisfied"};
      receipt.code = brokenReconciliation ? "inventory_unavailable" : "satisfied";
      brokenReconciliation = false;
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
      manualReads++;
      if (manualReads === 1) values=values.map(row => ({...row,finishedAt:undefined,code:"started"}));
      if (manualReads === 2) values=values.map(row => ({...row,results:row.results.slice(0,1)}));
    } else if (showStarted && u.searchParams.get("operationId")) { showStarted=false; values=values.map(row=>({...row,finishedAt:undefined,code:"started"})); }
    const page=Number(u.searchParams.get("page") || 1), size=Number(u.searchParams.get("pageSize") || 15);
    const response = json({items:values.slice((page-1)*size,page*size),total:values.length});
    if (delayHistoryTarget && delayHistoryTarget === target) {
      delayHistoryTarget = "";
      await new Promise(resolve => { releaseHistory=resolve; });
    }
    if (failHistory) { failHistory=false; throw new Error(secret); }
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
  check(quantityValues() === "23,0,2,1", "incorrect full-inventory quantities or overlapping state groups");
  const headers = [...stock().querySelectorAll("thead th")].map(cell=>cell.textContent);
  check(headers.join("|")==="|凭证身份 / 来源|库存状态|导入时间|上传时间|最近发现问题时间|自动巡检状态|操作","incorrect inventory columns");
  const cells = (row,label) => stock().querySelectorAll("tbody tr")[row].cells[headers.indexOf(label)];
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
  check(one('.nav-link[title="凭证管理"][aria-current="page"]'),"inventory navigation missing");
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
  await until(()=>more.textContent.includes("（1）") && stock().querySelectorAll("tbody tr").length===1,"advanced filter not applied");
  check(more.getAttribute("aria-expanded")==="false" && document.activeElement===more,"applying filters did not collapse or return focus");
  check(stock().querySelector("tbody tr").textContent.includes(items[2].email) && stock().querySelector("tbody tr").textContent.includes("需要更新授权"),"filtered item or its actual state missing");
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
  hit("导入 3 个账号",dialog());
  await until(()=>releaseLostImport && dialog()?.textContent.includes("正在保存凭证"),"save-in-progress state missing");
  check(button("关闭",dialog())?.disabled && !openFilePicker(),"in-flight save left an active file picker or dismiss action");
  downEscape();
  dropFiles(dialog(),[secondFile]);
  check(dialog() && !queuedFile(secondFile.name) && mutations.join()==="POST imports","saving allowed dismissal, extra files or a second request");
  releaseLostImport();
  await until(()=>dialog()?.textContent.includes("提交结果待核实"),"lost import response was not quarantined");
  check(!document.body.textContent.includes(secret) && fileInput.files.length===0,"import secret retained after submit");
  dropFiles(dialog(), [secondFile]);
  check(!openFilePicker() && !button("继续导入",dialog()) && !queuedFile(secondFile.name) && mutations.join()==="POST imports",
    "a drop during receipt recovery staged another import");
  hit("读取批次回执");
  await until(()=>dialog()?.textContent.includes("逐项回执不完整"),"partial JSON reply marked the import complete");
  check(!openFilePicker() && !dialog()?.querySelector(".inventory-batch"),"incomplete read unlocked a fresh import");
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
  dropFiles(dialog(),[firstFile]);
  await until(()=>queuedFile(firstFile.name)?.textContent.includes("2 个账号"),"original file could not be reselected");
  check(mutations.length===2 && !button("导入 2 个账号",dialog()),"reselecting pending material silently started a new batch");
  hit("继续导入 2 个账号",dialog());
  await until(()=>dialog()?.textContent.includes("批次处理完成") && button("继续导入",dialog()),"explicit continuation did not settle the original batch");
  check(mutations.length===3 && !openFilePicker() && !dialog().textContent.includes(secret),"local continuation repeated a save or exposed material");
  downEscape(); await until(()=>!dialog(),"import did not close");
  check(document.activeElement===importTrigger && !one('input[type=file]'),"closed dialog retained material or lost focus");

  const first=stock().querySelector("tbody tr"), detail=hit("详情",first);
  await until(()=>dialog()?.textContent.includes("synthetic-operation"),"item history missing");
  check(!dialog().textContent.includes(secret),"unrecognized error code leaked into history");
  hit("私密下载授权文件",dialog()); await until(()=>downloaded.endsWith(".json"),"private download failed");
  await until(()=>!button("关闭",dialog()).disabled,"download remained busy");
  downEscape(); await until(()=>!dialog(),"details did not close"); check(document.activeElement===detail,"detail focus lost");
  hit("详情",stock().querySelectorAll("tbody tr")[1]);
  const version = label => [...(dialog()?.querySelectorAll("dt") || [])].find(node => node.textContent===label)?.nextElementSibling?.textContent;
  await until(()=>version("清理配置版本"),"cleanup versions missing");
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
  await until(()=>releaseManual && button("关闭",dialog())?.disabled, "manual dispatch did not lock during the request");
  downEscape(); check(!!dialog() && !button("核对上传回执",dialog()), "active dispatch was misreported or dismissed");
  releaseManual(); await until(()=>button("核对上传回执",dialog()),"lost manual response did not offer read-only settlement");
  const manualId=dialog().querySelector(".inventory-upload-operation code").textContent;
  hit("复制操作编号",dialog()); await until(()=>copied===manualId,"manual operation ID copy failed");
  hit("关闭",dialog()); await until(()=>!dialog() && button("查看上传回执",stock()),"manual recovery entry missing");
  hit("运行记录"); await until(()=>one('[aria-label="全部目标运行记录"] .inventory-run-entry'),"missing manual run history");
  hit("库存"); await until(()=>button("查看上传回执",stock()),"manual recovery lost across tabs");
  hit("查看上传回执",stock());
  await until(()=>button("核对上传回执",dialog()),"returned to send instead of receipt");
  hit("核对上传回执",dialog());
  await until(()=>dialog().textContent.includes("正在等待逐条回执") && button("核对上传回执",dialog()),"running manual receipt finalized");
  hit("核对上传回执",dialog());
  await until(()=>dialog().textContent.includes("逐条回执尚不完整") && button("核对上传回执",dialog()),"partial manual receipt finalized");
  hit("核对上传回执",dialog());
  const manualResults=await until(()=>dialog()?.querySelector('[aria-label="逐条上传结果"]'),"could not recover all named upload results");
  check(manualResults.children.length === 2 && manualResults.children[0].textContent.includes(items.at(-1).email) &&
    manualResults.children[0].textContent.includes("远端额度待更新") && manualResults.children[1].textContent.includes("未执行") &&
    manualResults.children[1].textContent.includes("库存版本已变化") && !button("核对上传回执",dialog()), "manual outcomes not presented per selected identity");
  hit("关闭",dialog()); await until(()=>!dialog() && document.activeElement===button("导入凭证",stock()),"settled upload lost keyboard focus");
  check(mutations.length === writesBeforeManual + 1 && !button("查看上传回执",stock()), "manual recovery replayed the POST or retained unresolved state");

  delayedTarget="cpa";
  hit("补充策略"); await until(()=>releaseRead,"first target read was not issued");
  checkTarget("CPA");
  targetChoice("Sub2API");
  await until(()=>one(".inventory-connection")?.textContent.includes("sub2api.synthetic"),"new target missing");
  checkTarget("Sub2API");
  const pools = one('[aria-label="服务配置号池"]');
  check(pools?.textContent.includes("#7") && pools.textContent.includes("#8") && !pools.querySelector("input,select"),"saved groups were editable or missing from policy");
  check(document.activeElement === targetSelect(), "policy target switch lost keyboard focus");
  check(button("编辑策略")?.getAttribute("aria-expanded")==="false" && policyEditor()?.id===button("编辑策略")?.getAttribute("aria-controls") && !policyEditor().getClientRects().length &&
    policySummary()?.textContent.includes("不限来源"), "saved strategy should be readable before entering edit mode");
  releaseRead(); await delay(); check(!one(".inventory-connection").textContent.includes(connection("cpa").baseUrl),"old target read overwrote new");
  check(one(".inventory-page").textContent.includes("110%"),"capacity incorrectly clamped");
  const readCount = () => one('[aria-label="OAuth 凭证统计"] dt')?.nextElementSibling?.textContent;
  sub2ObservationOverride = {at:fixedTime,complete:false,reason:"management_denied"};
  hit("读取本地状态");
  await until(()=>readCount()==="待核实" && one(".inventory-observation")?.textContent.includes("目标管理密钥被拒绝"),"denied account list appeared empty");
  sub2ObservationOverride = {at:fixedTime,complete:false,observedRecords:2,reason:"observation_stale"};
  hit("读取本地状态");
  await until(()=>readCount()==="2 条" && one('[aria-label="OAuth 凭证统计"]').textContent.includes("上次观察值"),"expired observation appeared fresh");
  sub2ObservationOverride = {at:fixedTime,complete:true,observedRecords:0,normal:0,abnormal:0,unknown:0,percent:0,countComplete:true,quotaComplete:true,reason:"count_low"};
  hit("读取本地状态"); await until(()=>readCount()==="0 条","empty scoped OAuth list was presented as unreadable");
  const observedRows = Array.from({length:27},(_,i)=>({remoteId:String(i+1),state:"unknown",inScope:true,observedAt:fixedTime}));
  sub2ObservationOverride = {at:fixedTime,complete:true,observedRecords:27,countComplete:false,quotaComplete:false,
    normal:0,abnormal:0,unknown:27,reason:"count_incomplete",records:observedRows};
  hit("读取本地状态");
  const accounts=await until(()=>one('[aria-label="OAuth 账号明细"]'),"observation did not show the account list");
  const accountLabels=()=>[...accounts.querySelectorAll("details > summary")].filter(node=>node.offsetWidth>0).map(node=>node.querySelector("bdi").textContent);
  await until(()=>accountLabels().length===5,"initial observation did not show the first five accounts");
  check(accountLabels()[0]==="账号 #1" && accountLabels()[4]==="账号 #5","initial account range was incorrect");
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
  const quantity = () => byLabel("目标正常数量");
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
  checkTabs("补充策略");
  targetChoice("CPA");
  await until(()=>dialog()?.textContent.includes("放弃并切换"),"target change discarded a draft without confirming");
  hit("取消",dialog());
  await until(()=>!dialog(),"cancelled target change left a dialog open");
  checkTarget("Sub2API");
  check(localStorage.getItem(INVENTORY_TARGET_PREFERENCE_KEY)==="sub2api","cancelled change persisted a different management target");
  check(quantity().value === "15" && scopeSelect().value === "project" && !button("保存策略").disabled, "cancelled target change discarded its draft");
  policyTab.focus();
  moveFocus("ArrowRight",runsTab);
  check(!dialog() && quantity().value === "15", "focus navigation interrupted the policy draft");
  runsTab.click();
  await until(()=>dialog() || runsTab.getAttribute("aria-selected") === "true","tab switch produced neither dialog nor view");
  check(dialog()?.textContent.includes("放弃并切换"),"tab switched before dirty draft confirmation");
  hit("取消", dialog());
  await until(()=>!dialog() && document.activeElement === policyTab, "cancelled tab switch lost active-tab focus");
  checkTabs("补充策略");
  check(quantity().value === "15" && !button("保存策略").disabled, "cancelled tab switch lost the edited value");
  policies.sub2api.revision++; policies.sub2api.targetCount=12;
  hit("读取本地状态"); await until(()=>one(".inventory-page").textContent.includes("草稿已保留"),"stale draft conflict lost");
  check(quantity().value==="15" && button("保存策略").disabled,"polling overwrote draft or allowed stale save");
  hit("放弃草稿"); await until(()=>quantity().value==="12" && scopeSelect().value==="all","discard did not adopt durable version");
  inputValue(scopeSelect(),"project");
  inputValue(quantity(),"14"); await until(()=>!button("保存策略").disabled,"save not available"); hit("保存策略");
  await until(()=>one(".inventory-page").textContent.includes("策略已保存并读回确认"),"save not read back");
  check(policies.sub2api.sourceScope === "project" && one(".inventory-observation-header").textContent.includes("仅当前项目上传"),"source scope was not committed or labeled");
  targetChoice("CPA");
  await until(()=>one(".inventory-connection")?.textContent.includes(connection("cpa").baseUrl) && policySummary()?.textContent.includes("不限来源"),"Sub2API scope leaked into CPA");
  hit("预览补充计划"); await until(()=>one(".inventory-run")?.textContent.includes("预览已生成"),"CPA preview missing");
  targetChoice("Sub2API");
  await until(()=>one(".inventory-connection")?.textContent.includes("sub2api.synthetic") && policySummary()?.textContent.includes("仅当前项目上传"),"Sub2API scope lost on target switch");

  hit("预览补充计划"); await until(()=>one(".inventory-run")?.textContent.includes("预览已生成"),"preview result missing");
  check(!mutations.some(path=>path.endsWith("/execute")),"preview dispatched");
  hit("编辑策略");
  await until(()=>scopeSelect()?.offsetWidth>0,"cannot check scope during dispatch");
  holdExecute=true; hit("执行补充"); await until(()=>releaseExecute,"execution did not start");
  check(targetSelect().matches(":disabled") && scopeSelect().matches(":disabled"), "could change targets or scope during dispatch");
  releaseExecute(); await until(()=>button("核对本地回执"),"run response loss not isolated");
  check(button("执行补充").disabled && !document.body.textContent.includes(secret),"run replay or transport diagnostic");
  hit("运行记录"); await until(()=>one('[aria-label="全部目标运行记录"] .inventory-run-entry'),"record missing");
  check(!targetSelect() && !scopeSelect(),"run history exposes target-specific policy controls");
  const targets = [...document.querySelectorAll(".inventory-run-entry .inventory-run-target-label")].map(node=>node.textContent);
  check(targets.includes("CPA") && targets.includes("Sub2API"), "combined run history did not identify both targets");
  hit("补充策略"); await until(()=>button("核对本地回执"),"unverified run forgotten across views");
  hit("核对本地回执"); await until(()=>one(".inventory-page").textContent.includes("操作已受理，等待最终回执"),"ongoing receipt treated as final");
  check(button("执行补充").disabled,"ongoing receipt released mutation");
  await until(()=>!button("核对本地回执").disabled,"receipt read stuck"); hit("核对本地回执");
  await until(()=>one(".inventory-page").textContent.includes("已核对本次操作回执"),"run verification failed");
  check(mutations.filter(path=>path.endsWith("/execute")).length===1,"unconfirmed execution was retried");

  // A durable start survived, but after restart only observation finished. A
  // zero in the unfilled counter is not a proof of successful reconciliation.
  await until(()=>!button("执行补充").disabled,"new explicit run unavailable");
  hit("执行补充"); await until(()=>button("核对本地回执"),"interrupted run not pending");
  Object.assign(runs.at(-1), {code:"interrupted_check_receipts",finishedAt:undefined});
  hit("核对本地回执"); await until(()=>one(".inventory-page").textContent.includes("运行中断，请刷新远端观察"),"interrupt not recognized");
  brokenReconciliation=true;
  await until(()=>!button("刷新远端观察").disabled,"observation unavailable");
  hit("刷新远端观察"); await until(()=>one(".inventory-page").textContent.includes("请继续按原编号核对回执"),"failed reconciliation unlocked execution");
  check(button("执行补充").disabled,"local reconciliation failure treated as recovered");
  await until(()=>!button("刷新远端观察").disabled,"read-only retry unavailable");
  hit("刷新远端观察"); await until(()=>one(".inventory-page").textContent.includes("当前目标没有待核实的远端派发。原操作结果以逐项回执为准"),"successful observation did not settle");
  check(mutations.filter(path=>path.endsWith("/execute")).length===2,"an interrupted write was retried");
  hit("运行记录"); await until(()=>one('[aria-label="全部目标运行记录"] .inventory-run-entry'),"run search not mounted");
  inputValue(byLabel("按巡检操作编号查找"),"missing-fixture-receipt");
  hit("查找记录"); await until(()=>one(".inventory-page").textContent.includes("未找到此操作编号"),"receipt lookup did not scope to ID");
  const runID = runs.at(-1).operationId;
  inputValue(byLabel("按巡检操作编号查找"),runID);
  hit("查找记录"); await until(()=>one(".inventory-run-entry")?.dataset.operationId===runID,"saved operation ID not searchable");
  check(document.querySelectorAll(".inventory-run-entry").length===1,"operation search returned unrelated runs");
  const historyWrites=mutations.length;
  const historyRows=()=>[...document.querySelectorAll(".inventory-runs .inventory-run-entry")];
  const historyDetail=()=>one(".inventory-run-inspector");
  const selectedEntry=()=>historyRows().find(entry=>entry.getAttribute("aria-pressed")==="true");
  async function openHistory(entry) {
    if (!entry.getClientRects().length) {
      hit("返回运行列表",historyDetail());
      await until(()=>entry.getClientRects().length,"mobile list did not reopen");
    }
    entry.focus();entry.click();
    await until(()=>historyDetail()?.dataset.operationId===entry.dataset.operationId && historyDetail().getClientRects().length,"history detail not visible after selection");
    check(entry instanceof HTMLButtonElement && entry.type==="button" && selectedEntry()===entry &&
      document.getElementById(entry.getAttribute("aria-controls"))===historyDetail(),"history entry does not control the selected detail");
    return historyDetail();
  }
  hit("清除筛选");
  await until(()=>historyRows().length===runs.length,"clearing receipt lookup did not restore history");
  check(document.activeElement===byLabel("按巡检操作编号查找"),"clearing receipt lookup lost input focus");
  const runTarget=byLabel("记录目标");
  check(runTarget && runTarget.value==="","record target filter unavailable");
  delayHistoryTarget="cpa";
  inputValue(runTarget,"cpa");
  await until(()=>releaseHistory,"history reply was not delayed");
  check(!historyDetail(),"previous filter detail remained while a new scope was loading");
  inputValue(runTarget,"sub2api");
  await until(()=>historyRows().length===runs.filter(row=>row.target==="sub2api").length,"history target did not filter on server");
  releaseHistory(); await delay();
  check(historyRows().every(row=>row.querySelector(".inventory-run-target-label")?.textContent==="Sub2API") &&
    selectedEntry()?.dataset.operationId===historyDetail()?.dataset.operationId && historyDetail()?.querySelector(".inventory-run-heading")?.textContent.includes("Sub2API"),
    "late history reply replaced selected target or its detail");
  const originalRunCount=runs.length;
  const firstHistory={...runs.at(-1),target:"sub2api",action:"automatic",code:"running",at:new Date(2026,10,24,12,30,0).toISOString(),dispatched:0,accepted:0,pending:0,remaining:0,finishedAt:undefined,operationId:"fixture-history-running"};
  runs.unshift(firstHistory, ...Array.from({length:18},(_,index)=>({...firstHistory,operationId:"fixture-history-page-"+index,code:"satisfied",finishedAt:fixedTime})));
  Object.assign(runs[1], {action:"observe",code:"verification_pending",pending:2});
  inputValue(runTarget,"");
  await until(()=>historyRows().length===15 && !button("下一页").disabled,"run pagination missing");
  check(historyRows()[0].querySelector(".inventory-run-status").textContent==="运行中","active run marked as needing verification");
  const historyTime=historyRows()[0].querySelector(".inventory-run-time");
  check(/^\d{2}:\d{2}:\d{2}$/.test(historyTime.textContent) && historyTime.getAttribute("datetime")===firstHistory.at &&
    one(".inventory-run-day")?.textContent.includes("2026年11月24日"),"grouped history lost its date or repeated it in every timestamp");
  check(!historyRows()[0].querySelector(".inventory-run-dispatch"),"unstarted dispatch displayed a misleading saved-zero outcome");
  check(selectedEntry()?.dataset.operationId===firstHistory.operationId && historyDetail()?.dataset.operationId===firstHistory.operationId,
    "first history record was not selected by default");
  const insertedHistory={...firstHistory,operationId:"fixture-history-newest",code:"satisfied",finishedAt:fixedTime};
  runs.unshift(insertedHistory);
  hit("读取本地记录");
  await until(()=>historyRows()[0]?.dataset.operationId===insertedHistory.operationId,"new history entry did not arrive");
  check(selectedEntry()?.dataset.operationId===firstHistory.operationId && historyDetail()?.dataset.operationId===firstHistory.operationId,
    "a newer record replaced the default selected detail during refresh");
  runs.shift();hit("读取本地记录");
  await until(()=>historyRows()[0]?.dataset.operationId===firstHistory.operationId,"fixture history order did not restore");
  await openHistory(historyRows()[0]);
  if (innerWidth<=980) {
    check(!one('.inventory-run-list').getClientRects().length && document.activeElement===historyDetail().querySelector("h2"),
      "mobile selection did not hide the list and focus the detail heading");
    hit("返回运行列表",historyDetail());
    await until(()=>historyRows()[0].getClientRects().length && document.activeElement===historyRows()[0],"mobile back did not restore focus to the selected entry");
    check(!historyDetail().getClientRects().length,"mobile back kept the detail visible");
    await openHistory(historyRows()[0]);
  }
  historyDetail().querySelector(".inventory-run-diagnostics summary").click();
  firstHistory.code="satisfied"; firstHistory.finishedAt=fixedTime;
  hit("读取本地记录");
  await until(()=>historyRows()[0].querySelector(".inventory-run-status").textContent==="条件已达标","running receipt did not update");
  check(selectedEntry()?.dataset.operationId===firstHistory.operationId && historyDetail()?.dataset.operationId===firstHistory.operationId &&
    historyDetail().querySelector(".inventory-run-diagnostics").open,"record refresh changed selection or closed the diagnostics");
  check(!historyRows()[0].querySelector(".inventory-run-dispatch") && historyDetail().querySelector('[aria-label="执行结果"]').textContent.includes("确认保存0"),
    "no-dispatch completion lost its detailed zero count or restored list noise");
  hit("复制操作编号",historyDetail());
  await until(()=>copied===firstHistory.operationId,"history copy did not use operation ID");
  const anotherEntry=historyRows()[1], anotherID=anotherEntry.dataset.operationId;
  await openHistory(anotherEntry);
  check(historyDetail().querySelector(".inventory-run-pending-count")?.textContent==="待核实操作 2 条" &&
    !historyDetail().querySelector('[aria-label="执行结果"]'),"read-only observation hid pending operations or invented dispatch counts");
  historyDetail().querySelector(".inventory-run-diagnostics summary").click();
  const callsBeforeSelectionReload=calls.length;
  hit("读取本地记录");
  await until(()=>calls.length>callsBeforeSelectionReload && !one('.inventory-run-workspace').matches('[aria-busy="true"]') && !button("下一页").disabled,"history refresh did not finish");
  check(selectedEntry()?.dataset.operationId===anotherID && historyDetail()?.dataset.operationId===anotherID &&
    historyDetail().querySelector(".inventory-run-diagnostics").open,"refresh reset a non-first selection or its expanded diagnostics");
  failHistory=true; hit("下一页");
  await until(()=>one('.inventory-runs [role="alert"]'),"failed history page did not show error");
  check(!button("上一页").disabled && !historyDetail(),"failed history page trapped navigation or retained the previous page detail");
  hit("上一页"); await until(()=>historyRows().length===15 && !button("下一页").disabled,"could not leave failed page");
  hit("下一页");
  await until(()=>historyRows().length===runs.length-15 && !button("上一页").disabled,"second history page missing");
  inputValue(runTarget,"cpa");
  await until(()=>historyRows().length===runs.filter(row=>row.target==="cpa").length,"target change did not reset page");
  check(button("上一页").disabled && historyRows().every(row=>row.querySelector(".inventory-run-target-label")?.textContent==="CPA") &&
    selectedEntry()===historyRows()[0] && historyDetail()?.dataset.operationId===historyRows()[0]?.dataset.operationId &&
    historyDetail()?.querySelector(".inventory-run-heading")?.textContent.includes("CPA") &&
    one('.inventory-run-workspace')?.dataset.detailOpen==="false","target filter kept old pagination, selection, or mobile detail state");
  runs.splice(0,runs.length-originalRunCount);
  inputValue(runTarget,"");
  await until(()=>historyRows().length===originalRunCount,"history did not restore after paging");
  check(document.documentElement.scrollWidth<=innerWidth+1,"run history overflows viewport");
  check(mutations.length===historyWrites,"history reads repeated a remote operation");
  hit("补充策略"); await until(()=>one('[aria-label="远端观察"] dl') && button("刷新远端观察") && !button("刷新远端观察").disabled,"policy page did not remount");

  if (theme==="dark") { online=false; window.dispatchEvent(new Event("offline")); }
  else { hidden=true; document.dispatchEvent(new Event("visibilitychange")); }
  const total=calls.length;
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
  hit("补充策略"); await until(()=>policySummary()?.textContent.includes("仅当前项目上传"),"saved target source lost after reload");
  checkTarget("Sub2API");
  check(mutations.length===writes, "restoring the selected management target wrote to the server");

  hit("库存");
  const unrelated = await until(()=>button("上传凭证 " + items[6].email,stock())?.closest("tr"), "row actions missing after returning to stock");
  unrelated.querySelector("input").click();
  const trigger = hit("上传凭证 " + rowUploadItem.email,stock());
  const singleSend = () => button("上传 1 条凭证",dialog());
  await until(()=>singleSend() && !singleSend().disabled, "direct upload unavailable for pending row");
  const identities = [...dialog().querySelectorAll(".inventory-upload-selection li bdi")].map(node=>node.textContent);
  check(identities.length === 1 && identities[0] === rowUploadItem.email && destination().value === "sub2api" &&
    dialog().querySelector(".inventory-upload-address strong").textContent === connection("sub2api").baseUrl,
    "direct upload did not isolate the row or show its saved destination");
  downEscape();
  await until(()=>!dialog() && document.activeElement===trigger, "cancelling direct upload lost row focus");
  check(mutations.length === writes && unrelated.querySelector("input").checked, "cancelled row upload wrote data or cleared another selection");
  hit("上传凭证 " + rowUploadItem.email,stock());
  await until(()=>singleSend() && !singleSend().disabled, "direct upload failed to reopen");
  hit("上传 1 条凭证",dialog());
  await until(()=>dialog()?.querySelector(".inventory-upload-summary")?.textContent.includes("确认保存 1 条"), "named single upload receipt missing");
  hit("关闭",dialog());
  await until(()=>!dialog() && document.activeElement === button("查看凭证详情 " + rowUploadItem.email,stock()), "completed direct upload lost row focus");
  check(mutations.slice(writes).join() === "POST targets/sub2api/manual-upload" && trigger.disabled && unrelated.querySelector("input").checked &&
    stock().textContent.includes("跨页已选 1 条"), "row upload affected a different selection, repeated a write or could resend");
}
run().then(()=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:true})}),error=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:String(error.message).slice(0,120)})}));
