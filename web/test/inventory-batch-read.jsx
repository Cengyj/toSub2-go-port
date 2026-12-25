import {monitorFixture} from "./monitor-fixture.js";
// Exercise the production App and its recovery controls with a local transport.
// Neither the fixture nor any of its readbacks has a real management target.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import { accountBulkActions, assertDirectoryType, closeDirectoryFilters, openAccountBulkMenu, openCredentialInventory, openDirectoryFilters, openInventoryRecords } from "./unified-monitor-controls.js";

const originalFetch = window.fetch.bind(window);
const stock = () => document.querySelector('.accounts-section:not([hidden])');
const dialog = () => document.querySelector(".inventory-removal-dialog");
const upload = () => document.querySelector(".inventory-upload-dialog");
const pickPage = () => stock()?.querySelector("thead input");
const pickFirst = () => stock()?.querySelector("tbody input");
const button = (label, scope = stock()) => [...(scope?.querySelectorAll("button") || [])]
  .find(node => node.textContent.trim() === label || node.getAttribute("aria-label") === label || node.title === label);
const check = (condition, reason) => { if (!condition) throw new Error(reason); };
async function until(test, reason) {
  for (let i = 0; i < 200; i++) {
    if (test()) return;
    await new Promise(resolve => setTimeout(resolve, 5));
  }
  throw new Error(reason);
}
async function click(label, scope = stock) {
  await until(() => button(label,scope())?.disabled === false, "unavailable action " + label);
  button(label,scope()).click();
}
const json = (value,status=200) => new Response(JSON.stringify(value), {status,headers:{"Content-Type":"application/json","Cache-Control":"no-store"}});
const now = "2026-12-19T02:00:00Z";
const items = Array.from({length:2020}, (_,i) => ({
  id:i.toString(16).padStart(64,"0"), email:"batch-"+i+"@example.invalid",
  workspace:"",source:"sub2api",state:"available",revision:1,generation:1,importedAt:new Date(Date.parse(now)-i*1000).toISOString(),compatible:["cpa","sub2api"],
  scopedReferences:false, useTargetSettings:false,
  actions:{activate:true, download:true, remove:true, upload:true, repeatUpload:false},
}));
const idToItem = new Map(items.map(item=>[item.id,item]));
let mode = "activation", heldWrite, heldRead, failUploadDirectory = false, uploadDirectoryFailures = 0;
const writes = [], reads = [];
let unexpected;
function directoryResponse(url,options) {
  const query = options.method === "POST" ? JSON.parse(options.body) : Object.fromEntries(url.searchParams);
  const type = query.type || "all", visible = items.filter(item => !item.removedAt);
  const counts = {accounts:type === "credentials" ? null : 0,credentials:type === "accounts" ? null : visible.length,total:type === "accounts" ? 0 : visible.length};
  const sources = {accounts:{included:type !== "credentials",available:type === "credentials" ? null : true},
    credentials:{included:type !== "accounts",available:type === "accounts" ? null : true}};
  if (url.pathname.endsWith("/summary")) return {type,counts,sources,total:counts.total};
  const credentialCounts = type === "accounts" ? null : {};
  if (credentialCounts) for (const item of visible) credentialCounts[item.state] = (credentialCounts[item.state] || 0) + 1;
  const projected = visible.filter(item => type !== "accounts" && (!query.q || (item.email+" "+item.id).includes(query.q)) &&
    (!query.emails?.length || query.emails.includes(item.email)) && (!query.state || item.state === query.state) &&
    (!query.source || item.source === query.source)).map(item => ({...item,
      actions:{upload:false,repeatUpload:false,download:false,remove:false,activate:false,...item.actions}}));
  const wrap = credential => ({type:"credential",id:"credential:"+credential.id,credential});
  const selection = projected.map(({id,email,workspace,revision,generation,state,actions,compatible,scopedReferences,useTargetSettings,importedAt,removalRequestedAt}) =>
    wrap({id,email,workspace,revision,generation,state,actions,compatible,scopedReferences,useTargetSettings,importedAt,...(removalRequestedAt ? {removalRequestedAt} : {})}));
  const pageSize = Number(query.pageSize || 20), totalPages = Math.max(1,Math.ceil(projected.length/pageSize));
  const page = Math.min(Number(query.page || 1),totalPages);
  return {type,counts,sources,credentialCounts,selection,selectionMode:"typed",items:projected.slice((page-1)*pageSize,page*pageSize).map(wrap),total:projected.length,
    pagination:{page,pageSize,total:projected.length,totalAll:counts.total,totalPages},stats:{active:0,queued:0,completed:0,available:0}};
}
window.fetch = async (raw, options = {}) => {
  const url = new URL(raw, location.href);
  const method = options.method || "GET";
  if (url.origin !== location.origin) throw new Error("unexpected external request");
  if (url.pathname === "/api/bootstrap") return json({token:"fixture",features:{credentialInventory:true,
    accountDirectory:true,cpaUpload:true,sub2apiUpload:true}});
  if (["/api/account-directory","/api/account-directory/query","/api/account-directory/summary"].includes(url.pathname)) {
    check(method === (url.pathname.endsWith("/query") ? "POST" : "GET"),"unexpected directory mutation");
    check(new Headers(options.headers).get("x-console-token") === "fixture","missing directory private boundary");
    if (failUploadDirectory && !url.pathname.endsWith("/summary")) {
      uploadDirectoryFailures++;
      return json({code:"credential_directory_unavailable",error:"目录暂不可读"},503);
    }
    return json(directoryResponse(url,options));
  }
  check(url.pathname !== "/api/jobs","unified directory started a second account list");
  if (method === "GET" && url.pathname === "/api/pool-monitor") return json(monitorFixture("cpa"));
  if (method === "GET" && url.pathname === "/api/pool-monitor/runs") return json({items:[],total:0,page:1,pageSize:15});
  if (!url.pathname.startsWith("/api/inventory/") && method === "GET") return json({});
  if (options.headers?.["X-Console-Token"] !== "fixture" || options.cache !== "no-store") unexpected = "request outside private boundary";
  const path = url.pathname.slice("/api/inventory/".length);
  if (method === "GET" && path === "runs") return json({items:[],total:0,page:1,pageSize:15});
  check(path !== "items","unified directory started a second inventory list");
  if (method === "GET" && path === "item-states") {
    const ids = url.searchParams.get("ids").split(",");
    reads.push(ids);
    const rows = ids.map(id => idToItem.get(id));
    if (mode === "activation" && reads.length === 1) rows[0] = {id:ids[0],readError:"inventory_unavailable"};
    if (mode === "removal") rows[1] = {...rows[1],readError:"synthetic-private-error"};
    return json({items:rows});
  }
  if (method === "GET" && /^items\/[a-f0-9]{64}$/.test(path)) {
    const id = path.split("/")[1];
    reads.push([id]);
    if (mode === "hold") await new Promise(resolve => { heldRead = {resolve,signal:options.signal}; });
    return json(idToItem.get(id));
  }
  if (mode === "upload" && method === "GET" && /^targets\/(cpa|sub2api)$/.test(path)) {
    return json({policy:{revision:1}, connection:{configured:true,revision:"saved",baseUrl:"https://fixture.invalid"}});
  }
  if (method === "GET" && /^targets\/(cpa|sub2api)$/.test(path)) return json({running:false,
    policy:{revision:0,configRevision:"fixture",quotaBasis:"sum",sourceScope:"all",enabled:false,countEnabled:true,quotaEnabled:false,
      targetCount:10,thresholdPercent:30,intervalMinutes:5,roundLimit:5,totalLimit:100,cooldownMinutes:5,
      refreshEnabled:false,cleanupEnabled:false,cleanupLimit:5,advanceVersion:1,advanceEnabled:false,lifetimeMinutes:0,leadMinutes:0,
      advancePercent:50,preUploadReview:{enabled:false,count:1,intervalSeconds:10}},
    connection:{configured:false,revision:"fixture",baseUrl:""}});
  if (mode === "upload" && method === "POST" && path.endsWith("/manual-upload")) {
    const {ids,operationId,configRevision} = JSON.parse(options.body);
    writes.push({path,ids});
    idToItem.get(ids[0].id).revision++;
    idToItem.get(ids[2].id).generation++;
    idToItem.get(ids[2].id).revision++;
    failUploadDirectory = true;
    const results = ids.map(({id},i) => i ? {id,state:"not_attempted",code:"not_attempted",outcome:"not_sent"}
      : {id,operationId:"batch-rejected",state:idToItem.get(id).state,code:"management_forbidden",outcome:"rejected",httpStatus:403});
    return json({operationId,configRevision,action:"manual-upload",target:path.split("/")[1],finishedAt:now,
      selections:ids,claims:[{id:ids[0].id,operationId:"batch-rejected",generation:idToItem.get(ids[0].id).generation}],
      planned:ids.length,pending:0,remaining:ids.length-1,dispatched:1,accepted:0,code:"management_forbidden",results});
  }
  if (method === "POST" && (path === "activation" || path === "removal")) {
    const {ids, enabled} = JSON.parse(options.body);
    writes.push({path,ids,enabled});
    for (const {id,revision} of ids) {
      const item = idToItem.get(id);
      if (item.revision !== revision || item.removedAt) unexpected = "write used a stale or removed selection";
      item.revision++;
      if (path === "activation") item.state = enabled ? "available" : "paused";
      else if (mode === "reimport") {
        // A new grant was imported, then a different local deletion was started.
        item.generation++; item.revision += 3; item.removalRequestedAt = now;
        item.actions = {activate:false,download:false,remove:true,upload:false,repeatUpload:false};
      }
      else {
        item.removalRequestedAt = now;
        item.removedAt = now;
        item.actions = {activate:false,download:false,remove:false,upload:false,repeatUpload:false};
      }
    }
    if (mode === "hold") {
      await new Promise(resolve => { heldWrite = {resolve,signal:options.signal}; });
      return json({results:ids.map(({id}) => ({id,code:"revision_conflict"}))});
    }
    throw new Error("synthetic-private-error"); // Commit completed, response lost.
  }
  unexpected = "unexpected inventory request " + method + " " + path;
  throw new Error(unexpected);
};

