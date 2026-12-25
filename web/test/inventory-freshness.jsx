// All inventory requests stay in this fixture. Only the final test result leaves the document.
import React from "react";
import { createRoot } from "react-dom/client";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import { InventoryPage } from "./inventory-components.jsx";
import { monitorTransport, targetChoice, targetSelect } from "./monitor-fixture.js";
import "../src/styles.css";

const capture = window.fetch.bind(window, "/capture");
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers:{"Content-Type":"application/json"}});
const check = (value, message) => { if (!value) throw new Error(message); };
const byLabel = label => document.querySelector('[aria-label="' + label + '"]');
const button = (label, parent = document) => [...parent.querySelectorAll("button")].find(el =>
  el.getAttribute("aria-label") === label || el.textContent.trim() === label);
const delay = () => new Promise(resolve => setTimeout(resolve, 20));
async function until(predicate, message) {
  for (let i=0; i<200; i++) {
    if (predicate()) return;
    await delay();
  }
  throw new Error(message);
}
function change(node, value) {
  const select = node instanceof HTMLSelectElement;
  Object.getOwnPropertyDescriptor(select ? HTMLSelectElement.prototype : HTMLInputElement.prototype, "value").set.call(node, value);
  node.dispatchEvent(new Event(select ? "change" : "input", {bubbles:true}));
}
const stamp = "2026-12-17T12:34:56Z";
const largeID = "9007199254740993";
const item = {id:"a".repeat(64),state:"available",email:"stock@example.invalid",revision:1,source:"cpa",actions:{remove:true,download:true,upload:true}};
const policy = {revision:3,quotaBasis:"sum",countEnabled:true,targetCount:2,thresholdPercent:50,intervalMinutes:5,
  roundLimit:5,totalLimit:20000,cooldownMinutes:5,cleanupLimit:10};
const connection = {revision:"sub-5",configured:true,baseUrl:"https://sub.synthetic.invalid",sub2apiUpload:{groupIds:[2]}};
const monitor = monitorTransport({target:"sub2api",policies:{sub2api:policy,cpa:policy},connection:name =>
  name === "sub2api" ? connection : {...connection,revision:"cpa-2"}});
const records = Array.from({length:9999}, (_,i) => ({remoteId:String(i+1),account:{name:"group-"+i},inScope:true}));
records.push({remoteId:largeID,account:{name:"Last-Account",groupIds:[2],status:"active",schedulable:true},binding:"synthetic-binding-a",inScope:true},
  {remoteId:"2",inScope:false},{remoteId:"50000",inScope:false},{remoteId:"50001"},
  {remoteId:"03",inScope:true},{remoteId:"9223372036854775808",inScope:true});
