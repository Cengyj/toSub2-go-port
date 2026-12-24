// Isolated policy acceptance: synthetic transport; no remote service is contacted.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { maintenanceStage, outcome } from "../src/lib/inventoryRunPresentation.js";
import { ConfirmationProvider } from "../src/components/ui.jsx";
const secret="SYNTHETIC-PRIVATE-MATERIAL";
const fixedTime="2026-11-24T01:00:00Z";
const originalFetch=window.fetch.bind(window);
const json=value=>new Response(JSON.stringify(value),{headers:{"Content-Type":"application/json"}});
const one=selector=>document.querySelector(selector);
const button=(label,parent=document)=>[...(parent?.querySelectorAll("button")||[])].find(node=>node.textContent.trim()===label||node.getAttribute("aria-label")===label);
const byLabel=text=>document.querySelector('[aria-label="'+text+'"]');
const stock=()=>one('[aria-label="库存"]');
const dialog=()=>one('[role="dialog"]');
function check(value,message){if(!value)throw new Error(message);}
const delay=()=>new Promise(resolve=>setTimeout(resolve,20));
async function until(predicate,message){for(let i=0;i<300;i++){const value=predicate();if(value)return value;await delay();}throw new Error(message);}
function inputValue(node,value){const proto=node instanceof HTMLSelectElement?HTMLSelectElement.prototype:HTMLInputElement.prototype;Object.getOwnPropertyDescriptor(proto,"value").set.call(node,value);node.dispatchEvent(new Event(node instanceof HTMLSelectElement?"change":"input",{bubbles:true}));}
function hit(label,parent=document){const node=button(label,parent);check(node&&!node.disabled,"control unavailable: "+label);node.focus();node.click();return node;}
const targetSelect=()=>byLabel("管理目标");
const scopeSelect=()=>byLabel("统计数据来源");
const policySummary=()=>one('[aria-label="已保存的补充策略"]');
function savedCount(title) {
  const label=[...(policySummary()?.querySelectorAll(".policy-rule dt") || [])].find(node=>node.textContent===title);
  return label?.nextElementSibling?.querySelector("strong")?.textContent;
}
const policyEditor=()=>one('[aria-label="补充规则"]');
const previewFeedback=()=>policySummary()?.querySelector("#policy-preview-feedback");
const inlinePreview=()=>previewFeedback()?.querySelector('[role="status"][aria-label="本次补充预览"]');
function checkTarget(label){check(targetSelect()?.selectedOptions[0].textContent===label,"wrong target");}
function targetChoice(label){targetSelect().focus();inputValue(targetSelect(),label.toLowerCase());}
async function applyTarget(label, accept=true) {
  const before=mutations.length;
  const name="将 "+label+" 设为自动巡检目标";
  await until(()=>button(name) && !button(name).disabled,"missing explicit confirmation for "+label);
  hit(name);
  await until(()=>dialog()?.textContent.includes(label) && button("保存并应用",dialog()),"target confirmation did not name "+label);
  check(mutations.length===before,"opening the target prompt performed a write");
  hit(accept?"保存并应用":"取消",dialog());
  await until(()=>!dialog(),"target confirmation stayed open");
}
const defaultPolicy={quotaBasis:"sum",revision:1,enabled:false,countEnabled:true,quotaEnabled:true,targetCount:10,thresholdPercent:30,intervalMinutes:5,roundLimit:5,totalLimit:100,cooldownMinutes:5,refreshEnabled:false,cleanupEnabled:false,cleanupLimit:5};
const policies={cpa:{...defaultPolicy,targetCount:1,configRevision:"cpa-old"},sub2api:{...defaultPolicy,enabled:true,targetCount:2,thresholdPercent:10,cleanupEnabled:true,configRevision:"sub2api-old"}};
let cpaAddressGeneration=1,sub2AddressGeneration=1,sub2ObservationOverride=null,cpaObservationOverride=null,holdExecute=false,releaseExecute,receiptReads=0;
let nextPreview, nextCleanup, loseCleanupResponse=false, losePreviewResponse=false, loseExecuteBeforeCommit=false, losePolicyResponse=false;
let omitCPACleanupModeOnSave=false;
let automaticTarget={target:"",revision:0}, selectionFailure="", holdSelection=false, releaseSelection;
let holdReceipt = false, delayedReceipt;
let selectionReads=0, failNextRead=false, damagedSelection=true, holdTargetRead=false, releaseTargetRead;
let sub2Schedule = {};
const extendedSub2Connection={
  baseUrl:"https://sub2api.synthetic.invalid/"+"deployment".repeat(12),
  sub2apiUpload:{groupIds:Array.from({length:20},(_,i)=>10000+i)}
};
function connection(target) {
  const sub2=target==="sub2api";
  const config={configured:true,baseUrl:"https://"+target+".synthetic.invalid",revision:target+"-"+(sub2?sub2AddressGeneration:cpaAddressGeneration)};
  if(!sub2) return config;
  return {...config,...(sub2AddressGeneration===1?{sub2apiUpload:{groupIds:[7,8]}}:extendedSub2Connection)};
}
const historicalRun={target:"cpa",operationId:"earlier-policy-run",action:"observe",code:"satisfied",at:fixedTime,finishedAt:fixedTime,
  policyRevision:policies.cpa.revision,configRevision:connection("cpa").revision};
const runs=[historicalRun],mutations=[],statusReads={cpa:0,sub2api:0};
localStorage.clear();sessionStorage.clear();localStorage.setItem("tosub2.console.theme",new URL(location.href).searchParams.get("theme"));
window.fetch=async(raw,options={})=>{
 const url=new URL(raw,location.href),method=options.method||"GET";
 if(url.pathname==="/api/bootstrap")return json({token:"synthetic",features:{credentialInventory:true}});
 if(url.pathname==="/api/inventory/items")return json({items:[],total:0,counts:{},page:1,pageSize:25});
 if(!url.pathname.startsWith("/api/inventory/")){check(method==="GET","unexpected system write");return json({});}
 const path=url.pathname.slice("/api/inventory/".length);
 if(method!=="GET")mutations.push(method+" "+path);
 if(path==="automatic-target"){
   const failure=(status,body)=>new Response(JSON.stringify(body),{status,headers:{"Content-Type":"application/json"}});
   if(method==="GET"){
     selectionReads++;
     if(damagedSelection)return failure(503,{code:"automatic_target_unreadable"});
     if(failNextRead){failNextRead=false;return failure(503,{});}
     if(holdTargetRead){holdTargetRead=false;await new Promise(resolve=>{releaseTargetRead=resolve;});}
     return json(automaticTarget);
   }
   const body=JSON.parse(options.body);
   check(method==="PUT" && ["cpa","sub2api"].includes(body.target),"invalid automatic target submission");
   if(holdSelection){holdSelection=false;await new Promise(resolve=>{releaseSelection=resolve;});}
   if(selectionFailure==="conflict"){selectionFailure="";automaticTarget={...automaticTarget,revision:automaticTarget.revision+2};}
   if(body.target===automaticTarget.target)return json(automaticTarget);
   if(body.revision!==automaticTarget.revision)return failure(409,{code:"revision_changed"});
   if(selectionFailure==="maintenance"){selectionFailure="";return failure(503,{code:"MAINTENANCE_ACTIVE",outcome:"not_accepted"});}
   automaticTarget={target:body.target,revision:body.revision+1};
   if(selectionFailure==="lost"){selectionFailure="";failNextRead=true;throw new Error(secret);}
   return json(automaticTarget);
 }
 if(path.startsWith("targets/")){
  const [,target,action]=path.split("/"),config=connection(target);
  if(!action){
    statusReads[target]++;
    const observation=(target==="sub2api"?sub2ObservationOverride:cpaObservationOverride) ??
      {at:fixedTime,sourceScope:policies[target].sourceScope,complete:true,observedRecords:11,countComplete:true,quotaComplete:true,normal:11,percent:110,abnormal:0,unknown:0,reason:"satisfied",records:[]};
    return json({policy:policies[target],connection:config,observation,lastRun:runs.findLast(row=>row.target===target),
      ...(target === "sub2api" ? sub2Schedule : {})});
  }
  const body=JSON.parse(options.body);check(body.configRevision===config.revision,"old connection revision");
  if(action==="policy"){
    check(body.revision===policies[target].revision,"stale policy save");
    check(body.advanceVersion===1,"policy save omitted the advance feature contract");
    check(target==="cpa" ? ["terminal","upstream_status"].includes(body.cpaCleanupMode) : !Object.hasOwn(body,"cpaCleanupMode"),
      "cleanup rule was missing from CPA or leaked into Sub2API");
    policies[target]={...body,revision:body.revision+1};
    if(omitCPACleanupModeOnSave){omitCPACleanupModeOnSave=false;delete policies[target].cpaCleanupMode;}
    if(losePolicyResponse){losePolicyResponse=false;throw new Error(secret);}
    return json(policies[target]);
  }
  check(body.policyRevision===policies[target].revision&&body.operationId,"unbound action");
  const receipt={...body,target,action,at:fixedTime,finishedAt:fixedTime,code:action==="execute"?"verification_pending":"plan_ready",planned:1,pending:action==="execute"?1:0};
  if (action==="delete-account") {
    check(target==="sub2api" && body.remoteId==="31" && body.observedAt===fixedTime, "delete did not bind the selected account and observation");
    receipt.code="delete_confirmed"; receipt.cleaned=1; sub2ObservationOverride=null;
    receipt.selectedAt=body.observedAt;
    receipt.cleanupResults=[{operationId:body.operationId,remoteId:body.remoteId,observedAt:body.observedAt,
      code:"delete_confirmed",outcome:"deleted"}];
  }
  if (action==="preview") {
    Object.assign(receipt, nextPreview || {trigger:"count_low"});
    nextPreview = null;
  }
  if (action==="cleanup-preview" || action==="cleanup") {
    Object.assign(receipt,nextCleanup); nextCleanup=null;
  }
  if (action==="observe") {
    receipt.code="satisfied";
    receipt.observation={complete:true,reason:"satisfied"};
  }
  if (action==="execute" && loseExecuteBeforeCommit) {loseExecuteBeforeCommit=false; throw new Error(secret);}
  runs.push(receipt);
  if (action==="delete-account") return json({...receipt,finishedAt:"2026-02-30T00:00:00Z"});
  if (action==="cleanup" && loseCleanupResponse) {loseCleanupResponse=false; throw new Error(secret);}
  if (action==="preview" && losePreviewResponse) { losePreviewResponse=false; throw new Error(secret); }
  if(action==="execute"){
    if(holdExecute){holdExecute=false;await new Promise((resolve,reject)=>{
      releaseExecute=resolve;
      options.signal?.addEventListener("abort",()=>reject(new DOMException("explicit cancellation","AbortError")),{once:true});
    });}
    throw new Error(secret);
  }
  return json(receipt);
 }
 if(path==="runs"){
   const id=url.searchParams.get("operationId"), target=url.searchParams.get("target");
   const matches=runs.filter(row=>(!id||row.operationId===id)&&(!target||row.target===target));
   if (id && holdReceipt) {
     holdReceipt = false;
     return new Promise(resolve => { delayedReceipt = {resolve,signal:options.signal}; });
   }
   if (id && matches[0]?.action==="execute") {
     receiptReads++;
     if (receiptReads===1) return json({items:[{...matches[0],finishedAt:undefined,code:"started"}],total:1});
     if (receiptReads===2) return json({items:[matches[0],matches[0]],total:2});
     if (receiptReads===3) return json({items:matches,total:0});
     if (receiptReads===4) return json({items:[{...matches[0],configRevision:"different"}],total:1});
     if (receiptReads===5) return json({items:[{...matches[0],finishedAt:"2026-02-30T00:00:00Z"}],total:1});
     if (receiptReads===6) return json({items:[],total:0});
     if (receiptReads===7) return json({items:matches,total:2});
   }
   return json({items:matches,total:matches.length});
 }
 throw new Error("unexpected inventory request");
};
function checkNoConnectionRebind() {
  check(!button("使用当前目标连接") && !one(".inventory-page").textContent.includes("等待确认连接") &&
    !one(".inventory-page").textContent.includes("确认当前目标并保存策略"),"saved service connection still requires policy re-binding");
}
function checkTargetToolbar(mayWrap = false) {
  const toolbar = byLabel("目标连接");
  const address = toolbar.querySelector(".policy-target-url");
  const scope = toolbar.querySelector(".policy-target-scope");
  const controls = [toolbar.querySelector("h2"), targetSelect(), toolbar.querySelector(".policy-connection-status"),
    address, scope, button("服务配置", toolbar), button("读取本地状态", toolbar)];
  const bounds = toolbar.getBoundingClientRect();
  const fits = (rect, outer) => rect.left >= outer.left-1 && rect.right <= outer.right+1 &&
    rect.top >= outer.top-1 && rect.bottom <= outer.bottom+1;
  const boxes = controls.map(control => control.getBoundingClientRect());
  check(boxes.every(box => box.width > 0 && box.height > 0 && fits(box, bounds)), "policy toolbar exceeds card or hides controls");
  for (const node of [address, scope]) {
    const range = document.createRange();
    range.selectNodeContents(node);
    check([...range.getClientRects()].every(rect => fits(rect, node.getBoundingClientRect())), "service address or scope is clipped");
  }
  if (!mayWrap && innerWidth >= 1200) {
    const top = Math.max(...boxes.map(box => box.top)), bottom = Math.min(...boxes.map(box => box.bottom));
    check(top < bottom && boxes.slice(1).every((box,i) => box.left >= boxes[i].right-1), "desktop policy toolbar is split into rows or overlaps");
  }
}
function checkObservationLayout() {
  const card = byLabel("远端观察");
  const header = card.querySelector("header");
  const readings = byLabel("OAuth 凭证统计");
  const facts = [...readings.querySelectorAll("dt, dd")];
  const heading = header.querySelector("h2");
  const context = header.querySelector(".observation-context");
  const result = header.querySelector(".observation-result");
  const refresh = button("刷新远端观察",header);
  check(header.contains(readings) && result && refresh, "the observed count, policy result and refresh must be in the header");
  const textBox = node => {
    const range = document.createRange();
    range.selectNodeContents(node);
    return range.getBoundingClientRect();
  };
  const inside = (box, outer) => box.width > 0 && box.height > 0 && box.left >= outer.left - 1 &&
    box.right <= outer.right + 1 && box.top >= outer.top - 1 && box.bottom <= outer.bottom + 1;
  const headerBox = header.getBoundingClientRect();
  const boxes = [textBox(heading), ...facts.map(textBox), context.getBoundingClientRect(), result.getBoundingClientRect(), refresh.getBoundingClientRect()];
  check(facts.length > 0 && boxes.every(box => inside(box, headerBox)) &&
    document.documentElement.scrollWidth <= innerWidth + 1, "the header clips its metrics or controls");
  const sameLine = boxes => Math.max(...boxes.map(box => box.top)) < Math.min(...boxes.map(box => box.bottom));
  const count = textBox(readings.querySelector(".observation-record-count dt"));
  check(count.left >= boxes[0].right - 1 && sameLine([boxes[0],count]),
    "the visible OAuth count did not move beside the observation title");
  if (innerWidth >= 1200) {
    check(sameLine(boxes) && boxes.slice(1).every((box,i) => box.left >= boxes[i].right - 1),
      "the desktop observation header has wrapped or overlapping content");
  }
}
async function reloadStatus(target) {
  await until(()=>button("读取本地状态") && !button("读取本地状态").disabled,"current local status did not finish reading");
  const before=statusReads[target];
  hit("读取本地状态");
  await until(()=>statusReads[target]>before && !button("读取本地状态").disabled,"updated service configuration not read");
}
function checkRecoveredMaintenance() {
  const code = "remote_binding_confirmed";
  const receipt = {action:"auto-maintain", target:"cpa", code, pending:1, finishedAt:fixedTime,
    cleanupStage:{code:"delete_unknown",pending:1}, replenishStage:{code,pending:0,accepted:1},
    uploadReadback:{code,checkedAt:fixedTime,remoteId:"synthetic.json"}};
  for (const row of [receipt,{...receipt,pending:0},{...receipt,cleanupStage:undefined},
    {...receipt,pending:0,cleanupStage:undefined,replenishStage:{code,pending:1}}]) {
    check(outcome(row).label === "部分完成，待核实", "one delivery cleared an unrelated pending stage");
  }
  for (const cleanupStage of [{code:"delete_rejected",httpStatus:400},
    {code:"cleanup_complete",inspectionCode:"range_incomplete"}]) {
    check(outcome({...receipt,pending:0,cleanupStage}).label === "巡检完成，需关注", "readback hid cleanup failure");
  }
  for (const action of ["execute","automatic"]) {
    const direct = {action, target:"cpa", code, finishedAt:fixedTime, pending:1, accepted:2, dispatched:2,
      uploadReadback:receipt.uploadReadback, receiptChecks:[{state:"pending",code:"cpa_saved_waiting_listing"}]};
    check(outcome(direct).label === "部分完成，待核实" && outcome(direct).tone === "low",
      "one confirmed result hid another pending receipt on direct execution");
    check(outcome({...direct,pending:0,receiptChecks:[]}).label === "已核实保存",
      "a completed direct readback lost its confirmation");
  }
  for (const row of [maintenanceStage(receipt,false),{...receipt,action:"execute",pending:0},
    {...receipt,pending:0,cleanupStage:{code:"cleanup_complete",pending:0}}]) {
    check(outcome(row).label === "已核实保存", "verified delivery was lost");
  }
}

