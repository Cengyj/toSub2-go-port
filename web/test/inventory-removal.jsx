import {monitorFixture} from "./monitor-fixture.js";
// Local-only browser fixture: deletion never contacts CPA, Sub2API or OAuth.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import { accountBulkActions, assertDirectoryType, closeAccountBulkMenu, focusMenuTrigger, openAccountBulkMenu, openCredentialDetails, openCredentialInventory, openInventoryRecords, selectedMonitorTarget, waitForMenuLayout } from "./unified-monitor-controls.js";

const originalFetch = window.fetch.bind(window);
const fixedTime = "2026-11-25T02:22:00Z";
const items = Array.from({length:26}, (_, n) => ({id:String(n+1).padStart(64,"0"), email:`remove-${n+1}@example.invalid`,
  source:"sub2api", state:"pending", revision:1, generation:1, importedAt:new Date(Date.parse(fixedTime)-n*1000).toISOString(), compatible:["cpa","sub2api"],
  actions:{upload:true,remove:true,download:true,activate:true}}));
items[20].state = "save_pending";
items[0].email = "long-" + "a".repeat(200) + "@example.invalid";
const previouslySent = {upload:true,repeatUpload:true,remove:true,download:true};
const active = {download:true,removeReason:"REMOVAL_BUSY"};
Object.assign(items[1], {state:"verified",actions:previouslySent});
Object.assign(items[2], {state:"upload_unknown",actions:previouslySent});
Object.assign(items[3], {state:"claimed",actions:active});
let mode = "success", releaseRemoval, remoteCalls = 0;
let unreadableItem = "", heldReadId = "", removalSignal;
const heldReads = [];
const mutations = [];
const itemReads = [];
const json = value => new Response(JSON.stringify(value), {headers:{"Content-Type":"application/json","Cache-Control":"no-store"}});
const delay = (ms = 10) => new Promise(resolve => setTimeout(resolve, ms));
const one = selector => document.querySelector(selector);
const stock = () => one('.accounts-section:not([hidden])');
const dialog = () => one('[role="dialog"]');
const row = item => stock()?.querySelector('tr[data-credential-id="'+item.id+'"]');
const button = (label, scope = document) => [...(scope?.querySelectorAll("button") || [])].find(node => node.textContent.trim() === label || node.getAttribute("aria-label") === label || node.title === label);
function check(ok, message) { if (!ok) throw new Error(message); }
async function until(predicate, message) {
  for (let i=0; i<300; i++) { const value=predicate(); if (value) return value; await delay(); }
  throw new Error(message);
}
function hit(label, scope = document) {
  const node = button(label, scope); check(node && !node.disabled, "control unavailable: " + label);
  node.focus(); node.click(); return node;
}
async function openVisibleBulkMenu() {
  const trigger = await until(() => {
    const node = accountBulkActions()?.querySelector('[aria-label="打开其他批量操作菜单"]:enabled');
    return node?.checkVisibility() && !node.closest("[inert]") && node;
  }, "bulk menu trigger is not interactive");
  await focusMenuTrigger(trigger);
  let opened = false, outsideScrolls = 0;
  const changes = new MutationObserver(records => {
    opened ||= trigger.getAttribute("aria-expanded") === "true" || records.some(record => record.oldValue === "true");
  });
  const scroll = event => {
    if (!one('.floating-action-menu[aria-label="打开其他批量操作菜单"]')?.contains(event.target)) outsideScrolls++;
  };
  changes.observe(trigger, {attributes:true, attributeFilter:["aria-expanded"], attributeOldValue:true});
  document.addEventListener("scroll", scroll, true);
  try {
    const menu = await openAccountBulkMenu();
    await waitForMenuLayout();
    check(menu.isConnected && trigger.getAttribute("aria-expanded") === "true", "bulk menu closed without new user input");
    return menu;
  } catch (error) {
    throw new Error(`${error.message}; seen=${Number(opened)} scrolls=${outsideScrolls} inert=${Number(Boolean(trigger.closest("[inert]")))} focus=${document.activeElement?.tagName}`);
  } finally {
    changes.disconnect();
    document.removeEventListener("scroll", scroll, true);
  }
}
function escape() { document.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape",bubbles:true})); }
function directoryResponse(url, options) {
  const query = options.method === "POST" ? JSON.parse(options.body) : Object.fromEntries(url.searchParams);
  const type = query.type || "all", visible = items.filter(item => !item.removedAt);
  const counts = {accounts:type === "credentials" ? null : 0, credentials:type === "accounts" ? null : visible.length,
    total:type === "accounts" ? 0 : visible.length};
  const sources = {accounts:{included:type !== "credentials",available:type === "credentials" ? null : true},
    credentials:{included:type !== "accounts",available:type === "accounts" ? null : true}};
  if (url.pathname.endsWith("/summary")) return {type,counts,sources,total:counts.total};
  const credentialCounts = type === "accounts" ? null : {};
  if (credentialCounts) for (const item of visible) credentialCounts[item.state] = (credentialCounts[item.state] || 0) + 1;
  const projected = visible.filter(item => type !== "accounts" && (!query.q || (item.email+" "+item.id).includes(query.q)) &&
    (!query.emails?.length || query.emails.includes(item.email)) && (!query.state || item.state === query.state) &&
    (!query.source || item.source === query.source)).map(item => ({workspace:"",scopedReferences:false,useTargetSettings:false,...item,
      actions:{upload:false,repeatUpload:false,download:false,remove:false,activate:false,...item.actions}}));
  const wrap = credential => ({type:"credential",id:"credential:"+credential.id,credential});
  const selection = projected.map(({id,email,workspace,revision,generation,state,actions,compatible,scopedReferences,useTargetSettings,importedAt,removalRequestedAt}) =>
    wrap({id,email,workspace,revision,generation,state,actions,compatible,scopedReferences,useTargetSettings,importedAt,...(removalRequestedAt ? {removalRequestedAt} : {})}));
  const pageSize = Number(query.pageSize || 20), totalPages = Math.max(1,Math.ceil(projected.length/pageSize));
  const page = Math.min(Number(query.page || 1),totalPages);
  return {type,counts,sources,credentialCounts,selection,selectionMode:"typed",items:projected.slice((page-1)*pageSize,page*pageSize).map(wrap),total:projected.length,
    pagination:{page,pageSize,total:projected.length,totalAll:counts.total,totalPages},stats:{active:0,queued:0,completed:0,available:0}};
}
const theme = new URL(location.href).searchParams.get("theme");
localStorage.setItem("tosub2.console.theme",theme);

window.fetch = async (raw, options = {}) => {
  const u=new URL(raw,location.href), method=options.method || "GET";
  check(u.origin===location.origin,"external request during local removal");
  if (u.pathname === "/api/bootstrap") return json({token:"synthetic",features:{credentialInventory:true,accountDirectory:true,
    cpaUpload:true,sub2apiUpload:true,forceRelogin:true,totpReset:true}});
  if (["/api/account-directory","/api/account-directory/query","/api/account-directory/summary"].includes(u.pathname)) {
    check(method === (u.pathname.endsWith("/query") ? "POST" : "GET"),"unexpected directory mutation");
    check(new Headers(options.headers).get("x-console-token") === "synthetic","missing directory private boundary");
    return json(directoryResponse(u,options));
  }
  check(u.pathname !== "/api/jobs","unified directory started a second account list");
  if (method === "GET" && u.pathname === "/api/pool-monitor") return json(monitorFixture("cpa"));
  if (method === "GET" && u.pathname === "/api/pool-monitor/runs") return json({items:[],total:0,page:1,pageSize:15});
  if (!u.pathname.startsWith("/api/inventory/")) {check(method === "GET", "unexpected mutation"); return json({});}
  const path=u.pathname.slice("/api/inventory/".length);
  check(options.headers["X-Console-Token"] === "synthetic" && options.cache === "no-store", "missing private boundary");
  // Target status is a local read. Only an action can contact an upstream.
  if (path.startsWith("targets/") && method !== "GET") remoteCalls++;
  if (method !== "GET") mutations.push(path);
  if (method === "GET" && /^targets\/(cpa|sub2api)$/.test(path)) return json({running:false,
    policy:{revision:0,configRevision:"fixture",quotaBasis:"sum",sourceScope:"all",enabled:false,countEnabled:true,quotaEnabled:false,
      targetCount:10,thresholdPercent:30,intervalMinutes:5,roundLimit:5,totalLimit:100,cooldownMinutes:5,
      refreshEnabled:false,cleanupEnabled:false,cleanupLimit:5,advanceVersion:1,advanceEnabled:false,lifetimeMinutes:0,leadMinutes:0,
      advancePercent:50,preUploadReview:{enabled:false,count:1,intervalSeconds:10}},
    connection:{configured:false,revision:"fixture",baseUrl:""}});
  check(path !== "items","unified directory started a second inventory list");
  if (/^items\/[a-f0-9]{64}$/.test(path)) {
    const item=items.find(item=>item.id===path.split("/")[1]);
    itemReads.push(item.id);
    if (item.id === unreadableItem) return new Response(JSON.stringify({code:"inventory_unavailable"}), {status:503});
    const response=json({...item,history:[{state:item.state,at:fixedTime,code:item.removedAt ? "LOCAL_REMOVED" : "SAVED_PENDING_ACTIVATION"}]});
    // Let an old, pre-commit snapshot arrive even after the GET was aborted.
    if (item.id===heldReadId) await new Promise(release=>heldReads.push({release,signal:options.signal}));
    return response;
  }
  if (path === "removal") {
    const {ids}=JSON.parse(options.body);
    check(ids.length && ids.every(pick=>Object.keys(pick).sort().join() === "expectedState,id,revision"),"removal request leaked fields");
    if (mode==="held") {
      removalSignal=options.signal;
      await new Promise(resolve=>{releaseRemoval=resolve;});
    }
    const results=ids.map(pick=>{
      const item=items.find(item=>item.id===pick.id);
      check(item && pick.revision===item.revision && pick.expectedState===item.state,"removal lost revision or reviewed state");
      if (["replaced","lost-replaced","late-resume","wrong-state","no-state","no-revision","discard-pending"].includes(mode)) {
        // Another client deletes, reimports a new grant, then deletes it.
        // The repository returns the latest tombstone to an old request.
        if (mode === "replaced" || mode === "lost-replaced") { item.revision += 6; item.generation++; }
        else item.revision += 2;
        if (mode === "wrong-state") item.state = "available";
        if (mode === "discard-pending") item.state = "local_only";
        item.removalRequestedAt = item.removedAt = fixedTime;
        item.actions = {activate:false,download:false,remove:false,upload:false,repeatUpload:false};
        const receipt = {id:item.id,state:item.state,revision:item.revision,code:"LOCAL_REMOVED"};
        if (mode === "no-state") delete receipt.state;
        if (mode === "no-revision") delete receipt.revision;
        return receipt;
      }
      if (mode === "lost-unstarted") return {id:item.id,state:item.state,revision:item.revision,code:"INVENTORY_STORAGE_UNAVAILABLE"};
      if (mode === "partial" && item === items[5] || mode === "lost-partial" && item === items[8]) {
        item.revision++; item.state="claimed"; item.actions=active;
        return {id:item.id,state:item.state,revision:item.revision,code:"REVISION_CONFLICT"};
      }
      item.revision++; item.removalRequestedAt=fixedTime;
      const pending = mode === "pending" || (mode === "one-pending" && item === items[13]);
      if (!pending) item.removedAt=fixedTime;
      return {id:item.id,state:item.state,revision:item.revision,code:pending ? "INVENTORY_COMMIT_UNCERTAIN" : "LOCAL_REMOVED"};
    });
    if (mode.startsWith("lost")) { await new Promise(resolve=>{releaseRemoval=resolve;}); throw new Error("SYNTHETIC-SECRET-NETWORK-BODY"); }
    return json({results});
  }
  if (path === "runs") return json({items:[],total:0,page:1,pageSize:15});
  throw new Error("unexpected inventory request " + path);
};

async function run() {
  createRoot(one("#root")).render(<ConfirmationProvider><App/></ConfirmationProvider>);
  await until(()=>row(items[0]) && stock().getAttribute("aria-busy") === "false","credential directory did not load");
  await assertDirectoryType("all");
  check(location.hash === "#accounts" &&
    document.querySelectorAll(".accounts-table").length === 1 && !one(".stock-table"),"legacy inventory route did not use one typed table");
  const frame=stock().querySelector(".accounts-table-frame");
  frame.scrollLeft=frame.scrollWidth;
  const groups = [...row(items[0]).querySelectorAll(".row-primary-actions, .row-utility-actions")];
  const controls = groups.flatMap(group => [...group.querySelectorAll("button")]);
  const boxes = controls.map(node=>node.getBoundingClientRect());
  const viewport=frame.getBoundingClientRect();
  check(groups.length===2 && groups.map(group=>[...group.querySelectorAll("button")].map(node=>node.textContent.trim()).join()).join("|") ===
    "重登授权,重置 2FA,删除|上传,日志,更多" && controls.slice(0,2).every(node=>node.disabled) &&
    controls.every(node=>node.getAttribute("aria-label").includes(items[0].email)) &&
    boxes.every(box=>box.width>=40 && box.height>=28 && box.left>=viewport.left && box.right<=viewport.right+1) &&
    groups.every(group=>[...group.querySelectorAll("button")].map(node=>node.getBoundingClientRect()).every((box,index,groupBoxes)=>
      !index || box.left>=groupBoxes[index-1].right && Math.abs(box.top-groupBoxes[0].top)<1)) &&
    boxes.slice(3).every(box=>box.top>=Math.max(...boxes.slice(0,3).map(first=>first.bottom))),
    "labelled row controls overlap, overflow or are too small");
  check(row(items[0]).querySelector(".operation-type-cell").textContent.trim()==="—" &&
    document.querySelectorAll('[role="group"][aria-label="账号批量操作"]').length===1 &&
    !one('[aria-label="纯凭证批量操作"]'),"credential controls did not share the account layout and toolbar");
  check(!button("上传凭证 " + items[2].email,row(items[2])).disabled && !button("删除本地凭证 " + items[2].email,row(items[2])).disabled,
    "lost remote receipt blocked deliberate retry or local removal");
  check(button("上传凭证 " + items[3].email,row(items[3])).disabled && button("删除本地凭证 " + items[3].email,row(items[3])).disabled &&
    !button("查看日志 " + items[3].email,row(items[3])).disabled && row(items[3]).querySelector("input").disabled, "active row permits a mutation or hides details");
  await openCredentialDetails(row(items[2]));
  await until(()=>button("删除本地凭证",dialog()),"item delete action missing");
  check(!button("删除本地凭证",dialog()).disabled && button("下载原始导入材料",dialog()),"unresolved remote result prevented local management");
  hit("关闭",dialog()); await until(()=>!dialog(),"detail did not close");

  row(items[1]).querySelector("input").click();
  await until(()=>button("删除",accountBulkActions())?.disabled === false,"used item is not deletable");
  const activationMenu = await openVisibleBulkMenu();
  check(!button("上传",accountBulkActions()).disabled && button("加入自动补充库存",activationMenu).disabled && button("暂停所选凭证",activationMenu).disabled,"used credentials should permit a manual upload independently of activation");
  await closeAccountBulkMenu();
  hit("清除选择",stock());
  await openCredentialDetails(row(items[1]));
  await until(()=>button("删除本地凭证",dialog()) && !button("删除本地凭证",dialog()).disabled,"used detail cannot delete local material");
  hit("删除本地凭证",dialog());
  await until(()=>button("删除 1 条本地凭证",dialog()),"single delete confirmation missing");
  check(dialog().textContent.includes("使用历史") && dialog().textContent.includes("账号不受影响"),"scope of deletion missing");
  hit("取消",dialog()); await until(()=>!dialog(),"single cancel stuck");
  check(mutations.length===0 && !items[1].removedAt,"cancel deleted a credential");

  row(items[0]).querySelector("input").click();
  hit("下一页",stock()); await until(()=>row(items.at(-1)),"second page missing");
  row(items.at(-1)).querySelector("input").click();
  await until(()=>stock().textContent.includes("已选 2 条"),"cross-page selection lost");
  const trigger=hit("删除",accountBulkActions());
  await until(()=>button("删除 2 条本地凭证",dialog()),"batch deletion missing");
  check(dialog().querySelectorAll(".inventory-removal-items li").length===2 && dialog().textContent.includes(items[0].email),"cross-page identities missing");
  check(dialog().scrollWidth===dialog().clientWidth && document.documentElement.scrollWidth<=innerWidth+1,"removal dialog overflows");
  escape(); await until(()=>!dialog() && document.activeElement===trigger,"cancel did not restore trigger focus");
  hit("删除",accountBulkActions()); await until(()=>dialog(),"batch reopen failed");
  mode="lost"; hit("删除 2 条本地凭证",dialog());
  await until(()=>releaseRemoval,"write did not start");
  check(button("关闭删除窗口",dialog()).disabled && button("核对删除结果",dialog()).disabled,"busy deletion status incorrect");
  escape(); check(!!dialog(),"active deletion dismissed");
  releaseRemoval(); await until(()=>button("核对删除结果",dialog()) && !button("核对删除结果",dialog()).disabled,"lost result not recoverable");
  check(!button("删除 2 条本地凭证",dialog()),"unknown result permits a duplicate submission");
  hit("关闭",dialog()); await until(()=>!dialog() && button("查看删除结果",stock()),"pending removal lost");
  check(!one("#inventory-tab-runs") && !one("#inventory-tab-policies") && !one('.nav-link[title="凭证管理"]'),"inventory retained a duplicate entry");
  await openInventoryRecords("cpa"); await until(()=>one('[aria-label="CPA 巡检记录"]'),"unified history failed");
  check(!one('select[aria-label="监控模式"]') && selectedMonitorTarget()?.value === "cpa",
    "history shortcut changed the selected target or restored an obsolete mode");
  await openCredentialInventory(); await until(()=>button("查看删除结果",stock()),"pending removal lost after monitor navigation");
  if (!row(items[4])) { hit("上一页",stock()); await until(()=>row(items[4]),"could not return to first credential page"); }
  hit("查看删除结果",stock()); await until(()=>button("核对删除结果",dialog()),"pending delete reopen failed");
  unreadableItem=items.at(-1).id;
  const firstLookup=itemReads.length;
  hit("核对删除结果",dialog());
  await until(()=>dialog()?.textContent.includes("HTTP 503"), "missing individual receipt read error");
  const outcomes=dialog().querySelector('[aria-label="本地删除凭证清单"]').children;
  check(outcomes[0].textContent.includes("本地授权材料已删除") && outcomes[1].textContent.includes("HTTP 503") &&
    !button("重试本地删除（1 条）",dialog()), "one failed read discarded the confirmed deletion or permitted a new delete");
  hit("关闭",dialog());
  await until(()=>stock().textContent.includes("1 条本地删除结果待核实"),"completed deletion stayed pending after a sibling read failed");
  unreadableItem="";
  hit("查看删除结果",stock()); await until(()=>button("核对删除结果",dialog()),"remaining delete receipt missing");
  hit("核对删除结果",dialog()); await until(()=>!dialog() && !button("查看删除结果",stock()),"confirmed removal did not close after readback");
  check(itemReads.slice(firstLookup).join() === [items[0].id,items.at(-1).id,items.at(-1).id].join(),
    "verification re-read an already confirmed deletion");
  await until(()=>row(items[4]) && !row(items[4]).querySelector("input").disabled && !row(items[0]) && !row(items.at(-1)),
    "stock did not finish refreshing after deletion readback");
  check(mutations.length===1,"readback replayed deletion");

  mode="partial";
  row(items[4]).querySelector("input").click(); row(items[5]).querySelector("input").click();
  await until(()=>stock().textContent.includes("已选 2 条"),"partial selection missing");
  hit("删除",accountBulkActions()); await until(()=>dialog(),"partial dialog missing"); hit("删除 2 条本地凭证",dialog());
  await until(()=>dialog()?.textContent.includes("已删除 1 条") && dialog().textContent.includes("库存版本已变化"),"partial deletion not expressed per item");
  hit("关闭",dialog()); await until(()=>!dialog(),"partial close failed");
  check(!row(items[4]) && row(items[5]).querySelector("input").disabled,"partial deletion hid an undeleted item");

  mode="pending";
  row(items[6]).querySelector("input").click(); await until(()=>button("删除",accountBulkActions())?.disabled === false,"pending item selection missing");
  hit("删除",accountBulkActions()); await until(()=>dialog(),"pending dialog missing"); hit("删除 1 条本地凭证",dialog());
  await until(()=>button("核对删除结果",dialog()) && !button("核对删除结果",dialog()).disabled,"pending local commit missing");
  hit("核对删除结果",dialog()); await until(()=>button("完成本地清理（1 条）",dialog()),"readback cannot resume committed local deletion");
  check(mutations.length===3,"readback retried local cleanup automatically");
  mode="success"; hit("完成本地清理（1 条）",dialog());
  await until(()=>!dialog() && !row(items[6]),"explicit local cleanup did not close and remove the credential");
  const unrelated = row(items[9]).querySelector("input");
  unrelated.click();
  const rowDelete = hit("删除本地凭证 " + items[1].email,row(items[1]));
  await until(()=>button("删除 1 条本地凭证",dialog()),"direct delete confirmation unavailable");
  check(dialog().querySelectorAll(".inventory-removal-items li").length===1 &&
    dialog().querySelector(".inventory-removal-items bdi").textContent===items[1].email, "direct delete included another selection");
  escape(); await until(()=>!dialog() && document.activeElement===rowDelete,"cancelling direct delete lost row focus");
  check(unrelated.checked && mutations.length===4,"cancelling direct delete changed inventory or selection");
  hit("删除本地凭证 " + items[1].email,row(items[1]));
  await until(()=>button("删除 1 条本地凭证",dialog()),"single confirmation unavailable");
  hit("删除 1 条本地凭证",dialog()); await until(()=>!dialog() && !row(items[1]),"single successful removal did not close");
  await until(()=>document.activeElement===button("批量导入",stock()),"removed trigger lost focus without a visible fallback");
  check(unrelated.checked && !items[9].removedAt && mutations.length===5,"single deletion changed a different checked item");
  unrelated.click();
  mode="lost-partial"; releaseRemoval=null;
  row(items[7]).querySelector("input").click(); row(items[8]).querySelector("input").click();
  await until(()=>stock().textContent.includes("已选 2 条"),"lost partial selection missing");
  hit("删除",accountBulkActions()); await until(()=>dialog(),"lost partial dialog missing"); hit("删除 2 条本地凭证",dialog());
  await until(()=>releaseRemoval,"lost partial did not start"); releaseRemoval();
  await until(()=>button("核对删除结果",dialog()) && !button("核对删除结果",dialog()).disabled,"lost partial cannot verify");
  hit("核对删除结果",dialog());
  await until(()=>dialog()?.textContent.includes("其余所选版本已变化") && !button("核对删除结果",dialog()),"version conflict after lost response locked deletion forever");
  hit("关闭",dialog()); await until(()=>!dialog(),"lost partial cannot close");
  check(!button("查看删除结果",stock()),"settled partial stayed pending");
  row(items[9]).querySelector("input").click();
  await until(()=>button("删除",accountBulkActions()) && !button("删除",accountBulkActions()).disabled,"settled conflict prevented unrelated deletion");
  hit("清除选择",stock());
  mode="lost-unstarted"; releaseRemoval=null;
  row(items[10]).querySelector("input").click(); await until(()=>button("删除",accountBulkActions())?.disabled === false,"unstarted selection missing");
  hit("删除",accountBulkActions()); await until(()=>dialog(),"unstarted dialog missing"); hit("删除 1 条本地凭证",dialog());
  await until(()=>releaseRemoval,"unstarted request missing"); releaseRemoval();
  await until(()=>button("核对删除结果",dialog()) && !button("核对删除结果",dialog()).disabled,"unstarted cannot read");
  hit("核对删除结果",dialog()); await until(()=>dialog()?.textContent.includes("原请求仍可能迟到"),"same revision silently treated as a failed delete");
  hit("关闭",dialog()); await until(()=>!dialog() && button("查看删除结果",stock()),"unstarted recovery lost");
  row(items[11]).querySelector("input").click(); await until(()=>button("删除",accountBulkActions())?.disabled === false,"unknown delete globally locks unrelated items");
  hit("清除选择",stock()); row(items[10]).querySelector("input").click();
  await until(()=>row(items[10]).querySelector("input").checked && stock().textContent.includes("已选 1 条"),"pending selection missing");
  check(button("删除",accountBulkActions()).disabled && button("上传",accountBulkActions()).disabled,"unknown item permits duplicate deletion or upload");
  check(button("删除本地凭证 " + items[10].email,row(items[10])).disabled && button("上传凭证 " + items[10].email,row(items[10])).disabled &&
    !button("删除本地凭证 " + items[11].email,row(items[11])).disabled, "pending removal did not isolate its own row actions");
  hit("清除选择",stock());
  hit("查看删除结果",stock()); await until(()=>button("核对删除结果",dialog()),"unstarted removal receipt missing");
  hit("核对删除结果",dialog()); await until(()=>button("重试本地删除（1 条）",dialog()),"no retry for an unchanged local item");
  mode="success"; hit("重试本地删除（1 条）",dialog());
  await until(()=>!dialog() && !row(items[10]),"retried removal did not close and remove the credential");
  check(mutations.length===8 && mutations.every(path=>path==="removal") && remoteCalls===0,"local deletion performed remote work");
  mode="one-pending";
  row(items[12]).querySelector("input").click(); row(items[13]).querySelector("input").click();
  hit("删除",accountBulkActions()); await until(()=>dialog(),"mixed receipt confirmation missing");
  hit("删除 2 条本地凭证",dialog());
  await until(()=>dialog()?.textContent.includes("已确认删除 1 条"),"confirmed deletion missing from the mixed receipt");
  const results = () => dialog().querySelector('[aria-label="本地删除凭证清单"]').children;
  check(results()[0].textContent.includes("本地授权材料已删除"), "mixed receipt hid the confirmed outcome");
  hit("关闭",dialog()); await until(()=>!dialog(),"mixed receipt did not close");
  await until(()=>stock().textContent.includes("1 条本地删除结果待核实"),"unresolved count includes a completed deletion");
  // The same material can be imported again using a new batch and revision.
  delete items[12].removalRequestedAt; delete items[12].removedAt; items[12].revision+=2;
  items[13].removedAt=fixedTime; items[13].revision++;
  hit("查看删除结果",stock()); await until(()=>button("核对删除结果",dialog()),"mixed receipt could not reopen");
  const readsBefore=itemReads.length;
  hit("核对删除结果",dialog()); await until(()=>!dialog() && !button("查看删除结果",stock()),"completed mixed receipt did not close");
  check(itemReads.slice(readsBefore).join()===items[13].id, "checking an unresolved deletion re-read the confirmed outcome");
  await until(()=>row(items[12]) && !row(items[13]), "reimported material was not retained");
  check(mutations.length===9 && mutations.every(path=>path==="removal") && remoteCalls===0, "settling the mixed result issued a write");
  for (const [index, scenario] of [[14,"replaced"],[15,"lost-replaced"],[16,"pending"],[17,"wrong-state"],
    [18,"no-state"],[19,"no-revision"],[20,"discard-pending"]]) {
    mode=scenario; releaseRemoval=null;
    const item=items[index];
    await until(()=>button("删除本地凭证 "+item.email,row(item))?.disabled===false,"replacement fixture unavailable");
    hit("删除本地凭证 "+item.email,row(item)); await until(()=>dialog(),"replacement confirmation missing");
    hit("删除 1 条本地凭证",dialog());
    if (mode==="no-state" || mode==="no-revision" || mode==="discard-pending") {
      if (mode!=="discard-pending") {
        await until(()=>!dialog() || button("核对删除结果",dialog())?.disabled===false,"missing recovery for incomplete receipt");
        check(dialog(),"incomplete receipt confirmed a deletion: "+mode);
        hit("核对删除结果",dialog());
      }
      await until(()=>!dialog() && !row(item),"confirmed local removal did not settle: "+mode);
      continue;
    }
    if (mode==="pending") {
      await until(()=>button("核对删除结果",dialog())?.disabled===false,"missing intent receipt"); hit("核对删除结果",dialog());
      await until(()=>button("完成本地清理（1 条）",dialog())?.disabled===false,"intent not resumable");
      mode="late-resume"; hit("完成本地清理（1 条）",dialog());
    } else if (mode==="lost-replaced") {
      await until(()=>releaseRemoval,"delayed request never started"); releaseRemoval();
      await until(()=>button("核对删除结果",dialog())?.disabled===false,"delayed request had no verification");
      hit("核对删除结果",dialog());
    }
    const reason = mode==="wrong-state" ? "当前库存状态不允许此操作" : "库存版本已变化";
    await until(()=>!dialog() || dialog().textContent.includes(reason),"missing removal result: "+mode);
    check(dialog() && !button("核对删除结果",dialog()) && !button("完成本地清理（1 条）",dialog()),"later removal reported against old pick: "+mode);
    hit("关闭",dialog()); await until(()=>!dialog(),"late removal conflict did not close");
  }
  check(mutations.length===17 && remoteCalls===0,"a later removal caused another request");

  // Stopping a wait must leave the one confirmed submission recoverable.
  const slow=items[21], writesBefore=mutations.length, readsBeforeStop=itemReads.length;
  const pendingSlow=()=>JSON.parse(sessionStorage.getItem("tosub2.inventory.pending-removals"))?.find(
    entry=>entry.items.some(item=>item.id===slow.id));
  mode="held"; releaseRemoval=null;
  await until(()=>button("删除本地凭证 "+slow.email,row(slow))?.disabled===false,"slow removal fixture unavailable");
  hit("删除本地凭证 "+slow.email,row(slow));
  await until(()=>button("删除 1 条本地凭证",dialog()),"slow deletion skipped confirmation");
  check(mutations.length===writesBefore && !button("结束等待",dialog()),"opening the dialog submitted a removal");
  hit("删除 1 条本地凭证",dialog());
  await until(()=>releaseRemoval && button("结束等待",dialog()),"slow deletion offered no way to stop waiting");
  const expected=pendingSlow();
  check(expected?.id && expected.items[0].revision===slow.revision && button("关闭删除窗口",dialog()).disabled &&
    button("核对删除结果",dialog()).disabled && button("筛选账号",stock()).disabled,"in-flight deletion lost its selection or lock");
  one('.nav-link[title="号池监控"]').click();
  await delay();
  check(location.hash === "#accounts" && stock() && dialog(),"in-flight deletion allowed navigation");
  escape(); check(!!dialog(),"Escape dismissed a pending deletion");
  const waiting=()=>button("结束等待",dialog()) && button("筛选账号",stock()).disabled &&
    button("核对删除结果",dialog())?.disabled && pendingSlow()?.id===expected.id;
  const stopped=()=>button("核对删除结果",dialog())?.disabled===false && !button("筛选账号",stock()).disabled &&
    dialog()?.querySelector('[role="alert"]')?.textContent.includes("结果待核实");
  hit("结束等待",dialog());
  await until(stopped,"ending a removal wait did not restore navigation and readback");
  check(dialog().textContent.includes("可能仍在处理") && !button("删除 1 条本地凭证",dialog()) &&
    !button("重试本地删除（1 条）",dialog()) && !removalSignal?.aborted && pendingSlow()?.id===expected.id &&
    mutations.length===writesBefore+1 && itemReads.length===readsBeforeStop,"stopping cancelled, settled or replayed the write");
  hit("核对删除结果",dialog());
  await until(()=>button("重试本地删除（1 条）",dialog()) && dialog().textContent.includes("原请求仍可能迟到"),
    "readback before the original write committed was misreported");
  heldReadId=slow.id;
  hit("核对删除结果",dialog());
  const first=await until(()=>heldReads[0] && waiting() && heldReads[0],"slow verification did not lock the dialogue");
  releaseRemoval(); await delay();
  check(slow.removedAt && waiting() && !first.signal?.aborted,"a late write response superseded an active readback");
  hit("结束等待",dialog());
  await until(stopped,"a stalled verification could not be stopped");
  check(first.signal?.aborted && pendingSlow()?.id===expected.id && !button("重试本地删除（1 条）",dialog()) &&
    !button("完成本地清理（1 条）",dialog()),"stopping a GET left stale permissions or lost the pending removal");
  hit("关闭",dialog()); await until(()=>!dialog() && button("查看删除结果",stock()),"stopped removal could not reopen");
  hit("查看删除结果",stock()); await until(()=>button("核对删除结果",dialog())?.disabled===false,"reopened removal has no verification");
  check(dialog().textContent.includes(slow.email) && !button("删除 1 条本地凭证",dialog()),"reopening changed the pending selection");
  hit("核对删除结果",dialog());
  const second=await until(()=>heldReads[1] && waiting() && heldReads[1],"reopened readback did not start");
  first.release(); await delay();
  check(waiting() && !second.signal?.aborted && !button("重试本地删除（1 条）",dialog()),
    "a late cancelled GET unlocked or replaced a newer verification");
  heldReadId=""; second.release();
  await until(()=>!dialog() && !pendingSlow() && !button("查看删除结果",stock()) && !row(slow),
    "the original removal did not settle from the current readback");
  check(mutations.length===writesBefore+1 && mutations.at(-1)==="removal" && !remoteCalls &&
    itemReads.slice(readsBeforeStop).join()===[slow.id,slow.id,slow.id].join(),"stopping or reopening repeated work or read an unrelated item");
  check(!document.body.textContent.includes("SYNTHETIC-SECRET") && !JSON.stringify({...localStorage,...sessionStorage}).includes("SYNTHETIC-SECRET"),"error body leaked");
  check(document.documentElement.scrollWidth<=innerWidth+1,"inventory overflows");
}
run().then(()=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:true})}),error=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:String(error.message).slice(0,120)})}));