const current = {at:stamp,complete:true,reason:"satisfied",countBasis:"eligible_oauth_records",observedRecords:10000,eligibleRecords:10000,countComplete:true,records};
let observation = current, failed = false, mismatch = true, autoError = false, hidden = false;
let holdAuto = false, holdStatus = false, releaseAuto, releaseStatus;
let releaseDetail, detailReads = 0, recoveries = 0, staleDetail = 0, previousRecovery = false;
let hideRow = false, invalidState = false, holdRecovery = false, releaseRecovery;
const writes = [], unexpected = [];
const downloads = [], saves = [];
let holdDownloadDetail = false, parallelDetail;
const privateMarker = "SYNTHETIC-DOWNLOAD-PRIVATE";
const nativeClick = HTMLAnchorElement.prototype.click;
HTMLAnchorElement.prototype.click = function() {
  if (!this.download && !this.href.startsWith("blob:")) return nativeClick.call(this);
  saves.push({filename:this.download, local:this.href.startsWith("blob:")});
};
let reads = 0;
Object.defineProperty(document,"hidden",{get:() => hidden});
function visibility(value) {
  hidden = value;
  document.dispatchEvent(new Event("visibilitychange"));
}
window.fetch = async (url, options = {}) => {
  const path = new URL(url, location.href).pathname;
  const method = options.method || "GET";
  if (method === "GET") {
    if (path === "/api/inventory/items/" + item.id + "/download") {
      // Ignore abort deliberately so a late fetch can still reach the action.
      return new Promise((reply,fail) => downloads.push({reply,fail,signal:options.signal,
        query:new URL(url,location.href).searchParams, cache:options.cache}));
    }
    if (path === "/api/inventory/items" && hideRow) return json({items:[],counts:{},page:1,pageSize:25,total:0});
    if (path === "/api/inventory/items") return json({items:[item],counts:{[item.state]:1},page:1,pageSize:25,total:1});
    if (path === "/api/inventory/items/" + item.id) {
      detailReads++;
      if (holdDownloadDetail) {
        holdDownloadDetail = false;
        return new Promise(reply => { parallelDetail = {reply,signal:options.signal}; });
      }
      if (recoveries && !releaseDetail) {
        await new Promise(resolve => { releaseDetail = resolve; });
        return json({},503);
      }
      if (previousRecovery) return json({...item,state:"refresh_save_pending",revision:2,actions:{recover:true}});
      if (staleDetail) return json({...item,revision:staleDetail});
      if (invalidState) return json({...item,state:["paused"]});
      return json(mismatch ? {...item,id:"b".repeat(64),email:"unexpected@example.invalid"} : item);
    }
    if (path === "/api/pool-monitor") {
      if (holdAuto) await new Promise(resolve => { releaseAuto = resolve; });
      return autoError ? json({},503) : json(monitor.read());
    }
    if (path === "/api/inventory/targets/sub2api") {
      reads++;
      if (holdStatus) await new Promise(resolve => { releaseStatus = resolve; });
      return failed ? json({},503) : json({policy,connection,observation});
    }
    if (path === "/api/inventory/targets/cpa") return json({policy,connection:{...connection,revision:"cpa-2",baseUrl:"https://cpa.synthetic.invalid"}});
  } else {
    if (method === "POST" && path === "/api/inventory/items/" + item.id + "/recover") {
      recoveries++;
      check(JSON.parse(options.body).revision===item.revision,"recovery lost its item version");
      if (holdRecovery) {
        const outdated = json({...item,state:"available",revision:item.revision+1});
        await new Promise(resolve => { releaseRecovery = resolve; });
        return outdated;
      }
      Object.assign(item,{state:"paused",revision:3,actions:{remove:true}});
      throw new Error("interrupted recovery response");
    }
    writes.push({path,method,body:JSON.parse(options.body)});
    if (method === "POST" && path === "/api/inventory/targets/sub2api/delete-account") {
      const {body}=writes.at(-1);
      return json({...body,action:"delete-account",target:"sub2api",at:stamp,finishedAt:stamp,code:"delete_confirmed",cleaned:1,
        selectedAt:body.observedAt,cleanupDispatched:1,pending:0,cleanupResults:[{operationId:body.operationId,
          remoteId:body.remoteId,observedAt:body.observedAt,code:"delete_confirmed",outcome:"deleted"}]});
    }
  }
  unexpected.push(method + " " + path);
  return json({},404);
};