async function run() {
  checkRecoveredMaintenance();
  function mount() {
    const root=createRoot(one("#root"));
    root.render(<ConfirmationProvider><App/></ConfirmationProvider>);
    return root;
  }
  let root=mount();
  await until(()=>stock(),"inventory did not load");
  hit("策略设置");
  await until(()=>policySummary(),"policy did not load");
  checkTarget("CPA");
  check(savedCount("正常凭证数量")==="1","CPA did not display its saved quantity target");
  const cpaRule=()=>policyEditor()?.querySelector('[name="cpaCleanupMode"]');
  const savedCPARule=()=>[...(policySummary()?.querySelectorAll("dt") || [])].find(node=>node.textContent==="CPA 清理条件")?.nextElementSibling?.textContent;
  check(cpaRule()?.checked===false && savedCPARule()?.includes("续期永久失败"),
    "an older CPA policy did not retain terminal-only cleanup");
  check(targetSelect().disabled && one(".inventory-page").innerText.includes("自动巡检已暂停"),"damaged selection looked like an active scheduler choice");
  hit("仅查看 Sub2API 策略");
  await until(()=>savedCount("可用 OAuth 账号数")==="2" && !button("执行补充").disabled,"unreadable automatic selection blocked manual policy access");
  damagedSelection=false;
  automaticTarget={target:"",revision:"0"};
  hit("重新读取自动巡检目标");
  await until(()=>one(".inventory-page").textContent.includes("记录格式未能确认"),"malformed selection looked valid");
  check(document.activeElement===button("重新读取自动巡检目标"),"a malformed response lost the retry focus");
  holdTargetRead=true;
  hit("重新读取自动巡检目标");
  await until(()=>releaseTargetRead,"readback did not start before changing views");
  hit("运行记录");
  await until(()=>byLabel("记录目标"),"could not leave during a read-only retry");
  releaseTargetRead(); releaseTargetRead=null;
  hit("策略设置");
  await until(()=>button("重新读取自动巡检目标") && savedCount("可用 OAuth 账号数")==="2","policy fallback did not reopen");
  check(document.activeElement===button("策略设置"),"an abandoned readback reclaimed focus after returning");
  hit("编辑策略");
  const fallbackCount=()=>policyEditor()?.querySelector('input[name="targetCount"]');
  await until(()=>fallbackCount()?.offsetWidth,"manual editor unavailable after malformed selection");
  inputValue(fallbackCount(),"4");
  await until(()=>button("放弃草稿"),"manual draft was not tracked");
  automaticTarget={target:"",revision:0};
  holdTargetRead=true;
  hit("重新读取自动巡检目标");
  await until(()=>releaseTargetRead,"selection retry did not start");
  check(fallbackCount()?.value==="4" && targetSelect().disabled && button("正在读取自动巡检目标…")?.disabled,
    "retrying an invalid automatic selection discarded the draft or allowed target changes");
  releaseTargetRead();
  await until(()=>targetSelect() && !targetSelect().disabled,"automatic selection did not recover");
  check(document.activeElement===targetSelect(),"read-only repair did not restore focus to the available selector");
  check(targetSelect().value==="sub2api" && fallbackCount()?.value==="4" && !mutations.length,
    "recovering automatic selection moved the draft or wrote it");
  hit("放弃草稿");
  await until(()=>!button("放弃草稿"),"the fallback draft was not discarded");
  checkTarget("Sub2API");
  targetChoice("CPA");
  await until(()=>button("将 CPA 设为自动巡检目标") && !targetSelect().disabled,"legacy selection did not return after repair");
  check(!automaticTarget.target && mutations.length===0 && byLabel("管理目标").getAttribute("aria-describedby")==="policy-target-hint",
    "opening the legacy policy selected a scheduler target");
  await applyTarget("CPA",false);
  check(!automaticTarget.target && !mutations.length && document.activeElement===button("将 CPA 设为自动巡检目标"),
    "cancelling the prompt changed the target, wrote data or lost keyboard focus");
  await applyTarget("CPA");
  await until(()=>automaticTarget.target==="cpa" && !button("将 CPA 设为自动巡检目标"),"could not confirm the currently displayed target");
  check(document.activeElement===targetSelect(),"confirming the displayed target removed the focused button without a fallback");
  check(policies.cpa.enabled===false && mutations.join()==="PUT automatic-target","confirming the current target enabled or rewrote its policy");
  check(!inlinePreview() && !byLabel("最近操作回执") && !one(".inventory-run") && !button("查看本次记录"),"an earlier target receipt appeared in policy settings");
  checkTargetToolbar();
  check(policySummary().textContent.includes("自动补充已关闭") && policySummary().textContent.includes("不限来源"),"saved summary missing");
  check(!policyEditor().getClientRects().length && !button("执行补充").disabled,"manual execution incorrectly follows automatic toggle");
  check(document.querySelectorAll('[aria-label="OAuth 凭证统计"]').length===1 && !one(".policy-metric-strip"),"duplicated observation metrics");
  const observed=()=>byLabel("OAuth 凭证统计");
  const reading=label=>[...observed().querySelectorAll("dt")].find(node=>node.textContent===label)?.nextElementSibling?.textContent;
  cpaObservationOverride={at:fixedTime,complete:true,observedRecords:11,countComplete:true,quotaComplete:false,normal:10,unknown:0,abnormal:1,reason:"quota_incomplete",
    records:[{remoteId:"payment.json",email:"payment@example.invalid",inScope:true,state:"query_failed",reason:"upstream_402",upstreamStatus:402,observedAt:fixedTime}]};
  await reloadStatus("cpa");
  check(reading("合计剩余额度")==="待核实" && byLabel("远端观察").querySelector('.observation-result[data-tone="attention"]'),
    "an incomplete CPA quota observation was presented as an unsupported interface");
  const cpaAccount=byLabel("OAuth 账号明细")?.querySelector("details");
  check(cpaAccount?.querySelector("summary")?.textContent.includes("payment@example.invalid") && cpaAccount.querySelector("summary").textContent.includes("账号错误 HTTP 402") &&
    cpaAccount.textContent.includes("账号上游状态HTTP 402") && cpaAccount.textContent.includes("计费"),
    "CPA observation did not identify the upstream credential error and account");
  cpaObservationOverride={...cpaObservationOverride,quotaComplete:true,percent:0,quotaLow:true,reason:"quota_low"};
  await reloadStatus("cpa");
  check(reading("合计剩余额度")==="0%" && byLabel("远端观察").innerText.includes("低于阈值"),"a confirmed zero was lost");
  cpaObservationOverride=null;
  const beforeTargetSwitch=mutations.length;
  targetChoice("Sub2API");
  await until(()=>savedCount("可用 OAuth 账号数")==="2","the Sub2API view did not open");
  check(automaticTarget.target==="cpa" && mutations.length===beforeTargetSwitch && document.activeElement===targetSelect(),
    "browsing another target changed the scheduler or lost keyboard focus");
  check(one(".policy-automation-state")?.textContent==="本目标自动巡检已暂停",
    "browsing a configured but paused target implied it was running");
  const beforePromptRead=selectionReads;
  hit("将 Sub2API 设为自动巡检目标");
  await until(()=>button("保存并应用",dialog()),"stale prompt did not open");
  automaticTarget={...automaticTarget,revision:automaticTarget.revision+1};
  window.dispatchEvent(new Event("online"));
  await until(()=>selectionReads>beforePromptRead,"another tab's update was not read during confirmation");
  await delay();
  hit("保存并应用",dialog());
  await until(()=>!dialog() && one(".inventory-page").textContent.includes("未切换自动巡检目标"),"stale confirmation was not invalidated");
  check(automaticTarget.target==="cpa" && mutations.length===beforeTargetSwitch,"an invalidated confirmation performed a write");
  holdSelection=true;
  await applyTarget("Sub2API");
  await until(()=>releaseSelection,"target selection was not submitted");
  checkTarget("Sub2API");
  check(savedCount("可用 OAuth 账号数")==="2" && automaticTarget.target==="cpa" && targetSelect().disabled,
    "unconfirmed target appeared active or allowed another switch");
  const themeControl=byLabel("外观主题");
  themeControl.focus();
  releaseSelection();
  await until(()=>automaticTarget.target==="sub2api" && !targetSelect().disabled &&
    one("#policy-target-hint").textContent.includes("当前自动巡检目标为 Sub2API"),"target did not change");
  check(!localStorage.getItem("tosub2.inventory-target-v1"),"automatic target changed the independent manual preference");
  check(document.activeElement===themeControl,"a delayed selection stole focus from another control");
  check(savedCount("可用 OAuth 账号数")==="2","Sub2API showed another target's quantity");
  const due = new Date(Date.now() + 60000).toISOString();
  sub2Schedule = {nextInspectionAt:due};
  await reloadStatus("sub2api");
  const schedule = () => policySummary()?.querySelector('[aria-label="自动巡检进度"]');
  check(schedule()?.querySelector("time")?.dateTime === due && schedule().textContent.includes("后到期"),
    "policy did not show the due time from the scheduled receipt");
  sub2Schedule = {running:true,activeInspection:{operationId:"scheduled-phase",cleanupStage:{code:"started"}}};
  await reloadStatus("sub2api");
  check(schedule()?.textContent.includes("正在清理") && !schedule().querySelector("time"),"active phase showed a countdown");
  sub2Schedule = {running:true,nextInspectionAt:due,activeInspection:{operationId:"scheduled-review",action:"auto-maintain",
    reviewProgress:{attempt:2,count:2,intervalSeconds:10},replenishStage:{code:"started"}}};
  await reloadStatus("sub2api");
  check(schedule()?.textContent.includes("上传前复核第 2/2 次") && !schedule().querySelector("time"),
    "active per-account review did not replace the countdown");
  const checked = {code:"remote_binding_confirmed",checkedAt:fixedTime};
  sub2Schedule = {running:true,activeInspection:{operationId:"scheduled-checked",action:"auto-maintain",uploadReadback:checked}};
  await reloadStatus("sub2api");
  check(schedule()?.textContent.includes("正在保存本轮结果") && !schedule().textContent.includes("正在核对"),
    "a completed readback was still described as another target check");
  sub2Schedule = {scheduleRecoveryOperationId:"scheduled-phase",policy:{...policies.sub2api,enabled:false,cleanupEnabled:false}};
  await reloadStatus("sub2api");
  check(schedule()?.textContent.includes("巡检已中断，回执待核对") && !schedule().textContent.includes("正在") &&
    !schedule().querySelector("time") && button("查看本轮记录",schedule()),
    "a waiting inspection claimed to be running or lost its history link");
  sub2Schedule = {...sub2Schedule,running:true,activeInspection:{operationId:"manual-current",action:"manual-upload",code:"started"}};
  await reloadStatus("sub2api");
  const currentOperation = () => policySummary()?.querySelector('[aria-label="当前操作进度"]');
  const manual = currentOperation();
  check(manual?.textContent.includes("手动上传") && manual.textContent.includes("进行中") && !manual.textContent.includes("巡检") &&
    schedule()?.textContent.includes("回执待核对") && button("查看操作记录",manual) && button("查看本轮记录",schedule()),
    "a manual action replaced an interrupted inspection or looked like its recovery");
  const beforeView = mutations.length;
  damagedSelection = true;
  window.dispatchEvent(new Event("online"));
  await until(()=>button("仅查看 CPA 策略") && targetSelect()?.disabled,"automatic selection failure did not allow local viewing");
  hit("仅查看 CPA 策略");
  await until(()=>savedCount("正常凭证数量")==="1" && button("仅查看 Sub2API 策略"),"CPA local view did not load");
  check(!currentOperation() && !schedule(),"Sub2API progress leaked into CPA local view");
  const interrupted = sub2Schedule;
  sub2Schedule = {nextInspectionAt:due};
  hit("仅查看 Sub2API 策略");
  await until(()=>savedCount("可用 OAuth 账号数")==="2" && targetSelect()?.disabled,"Sub2API local view did not load");
  check(!schedule(),"a local view inferred a countdown without a confirmed automatic target");
  sub2Schedule = interrupted;
  await reloadStatus("sub2api");
  for (const [progress,label,id] of [[currentOperation,"查看操作记录","manual-current"],[schedule,"查看本轮记录","scheduled-phase"]]) {
    await until(()=>currentOperation() && schedule() && targetSelect()?.disabled,"a local view lost active or interrupted progress");
    hit(label,progress());
    await until(()=>one(".rf-active-filter code")?.textContent===id && byLabel("记录目标")?.value==="sub2api",
      "progress opened the wrong operation or target: "+id);
    hit("策略设置");
  }
  await until(()=>button("重新读取自动巡检目标") && currentOperation() && schedule(),"local view did not recover after viewing history");
  damagedSelection = false;
  hit("重新读取自动巡检目标");
  await until(()=>targetSelect()?.value==="sub2api" && !targetSelect().disabled,"automatic selection did not recover after local viewing");
  check(mutations.length===beforeView && automaticTarget.target==="sub2api","viewing progress changed the automatic target or wrote data");
  sub2Schedule = {running:true,activeInspection:{operationId:"policy-execute",action:"execute",code:"started"}};
  await reloadStatus("sub2api");
  check(currentOperation()?.textContent.includes("按策略执行") && currentOperation().textContent.includes("正在检查补充条件与库存") &&
    !currentOperation().querySelector("time") && !schedule(),"active execution was mislabeled as an inspection or saving its final result");
  sub2Schedule = {};
  await reloadStatus("sub2api");
  check(!schedule() && !currentOperation(),"a legacy target invented a due date or retained an active operation");
  const beforeConflict=selectionReads;
  selectionFailure="conflict"; // another tab changes away and back before this PUT
  targetChoice("CPA");
  await applyTarget("CPA");
  await until(()=>selectionReads>beforeConflict && one(".inventory-page").textContent.includes("已读回当前自动巡检目标 Sub2API") && !targetSelect().disabled,
    "revision conflict did not read the server's current selection");
  checkTarget("CPA");
  check(document.activeElement===button("将 CPA 设为自动巡检目标"),"a conflict left focus behind while retaining the intended target");
  selectionFailure="maintenance";
  holdTargetRead=true; releaseTargetRead=null;
  await applyTarget("CPA");
  await until(()=>releaseTargetRead && !button("策略设置").disabled,"maintenance readback did not start");
  button("策略设置").focus();
  button("策略设置").dispatchEvent(new KeyboardEvent("keydown",{key:"ArrowRight",bubbles:true,cancelable:true}));
  check(document.activeElement===button("运行记录"),"the tab list was not usable during readback");
  releaseTargetRead();
  await until(()=>one(".inventory-page").textContent.includes("本次操作未受理") && !targetSelect().disabled,
    "maintenance did not explain that selection was refused");
  checkTarget("CPA");
  check(document.activeElement===button("运行记录"),"readback replaced the user's keyboard focus");
  selectionFailure="lost";
  await applyTarget("CPA");
  await until(()=>button("重新读取自动巡检目标"),"lost reply and unavailable readback did not offer a read-only retry");
  checkTarget("CPA");
  check(document.activeElement===button("重新读取自动巡检目标"),"unavailable readback did not focus the safe retry");
  const beforeRetry=selectionReads;
  failNextRead=true;
  hit("重新读取自动巡检目标");
  await until(()=>selectionReads>beforeRetry && button("重新读取自动巡检目标"),"the read-only retry did not settle");
  check(document.activeElement===button("重新读取自动巡检目标"),"a failed retry stranded focus in the inactive editor");
  hit("重新读取自动巡检目标");
  await until(()=>savedCount("正常凭证数量")==="1" && !targetSelect().disabled && !button("将 CPA 设为自动巡检目标"),
    "readback lost CPA's saved quantity or did not confirm the intended target");
  check(document.activeElement===targetSelect(),"readback did not wait for the new target selector to become usable");
  targetChoice("Sub2API");
  await until(()=>savedCount("可用 OAuth 账号数")==="2","switching back lost Sub2API's saved quantity");
  await applyTarget("Sub2API");
  await until(()=>!targetSelect().disabled && automaticTarget.target==="sub2api","target was not explicitly restored");
  hit("编辑策略");
  const openCount=()=>policyEditor()?.querySelector('input[name="targetCount"]');
  await until(()=>openCount()?.offsetWidth,"policy editor did not open");
  inputValue(openCount(),"3");
  await until(()=>!button("保存策略").disabled,"test draft did not become editable");
  automaticTarget={target:"cpa",revision:automaticTarget.revision+1};
  window.dispatchEvent(new Event("online"));
  await until(()=>one("#policy-target-hint")?.textContent.includes("当前自动巡检目标为 CPA"),"selection changed in another tab was not read");
  check(targetSelect().value==="sub2api" && openCount().value==="3","another tab erased the open draft");
  const beforeBrowsing=mutations.length;
  targetChoice("CPA");
  await until(()=>savedCount("正常凭证数量")==="1" && one("#policy-target-hint").textContent.includes("已保留 Sub2API 草稿"),
    "browsing another tab's selection lost the saved policy or the hidden draft");
  check(document.activeElement===targetSelect() && !dialog(),"a browse opened a dialog or lost target focus");
  hit("编辑策略");
  await until(()=>openCount()?.offsetWidth,"second draft editor did not open");
  inputValue(openCount(),"8");
  await until(()=>button("放弃草稿"),"second draft not tracked");
  sub2AddressGeneration++;
  targetChoice("Sub2API");
  await until(()=>openCount()?.value==="3" && one("#policy-target-hint").textContent.includes("已保留 CPA 草稿"),
    "the second draft overwrote the first");
  check(button("将 Sub2API 设为自动巡检目标").disabled,"unsaved rules allowed a target change");
  check(button("保存策略").disabled && button("已核对当前连接") && mutations.length === beforeBrowsing,
    "returning to a draft silently adopted another connection");
  sub2AddressGeneration--;
  hit("运行记录");await until(()=>dialog(),"leaving with two drafts did not prompt");
  hit("取消",dialog());await until(()=>!dialog(),"draft confirmation stayed open");
  check(openCount().value==="3","canceling discarded the draft");
  targetChoice("CPA");
  await until(()=>openCount()?.value==="8","cancelling navigation discarded a hidden draft");
  hit("放弃草稿");
  await until(()=>openCount()?.value==="1","the CPA draft was committed");
  hit("库存");await until(()=>dialog(),"a hidden draft failed to guard navigation");
  hit("取消",dialog());
  await until(()=>!dialog() && document.activeElement===button("策略设置"),"cancelling navigation with a hidden draft lost focus");
  targetChoice("Sub2API");
  await until(()=>openCount()?.value==="3" && savedCount("可用 OAuth 账号数")==="2","discarding the CPA draft lost the Sub2API draft");
  check(mutations.length===beforeBrowsing,"browsing or discarding a draft wrote data");
  hit("运行记录");await until(()=>dialog(),"leaving with the remaining draft did not prompt");
  hit("放弃并切换",dialog());await until(()=>byLabel("记录目标"),"confirmed draft discard did not open history");
  hit("策略设置");
  await until(()=>openCount()?.value==="2" && !button("放弃草稿"),"the Sub2API draft was committed or survived an explicit discard");
  check(mutations.length===beforeBrowsing,"discarding the draft from navigation performed a write");
  await applyTarget("Sub2API");
  await until(()=>automaticTarget.target==="sub2api" && !targetSelect().disabled,"explicit target confirmation was lost");
  const afterTargetSwitch=mutations.length;
  check(mutations.slice(beforeTargetSwitch).length===6 && mutations.slice(beforeTargetSwitch).every(value=>value==="PUT automatic-target") &&
    policies.cpa.enabled===false && policies.sub2api.enabled===true,"selection rewrote a policy or retried a write");
  check(document.activeElement===targetSelect(),"target switch lost focus");
  check(one('[aria-label="服务配置号池"]').textContent.includes("#8"),"saved groups missing");
  checkTargetToolbar();
  checkNoConnectionRebind();
  const cleanup = byLabel("远端清理");
  check(!cpaRule() && !savedCPARule(),"a CPA cleanup switch or summary appeared on Sub2API");
  check(cleanup.open && cleanup.querySelector("summary").textContent.includes("自动清理已开启") &&
    button("预览清理",cleanup) && button("执行清理",cleanup), "automatic Sub2API cleanup controls are missing");
  check(cleanup.open && button("删除所选账号",cleanup).getBoundingClientRect().height > 0 && button("删除所选账号",cleanup).disabled,
    "unselected account deletion was enabled");
  cleanup.querySelector("summary").click();
  const formula = one(".observation-formula");
  check(!formula.open,"quota formula expanded by default");
  formula.querySelector("summary").click();
  check(formula.open && formula.innerText.includes("23%"),"quota formula is unavailable");
  formula.querySelector("summary").click();
  check(policySummary().textContent.includes("自动补充已开启") && !button("执行补充").disabled && mutations.length===afterTargetSwitch,
    "stale policy connection disabled configured Sub2API or silently saved it");
  await reloadStatus("sub2api");
  checkNoConnectionRebind();
  check(mutations.length===afterTargetSwitch && policies.sub2api.configRevision==="sub2api-old","reading status rewrote the saved policy");
  // A fresh React lifecycle must use the configured service without binding it again.
  root.unmount();localStorage.setItem("tosub2.inventory-target-v1","cpa");root=mount();
  await until(()=>stock(),"inventory did not remount");
  hit("策略设置");
  await until(()=>policySummary() && targetSelect()?.value==="sub2api","saved target did not return after remount");
  checkNoConnectionRebind();
  check(policySummary().textContent.includes("自动补充已开启") && !button("执行补充").disabled && mutations.length===afterTargetSwitch,
    "page remount required policy connection approval or triggered a write");
  check([...policySummary().querySelectorAll("dt")].find(node=>node.textContent==="自动清理")?.nextElementSibling?.textContent==="已开启" &&
    policies.sub2api.cleanupEnabled===true,"saved Sub2API cleanup switch was not honored");
  const scopedObservation={at:fixedTime,complete:true,countBasis:"visible_oauth_records",identitiesRedacted:true,observedRecords:3,
    countComplete:true,quotaComplete:false,normal:0,percent:0,abnormal:0,unknown:3,accountStatuses:{active:3},records:[]};
  sub2ObservationOverride={...scopedObservation,quotaAvailability:"unsupported",reason:"count_satisfied_quota_unsupported"};
  await reloadStatus("sub2api");
  check(reading("可见 OAuth 账号")==="3 条" && reading("已启用")==="3" && reading("合计剩余额度")==="接口未提供" &&
    !reading("可见 OAuth 数量") && !reading("远端 OAuth 记录") && observed().textContent.includes("2 条") && observed().textContent.includes("10%") &&
    byLabel("远端观察").innerText.includes("达标") && !byLabel("远端观察").querySelector('.observation-result[data-tone="attention"]'),
    "3 enabled accounts at a target of 2 with no quota API did not get a single confirmed quantity and a separate quota state");
  sub2ObservationOverride={...scopedObservation,observedRecords:2,unknown:2,accountStatuses:{active:2},quotaComplete:true,percent:151,reason:"satisfied"};
  await reloadStatus("sub2api");
  check(reading("可见 OAuth 账号")==="2 条" && reading("合计剩余额度")==="151%" && reading("已启用")==="2" &&
    observed().querySelector(".observation-count-target")?.innerText.includes("目标 2 条") && observed().textContent.includes("10%"),
    "measured summary lost an account status, target or quota");
  checkObservationLayout();
  sub2ObservationOverride={...scopedObservation,reason:"quota_incomplete"};
  await reloadStatus("sub2api");
  check(reading("合计剩余额度")==="接口未提供" && byLabel("远端观察").innerText.includes("达标") &&
    !byLabel("远端观察").innerText.includes("汇总额度无法确认"),"older scoped observations were mislabeled as failed quota queries");
  const eligibleObservation={...scopedObservation,countBasis:"eligible_oauth_records",observedRecords:2,eligibleRecords:1,
    countLow:true,quotaAvailability:"unsupported",unknown:2,accountStatuses:{active:1,error:1},reason:"count_low",records:[
      {remoteId:"31",inScope:true,account:{status:"active",schedulable:true},state:"unknown"},
      {remoteId:"32",inScope:true,account:{status:"error",schedulable:true},state:"unknown"}
    ]};
  sub2ObservationOverride=eligibleObservation;
  await reloadStatus("sub2api");
  const availableReading=[...observed().querySelectorAll("dt")].find(node=>node.textContent==="可用 OAuth 账号")?.parentElement;
  check(reading("可见 OAuth 账号")==="2 条" && reading("可用 OAuth 账号")==="1" && availableReading?.dataset.low==="true" &&
    availableReading.textContent.includes("数量目标 2 条") && reading("异常")==="1" && reading("合计剩余额度")==="接口未提供" &&
    !byLabel("远端观察").innerText.includes("达标") && !reading("正常凭证"),
    "active plus error accounts falsely satisfied the target or presented availability as verified grant health");
  const availableBoxes=[...observed().querySelectorAll("dt, dd")].map(node=>node.getBoundingClientRect());
  check(availableBoxes.every(box=>box.width>0 && box.height>0 && box.left>=0 && box.right<=innerWidth+1) &&
    document.documentElement.scrollWidth<=innerWidth+1,"available and visible counts overflowed the policy page");
  sub2ObservationOverride={at:fixedTime,complete:true,countComplete:false,quotaComplete:false,observedRecords:2,normal:0,percent:0,abnormal:0,unknown:2,reason:"count_incomplete"};
  hit("读取本地状态");
  await until(()=>observed()?.textContent.includes("待核实"),"incomplete metrics reported zero");
  check([...observed().querySelectorAll(".observation-condition-value")].every(node=>node.textContent==="待核实"),"unverified metrics displayed as measured");
  sub2ObservationOverride={...sub2ObservationOverride,records:[
    {remoteId:"31",inScope:true,account:{name:"测试账号"},state:"unknown"},
    {remoteId:"32",inScope:false,account:{name:"其它号池"},state:"unknown"}
  ]};
  await reloadStatus("sub2api");
  const removal=byLabel("远端清理");
  if (!removal.open) removal.querySelector("summary").click();
  const picker=byLabel("要删除的远端账号");
  check(picker.options.length===2 && !picker.querySelector('option[value="32"]'),"outside-scope account offered for deletion");
  inputValue(picker,"31");
  const beforeDelete=mutations.length;
  hit("删除所选账号",removal); await until(()=>dialog(),"missing remote deletion confirmation");
  check(dialog().textContent.includes("#31") && dialog().textContent.includes("测试账号"),"confirmation lost account identity");
  hit("取消",dialog()); await until(()=>!dialog(),"cancel did not close");
  check(mutations.length===beforeDelete,"cancel sent a delete");
  hit("删除所选账号",removal); await until(()=>dialog(),"confirmation unavailable"); hit("确认删除",dialog());
  await until(()=>removal.textContent.includes("未能核实操作完成状态"),"unverified completion not flagged");
  check(!removal.textContent.includes("已删除") && !removal.querySelector('[aria-label="逐条清理结果"]') &&
    one(".policy-pending-id code")?.textContent===runs.at(-1).operationId,"unverified response claimed a deletion");
  const undatedReceipt = runs.at(-1);
  delete undatedReceipt.finishedAt;
  hit("核对本地回执",removal);
  await until(()=>button("结束核对",removal) && removal.textContent.includes("旧回执缺少完成时间"),"undated legacy deletion locked the target");
  check(!removal.textContent.includes("已删除") && removal.textContent.includes("勿重复删除"),"undated receipt settled automatically");
  undatedReceipt.finishedAt="2026-02-30T00:00:00Z";
  hit("核对本地回执",removal);
  await until(()=>!button("核对本地回执",removal).disabled && removal.textContent.includes("未能核实操作完成状态"),"invalid completion lost during readback");
  check(!button("结束核对",removal),"old permission survived contradictory evidence");
  undatedReceipt.finishedAt=fixedTime;
  hit("核对本地回执",removal);
  await until(()=>removal.textContent.includes("所选远端账号已删除"),"remote deletion outcome missing");
  check(removal.querySelector('[aria-label="逐条清理结果"]')?.textContent.includes("已删除") &&
    !one(".policy-pending-id"),"confirmed receipt lost its account result");
  check(mutations.slice(beforeDelete).join()==="POST targets/sub2api/delete-account" && button("查看本次记录",removal),"remote deletion not bound to a single confirmed action");
  removal.querySelector("summary").click();
  sub2ObservationOverride=null; await reloadStatus("sub2api");
  await until(()=>observed()?.textContent.includes("110%"),"sum over 100% not displayed");
  const beforeDraft=mutations.length;
  hit("编辑策略");
  const quantity=()=>document.querySelector('input[name="targetCount"]');
  await until(()=>quantity()?.offsetWidth>0,"editor did not open");
  check(quantity().getAttribute("aria-label")==="目标可用 OAuth 账号数" && policyEditor().querySelector('[name="cleanupEnabled"]')?.checked &&
    policyEditor().textContent.includes("HTTP 401、402、403 或 429") && !policyEditor().textContent.includes("含停用记录"),
    "Sub2API policy editor lost cleanup codes or counts unavailable accounts");
  const advanceInput = name => policyEditor().querySelector('[name="' + name + '"]');
  check(!advanceInput("advanceEnabled").checked && advanceInput("lifetimeMinutes").value === "" &&
    advanceInput("leadMinutes").value === "" && advanceInput("advancePercent").value === "50" &&
    advanceInput("lifetimeMinutes").disabled, "old policy acquired an enabled prediction or invented a lifetime");
  inputValue(scopeSelect(),"project"); inputValue(quantity(),"15");
  await until(()=>!button("保存策略").disabled,"draft not editable");
  hit("收起编辑"); await until(()=>button("编辑策略"),"editor did not collapse");
  check(policySummary().textContent.includes("有未保存的修改") && policySummary().textContent.includes("不限来源") && !policySummary().textContent.includes("仅当前项目上传"),"collapsed draft relabeled saved summary");
  check(button("执行补充").disabled && mutations.length===beforeDraft,"editing triggered remote work");
  hit("库存"); await until(()=>dialog(),"leaving the policy view did not guard the collapsed draft"); hit("取消",dialog());
  await until(()=>!dialog(),"draft guard did not close"); checkTarget("Sub2API");
  hit("编辑策略"); await until(()=>quantity()?.value==="15","draft was lost");
  policies.sub2api.revision++; policies.sub2api.targetCount=12;
  hit("读取本地状态"); await until(()=>policyEditor().textContent.includes("草稿已保留"),"conflict missing");
  check(quantity().value==="15" && button("保存策略").disabled,"conflicting draft could save");
  hit("放弃草稿"); await until(()=>quantity().value==="12","discard did not load latest");
  const cooldown = byLabel("两轮补充间隔");
  const limits = cooldown.closest("details");
  check(limits && !limits.open, "advanced schedule expanded by default");
  limits.querySelector("summary").click();
  check(limits.open && cooldown.offsetWidth > 0, "schedule limit cannot be edited");
  const reviewToggle = byLabel("上传前复核"), reviewCount = byLabel("额外复核次数"), reviewInterval = byLabel("复核间隔");
  check(reviewToggle && !reviewToggle.checked && reviewCount?.value === "1" && reviewInterval?.value === "10" && reviewCount.disabled,
    "older policy did not retain the disabled default review");
  reviewToggle.click();
  inputValue(reviewCount, "10"); inputValue(reviewInterval, "60");
  await until(()=>button("保存策略").disabled && policyEditor().textContent.includes("300 秒"),"review wait budget was not enforced");
  inputValue(reviewCount, "2"); inputValue(reviewInterval, "10");
  await until(()=>!button("保存策略").disabled,"valid per-upload review was rejected");
  inputValue(scopeSelect(),"project"); inputValue(cooldown,"0"); inputValue(quantity(),"14");
  const beforeConnectionRead=mutations.length;
  sub2AddressGeneration++;
  await reloadStatus("sub2api");
  await until(()=>one(".policy-target-url")?.textContent===extendedSub2Connection.baseUrl,"extended service address missing");
  check(byLabel("服务配置号池").textContent.includes("#10019"),"long group list is incomplete");
  checkTargetToolbar(true);
  checkNoConnectionRebind();
  check(quantity().value==="14" && button("保存策略").disabled && policyEditor().textContent.includes("草稿已保留") && mutations.length===beforeConnectionRead,
    "service configuration change lost the draft or silently rebound it");
  hit("已核对当前连接");
  await until(()=>!button("保存策略").disabled && !button("已核对当前连接"),"connection review did not keep the draft editable");
  check(mutations.length===beforeConnectionRead && quantity().value==="14","connection review submitted or changed the draft");
  hit("保存策略"); await until(()=>policyEditor().textContent.includes("策略已保存并读回确认"),"save readback missing");
  check(policies.sub2api.preUploadReview?.enabled && policies.sub2api.preUploadReview.count === 2 &&
    policies.sub2api.preUploadReview.intervalSeconds === 10 && !policies.cpa.preUploadReview &&
    policySummary().textContent.includes("每条额外复核 2 次，每次间隔 10 秒"),"review settings were not saved per target");
  check(policies.sub2api.cooldownMinutes===0 && policies.sub2api.sourceScope==="project" && policies.sub2api.targetCount===14 &&
    policies.sub2api.configRevision===connection("sub2api").revision && policies.sub2api.cleanupEnabled===true && policySummary().textContent.includes("无冷却"),"saved rules did not use the current service configuration or preserve cleanup selection");
  check(policies.sub2api.advanceEnabled === false && policies.sub2api.lifetimeMinutes === 0 &&
    policies.sub2api.leadMinutes === 0 && policies.sub2api.advancePercent === 50,
    "saving an older policy was blocked by unset lifetime or lost the default percentage");

  // This condition stands on its own, keeps a shared floored limit, and recovers
  // a committed save without resubmitting when its acknowledgement is lost.
  advanceInput("advanceEnabled").click();
  await until(() => !advanceInput("lifetimeMinutes").disabled && button("保存策略").disabled,
    "enabling advance accepted an unspecified lifetime");
  check(advanceInput("lifetimeMinutes").validity.valueMissing && advanceInput("leadMinutes").validity.valueMissing,
    "the custom time inputs are not required when enabled");
  check(policyEditor().textContent.includes("全部实际失效或确认移除") && !policyEditor().textContent.includes("移出范围后"),
    "advance editor releases a batch merely because the visible scope changes");
  inputValue(advanceInput("lifetimeMinutes"), "120");
  inputValue(advanceInput("leadMinutes"), "120");
  await until(() => policyEditor().textContent.includes("小于预计存活时长"), "invalid lead time has no explanation");
  check(button("保存策略").disabled, "lead time equal to lifetime was accepted");
  inputValue(advanceInput("leadMinutes"), "20");
  inputValue(quantity(), "2");
  advanceInput("countEnabled").click(); advanceInput("quotaEnabled").click();
  await until(() => !button("保存策略").disabled && one(".inventory-rule-advance-limit strong")?.textContent === "1",
    "advance-only condition or the 2 × 50% shared limit is wrong");
  inputValue(quantity(), "1");
  await until(() => one(".inventory-rule-advance-limit").textContent.includes("当前设置不会提前上传") &&
    one(".inventory-rule-advance-limit strong").textContent === "0", "one account at 50% rounded up");
  inputValue(quantity(), "2");
  const beforeAdvanceSave = mutations.length;
  losePolicyResponse = true;
  hit("保存策略");
  await until(() => policies.sub2api.advanceEnabled && !button("执行补充").disabled &&
    policyEditor().textContent.includes("策略已保存并读回确认"), "committed advance settings were not recovered");
  check(mutations.slice(beforeAdvanceSave).join() === "PUT targets/sub2api/policy" &&
    policies.sub2api.lifetimeMinutes === 120 && policies.sub2api.leadMinutes === 20 &&
    policies.sub2api.advancePercent === 50 && policies.sub2api.countEnabled === false && policies.sub2api.quotaEnabled === false &&
    savedCount("按上传时间提前补充") === "1", "advance save was replayed or did not preserve the requested fields");
  root.unmount(); root = mount();
  await until(() => stock(), "inventory did not remount after advance policy save");
  hit("策略设置");
  await until(() => savedCount("按上传时间提前补充") === "1", "saved advance summary did not survive remount");
  check(policySummary().textContent.includes("预计存活 120 分钟") && policySummary().textContent.includes("提前 20 分钟") &&
    !byLabel("远端观察").textContent.includes("补充条件均已关闭") && document.documentElement.scrollWidth <= innerWidth + 1,
    "advance-only policy appeared disabled or the saved policy overflowed");
  hit("编辑策略");
  await until(() => advanceInput("advanceEnabled")?.checked && advanceInput("lifetimeMinutes").value === "120",
    "advance draft did not load the saved policy");
  advanceInput("advanceEnabled").click(); advanceInput("countEnabled").click(); advanceInput("quotaEnabled").click();
  inputValue(quantity(), "14");
  await until(() => !button("保存策略").disabled, "advance could not be disabled");
  hit("保存策略");
  await until(() => policies.sub2api.advanceEnabled === false && !button("执行补充").disabled,
    "disabling advance did not settle");
  check(policies.sub2api.lifetimeMinutes === 120 && policies.sub2api.leadMinutes === 20 &&
    policies.sub2api.quotaEnabled && policies.sub2api.countEnabled, "disabling advance discarded times or other conditions");
  const cleanupSwitch=policyEditor().querySelector('[name="cleanupEnabled"]');
  cleanupSwitch.closest("details").querySelector("summary").click();
  cleanupSwitch.click();
  await until(()=>!button("保存策略").disabled,"cleanup switch could not be edited");
  hit("保存策略"); await until(()=>policies.sub2api.cleanupEnabled===false && policyEditor().textContent.includes("策略已保存并读回确认"),"cleanup disable was not saved");
  check(button("执行清理").disabled,"disabled cleanup still allowed an execution");
  cleanupSwitch.click();
  await until(()=>!button("保存策略").disabled,"cleanup enable draft unavailable");
  hit("保存策略"); await until(()=>policies.sub2api.cleanupEnabled===true && !button("执行清理").disabled,"cleanup enable was not saved");
  hit("收起编辑");
  const automaticCleanup=byLabel("远端清理");
  if (!automaticCleanup.open) automaticCleanup.querySelector("summary").click();
  const cleanupRows=[401,402,403,429].map((upstreamStatus,index)=>({remoteId:String(51+index),upstreamStatus,outcome:"planned",code:"cleanup_plan_ready"}));
  const cleanupEmail="cleanup-"+"x".repeat(180)+"@example.invalid";
  Object.assign(cleanupRows[0],{email:cleanupEmail,accountName:"editable display name"});
  cleanupRows[1].accountName="named-cleanup-account";
  const cleanupObservation={records:[{remoteId:"53",email:"historical-cleanup@example.invalid",account:{name:"older display name"}}]};
  const cleanupIdentities=[cleanupEmail,"named-cleanup-account","historical-cleanup@example.invalid","远端账号 #54"];
  function checkCleanupIdentities(container) {
    cleanupRows.forEach((row,index)=>{
      const item=container.querySelector('[data-remote-id="'+row.remoteId+'"]');
      check(item?.querySelector("bdi")?.textContent===cleanupIdentities[index] &&
        item.textContent.includes("远端账号 #"+row.remoteId) && item.textContent.includes("账号错误 HTTP "+row.upstreamStatus),
        "cleanup did not retain the account identity, ID and trigger together");
    });
  }
  nextCleanup={code:"cleanup_plan_ready",planned:4,pending:0,initialObservation:cleanupObservation,cleanupResults:cleanupRows};
  const beforeCleanup=mutations.length;
  await until(()=>!button("预览清理",automaticCleanup)?.disabled,"cleanup preview remained busy");
  hit("预览清理",automaticCleanup);
  await until(()=>automaticCleanup.textContent.includes("预计清理 4 条") && automaticCleanup.querySelector('[aria-label="逐条清理结果"]'),"automatic cleanup preview missing");
  check(automaticCleanup.querySelector('[aria-label="要删除的远端账号"]').value==="" &&
    mutations.slice(beforeCleanup).join()==="POST targets/sub2api/cleanup-preview" &&
    cleanupRows.every(row=>automaticCleanup.textContent.includes("账号错误 HTTP "+row.upstreamStatus)),
    "cleanup preview required a manual selection, lost codes, or dispatched cleanup");
  checkCleanupIdentities(automaticCleanup);
  nextCleanup={code:"cleanup_limit",planned:1,pending:0,initialObservation:cleanupObservation,
    cleanupResults:cleanupRows.map((row,index)=>({...row,...(index ? {outcome:"not_sent",code:"cleanup_limit_deferred"} : {})}))};
  await until(()=>!button("预览清理",automaticCleanup)?.disabled,"cleanup preview remained busy");
  hit("预览清理",automaticCleanup);
  await until(()=>automaticCleanup.querySelector('[data-remote-id="52"]')?.textContent.includes("本轮未处理"),"cleanup limit silently omitted the deferred account");
  check(automaticCleanup.querySelector('[data-remote-id="52"]').textContent.includes("下轮巡检") &&
    mutations.slice(beforeCleanup).every(value=>value==="POST targets/sub2api/cleanup-preview"),
    "deferred cleanup did not explain the next step or preview dispatched a mutation");
  checkCleanupIdentities(automaticCleanup);
  nextCleanup={code:"cleanup_evidence_unavailable",planned:0,pending:0};
  await until(()=>!button("预览清理",automaticCleanup)?.disabled,"cleanup preview remained busy");
  hit("预览清理",automaticCleanup);
  await until(()=>automaticCleanup.textContent.includes("账号响应未提供可核实的错误状态码"),"missing cleanup evidence not actionable");
  check(!automaticCleanup.textContent.includes("预计清理 0 条"),"missing evidence became a successful zero plan");
  nextCleanup={code:"cleanup_verification_pending",planned:4,pending:1,cleanupDispatched:3,cleaned:1,initialObservation:cleanupObservation,
    observation:{records:[]},cleanupResults:cleanupRows.map((row,index)=>({...row,
    outcome:["deleted","rejected","unknown","not_sent"][index],code:["delete_confirmed","management_forbidden","delete_unknown","cleanup_account_changed"][index],httpStatus:[200,403,503,0][index]}))};
  loseCleanupResponse=true;
  const beforeCleanupSend=mutations.length;
  await until(()=>!button("执行清理",automaticCleanup)?.disabled,"cleanup execution remained busy");
  hit("执行清理",automaticCleanup);
  await until(()=>button("核对本地回执",automaticCleanup) && !button("核对本地回执",automaticCleanup).disabled,"lost cleanup response missing original receipt lookup");
  check(button("执行清理",automaticCleanup).disabled,"unknown cleanup response allowed another submission");
  hit("核对本地回执",automaticCleanup);
  await until(()=>automaticCleanup.querySelector('[aria-label="逐条清理结果"]')?.children.length===4,"original cleanup receipt was not restored");
  const cleanupResults=automaticCleanup.querySelector('[aria-label="逐条清理结果"]');
  check(cleanupResults.textContent.includes("已删除") && cleanupResults.textContent.includes("删除被拒绝") &&
    cleanupResults.textContent.includes("删除结果待核实") && cleanupResults.textContent.includes("未发送删除") &&
    cleanupResults.textContent.includes("账号错误 HTTP 429") && cleanupResults.textContent.includes("删除接口 HTTP 403") &&
    mutations.slice(beforeCleanupSend).join()==="POST targets/sub2api/cleanup", "cleanup readback lost per-account outcomes or resent deletion");
  checkCleanupIdentities(cleanupResults);
  async function previewResult(receipt, expected) {
    // Receipt details can render before the target status reread releases
    // the next operation. Do not click through that real disabled state.
    await until(() => {
      const control = button("预览补充计划",policySummary());
      return control && !control.matches(":disabled");
    }, "preview remained unavailable after " + (runs.at(-1)?.action || "local status"));
    nextPreview = receipt;
    const before = statusReads[targetSelect().value];
    hit("预览补充计划",policySummary());
    const result = await until(() => {
      const result = inlinePreview();
      return statusReads[targetSelect().value] > before && !button("预览补充计划",policySummary()).disabled && result?.getBoundingClientRect().height > 0 &&
        expected.test(result.innerText) && result;
    }, "missing preview inside the saved policy for " + receipt.code);
    const feedback = previewFeedback();
    check(document.activeElement === feedback && one("#inventory-tab-policies").getAttribute("aria-selected") === "true",
      "preview did not move focus to its result in policy settings");
    check(policySummary().querySelector(".policy-saved-heading").getBoundingClientRect().bottom <= feedback.getBoundingClientRect().top + 1 &&
      feedback.getBoundingClientRect().bottom <= policySummary().querySelector(".policy-saved-grid").getBoundingClientRect().top + 1,
      "preview did not appear between the saved policy heading and rules");
    check(!button("预览补充计划",byLabel("手动操作")) && !byLabel("手动操作").querySelector('[aria-label="本次补充预览"]'),
      "manual operations duplicated the preview controls or result");
    return result;
  }
  let result = await previewResult({code:"inventory_limited", planned:2, trigger:"count_low"}, /2\s*条/);
  check(result.innerText.includes("库存") && button("查看库存",result) && button("查看本次记录") && one("#inventory-tab-policies").getAttribute("aria-selected")==="true",
    "partial preview did not explain its inventory limit on the policy tab");
  await reloadStatus("sub2api");
  check(/2\s*条/.test(inlinePreview()?.innerText),"reading unchanged settings dismissed this preview");
  result = await previewResult({code:"inventory_empty", planned:0, trigger:"count_low", stockShortfall:{total:3,pending:1,paused:1}}, /0\s*条/);
  check(result.innerText.includes("本轮本地库存 3 条") && result.innerText.includes("待启用 1 条") && result.innerText.includes("已暂停 1 条") && !/2\s*条/.test(result.innerText),"empty inventory preview lost the reason or retained an earlier quantity");
  const beforeStockVisit = mutations.length;
  hit("查看库存",result);
  await until(()=>stock() && one("#inventory-tab-stock").getAttribute("aria-selected")==="true","stock shortcut did not open inventory");
  hit("策略设置");
  await until(()=>policySummary() && targetSelect().value==="sub2api" && !button("预览补充计划").disabled,"return from inventory lost the selected target");
  check(!inlinePreview() && mutations.length===beforeStockVisit,"stock shortcut submitted another operation or replayed the old preview");
  const pendingPreview = {code:"verification_pending", planned:0, pending:2};
  for (const reason of ["satisfied","count_satisfied_quota_unsupported"]) {
    result = await previewResult({...pendingPreview, observation:{complete:true, reason}}, /预计补充 0 条/);
    check(result.innerText.includes("达标") && result.innerText.includes("待核实操作 2 条"),
      "pending operations obscured a verified zero or disappeared from the preview");
  }
  for (const observation of [{complete:true, reason:"count_low"}, {complete:false, reason:"range_incomplete"}]) {
    result = await previewResult({...pendingPreview, observation}, /预计数量待核实/);
    check(!result.innerText.includes("预计补充 0 条") && result.innerText.includes("待核实操作 2 条"),
      "pending operations with an unresolved deficit yielded a confirmed zero");
  }
  result = await previewResult({code:"management_unauthorized", planned:0}, /管理密钥/);
  check(!/0\s*条/.test(result.innerText),"failed observation displayed a calculated zero");
  result = await previewResult({code:"plan_ready", planned:undefined, trigger:"count_low"}, /\S/);
  check(!/\d+\s*条/.test(result.innerText) && !result.innerText.includes("管理密钥"),"missing preview quantity was invented or the previous failure persisted");
  policies.sub2api.revision++;
  await reloadStatus("sub2api");
  await until(()=>!inlinePreview(),"old preview survived a saved policy revision change");
  nextPreview = {code:"plan_ready", planned:3, trigger:"count_low"};
  losePreviewResponse = true;
  const beforeLostPreview = mutations.length;
  hit("预览补充计划",policySummary());
  await until(()=>button("核对本地回执",policySummary()) && !button("核对本地回执",policySummary()).disabled,
    "lost preview did not offer receipt recovery inside the saved policy");
  check(!inlinePreview(),"lost response displayed an unconfirmed preview");
  hit("核对本地回执",policySummary());
  await until(()=>/3\s*条/.test(inlinePreview()?.innerText) && button("查看本次记录",policySummary()) && !button("执行补充").disabled,
    "verified preview and history shortcut were not shown inside the saved policy");
  check(mutations.slice(beforeLostPreview).join()==="POST targets/sub2api/preview","recovering the preview issued another action");
  check(!byLabel("最近操作回执") && !one(".inventory-run"),"preview rendered another receipt card in policy settings");
  check(!mutations.some(path=>path.endsWith("/execute")),"preview dispatched");
  holdExecute=true; hit("执行补充"); await until(()=>releaseExecute,"execute did not begin");
  check(!inlinePreview(),"starting execution retained the preview of an earlier operation");
  check(!targetSelect().disabled && !button("编辑策略").disabled && button("取消本轮执行"),
    "policy execution prevented cancellation, target switching, or draft editing");
  hit("取消本轮执行");
  await until(()=>button("核对本地回执"),"lost response not isolated");
  check(button("执行补充").disabled,"lost response allowed replay");
  const lostId=runs.at(-1).operationId;
  root.unmount(); root=mount();
  await until(()=>stock(),"stock did not remount with an outstanding policy run");
  hit("策略设置"); await until(()=>policySummary(),"saved policy did not remount");
  check(button("核对本地回执") && button("执行补充").disabled && one(".policy-pending-id code")?.textContent===lostId,
    "remount lost the original execution ID and enabled another execution");
  hit("核对本地回执"); await until(()=>one(".inventory-page").textContent.includes("操作已受理，等待最终回执"),"ongoing response treated as final");
  for (const message of ["本地回执的条数或内容不符","本地回执的条数或内容不符","本地回执与原操作的编号或版本不符",
      "未能核实操作完成状态","尚未找到原操作编号","本地回执的条数或内容不符"]) {
    await until(()=>button("核对本地回执") && !button("核对本地回执").disabled,"receipt read stuck");
    const before=receiptReads;
    hit("核对本地回执");
    await until(()=>receiptReads===before+1 && one(".inventory-page").textContent.includes(message) &&
      button("核对本地回执") && !button("核对本地回执").disabled,"contradictory return settled an operation");
    check(button("执行补充").disabled && one(".policy-pending-id code")?.textContent===lostId,"invalid read enabled a second operation");
    check(Boolean(button("结束核对"))===(message==="尚未找到原操作编号"),"conflicting receipt allowed ending the check");
  }
  hit("核对本地回执");
  await until(()=>one(".inventory-page").textContent.includes("已核对本次操作回执"),"final receipt not reconciled");
  check(mutations.filter(path=>path.endsWith("/execute")).length===1,"execute replayed");
  async function executeWithoutReceipt() {
    loseExecuteBeforeCommit=true;
    await until(()=>!button("执行补充").disabled,"execution is still busy");
    hit("执行补充");
    await until(()=>button("核对本地回执") && !button("核对本地回执").disabled,"missing execution could not be looked up");
    return one(".policy-pending-id code").textContent;
  }
  const missingId=await executeWithoutReceipt();
  sub2AddressGeneration++;
  await reloadStatus("sub2api");
  hit("核对本地回执");
  await until(()=>one(".inventory-page").textContent.includes("尚未找到原操作编号"),"missing receipt was treated as final");
  check(one(".policy-pending-id code")?.textContent===missingId && button("执行补充").disabled && button("结束核对"),
    "changing the connection left an unresolvable receipt blocking the target");
  const writesBeforeEnding=mutations.length;
  holdReceipt=true;
  hit("核对本地回执");
  await until(()=>delayedReceipt && button("结束等待"),"stalled policy receipt trapped the user");
  check(!button("结束核对") && !delayedReceipt.signal.aborted && button("执行补充").disabled, "an older empty page still authorized ending the check");
  hit("结束等待");
  await until(()=>button("核对本地回执") && one(".inventory-page").textContent.includes("已停止读取本地回执"),"receipt check did not stop");
  const pendingKey="tosub2.inventory.policy-run.sub2api";
  const expected=JSON.parse(sessionStorage.getItem(pendingKey));
  check(expected.id===missingId && !expected.canEnd && !expected.missing && !expected.interrupted && delayedReceipt.signal.aborted && !button("结束核对") &&
    button("执行补充").disabled && one(".policy-pending-id code")?.textContent===missingId, "stopped receipt check released the original operation");
  delayedReceipt.resolve(json({items:[{...expected,operationId:expected.id,at:fixedTime,finishedAt:fixedTime,code:"satisfied"}],total:1}));
  await delay(); await delay();
  check(!button("结束核对") && button("执行补充").disabled && one(".policy-pending-id code")?.textContent===missingId &&
    one(".inventory-page").textContent.includes("已停止读取本地回执") && writesBeforeEnding===mutations.length, "late receipt replaced a newer check");
  hit("核对本地回执");
  await until(()=>button("结束核对") && !button("核对本地回执")?.disabled, "explicit receipt retry was blocked");
  hit("结束核对");
  await until(()=>!button("执行补充").disabled && !one(".policy-pending-id"),"ending a missing receipt check did not release the current target");
  check(one(".inventory-page").innerText.includes(missingId) && mutations.length===writesBeforeEnding && !runs.some(row=>row.operationId===missingId),
    "ending a receipt check repeated the execution or invented a confirmed run");
  await previewResult({code:"satisfied",planned:0}, /预计补充 0 条/);
  check(runs.at(-1).operationId!==missingId && runs.at(-1).configRevision===connection("sub2api").revision &&
    mutations.slice(writesBeforeEnding).join()==="POST targets/sub2api/preview","new preview reused the missing execution or its previous connection");
  const observedRunId=await executeWithoutReceipt();
  hit("核对本地回执");
  await until(()=>button("结束核对") && !button("刷新远端观察").disabled,"missing original execution could not be checked against the current target");
  const beforeObserver=mutations.length;
  hit("刷新远端观察");
  await until(()=>one(".inventory-page").textContent.includes("已刷新远端观察") && button("查看本次记录"),"fresh observation did not return");
  const observerId=runs.at(-1).operationId;
  check(button("执行补充").disabled && one(".policy-pending-id code")?.textContent===observedRunId && button("结束核对"),
    "fresh counts settled an execution whose receipt is missing");
  hit("查看本次记录");
  await until(()=>one(".rf-active-filter code"),"original execution's history did not open");
  check(one(".rf-active-filter code").textContent===observedRunId && observerId!==observedRunId &&
    mutations.slice(beforeObserver).join()==="POST targets/sub2api/observe","observation replaced the execution's original receipt ID");
  hit("策略设置"); await until(()=>policySummary() && targetSelect().value==="sub2api","return to policy failed after checking original history");
  targetChoice("CPA"); await until(()=>policySummary()?.textContent.includes("不限来源"),"target scope leaked");
  check(!one(".policy-pending-id") && !button("执行补充").disabled,"missing Sub2API receipt blocked CPA");
  const beforeOtherReceipt=mutations.length;
  hit("查看 Sub2API 待核实回执");
  await until(()=>one(".rf-active-filter code")?.textContent===observedRunId,"other target's pending receipt did not open");
  hit("策略设置");
  await until(()=>savedCount("正常凭证数量")==="1","reading the other receipt switched the automatic target");
  check(automaticTarget.target==="sub2api" && mutations.length===beforeOtherReceipt,"reading another target's evidence changed the selection");
  targetChoice("Sub2API"); await until(()=>one(".policy-pending-id code")?.textContent===observedRunId,"target switch lost the original missing execution");
  root.unmount(); root=mount();
  await until(()=>stock(),"stock did not remount after observation");
  hit("策略设置");
  await until(()=>one(".policy-pending-id code")?.textContent===observedRunId && button("结束核对"),"remount lost the missing execution or how to end the check");
  const storedRun = JSON.parse(sessionStorage.getItem(pendingKey));
  check(storedRun?.id===observedRunId && storedRun.canEnd===true,"missing receipt was not persisted");
  for (const [fields,canEnd] of [[{canEnd:false,missing:true},false],[{canEnd:"true"},false],
      [{canEnd:undefined,interrupted:true},true],[{canEnd:undefined,missing:true},true]]) {
    root.unmount();
    sessionStorage.setItem(pendingKey,JSON.stringify({...storedRun,...fields}));
    root=mount();
    await until(()=>stock(),"stock did not remount with stored receipt flags");
    hit("策略设置");
    await until(()=>one(".policy-pending-id code")?.textContent===observedRunId && policySummary(),"stored execution did not return");
    check(Boolean(button("结束核对"))===canEnd && button("执行补充").disabled,"stale or legacy receipt flag restored incorrectly");
  }
  const removeKey = Storage.prototype.removeItem;
  let failedRemoval=false;
  try {
    Storage.prototype.removeItem = function(key) {
      if (key===pendingKey) { failedRemoval=true; throw new Error("storage unavailable"); }
      return removeKey.call(this,key);
    };
    hit("结束核对");
    await until(()=>!button("执行补充").disabled && !one(".policy-pending-id"),"explicitly ending the check did not release the target");
  } finally { Storage.prototype.removeItem=removeKey; }
  check(failedRemoval && sessionStorage.getItem(pendingKey),"failed storage cleanup was not exercised");
  hit("库存"); await until(()=>stock(),"stock did not reopen");
  hit("策略设置"); await until(()=>policySummary() && button("执行补充"),"policy did not reopen");
  check(!one(".policy-pending-id") && !button("执行补充").disabled,"a cleared policy receipt returned after failed storage cleanup");
  sessionStorage.removeItem(pendingKey);
  check(mutations.slice(beforeObserver).join()==="POST targets/sub2api/observe",
    "checking or ending the original operation caused an extra write");
  targetChoice("CPA"); await until(()=>policySummary()?.textContent.includes("不限来源"),"CPA policy did not reopen");
  const beforeCPARead=mutations.length;
  cpaAddressGeneration=2; await reloadStatus("cpa");
  checkNoConnectionRebind();
  check(!button("执行补充").disabled && !button("刷新远端观察").disabled && mutations.length===beforeCPARead,
    "configured CPA required a second connection save");
  hit("编辑策略"); await until(()=>scopeSelect()?.offsetWidth>0,"editor unavailable");
  const cleanupMaster=()=>policyEditor().querySelector('[name="cleanupEnabled"]');
  cpaRule().closest("details").querySelector("summary").click();
  check(!cleanupMaster().checked && !cpaRule().checked && !cpaRule().disabled,"CPA cleanup mode depended on the master switch");
  inputValue(quantity(),"9"); cpaRule().click();
  await until(()=>!button("保存策略").disabled,"rules save unavailable");
  // An older server may accept the document while omitting the new selection.
  omitCPACleanupModeOnSave=true;
  hit("保存策略");
  const adopt=await until(()=>button("采用当前保存版本 "+policies.cpa.revision),"missing cleanup mode was falsely accepted as a readback");
  check(!policyEditor().textContent.includes("策略已保存并读回确认") && !policies.cpa.cpaCleanupMode,
    "a missing CPA mode confirmed upstream-status cleanup");
  check(!policyEditor().textContent.includes("正在读回") && policyEditor().textContent.includes("当前保存版本与提交内容不符"),
    "mismatched policy readback still claimed progress");
  adopt.click();
  await until(()=>!cpaRule().checked && !cpaRule().disabled,"could not adopt the terminal-only server policy");
  cpaRule().click();
  await until(()=>!button("保存策略").disabled,"CPA cleanup switch did not enable a save");
  hit("保存策略");
  await until(()=>policyEditor().textContent.includes("策略已保存并读回确认") && policies.cpa.cpaCleanupMode==="upstream_status" &&
    savedCPARule()?.includes("401、402、403、429"),"CPA upstream-status rule was not saved and read back");
  const cpaCleanup=byLabel("远端清理");
  cpaCleanup.querySelector("summary").click();
  check(cpaCleanup.open && button("执行清理",cpaCleanup).disabled && !button("预览清理",cpaCleanup).disabled &&
    cpaCleanup.innerText.includes("429") && cpaCleanup.innerText.includes("临时限流不删除") && cpaCleanup.innerText.includes("额度耗尽") && cpaCleanup.innerText.includes("同一代"),
    "CPA cleanup did not explain the active rule or allow preview with cleanup disabled");
  const beforeCPACleanupPreview=mutations.length;
  nextCleanup={code:"cleanup_plan_ready",planned:1,pending:0,cleanupResults:[
    {remoteId:"cpa-limited.json",email:"limited@example.invalid",upstreamStatus:429,outcome:"planned",code:"cleanup_planned"}]};
  hit("预览清理",cpaCleanup);
  await until(()=>cpaCleanup.textContent.includes("本次预览未执行删除") && !button("预览清理",cpaCleanup).disabled,
    "preview with the CPA master switch off lost its receipt");
  check(cpaCleanup.textContent.includes("limited@example.invalid") && mutations.slice(beforeCPACleanupPreview).join()==="POST targets/cpa/cleanup-preview",
    "preview dispatched CPA cleanup or omitted the planned account");
  const beforeCPARemount=mutations.length, priorCPAReads=statusReads.cpa;
  root.unmount(); root=mount();
  await until(()=>stock(),"inventory did not remount for the CPA policy read");
  hit("策略设置");
  await until(()=>targetSelect()?.value==="sub2api" && !targetSelect().disabled,"browsing CPA silently saved a new target");
  targetChoice("CPA");
  await until(()=>savedCPARule()?.includes("401、402、403、429") && statusReads.cpa>priorCPAReads,"remount lost the saved CPA cleanup rule");
  hit("编辑策略"); await until(()=>scopeSelect()?.offsetWidth>0,"CPA editor did not reopen");
  cpaRule().closest("details").querySelector("summary").click();
  check(cpaRule().checked && !cleanupMaster().checked && button("执行清理").disabled && mutations.length===beforeCPARemount,
    "reading CPA cleanup settings changed the master switch or wrote remotely");
  cleanupMaster().click(); await until(()=>!button("保存策略").disabled,"CPA cleanup master switch did not enable a save");
  hit("保存策略");
  await until(()=>policyEditor().textContent.includes("策略已保存并读回确认") && !button("执行清理").disabled,
    "saved CPA master switch did not enable execution");
  await previewResult({code:"plan_ready", planned:4, trigger:"count_low"}, /4\s*条/);
  const savedCPA={...policies.cpa}, beforeChangedCPARead=mutations.length;
  cpaAddressGeneration=3; await reloadStatus("cpa");
  await until(()=>!inlinePreview(),"old preview survived a service connection change");
  checkNoConnectionRebind();
  check(!button("执行补充").disabled && !button("刷新远端观察").disabled && mutations.length===beforeChangedCPARead &&
    policies.cpa.revision===savedCPA.revision && policies.cpa.configRevision===savedCPA.configRevision,
    "new service configuration required rebinding or silently changed the saved rule");
  hit("收起编辑"); await until(()=>button("编辑策略"),"final collapse pending");
  await previewResult({code:"plan_ready", planned:1, trigger:"count_low"}, /1\s*条/);
  await until(()=>runs.at(-1)?.target==="cpa" && runs.at(-1)?.configRevision===connection("cpa").revision && !button("预览补充计划").disabled,
    "explicit preview did not use the current service connection");
  check(mutations.slice(beforeChangedCPARead).join()==="POST targets/cpa/preview","connection refresh performed unexpected writes");
  check(document.documentElement.scrollWidth<=innerWidth+1,"policy page overflows viewport");
  hit("编辑策略"); await until(()=>scopeSelect()?.offsetWidth>0,"final editor not visible");
  check(document.documentElement.scrollWidth<=innerWidth+1,"policy editor overflows viewport");
  check(!document.body.textContent.includes(secret),"private diagnostics disclosed");
  const latest=runs.at(-1), beforeHistory=mutations.length;
  hit("查看本次记录");
  const expanded=await until(()=>one(".rf-body"),"current record was not opened in history");
  check(one("#inventory-tab-runs").getAttribute("aria-selected")==="true" && document.querySelectorAll(".rf-item").length===1 &&
    one(".rf-active-filter code")?.textContent===latest.operationId && expanded.dataset.operationId===latest.operationId &&
    expanded.closest(".rf-item").querySelector(".rf-target").textContent==="CPA" && expanded.textContent.includes("预览已生成"),
    "history shortcut did not isolate and expand this target's preview");
  check(mutations.length===beforeHistory,"reading a saved preview repeated an operation");
  const eligibleRun={target:"sub2api",operationId:"eligible-history-run",action:"execute",code:"round_limit",at:fixedTime,finishedAt:fixedTime,
    policySnapshot:{...defaultPolicy,targetCount:3},initialObservation:{...eligibleObservation,observedRecords:3},
    observation:{...eligibleObservation,observedRecords:3,eligibleRecords:2}};
  runs.push(eligibleRun);
  inputValue(byLabel("记录目标"),"sub2api");
  inputValue(byLabel("按操作编号查找"),eligibleRun.operationId); hit("查找记录");
  const eligibleRow=await until(()=>one('.rf-item[data-operation-id="'+eligibleRun.operationId+'"]'),"new availability receipt did not load");
  eligibleRow.querySelector(".rf-row").click();
  const eligibleDetail=await until(()=>eligibleRow.querySelector(".rf-body"),"availability receipt did not open");
  const metricCells=kind=>[...eligibleDetail.querySelectorAll('[data-metric="'+kind+'"] td')];
  check(eligibleRow.querySelector(".rf-metrics").textContent.includes("可用 OAuth 账号2 条") &&
    eligibleDetail.querySelector('[data-metric="records"] th')?.textContent==="可见 OAuth 账号" &&
    metricCells("records")[0]?.textContent==="3 条" && metricCells("records")[1]?.textContent==="3 条" &&
    metricCells("count")[0]?.querySelector("span")?.textContent==="1 条" &&
    metricCells("count")[1]?.querySelector("span")?.textContent==="2 条" &&
    metricCells("count")[1]?.querySelector("small")?.textContent==="未达标 · 还差 1 条",
    "receipt history conflated availability with visible totals or lost an availability-only change");
  runs.push({...eligibleRun,operationId:"unsupported-cleanup-run",action:"cleanup-preview",code:"cleanup_unsupported",planned:0});
  inputValue(byLabel("按操作编号查找"),"unsupported-cleanup-run"); hit("查找记录");
  const unsupportedRow=await until(()=>one('.rf-item[data-operation-id="unsupported-cleanup-run"]'),"unsupported cleanup receipt did not load");
  unsupportedRow.querySelector(".rf-row").click();
  await until(()=>unsupportedRow.querySelector(".rf-body"),"unsupported cleanup receipt did not open");
  check(unsupportedRow.textContent.includes("自动清理不支持") && unsupportedRow.textContent.includes("手动删除所选账号") &&
    !unsupportedRow.textContent.includes("预计清理 0 条"),"unsupported cleanup was presented as a successful zero-item plan");
  const cleanupHistory=runs.findLast(row=>row.action==="cleanup");
  inputValue(byLabel("按操作编号查找"),cleanupHistory.operationId); hit("查找记录");
  const cleanupHistoryRow=await until(()=>one('.rf-item[data-operation-id="'+cleanupHistory.operationId+'"]'),"cleanup history not found");
  cleanupHistoryRow.querySelector(".rf-row").click();
  const cleanupDetail=await until(()=>cleanupHistoryRow.querySelector('[aria-label="本轮清理回执"]'),"cleanup history per-account receipts missing");
  checkCleanupIdentities(cleanupDetail);
  check(cleanupDetail.querySelectorAll("li").length===4 && cleanupRows.every(row=>cleanupDetail.textContent.includes("账号错误 HTTP "+row.upstreamStatus)) &&
    cleanupDetail.textContent.includes("不会自动重发删除") && document.documentElement.scrollWidth<=innerWidth+1,
    "cleanup history lost error codes, recovery instructions, or overflowed");
  const deletion = runs.find(row=>row.action==="delete-account");
  for (const [name,changes] of [["conflict",{cleaned:0}],["pending",{pending:1}],
      ["outcome",{cleanupResults:[{...deletion.cleanupResults[0],outcome:"unknown"}]}],
      ["legacy",{cleanupResults:undefined,selectedAt:undefined,finishedAt:undefined}],
      ["legacy-dated",{cleanupResults:undefined,selectedAt:undefined}],["undated",{finishedAt:undefined}],
      ["dated",{}],["invalid-date",{finishedAt:"2026-02-30T00:00:00Z"}],
      ["unknown",{finishedAt:undefined,cleaned:0,pending:1,code:"delete_unknown",
        cleanupResults:[{...deletion.cleanupResults[0],outcome:"unknown",code:"delete_unknown"}]}],
      ["unsent",{finishedAt:undefined,cleaned:0,code:"delete_unsent",
        cleanupResults:[{...deletion.cleanupResults[0],outcome:"not_sent",code:"not_attempted"}]}]]) {
    const operationId="selected-deletion-"+name;
    const sample={...deletion,...changes,operationId};
    if (sample.cleanupResults) sample.cleanupResults=sample.cleanupResults.map(row=>({...row,operationId}));
    runs.push(sample);
    inputValue(byLabel("按操作编号查找"),operationId); hit("查找记录");
    const row=await until(()=>one('.rf-item[data-operation-id="'+operationId+'"]'),"selected deletion did not load");
    row.querySelector(".rf-row").click();
    const detail=await until(()=>row.querySelector(".rf-body"),"selected deletion did not open");
    const result=row.querySelector(".rf-status");
    if (["legacy","legacy-dated","undated","dated"].includes(name)) {
      check(result.textContent==="所选远端账号已删除" &&
        detail.textContent.includes("远端账号 #31"),"legacy deletion no longer readable");
      const undated=sample.finishedAt===undefined;
      check(result.dataset.tone===(undated ? "low" : "good") &&
        row.querySelector(".rf-metrics").textContent.includes("完成时间待核实")===undated &&
        detail.textContent.includes("旧回执缺少完成时间")===undated &&
        detail.textContent.includes("勿重复删除")===undated && detail.textContent.includes(operationId),
        "history lost the completion boundary for "+name);
      if (sample.cleanupResults) check(detail.querySelector('[aria-label="逐条清理结果"]')?.textContent.includes("已删除"),
        "recovered cleanup evidence disappeared");
    } else if (name==="unknown" || name==="unsent") {
      check(result.textContent===(name==="unknown" ? "删除结果待核实" : "删除请求未发送") &&
        result.dataset.tone==="low" && !row.textContent.includes("已删除") &&
        detail.querySelector('[aria-label="逐条清理结果"] strong')?.textContent===(name==="unknown" ? "删除结果待核实" : "未发送删除"),
        "interruption lost its per-account outcome for "+name);
    } else if (name==="invalid-date") {
      check(result.dataset.tone==="unknown" && !row.textContent.includes("已删除") &&
        detail.textContent.includes("完成时间无效") && !detail.querySelector('[aria-label="逐条清理结果"]'),
        "an invalid completion date confirmed a deletion");
    } else {
      check(row.querySelector(".rf-status").textContent==="删除回执待核实" &&
        !row.textContent.includes("已删除") && detail.textContent.includes(operationId) &&
        detail.textContent.includes("勿重复删除"),"conflicting deletion appeared successful in history");
    }
  }
  check(mutations.length===beforeHistory,"reading availability or cleanup receipts performed a write");
  const combinedRun={...eligibleRun,action:"auto-maintain",operationId:"combined-success-run",code:"automatic_complete",nextInspectionAt:"2026-11-24T01:05:00Z",
    planned:1,dispatched:1,accepted:1,pending:0,remaining:0,cleanupDispatched:1,cleaned:1,
    cleanupStage:{code:"cleanup_complete",planned:1,dispatched:1,accepted:0,cleaned:1,pending:0,remaining:0},
    replenishStage:{code:"satisfied",planned:1,dispatched:1,accepted:1,cleaned:0,pending:0,remaining:0},
    cleanupResults:[{remoteId:"91",email:"removed@example.invalid",upstreamStatus:429,outcome:"deleted",code:"delete_confirmed"}],
    results:[{id:"replacement-local-id",state:"verified",outcome:"saved",code:"remote_verified"}]};
  async function combinedHistory(receipt) {
    runs.push(receipt);
    inputValue(byLabel("按操作编号查找"),receipt.operationId); hit("查找记录");
    const row=await until(()=>one('.rf-item[data-operation-id="'+receipt.operationId+'"]'),"combined receipt did not load");
    row.querySelector(".rf-row").click();
    await until(()=>row.querySelector('[aria-label="本轮清理与补号"]'),"combined stages did not open");
    check(document.querySelectorAll(".rf-item").length===1 && row.querySelector(".rf-action").textContent==="自动巡检" &&
      row.querySelectorAll('[aria-label="清理阶段"]').length===1 && row.querySelectorAll('[aria-label="补号阶段"]').length===1 &&
      document.documentElement.scrollWidth<=innerWidth+1,"one automatic cycle split into records or overflowed");
    return row;
  }
  let combined=await combinedHistory(combinedRun);
  const stageFact=(row,label)=>[...row.querySelectorAll("dt")].find(node=>node.textContent===label)?.nextElementSibling?.textContent;
  check(combined.querySelector('time[datetime="' + combinedRun.nextInspectionAt + '"]'),"history lost the due date recorded at closure");
  check(combined.querySelector(".rf-status").textContent==="巡检完成" &&
    combined.querySelector(".rf-metrics").textContent.includes("已清理1 条") &&
    combined.querySelector(".rf-metrics").textContent.includes("已补充1 条") &&
    combined.querySelector('[aria-label="清理阶段"]').textContent.includes("removed@example.invalid") &&
    combined.querySelector('[aria-label="清理阶段"]').textContent.includes("账号错误 HTTP 429") &&
    combined.querySelector('[aria-label="补号阶段"]').textContent.includes("replacement-local-id") &&
    stageFact(combined.querySelector('[aria-label="清理阶段"]'),"已清理")==="1" &&
    stageFact(combined.querySelector('[aria-label="补号阶段"]'),"确认保存")==="1",
    "combined receipt lost cleanup identity or replenishment delivery");
  combined=await combinedHistory({...combinedRun,operationId:"combined-partial-run",code:"automatic_attention",cleaned:0,
    cleanupStage:{...combinedRun.cleanupStage,code:"management_forbidden",cleaned:0,httpStatus:403},
    cleanupResults:[{...combinedRun.cleanupResults[0],upstreamStatus:401,outcome:"rejected",code:"management_forbidden",httpStatus:403}]});
  check(combined.querySelector(".rf-status").textContent==="巡检完成，需关注" &&
    combined.querySelector('[aria-label="清理阶段"]').textContent.includes("管理密钥权限不足") &&
    combined.querySelector('[aria-label="清理阶段"]').textContent.includes("账号错误 HTTP 401") &&
    combined.querySelector('[aria-label="清理阶段"]').textContent.includes("删除接口 HTTP 403") &&
    combined.querySelector('[aria-label="补号阶段"] .rf-stage-status').textContent==="补充后达标" &&
    stageFact(combined.querySelector('[aria-label="清理阶段"]'),"已清理")==="0" &&
    stageFact(combined.querySelector('[aria-label="补号阶段"]'),"确认保存")==="1",
    "replenishment success hid the cleanup denial or replaced its counters");
  combined=await combinedHistory({...combinedRun,operationId:"combined-pending-run",code:"automatic_attention",pending:1,cleaned:0,
    cleanupStage:{...combinedRun.cleanupStage,code:"delete_unknown",cleaned:0,pending:1},
    cleanupResults:[{...combinedRun.cleanupResults[0],outcome:"unknown",code:"delete_unknown"}]});
  check(combined.querySelector(".rf-status").textContent==="部分完成，待核实" &&
    combined.querySelector('[aria-label="清理阶段"]').textContent.includes("不会自动重发删除") &&
    stageFact(combined.querySelector('[aria-label="补号阶段"]'),"待核实操作")==="0",
    "cleanup uncertainty was lost or attributed to replenishment");
  combined=await combinedHistory({...combinedRun,operationId:"combined-cleanup-disabled",cleanupStage:{code:"automatic_disabled"},cleanupResults:[],cleaned:0,cleanupDispatched:0});
  check(combined.querySelector('[aria-label="清理阶段"]').textContent.includes("本轮该功能已关闭") &&
    !combined.querySelector('[aria-label="清理阶段"] [aria-label="执行结果"]') &&
    combined.querySelector('[aria-label="补号阶段"] .rf-stage-status').textContent==="补充后达标",
    "disabled cleanup was shown as a failed or executed stage");
  combined=await combinedHistory({...combinedRun,operationId:"combined-interrupted-run",code:"interrupted_check_receipts",replenishStage:{code:"not_attempted"},results:[],accepted:0,dispatched:0});
  check(combined.querySelector(".rf-status").textContent==="运行已中断" &&
    combined.querySelector('[aria-label="清理阶段"]').textContent.includes("已删除") &&
    combined.querySelector('[aria-label="补号阶段"]').textContent.includes("本阶段未执行") &&
    !combined.querySelector('[aria-label="补号阶段"] [aria-label="执行结果"]'),
    "interrupted cycle lost the completed cleanup or invented a replenishment result");
  combined=await combinedHistory({...combinedRun,operationId:"combined-target-switch",code:"automatic_target_changed",
    replenishStage:{code:"automatic_target_changed"},results:[],accepted:0,dispatched:0});
  check(combined.querySelector(".rf-status").textContent.includes("本轮已停止") &&
    combined.querySelector('[aria-label="补号阶段"]').innerText.includes("自动巡检目标已切换"),"target-switch interruption missing from the run or its stage");
  const advanceEmail="advance-"+"x".repeat(180)+"@example.invalid";
  const advanceSummary={limit:1,used:1,eligible:1,unknownTime:2,remaining:0,batchId:"advance-batch-fixture",reason:"advance_verification_pending"};
  const pendingAdvance={...combinedRun,operationId:"combined-advance-pending",code:"automatic_attention",accepted:0,pending:1,
    results:[],cleanupResults:[],cleaned:0,cleanupDispatched:0,cleanupStage:{code:"automatic_disabled"},
    policySnapshot:{...defaultPolicy,advanceEnabled:true,lifetimeMinutes:120,leadMinutes:20,advancePercent:50,targetCount:2},
    replenishStage:{...combinedRun.replenishStage,code:"advance_verification_pending",accepted:0,pending:1},
    observation:{...eligibleObservation,advance:advanceSummary},
    advanceBatch:{id:advanceSummary.batchId,limit:1,members:[
      {remoteId:"201",email:advanceEmail,uploadedAt:fixedTime,estimatedAt:"2026-11-24T03:00:00Z"},
      {remoteId:"202",email:"advance-b@example.invalid",uploadedAt:fixedTime,estimatedAt:"2026-11-24T03:00:00Z"}]},
    advanceUploads:[{id:"advance-local-id",operationId:"advance-upload-fixture",sourceRemoteId:"201",email:"reserve@example.invalid",
      outcome:"unknown",state:"upload_unknown",code:"upload_result_unknown"}]};
  combined=await combinedHistory(pendingAdvance);
  let advanceDetail=combined.querySelector('[aria-label="本次提前补充"]');
  check(advanceDetail && advanceDetail.querySelectorAll('[aria-label="本批标记账号"] li').length===2 &&
    advanceDetail.textContent.includes(advanceEmail) && advanceDetail.textContent.includes("reserve@example.invalid") &&
    advanceDetail.textContent.includes("触发账号 #201") && advanceDetail.textContent.includes("预计到期") &&
    advanceDetail.textContent.includes("不会重复发送") && !advanceDetail.textContent.includes("上传成功") &&
    stageFact(advanceDetail,"已用名额")==="1 条" && stageFact(advanceDetail,"上传时间未知")==="2 条" &&
    combined.querySelector(".rf-status").textContent==="部分完成，待核实" && document.documentElement.scrollWidth<=innerWidth+1,
    "advance uncertainty lost the shared slot, the two original identities, or a safe next step");
  combined=await combinedHistory({...pendingAdvance,operationId:"combined-advance-saved",code:"automatic_complete",accepted:1,pending:0,
    replenishStage:{...pendingAdvance.replenishStage,code:"advance_batch_limit",accepted:1,pending:0},
    observation:{...pendingAdvance.observation,advance:{...advanceSummary,reason:"advance_batch_limit"}},
    advanceUploads:[{...pendingAdvance.advanceUploads[0],outcome:"saved",state:"accepted",code:"remote_accepted",remoteId:"203"}]});
  advanceDetail=combined.querySelector('[aria-label="本次提前补充"]');
  check(combined.querySelector('[aria-label="补号阶段"] .rf-stage-status').textContent==="补充已完成" &&
    advanceDetail.querySelector('[aria-label="提前上传回执"]').textContent.includes("上传成功") &&
    advanceDetail.textContent.includes("全部实际失效或确认移除"),
    "completed advance upload was reduced to a limit warning or described a scope change as death");
  combined=await combinedHistory({...pendingAdvance,operationId:"combined-advance-unreadable",pending:0,advanceBatch:undefined,advanceUploads:[],
    replenishStage:{...pendingAdvance.replenishStage,code:"advance_state_unavailable",pending:0},
    observation:{...pendingAdvance.observation,advance:{limit:0,used:0,eligible:0,remaining:0,reason:"advance_state_unavailable"}}});
  advanceDetail=combined.querySelector('[aria-label="本次提前补充"]');
  check(stageFact(advanceDetail,"已用名额")==="待核实" && stageFact(advanceDetail,"本轮可提前补充")==="待核实" &&
    advanceDetail.textContent.includes("检查本地存储") && !advanceDetail.querySelector('[aria-label="本批标记账号"]') &&
    !advanceDetail.querySelector('[aria-label="提前上传回执"]') && !advanceDetail.textContent.includes("0 条"),
    "an unreadable advance journal invented zero slots, marked originals, or reported an upload");
  const retainedCPA = [
    [401, "cpa_cleanup_terminal_unconfirmed", "续期"],
    [402, "cpa_cleanup_payment_required", "计费"],
    [403, "cpa_cleanup_forbidden", "访问权限"],
    [429, "cpa_cleanup_rate_limited", "限流"],
    [401, "cpa_cleanup_unowned", "上传回执"],
    [403, "cpa_cleanup_ownership_unconfirmed", "上传回执"],
    [429, "cpa_cleanup_stale", "刷新远端观察"],
  ].map(([upstreamStatus, code, nextStep], i) => ({
    row: {remoteId: "cpa-" + i, email: "cpa-" + i + "@example.invalid", upstreamStatus, code, outcome:"retained"},
    nextStep,
  }));
  inputValue(byLabel("记录目标"),"cpa");
  const cpaHistory = await combinedHistory({...combinedRun,target:"cpa",operationId:"cpa-mixed-cleanup",
    cleanupResults:[{remoteId:"cpa-deleted",email:"revoked@example.invalid",upstreamStatus:401,outcome:"deleted",code:"delete_confirmed"},
      ...retainedCPA.map(entry => entry.row)]});
  const cpaStage = cpaHistory.querySelector('[aria-label="清理阶段"]');
  check(stageFact(cpaHistory,"CPA 清理条件")?.includes("续期永久失败") && stageFact(cpaStage,"清理已派发")==="1" && stageFact(cpaStage,"已清理")==="1" &&
    cpaStage.querySelector('[data-remote-id="cpa-deleted"] strong')?.textContent==="已删除",
    "retained CPA credentials affected deletion totals");
  for (const {row, nextStep} of retainedCPA) {
    const li = cpaStage.querySelector('[data-remote-id="' + row.remoteId + '"]');
    check(li?.querySelector("strong")?.textContent==="已保留，未删除" && li.textContent.includes(row.email) &&
      li.textContent.includes("账号错误 HTTP " + row.upstreamStatus) && li.textContent.includes(nextStep) && !li.textContent.includes(row.code),
      "CPA cleanup did not distinguish retained credentials and their next steps");
  }
  const statusHistory=await combinedHistory({...combinedRun,target:"cpa",operationId:"cpa-status-cleanup",
    policySnapshot:{...defaultPolicy,cpaCleanupMode:"upstream_status",cleanupEnabled:true},
    cleanupResults:[{remoteId:"cpa-limited",email:"limited@example.invalid",upstreamStatus:429,outcome:"deleted",code:"delete_confirmed"},
      {remoteId:"cpa-unconfirmed",email:"unconfirmed@example.invalid",upstreamStatus:429,outcome:"retained",code:"cpa_cleanup_status_unconfirmed"},
      {remoteId:"cpa-quota-flag",email:"quota-flag@example.invalid",upstreamStatus:200,outcome:"retained",code:"remote_quota_blocked"}]});
  check(stageFact(statusHistory,"CPA 清理条件")?.includes("401、402、403、429") &&
    statusHistory.querySelector('[data-remote-id="cpa-limited"] strong')?.textContent==="已删除" &&
    statusHistory.querySelector('[data-remote-id="cpa-limited"]').textContent.includes("账号错误 HTTP 429") &&
    statusHistory.querySelector('[data-remote-id="cpa-unconfirmed"]')?.textContent.includes("本次上游响应"),
    "CPA cleanup history lost the selected rule or the exact trigger for deletion");
  const quotaOnly=statusHistory.querySelector('[data-remote-id="cpa-quota-flag"]');
  check(quotaOnly?.querySelector("strong")?.textContent==="已保留，未删除" && quotaOnly.textContent.includes("上游 HTTP 200") &&
    !quotaOnly.textContent.includes("错误 HTTP 200") && quotaOnly.textContent.includes("额度受限"),
    "a quota flag turned a successful upstream response into a credential HTTP error");
  const rechecked=await combinedHistory({...combinedRun,target:"cpa",operationId:"cpa-cleanup-rechecked",code:"automatic_attention",
    cleanupDispatched:4,cleaned:0,pending:4,cleanupStage:{code:"delete_unknown",planned:4,dispatched:4,cleaned:0,pending:4,remaining:0},
    cleanupResults:["absence_confirmed","delete_confirmed",undefined,"local_commit_pending"].map((verificationCode,i)=>({
      remoteId:"lost-"+i,email:"lost-"+i+"@example.invalid",upstreamStatus:401,outcome:"unknown",code:"delete_unknown",verificationCode,
    }))});
  const recheckedStage=rechecked.querySelector('[aria-label="清理阶段"]');
  const recheckedList=recheckedStage.querySelector('[aria-label="本轮清理回执"]');
  check(stageFact(recheckedStage,"已清理")==="0" && stageFact(recheckedStage,"待核实操作")==="4" &&
    rechecked.querySelector(".rf-status").textContent==="部分完成，待核实" &&
    [...recheckedList.querySelectorAll("p")].filter(p=>p.textContent.includes("统计为运行结束时的结果")).length===1,
    "later cleanup verification rewrote the original counters or lost their time basis");
  ["后续已核实远端文件不存在","后续已读到原删除回执"].forEach((evidence,i)=>{
    const item=recheckedList.querySelector('[data-remote-id="lost-'+i+'"]');
    check(item?.textContent.includes("当时未收到删除确认") && item.textContent.includes(evidence) &&
      !item.textContent.includes("待核实") && !item.textContent.includes("请按原操作编号") && !item.textContent.includes("请在目标服务核对"),
      "verified deletion still requested another check or attributed absence to a successful response");
  });
  const unresolved=recheckedList.querySelector('[data-remote-id="lost-2"]');
  check(unresolved?.textContent.includes("删除结果待核实") && unresolved.textContent.includes("不会自动重发删除") && !unresolved.textContent.includes("后续已"),
    "a different row's later evidence settled an unresolved deletion");
  const unreadable=recheckedList.querySelector('[data-remote-id="lost-3"]');
  check(unreadable?.textContent.includes("本地核对记录暂不可读") && unreadable.textContent.includes("读取权限") &&
    unreadable.textContent.includes("删除结果待核实") && unreadable.textContent.includes("不会自动重发删除") && !unreadable.textContent.includes("后续已"),
    "an unreadable local verification was presented as a successful deletion");
  const refusedDeletion = await combinedHistory({...combinedRun,target:"cpa",operationId:"cpa-cleanup-later-refused",code:"automatic_attention",
    cleanupDispatched:4,cleaned:0,pending:4,cleanupStage:{code:"delete_unknown",planned:4,dispatched:4,cleaned:0,pending:4,remaining:0},
    cleanupResults:["management_forbidden","paused","local_commit_pending","run_timeout"].map((verificationCode,index)=>({
      remoteId:"later-refused-"+index,outcome:"unknown",code:"delete_unknown",verificationCode,
    }))});
  const refusalList = refusedDeletion.querySelector('[aria-label="逐条清理结果"]');
  const rejectedDelete = refusalList.querySelector('[data-remote-id="later-refused-0"]');
  const unsentDelete = refusalList.querySelector('[data-remote-id="later-refused-1"]');
  const unreadableDelete = refusalList.querySelector('[data-remote-id="later-refused-2"]');
  const timedOutDelete = refusalList.querySelector('[data-remote-id="later-refused-3"]');
  check(rejectedDelete?.textContent.includes("后续已核实删除被拒绝") && rejectedDelete.textContent.includes("管理密钥权限不足") &&
    unsentDelete?.textContent.includes("后续已核实未发送删除") && unsentDelete.textContent.includes("暂停") &&
    timedOutDelete?.textContent.includes("后续已核实未发送删除") && timedOutDelete.textContent.includes("运行时限") &&
    !unreadableDelete?.textContent.includes("后续已核实") &&
    stageFact(refusedDeletion.querySelector('[aria-label="清理阶段"]'),"已清理")==="0" &&
    stageFact(refusedDeletion.querySelector('[aria-label="清理阶段"]'),"待核实操作")==="4",
    "later rejection or unsent evidence was lost or rewrote the original cleanup counters");
  const healthCheck={id:"saved-stock",operationId:"saved-earlier",remoteId:"owned-codex.json",email:"previous@example.invalid",
    state:"pending",code:"cpa_saved_health_pending",observationState:"quota_or_rate_limited",observationReason:"remote_quota_blocked",observedAt:fixedTime};
  const healthRun={...combinedRun,target:"cpa",operationId:"cpa-saved-quota",code:"automatic_attention",planned:0,dispatched:0,accepted:0,pending:1,
    cleanupDispatched:0,cleaned:0,
    cleanupStage:{code:"cleanup_complete",planned:0,dispatched:0,cleaned:0,pending:0,remaining:0},
    replenishStage:{code:"verification_pending",planned:0,dispatched:0,accepted:0,pending:1,remaining:0},
    cleanupResults:[],results:[],receiptChecks:[healthCheck]};
  const conflicting=await combinedHistory({...healthRun,operationId:"cpa-saved-quota-conflict",cleanupDispatched:1,cleaned:1});
  check(conflicting.querySelector(".rf-status").textContent==="清理回执待核实" &&
    !conflicting.querySelector(".rf-metrics").textContent.includes("已清理1 条") &&
    conflicting.querySelector('[aria-label="清理阶段"]').textContent.includes("勿重复删除"),
    "a previous health check concealed a conflicting cleanup total");
  const paused=await combinedHistory(healthRun);
  const phase=paused.querySelector('[aria-label="补号阶段"]');
  const checkList=parent=>parent.querySelector('[aria-label="逐条库存凭证回执核对"]');
  const healthItem=checkList(phase)?.querySelector('[data-operation-id="saved-earlier"]');
  check(phase.querySelector(".rf-stage-status").textContent==="已上传凭证等待健康核实" && paused.querySelector(".rf-status").textContent.includes("健康") &&
    stageFact(phase,"待核实凭证健康")==="1" && phase.querySelector(".rf-stage-reason").textContent.includes("本轮未派发"),
    "CPA's health-only pause looked like an unconfirmed upload in the stage title or count");
  check(healthItem?.textContent.includes("previous@example.invalid") && healthItem.textContent.includes("上传已保存") &&
    healthItem.textContent.includes("标记为额度受限") && healthItem.textContent.includes("本轮未派发") &&
    !healthItem.textContent.includes("HTTP") && !healthItem.textContent.includes("429"),
    "a matched CPA quota flag erased the original delivery or invented an upstream status");
  const checks=[
    {...healthCheck,upstreamStatus:429,observationReason:"upstream_429",operationId:"limited-upload"},
    {id:"not-listed",operationId:"saved-missing",state:"pending",code:"cpa_saved_waiting_listing"},
    {id:"different-file",operationId:"saved-mismatch",state:"pending",code:"cpa_saved_binding_unconfirmed"},
    {id:"unconfirmed-upload",operationId:"unknown-upload",state:"pending",code:"upload_result_unknown"},
    {id:"unconfirmed-delete",operationId:"original-delete",state:"pending",code:"cpa_delete_verification_pending",httpStatus:403},
  ];
  const mixedChecks=await combinedHistory({...healthRun,operationId:"cpa-mixed-pending",pending:checks.length,
    replenishStage:{...healthRun.replenishStage,pending:checks.length},receiptChecks:checks});
  const mixedPhase=mixedChecks.querySelector('[aria-label="补号阶段"]');
  const entry=id=>checkList(mixedPhase).querySelector('[data-operation-id="'+id+'"]');
  check(!mixedPhase.querySelector(".rf-stage-status").textContent.includes("凭证等待健康核实") && stageFact(mixedPhase,"待核实操作")==="5" &&
    entry("limited-upload")?.textContent.includes("凭证上游 HTTP 429") &&
    entry("saved-missing")?.textContent.includes("上传已保存") && entry("saved-missing").textContent.includes("未发现") &&
    entry("saved-mismatch")?.textContent.includes("绑定") && entry("unknown-upload")?.textContent.includes("上传结果待核实") &&
    entry("original-delete")?.textContent.includes("删除结果待核实") && entry("original-delete").textContent.includes("原删除操作") &&
    entry("original-delete").textContent.includes("只读查询 HTTP 403") && !entry("original-delete").textContent.includes("凭证上游 HTTP"),
    "CPA history conflated missing files, changed bindings, upload, deletion, or management and upstream status");
  const legacyHealth=await combinedHistory({...healthRun,operationId:"cpa-old-pending",receiptChecks:[],
    observation:{...eligibleObservation,records:[{remoteId:healthCheck.remoteId,reason:"remote_quota_blocked"}]}});
  const legacyPhase=legacyHealth.querySelector('[aria-label="补号阶段"]');
  check(!checkList(legacyPhase) && !legacyPhase.querySelector(".rf-stage-status").textContent.includes("凭证等待健康核实") &&
    stageFact(legacyPhase,"待核实操作")==="1" && !legacyPhase.textContent.includes("额度受限"),
    "a legacy CPA receipt gained an account, cause or health check it never recorded");
  const partial=await combinedHistory({...healthRun,operationId:"cpa-incomplete-pending-evidence",pending:2,
    replenishStage:{...healthRun.replenishStage,pending:2}});
  check(!partial.querySelector(".rf-status").textContent.includes("健康") && stageFact(partial.querySelector('[aria-label="补号阶段"]'),"待核实操作")==="2",
    "one recorded health check was attributed to every pending operation");
  const didSend=await combinedHistory({...healthRun,operationId:"cpa-previous-dispatch",dispatched:1,accepted:1,
    replenishStage:{...healthRun.replenishStage,planned:1,dispatched:1,accepted:1}});
  check(stageFact(didSend.querySelector('[aria-label="补号阶段"]'),"实际派发")==="1" &&
    !didSend.querySelector('[aria-label="补号阶段"]').textContent.includes("本轮未派发"),
    "a pause after a new delivery was described as zero dispatches");
  const currentReceipt = await combinedHistory({...combinedRun,target:"cpa",operationId:"independent-candidate-completed",localCandidates:2,
    candidatePlan:[{id:"candidate-b",version:2},{id:"candidate-c",version:1}],
    candidateSkips:[{id:"candidate-a",state:"unsent",outcome:"not_sent",code:"remote_exists"},
      {id:"candidate-busy",state:"unsent",outcome:"not_sent",code:"account_busy"}],
    receiptChecks:[healthCheck],results:[{id:"candidate-b",state:"quota_pending",outcome:"saved",code:"remote_accepted"}],
    replenishStage:{...combinedRun.replenishStage,code:"saved_waiting_quota_reading"}});
  const currentPhase=currentReceipt.querySelector('[aria-label="补号阶段"]');
  const skips=currentPhase.querySelector('[aria-label="本轮候选跳过原因"]');
  check(skips?.querySelectorAll("li").length===2 && skips.textContent.includes("candidate-a") &&
    skips.textContent.includes("远端已有相同身份") && skips.textContent.includes("candidate-busy") &&
    stageFact(currentPhase,"实际派发")==="1" && stageFact(currentPhase,"确认保存")==="1" &&
    currentPhase.querySelector(".rf-stage-status").textContent==="已保存，等待新额度读数" &&
    checkList(currentPhase)?.textContent.includes("saved-earlier") && !currentPhase.textContent.includes("本轮未派发"),
    "independent candidate result lost skipped accounts, saved count, or the separate historical receipt");
  const rejectedCandidate = await combinedHistory({...combinedRun,target:"cpa",operationId:"candidate-request-rejected",dispatched:2,
    candidateSkips:[{id:"rejected-material",outcome:"rejected",code:"upload_bad_request",httpStatus:400}],
    replenishStage:{...combinedRun.replenishStage,dispatched:2}});
  const rejectedCandidateRows = rejectedCandidate.querySelector('[aria-label="本轮候选跳过原因"]');
  check(rejectedCandidateRows?.textContent.includes("已发送，远端拒绝") &&
    rejectedCandidateRows.textContent.includes("上传接口 HTTP 400") &&
    stageFact(rejectedCandidate.querySelector('[aria-label="补号阶段"]'),"实际派发")==="2",
    "a sent rejection was incorrectly described as an unsent candidate skip");
  const previewCandidates={...combinedRun,target:"cpa",action:"preview",operationId:"ordered-preview-candidates",code:"plan_ready",
    planned:2,dispatched:0,accepted:0,cleanupStage:undefined,replenishStage:undefined,results:[],cleanupResults:[],
    localCandidates:2,candidatePlan:[{id:"candidate-b",version:2},{id:"candidate-c",version:1}],
    policySnapshot:{...combinedRun.policySnapshot,preUploadReview:{enabled:true,count:2,intervalSeconds:10}}};
  runs.push(previewCandidates);
  inputValue(byLabel("按操作编号查找"),previewCandidates.operationId); hit("查找记录");
  const plannedRow=await until(()=>one('.rf-item[data-operation-id="'+previewCandidates.operationId+'"]'),"candidate preview did not load");
  plannedRow.querySelector(".rf-row").click();
  const plannedList=await until(()=>plannedRow.querySelector('[aria-label="补充候选顺序"]'),"preview candidate order is missing");
  check([...plannedList.querySelectorAll("li")].map(node=>node.dataset.candidateId).join(",")==="candidate-b,candidate-c" &&
    plannedRow.textContent.includes("每条额外复核 2 次，每次间隔 10 秒") && plannedRow.textContent.includes("本次预览未执行上传"),
    "preview did not retain candidate order and per-upload review settings");
  const mixedPlan={...previewCandidates,operationId:"mixed-preview-candidates",planned:3,
    accountPlan:[{sourceId:"private-preview-source",jobId:"private-preview-job"}],
    policySnapshot:{...previewCandidates.policySnapshot,sourcePreference:"accounts_first"}};
  runs.push(mixedPlan);
  inputValue(byLabel("按操作编号查找"),mixedPlan.operationId); hit("查找记录");
  const mixedRow=await until(()=>one('.rf-item[data-operation-id="'+mixedPlan.operationId+'"]'),"mixed preview did not load");
  mixedRow.querySelector(".rf-row").click();
  const ordered=await until(()=>mixedRow.querySelector('[aria-label="补充候选顺序"]'),"mixed preview is missing");
  const items=[...ordered.querySelectorAll("li")];
  check(items.length===3 && items[0].textContent.includes("账号 1") && !ordered.outerHTML.includes("private-preview") &&
    items.slice(1).map(node=>node.dataset.candidateId).join(",")==="candidate-b,candidate-c" &&
    mixedRow.textContent.includes("未登录账号") && mixedRow.textContent.includes("未发送上传请求"),
    "mixed preview lost order, exposed private account references or implied a delivery");
  check(mutations.length===beforeHistory,"reading combined cycle receipts repeated an operation");
  root.unmount();
}
run().then(()=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:true})}),error=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:String(error.message).slice(0,120)})}));