async function run() {
  createRoot(document.querySelector("#root")).render(<ConfirmationProvider><App/></ConfirmationProvider>);
  await until(() => stock()?.getAttribute("aria-busy") === "false","credential directory not ready");
  await assertDirectoryType("all");
  check(location.hash === "#accounts" &&
    !document.querySelector(".stock-table") && document.querySelectorAll(".accounts-table").length === 1,"account directory did not use one typed table");
  for (let page = 0; page < 100; page++) {
    await until(() => pickFirst()?.getAttribute("aria-label") === "选择纯凭证 " + items[page*20].email && !pickPage().disabled, "page missing " + page);
    pickPage().click();
    await until(() => pickPage()?.checked, "page did not select");
    if (page === 4) check(!button("上传",accountBulkActions()).disabled,"manual limit rejected 100");
    if (page === 5) check(button("上传",accountBulkActions()).disabled,"manual limit accepted 120");
    await click("下一页");
  }
  await until(() => pickFirst()?.getAttribute("aria-label") === "选择纯凭证 " + items[2000].email,"last page missing");
  check(pickPage().disabled && pickFirst().disabled && stock().textContent.includes("最多选择 2000 条"), "local selection limit missing");
  await click("上一页");
  await until(() => pickFirst()?.checked && !pickFirst().disabled,"could not deselect at the cap");
  pickFirst().click();
  await click("下一页");
  await until(() => pickFirst()?.getAttribute("aria-label") === "选择纯凭证 " + items[2000].email && !pickFirst().disabled,"single remaining slot not released");
  check(pickPage().disabled && stock().textContent.includes("还可逐条选择 1 条"),"partial page would exceed cap");
  pickFirst().click();
  const activationMenu = await openAccountBulkMenu();
  await click("暂停所选凭证", () => activationMenu);
  await until(() => stock().textContent.includes("提交结果待核实"),"lost activation was not pending");
  check(writes.length === 1 && writes[0].ids.length === 2000 && writes[0].enabled === false,"incorrect activation selection");
  await click("核对所选凭证状态");
  await until(() => stock().textContent.includes("1 条仍待核实") && stock().textContent.includes("1999 条当前状态符合目标"),"partial activation read was not preserved");
  check(reads.length === 20 && reads.every(group=>group.length===100) &&
    reads.flat().every((id,i)=>id===writes[0].ids[i].id),"verification changed selection order or made extra requests");
  // A later selection on this page does not belong to the pending read on page one.
  const other = stock().querySelectorAll("tbody input")[1];
  await until(() => !other.disabled && !other.checked,"unrelated row unavailable after partial read");
  other.click();
  await until(() => other.checked,"unrelated selection missing");
  await click("核对所选凭证状态");
  await until(() => !button("核对所选凭证状态") && stock().textContent.includes("2000 条当前状态符合目标"),"remaining activation did not settle");
  check(writes.length === 1 && reads.length === 21 && reads.at(-1).join() === items[0].id,"activation retry repeated settled items or a write");
  await until(() => !other.disabled,"inventory not current after verification");
  check(other.checked && stock().textContent.includes("已选 1 条"),"activation verification cleared another selection");
  other.click();
  await until(() => !other.checked,"unrelated selection not cleared");
  const receipt = stock().querySelector(".stock-feedback");
  check(receipt && !receipt.open && !receipt.querySelector("li"),"closed receipt built hidden rows");
  receipt.querySelector("summary").click();
  await until(() => receipt.querySelectorAll("li").length === 2000, "expanded receipt missing results");
  check([...receipt.querySelectorAll("code")].every((code,i)=>code.textContent===writes[0].ids[i].id),
    "receipt expansion changed order or repeated reads");
  receipt.querySelector("summary").click();
  await until(() => !receipt.querySelector("li"), "collapsed receipt retained hidden rows");
  mode = "removal";
  await until(() => pickPage()?.disabled === false && !pickPage().checked,"last page not selectable after activation");
  pickPage().click();
  await click("删除",accountBulkActions);
  await click("删除 20 条本地凭证", dialog);
  await click("核对删除结果",dialog);
  await until(() => dialog()?.textContent.includes("已核实删除 19 条，1 条仍待核实"),"ambiguous removal classified as confirmed");
  check(!dialog().textContent.includes("重试本地删除") && !dialog().textContent.includes("完成本地清理"),"unverified removal permits another write");
  check(!document.body.textContent.includes("synthetic-private") &&
    !/synthetic-private|@example.invalid/.test(JSON.stringify({...sessionStorage})),"private response or email appeared in recovery storage");
  await click("关闭",dialog);
  await click("查看删除结果");
  await click("核对删除结果",dialog);
  await until(() => !dialog() && !button("查看删除结果"),"remaining deletion did not settle");
  check(writes.length === 2 && writes[1].path === "removal" && reads.length === 23 && reads.at(-1).join() === writes[1].ids[1].id,
    "deletion repeated a write or read a settled sibling");
  mode = "upload";
  await until(() => pickPage()?.disabled === false && !pickPage().checked && stock().textContent.includes("共 2000 条"),"inventory not current for retry");
  pickPage().click();
  await click("上一页");
  await until(() => pickFirst()?.getAttribute("aria-label") === "选择纯凭证 " + items[1960].email,"retry page missing");
  pickPage().click();
  await click("上传",accountBulkActions);
  await click("上传 40 条凭证",upload);
  await until(() => upload()?.querySelector(".inventory-upload-summary"),"missing rejection receipt");
  await click("关闭",upload);
  await until(() => uploadDirectoryFailures > 0 && stock().getAttribute("aria-busy") === "true" && button("上传",accountBulkActions()).disabled,
    "failed directory read enabled an unverified upload selection");
  check(reads.length === 23 && writes.length === 3,"failed directory recovery issued extra per-item reads or a write");
  failUploadDirectory = false;
  const filters = await openDirectoryFilters();
  await click("读取状态", () => filters);
  await until(() => stock().getAttribute("aria-busy") === "false" && stock().textContent.includes("已选 39 条") && !button("上传",accountBulkActions()).disabled,
    "typed directory did not recheck off-page revisions and remove a replaced grant");
  await closeDirectoryFilters();
  check(reads.length === 23 && writes.length === 3,"complete typed index did not eliminate redundant per-item readback");
  await click("清除选择");
  await until(() => !pickFirst().checked,"selection not cleared");
  pickFirst().click();
  stock().querySelectorAll("tbody input")[1].click();
  await click("上传",accountBulkActions);
  await until(() => button("上传 2 条凭证",upload())?.disabled === false,"upload confirmation unavailable");
  // A separately published legacy receipt changes the projected state even
  // though the source item file (including its revision) has not changed.
  items[1960].state = "accepted";
  Object.assign(items[1960].actions, {activate:false,repeatUpload:true});
  window.dispatchEvent(new Event("online"));
  await until(() => upload().textContent.includes("所选凭证状态或版本已变化"),"open upload ignored the newly accepted projection");
  check(button("上传 2 条凭证",upload()).disabled && !pickFirst().checked && stock().querySelectorAll("tbody input")[1].checked &&
    writes.length === 3, "same-revision change left an old action enabled or cleared a sibling");
  await click("取消",upload);
  await until(() => !upload(), "stale upload did not close");
  pickFirst().click();
  await click("上传",accountBulkActions);
  await until(() => upload()?.querySelector("select"),"repeat selection missing");
  const picker = upload().querySelector("select");
  picker.value = "cpa"; picker.dispatchEvent(new Event("change",{bubbles:true}));
  await until(() => upload().textContent.includes("已有上传记录") && !button("上传 2 条凭证",upload()).disabled,
    "deliberate reselection lost the repeat-upload warning or action");
  await click("取消",upload);
  await click("清除选择");
  mode = "reimport";
  await until(() => !pickFirst().checked,"selection not cleared");
  pickFirst().click();
  await click("删除",accountBulkActions);
  await click("删除 1 条本地凭证",dialog);
  await click("核对删除结果",dialog);
  await until(() => dialog()?.textContent.includes("其余所选版本已变化"),"later deletion intent was associated with the old revision");
  check(!dialog().textContent.includes("完成本地清理") && writes.length === 4,"old dialog could finish a reimported grant's deletion");
  await click("关闭",dialog);
  await until(() => !dialog() && !button("筛选账号").disabled, "reimport result did not close");
  if (button("清除选择")) await click("清除选择");
  await until(() => !button("清除选择"),"stale selection after reimport");
  // A stalled activation and a stalled verification must each release the
  // navigation lock without resubmitting the write or losing its selection.
  mode = "hold";
  const active = [...stock().querySelectorAll("tbody input")].find(node => !node.disabled &&
    items.some(item => item.actions.activate && node.getAttribute("aria-label") === "选择纯凭证 " + item.email));
  check(active, "no remaining item for delayed activation");
  active.click();
  const delayedMenu = await openAccountBulkMenu();
  await until(() => !button("加入自动补充库存",delayedMenu).disabled || !button("暂停所选凭证",delayedMenu).disabled, "selection lost before delayed activation");
  await click(button("暂停所选凭证",delayedMenu).disabled ? "加入自动补充库存" : "暂停所选凭证", () => delayedMenu);
  await until(() => heldWrite && button("结束等待"),"stalled activation trapped the user");
  const key = "tosub2.inventory.pending-activation";
  const saved = sessionStorage.getItem(key);
  check(JSON.parse(saved).ids.join() === writes[4].ids[0].id && button("核对所选凭证状态").disabled,
    "delayed activation lost its pending selection");
  await click("结束等待");
  await until(() => stock().textContent.includes("可能仍在处理") && !button("核对所选凭证状态").disabled, "activation did not offer readback");
  await click("核对所选凭证状态");
  await until(() => heldRead && button("结束等待"), "stalled activation verification trapped the user");
  await click("结束等待");
  await until(() => !button("核对所选凭证状态").disabled, "stopped verification could not resume");
  check(!heldWrite.signal?.aborted && heldRead.signal.aborted && sessionStorage.getItem(key)===saved, "stopping a read cancelled the write or lost evidence");
  mode = "settle";
  const request = writes[4].ids[0], savedItem = idToItem.get(request.id);
  const committed = {...savedItem};
  Object.assign(savedItem,{revision:request.revision,state:writes[4].enabled ? "paused" : "available"});
  await click("核对所选凭证状态");
  await until(() => button("结束启停核对") && stock().textContent.includes("原请求可能稍后生效"),"a pre-commit read released a pending activation");
  check(JSON.parse(sessionStorage.getItem(key)).revisions[0]===request.revision && writes.length===5,
    "lost the submitted revision or replayed a pending write");
  if (request.revision>1) {
    savedItem.revision--;
    await click("核对所选凭证状态");
    await until(()=>stock().textContent.includes("早于提交版本") && !button("结束启停核对"),"older activation state ended verification");
  }
  const staleSelection = sessionStorage.getItem(key);
  Object.assign(savedItem,committed);
  await click("核对所选凭证状态");
  await until(() => !button("核对所选凭证状态") && stock().textContent.includes("1 条当前状态符合目标"),"explicit verification failed");
  heldRead.resolve(); heldWrite.resolve();
  await new Promise(resolve => setTimeout(resolve, 20));
  check(!sessionStorage.getItem(key) && stock().textContent.includes("1 条当前状态符合目标") &&
    writes.length===5 && !button("结束等待"), "late reply changed an already verified activation");
  // Simulate a blocked removal of the persisted fallback, then return
  // within this page. The in-memory decision is newer than that value.
  sessionStorage.setItem(key,staleSelection);
  check(!document.querySelector("#inventory-tab-runs") && !document.querySelector("#inventory-tab-policies") && !document.querySelector('.nav-link[title="凭证管理"]'),
    "inventory retained a duplicate entry");
  await openInventoryRecords("cpa");
  await until(()=>!stock() && document.querySelector('[aria-label="CPA 巡检记录"]'),"could not open the unified history");
  await openCredentialInventory();
  await until(()=>pickFirst(),"could not return to inventory");
  check(!button("核对所选凭证状态") && writes.length===5,"a cleared activation returned after failed storage cleanup");
  sessionStorage.removeItem(key);
  check(!unexpected,unexpected);
}
run().then(() => originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:true})}),
  error => originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message.slice(0,160)})}));