const picker = () => byLabel("要删除的远端账号");
const search = () => byLabel("搜索远端账号");
const cleanup = () => byLabel("远端清理");
const observationCard = () => byLabel("远端观察");
const remove = () => button("删除所选账号");
const dialog = () => document.querySelector('[role="dialog"]');
async function checkDownloadWait() {
  const source = () => button("下载原始导入材料",dialog());
  const stop = () => button("结束等待",dialog());
  const feedback = () => dialog().querySelector(".stock-detail-footer .inventory-notice");
  const file = name => new Response(JSON.stringify({fixture:privateMarker}),{headers:{
    "Content-Type":"application/json","Cache-Control":"no-store","Content-Disposition":'attachment; filename="'+name+'"'}});
  const noLeak = () => !document.getElementById("root").innerHTML.includes(privateMarker) &&
    !JSON.stringify({...localStorage,...sessionStorage}).includes(privateMarker);
  holdDownloadDetail = true;
  button("读取本地状态",dialog()).click();
  await until(() => parallelDetail, "concurrent detail refresh did not start");
  source().click();
  await until(() => downloads[0] && stop(), "stalled download did not offer to end the wait");
  const first = downloads[0];
  check(first.query.get("version")==="source" && !first.query.has("format") && first.cache==="no-store" &&
    feedback()?.textContent.includes("正在读取下载文件") && source().disabled && button("关闭凭证详情",dialog()).disabled &&
    button("运行记录").disabled, "the pending download lost its request scope or lock");
  stop().click();
  await until(() => !stop() && !source().disabled && !button("关闭凭证详情",dialog()).disabled &&
    !button("运行记录").disabled && feedback()?.textContent.includes("已停止读取下载文件"), "ending a download wait did not release the dialog");
  check(first.signal?.aborted && parallelDetail.signal && !parallelDetail.signal.aborted && !saves.length &&
    !button("核对本地恢复结果",dialog()) && downloads.length===1, "stopping a download interrupted a detail read or created a recovery");
  parallelDetail.reply(json({...item,generation:7}));
  await until(() => dialog().textContent.includes("第 7 代"), "the concurrent detail refresh was lost");

  source().click();
  await until(() => downloads[1] && stop(), "a new download could not start after stopping");
  first.reply(file("late.json"));
  await delay();
  check(!saves.length && stop() && source().disabled && !downloads[1].signal?.aborted &&
    feedback()?.textContent.includes("正在读取下载文件") && dialog().textContent.includes("第 7 代"),
    "a late download saved a file, unlocked a newer request or replaced refreshed details");
  downloads[1].reply(json({message:privateMarker,error:{code:privateMarker,message:privateMarker}},503));
  await until(() => feedback()?.getAttribute("role")==="alert" && feedback().textContent.includes("HTTP 503"),
    "a refused download did not explain the failure");
  check(noLeak() && !saves.length && !source().disabled, "a download error exposed the response body or saved a file");
  source().click();
  await until(() => downloads[2] && stop(), "a failed download blocked a later attempt");
  downloads[2].fail(new Error(privateMarker));
  await until(() => feedback()?.getAttribute("role")==="alert" && feedback().textContent.includes("连接中断"),
    "an interrupted download was not reported");
  check(noLeak() && !saves.length, "a download exposed the transport error or saved a failed response");

  // Positive control for the intercepted browser save, using the format chooser.
  button("下载本地当前授权",dialog()).click();
  await until(() => button("下载 CPA 凭证"), "current download skipped format confirmation");
  check(downloads.length===3, "the format chooser downloaded without confirmation");
  button("下载 CPA 凭证").click();
  await until(() => downloads[3] && stop(), "confirmed download did not start");
  downloads[3].reply(file("current.json"));
  await until(() => !stop() && feedback()?.textContent.includes("已交给浏览器下载"), "confirmed download never completed");
  check(saves.length===1 && saves[0].local && saves[0].filename==="current.json" && noLeak() &&
    downloads.length===4 && downloads[3].query.get("version")==="current" && downloads[3].query.get("format")==="cpa" &&
    !writes.length && !recoveries && dialog().textContent.includes("第 7 代"), "stopping a download changed the requested file or caused extra work");
}
const ready = () => picker() && !picker().disabled && !button("执行补充").disabled;
async function reload(next) {
  observation = next;
  const before = reads;
  button("读取本地状态").click();
  await until(() => reads > before && !button("读取本地状态").disabled, "policy did not finish reloading");
}
async function selectLast() {
  change(search(), "#" + largeID);
  await until(() => picker().options.length === 2 && picker().options[1].value === largeID, "exact ID lost precision");
  change(picker(), largeID);
  await until(() => !remove().disabled, "selected account unavailable");
  remove().click();
  await until(() => dialog(), "confirmation was bypassed");
  check([largeID,"Last-Account",connection.baseUrl,"所有号池"].every(text => dialog().textContent.includes(text)), "confirmation omitted scope or identity");
}
// A background status poll keeps the selection usable while it reads.
// Wait for a different row on that response to render before confirming.
let observedRevision = 0;
async function pollSelected(change) {
  const next = observation.records.slice();
  const marker = "poll-" + ++observedRevision;
  next[0] = {...next[0],account:{name:marker}};
  next[9999] = change(next[9999]);
  observation = {...observation,records:next};
  window.dispatchEvent(new Event("online"));
  await until(() => observationCard().textContent.includes(marker), "new account snapshot was not displayed");
}
async function rejectChangedSelection(label,change) {
  await selectLast();
  await pollSelected(change);
  button("确认删除",dialog()).click();
  await until(() => !dialog(), "old prompt remained open after "+label);
  check(!writes.length && !picker().value && remove().disabled && cleanup().textContent.includes("未提交删除"),
    "same ID and time retained confirmation after "+label);
}

async function run() {
  document.documentElement.dataset.theme = new URL(location.href).searchParams.get("theme");
  const render = () => {
    const root = createRoot(document.getElementById("root"));
    root.render(<ConfirmationProvider><InventoryPage token="synthetic" available target="sub2api"
      onConfigure={()=>{}}/></ConfirmationProvider>);
    return root;
  };
  const root = render();
  await until(() => button("查看凭证详情 " + item.email), "missing item");
  button("查看凭证详情 " + item.email).click();
  await until(() => dialog()?.textContent.includes("返回的库存编号不符"), "mismatched detail accepted");
  check(!dialog().textContent.includes("unexpected@") && !button("删除本地凭证",dialog()) && !button("下载原始导入材料",dialog()), "wrong item actions were exposed");
  mismatch = false;
  button("读取本地状态",dialog()).click();
  await until(() => dialog().textContent.includes(item.email) && button("删除本地凭证",dialog()), "corrected detail not restored");
  await checkDownloadWait();
  Object.assign(item,{state:"refresh_save_pending",revision:2,actions:{recover:true}});
  button("读取本地状态",dialog()).click();
  await until(() => button("恢复本地记录",dialog()),"local recovery unavailable");
  button("恢复本地记录",dialog()).click();
  const verify = () => button("核对本地恢复结果",dialog());
  await until(() => releaseDetail && verify(),"unconfirmed recovery did not recheck detail");
  const waitingReads = detailReads;
  check(verify().disabled && button("读取本地状态",dialog()).getAttribute("aria-disabled")==="true",
    "unfinished detail read offered duplicate verification");
  verify().click();
  await delay();
  check(detailReads===waitingReads && recoveries===1,"repeated detail verification or recovery");
  releaseDetail();
  await until(() => verify() && !verify().disabled,"explicit verification did not become available");
  check(dialog().textContent.includes("当前显示上次读取的详情") && dialog().textContent.includes("HTTP 503"),
    "stale recovery badge looked current");
  // Closing a dialog cannot make an unresolved write safe to repeat.
  previousRecovery = true;
  button("关闭凭证详情",dialog()).click();
  await until(() => !dialog(), "detail did not close after failed recovery");
  button("查看凭证详情 " + item.email).click();
  await until(() => dialog() && button("恢复本地记录",dialog()), "reopened recovery state missing");
  check(verify() && button("恢复本地记录",dialog()).disabled && recoveries===1,
    "reopening the dialog lost recovery verification");
  button("恢复本地记录",dialog()).click();
  await delay();
  check(recoveries===1, "reopening the dialog allowed another recovery");
  previousRecovery = false;
  // A later local status read succeeds before the explicit confirmation.
  button("读取本地状态",dialog()).click();
  await until(() => dialog().querySelector(".stock-detail-state")?.textContent.includes("已暂停") &&
    !verify().disabled && !dialog().textContent.includes("HTTP 503"),"automatic verification did not refresh the detail");
  const pendingKey = "tosub2.inventory.pending-recoveries";
  const saved = sessionStorage.getItem(pendingKey);
  check(saved===JSON.stringify({[item.id]:3}) && !saved.includes(item.email),
    "recovery stored more than the ID and latest revision or kept a stale revision");
  staleDetail = 2;
  // Recovery can move the row out of the current page or filter.
  hideRow = true;
  root.unmount();
  render();
  await until(() => button("查看恢复记录") && document.querySelector(".stock-empty h3"), "pending recovery unavailable outside the list");
  check(!button("查看凭证详情 " + item.email), "pending recovery unexpectedly restored an absent row");
  button("查看恢复记录").click();
  await until(() => dialog() && verify() && !verify().disabled && dialog().textContent.includes("版本或状态待核实"),
    "remount lost the revision required to verify recovery");
  verify().click();
  await until(() => verify() && !verify().disabled && dialog().textContent.includes("版本或状态待核实"),
    "old item version confirmed a recovery");
  check(!dialog().querySelector(".stock-detail-state") && !button("删除本地凭证",dialog()),
    "stale verification exposed item actions");
  check(dialog().textContent.includes("恢复了旧备份"),"older version did not explain how to recheck a restored instance");
  staleDetail = 0; invalidState = true;
  verify().click();
  await until(() => verify() && !verify().disabled && dialog().textContent.includes("版本或状态待核实") &&
    !dialog().textContent.includes("恢复了旧备份"),"invalid state confirmed a recovery");
  check(sessionStorage.getItem(pendingKey)===saved,"an invalid response cleared the recovery");
  invalidState = false; hideRow = false;
  const beforeCheck = detailReads;
  verify().click();
  await until(() => !verify() && dialog().textContent.includes("已核对本地状态 · 已暂停"),"fresh local result not shown");
  await delay();
  check(detailReads===beforeCheck+1 && dialog().querySelector(".stock-detail-state").textContent.includes("已暂停") &&
    !dialog().textContent.includes("HTTP 503") && recoveries===1,"verification re-read detail, replayed a write or left the old state");
  check(!sessionStorage.getItem(pendingKey) && !button("删除本地凭证",dialog()).disabled,
    "verified recovery did not release the pending state");
  // Ending a stalled wait releases the dialog, never restarts the write,
  // and does not let the old response overwrite a later verified reading.
  Object.assign(item,{state:"refresh_save_pending",revision:4,actions:{recover:true}});
  holdRecovery = true;
  button("读取本地状态",dialog()).click();
  await until(() => button("恢复本地记录",dialog()),"second recovery unavailable");
  button("恢复本地记录",dialog()).click();
  await until(() => releaseRecovery && button("结束等待",dialog()), "network stall did not offer an end to the wait");
  check(verify().disabled && dialog().textContent.includes("正在等待本地恢复结果") &&
    sessionStorage.getItem(pendingKey)===JSON.stringify({[item.id]:4}), "held recovery lost its confirmation state");
  button("结束等待",dialog()).click();
  await until(() => verify() && !verify().disabled && !button("关闭凭证详情",dialog()).disabled &&
    dialog().textContent.includes("服务可能仍在处理"), "stalled recovery trapped the dialog or claimed cancellation");
  verify().click();
  await until(() => button("结束恢复核对",dialog()) && dialog().textContent.includes("原恢复请求可能仍在处理"),"same revision released recovery before commit");
  check(verify() && button("恢复本地记录",dialog()).disabled && recoveries===2 && sessionStorage.getItem(pendingKey)===JSON.stringify({[item.id]:4}),
    "same revision enabled another recovery");
  // Auto-refresh to another recoverable revision cannot transfer the
  // previous decision. An explicit read sees the same state either way.
  item.revision = 5;
  button("读取本地状态",dialog()).click();
  await until(() => !verify()?.disabled && sessionStorage.getItem(pendingKey)===JSON.stringify({[item.id]:5}),
    "newer local state was not retained");
  check(!button("结束恢复核对",dialog()) && !dialog().textContent.includes("原恢复请求可能仍在处理"),
    "old recovery decision reappeared on a newer revision");
  verify().click();
  await until(() => button("结束恢复核对",dialog()) && !verify()?.disabled,"newer recoverable state could not be checked");
  item.revision = 6;
  verify().click();
  await until(() => button("结束恢复核对",dialog()) && sessionStorage.getItem(pendingKey)===JSON.stringify({[item.id]:6}) &&
    !verify()?.disabled,"read ordering changed an unresolved recovery");
  Object.assign(item,{state:"paused",revision:7,actions:{remove:true}});
  button("读取本地状态",dialog()).click();
  await until(() => dialog().querySelector(".stock-detail-state")?.textContent.includes("已暂停") && verify() && !verify().disabled,
    "a local refresh settled the pending operation without confirmation");
  check(!button("结束恢复核对",dialog()) && !dialog().textContent.includes("原恢复请求可能仍在处理"),
    "an obsolete recovery warning survived a newer non-recoverable state");
  verify().click();
  await until(() => !verify() && dialog().textContent.includes("已核对本地状态 · 已暂停"), "stopped wait did not support verification");
  releaseRecovery();
  await delay();
  check(dialog().textContent.includes("已核对本地状态 · 已暂停") && !sessionStorage.getItem(pendingKey) && recoveries===2,
    "late reply changed verified state or caused multiple requests");
  button("关闭凭证详情",dialog()).click();
  await until(() => !dialog(), "detail remained open");
  button("策略设置").click();
  await until(ready, "Sub2API controls unavailable");
  check(!cleanup().open && picker().options.length === 101, "collapsed cleanup rendered unbounded options");
  cleanup().querySelector("summary").click();
  const initialReads = reads;
  check(cleanup().textContent.includes("共 10000 条") && document.documentElement.scrollWidth <= innerWidth+1, "picker included ineligible IDs or overflowed");
  change(picker(),"2");
  await until(() => cleanup().textContent.includes("远端编号重复"), "duplicate across scope boundary was trusted");
  check(remove().disabled, "duplicate ID could be submitted");
  change(picker(),"1");
  await until(() => !remove().disabled, "first page selection unavailable");
  button("下一页",cleanup()).click();
  await until(() => picker().options[1].value === "101" && !picker().value && remove().disabled, "page change retained hidden selection");
  change(search(),"last-acCOUNT");
  await until(() => picker().options.length === 2 && picker().options[1].value === largeID, "name search missed last page");
  change(picker(),largeID);
  change(search(),"#50000");
  await until(() => picker().disabled && !picker().value && remove().disabled && cleanup().textContent.includes("未找到匹配账号"), "out-of-scope result or stale selection");
  check(reads === initialReads && writes.length === 0, "selection caused an external read or write");

  await rejectChangedSelection("account settings", row => ({...row,account:{...row.account,groupIds:[2,7]}}));
  await rejectChangedSelection("binding", row => ({...row,binding:"synthetic-binding-b"}));
  await selectLast();
  visibility(true);
  await until(() => picker().disabled && button("执行补充").disabled, "hidden page kept mutation controls");
  holdAuto = holdStatus = true;
  visibility(false);
  await until(() => releaseAuto && releaseStatus, "resume did not recheck both local reads");
  check(!observationCard().textContent.includes("达标") && observationCard().textContent.includes("等待核对本地状态"), "old reading appeared current");
  holdStatus = false;
  releaseStatus();
  await until(() => !button("读取本地状态").disabled, "status recheck did not finish");
  check(picker().disabled && button("执行补充").disabled, "old automatic target was trusted before recheck");
  holdAuto = false;
  releaseAuto();
  await until(ready, "fresh controls not restored");
  button("确认删除",dialog()).click();
  await until(() => !dialog(), "old prompt remained open");
  check(!picker().value && writes.length === 0 && cleanup().textContent.includes("未提交删除"), "suspended confirmation sent a deletion or hid cancellation");

  await selectLast();
  const newer = {...current,at:"2026-12-17T12:35:00Z"};
  await reload(newer);
  button("确认删除",dialog()).click();
  await until(() => !dialog(), "cross-observation prompt remained open");
  check(!picker().value && !search().value && !writes.length, "stale prompt bound to another observation");
  await reload({...newer,reason:"observation_stale"});
  check(picker().disabled && !observationCard().textContent.includes("达标") && observationCard().textContent.includes("观察已过期"), "expired observation still actionable");
  await reload({...newer,complete:false});
  check(picker().disabled && !observationCard().textContent.includes("达标") && observationCard().textContent.includes("统计范围未完整读取"), "incomplete observation appeared satisfied");
  await reload({...newer,countComplete:false});
  check(!observationCard().textContent.includes("达标") && observationCard().textContent.includes("数量尚未核实"), "unknown count appeared satisfied");
  await reload(newer);
  failed = true;
  await reload(newer);
  await until(() => document.querySelector(".policy-connection-status")?.textContent === "读取失败", "read failure retained configured indicator");
  check(document.body.textContent.includes("上次读取") && !document.body.textContent.includes("正在更新本地状态"),
    "idle failure incorrectly reported an active refresh");
  check(picker().disabled && !observationCard().textContent.includes("达标"), "failed poll retained current actions");
  failed = false;
  await reload(newer);
  await until(ready,"failed status could not be rechecked");
  await selectLast();
  await pollSelected(row => ({...row,account:{...row.account}}));
  check(picker().value === largeID && !remove().disabled, "unrelated row invalidated an unchanged selection");
  button("确认删除",dialog()).click();
  await until(() => cleanup().textContent.includes("所选远端账号已删除") && ready(), "confirmed receipt missing");
  const {body} = writes[0];
  check(writes.length === 1 && body.remoteId === largeID && body.observedAt === newer.at &&
    body.configRevision === connection.revision && body.policyRevision === policy.revision && body.operationId, "deletion did not bind one exact selection");

  visibility(true);
  await until(() => picker().disabled, "repeat suspension did not invalidate selection");
  autoError = true;
  visibility(false);
  await until(() => document.body.textContent.includes("监控配置读取失败") && button("执行补充").disabled && picker().disabled,
    "failed monitor refresh retained write authority");
  autoError = false;
  button("读取状态").click();
  await until(ready,"fresh policy did not restore manual controls");
  targetChoice("CPA");
  await until(() => targetSelect()?.value === "cpa" && button("执行补充") && !button("执行补充").disabled, "explicit CPA management blocked");
  check(!picker() && writes.length === 1 && !unexpected.length, "unexpected operation after switching target");
  check(downloads.length===4 && saves.length===1, "a late response triggered a download after leaving the item");
}
run().then(() => capture({method:"POST",body:JSON.stringify({ok:true})}),
  error => capture({method:"POST",body:JSON.stringify({ok:false,error:error.message})}));
