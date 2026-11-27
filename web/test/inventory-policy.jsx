// Isolated policy acceptance: synthetic transport; no remote service is contacted.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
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
const policyEditor=()=>one('[aria-label="补充规则"]');
const previewFeedback=()=>policySummary()?.querySelector("#policy-preview-feedback");
const inlinePreview=()=>previewFeedback()?.querySelector('[role="status"][aria-label="本次补充预览"]');
function checkTarget(label){check(targetSelect()?.selectedOptions[0].textContent===label,"wrong target");}
function targetChoice(label){targetSelect().focus();inputValue(targetSelect(),label.toLowerCase());}
const defaultPolicy={quotaBasis:"sum",revision:1,enabled:false,countEnabled:true,quotaEnabled:true,targetCount:10,thresholdPercent:30,intervalMinutes:5,roundLimit:5,totalLimit:100,cooldownMinutes:5,refreshEnabled:false,cleanupEnabled:false,cleanupLimit:5};
const policies={cpa:{...defaultPolicy,configRevision:"cpa-old"},sub2api:{...defaultPolicy,enabled:true,targetCount:2,thresholdPercent:10,configRevision:"sub2api-old"}};
let cpaAddressGeneration=1,sub2AddressGeneration=1,sub2ObservationOverride=null,cpaObservationOverride=null,holdExecute=false,releaseExecute,receiptReads=0;
let nextPreview, losePreviewResponse=false, loseExecuteBeforeCommit=false;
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
 if(path.startsWith("targets/")){
  const [,target,action]=path.split("/"),config=connection(target);
  if(!action){
    statusReads[target]++;
    const observation=(target==="sub2api"?sub2ObservationOverride:cpaObservationOverride) ??
      {at:fixedTime,sourceScope:policies[target].sourceScope,complete:true,observedRecords:11,countComplete:true,quotaComplete:true,normal:11,percent:110,abnormal:0,unknown:0,reason:"satisfied",records:[]};
    return json({policy:policies[target],connection:config,observation,lastRun:runs.findLast(row=>row.target===target)});
  }
  const body=JSON.parse(options.body);check(body.configRevision===config.revision,"old connection revision");
  if(action==="policy"){check(body.revision===policies[target].revision,"stale policy save");policies[target]={...body,revision:body.revision+1};return json(policies[target]);}
  check(body.policyRevision===policies[target].revision&&body.operationId,"unbound action");
  const receipt={...body,target,action,at:fixedTime,finishedAt:fixedTime,code:action==="execute"?"verification_pending":"plan_ready",planned:1,pending:action==="execute"?1:0};
  if (action==="delete-account") {
    check(target==="sub2api" && body.remoteId==="31" && body.observedAt===fixedTime, "delete did not bind the selected account and observation");
    receipt.code="delete_confirmed"; receipt.cleaned=1; sub2ObservationOverride=null;
  }
  if (action==="preview") {
    Object.assign(receipt, nextPreview || {trigger:"count_low"});
    nextPreview = null;
  }
  if (action==="observe") {
    receipt.code="satisfied";
    receipt.observation={complete:true,reason:"satisfied"};
  }
  if (action==="execute" && loseExecuteBeforeCommit) {loseExecuteBeforeCommit=false; throw new Error(secret);}
  runs.push(receipt);
  if (action==="preview" && losePreviewResponse) { losePreviewResponse=false; throw new Error(secret); }
  if(action==="execute"){if(holdExecute){holdExecute=false;await new Promise(resolve=>{releaseExecute=resolve;});}throw new Error(secret);}
  return json(receipt);
 }
 if(path==="runs"){
   const id=url.searchParams.get("operationId"), target=url.searchParams.get("target");
   const matches=runs.filter(row=>(!id||row.operationId===id)&&(!target||row.target===target));
   if(id && matches[0]?.action==="execute" && ++receiptReads===1)return json({items:[{...matches[0],finishedAt:undefined,code:"started"}],total:1});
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
async function run() {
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
  check(!inlinePreview() && !byLabel("最近操作回执") && !one(".inventory-run") && !button("查看本次记录"),"an earlier target receipt appeared in policy settings");
  checkTargetToolbar();
  check(policySummary().textContent.includes("自动补充已关闭") && policySummary().textContent.includes("不限来源"),"saved summary missing");
  check(!policyEditor().getClientRects().length && !button("执行补充").disabled,"manual execution incorrectly follows automatic toggle");
  check(document.querySelectorAll('[aria-label="OAuth 凭证统计"]').length===1 && !one(".policy-metric-strip"),"duplicated observation metrics");
  const observed=()=>byLabel("OAuth 凭证统计");
  const reading=label=>[...observed().querySelectorAll("dt")].find(node=>node.textContent===label)?.nextElementSibling?.textContent;
  cpaObservationOverride={at:fixedTime,complete:true,observedRecords:10,countComplete:true,quotaComplete:false,normal:10,unknown:0,abnormal:0,reason:"quota_incomplete"};
  await reloadStatus("cpa");
  check(reading("合计剩余额度")==="待核实" && byLabel("远端观察").querySelector('.observation-result[data-tone="attention"]'),
    "an incomplete CPA quota observation was presented as an unsupported interface");
  cpaObservationOverride={...cpaObservationOverride,quotaComplete:true,percent:0,quotaLow:true,reason:"quota_low"};
  await reloadStatus("cpa");
  check(reading("合计剩余额度")==="0%" && byLabel("远端观察").innerText.includes("低于阈值"),"a confirmed zero was lost");
  cpaObservationOverride=null;
  targetChoice("Sub2API");
  await until(()=>policySummary() && one(".inventory-connection")?.textContent.includes("sub2api.synthetic"),"target did not change");
  check(document.activeElement===targetSelect(),"target switch lost focus");
  check(one('[aria-label="服务配置号池"]').textContent.includes("#8"),"saved groups missing");
  checkTargetToolbar();
  checkNoConnectionRebind();
  const cleanup = byLabel("远端清理");
  check(!cleanup.open && cleanup.querySelector("summary").textContent.includes("按账号删除"), "manual Sub2API deletion is not summarized");
  cleanup.querySelector("summary").click();
  check(cleanup.open && button("删除所选账号",cleanup).getBoundingClientRect().height > 0 && button("删除所选账号",cleanup).disabled,
    "unselected account deletion was enabled");
  cleanup.querySelector("summary").click();
  const formula = one(".observation-formula");
  check(!formula.open,"quota formula expanded by default");
  formula.querySelector("summary").click();
  check(formula.open && formula.innerText.includes("23%"),"quota formula is unavailable");
  formula.querySelector("summary").click();
  check(policySummary().textContent.includes("自动补充已开启") && !button("执行补充").disabled && mutations.length===0,
    "stale policy connection disabled configured Sub2API or silently saved it");
  await reloadStatus("sub2api");
  checkNoConnectionRebind();
  check(mutations.length===0 && policies.sub2api.configRevision==="sub2api-old","reading status rewrote the saved policy");
  // A fresh React lifecycle must use the configured service without binding it again.
  root.unmount();root=mount();
  await until(()=>stock(),"inventory did not remount");
  hit("策略设置");
  await until(()=>policySummary() && targetSelect()?.value==="sub2api","saved target did not return after remount");
  checkNoConnectionRebind();
  check(policySummary().textContent.includes("自动补充已开启") && !button("执行补充").disabled && mutations.length===0,
    "page remount required policy connection approval or triggered a write");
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
  removal.querySelector("summary").click();
  const picker=byLabel("要删除的远端账号");
  check(picker.options.length===2 && !picker.querySelector('option[value="32"]'),"outside-scope account offered for deletion");
  inputValue(picker,"31");
  const beforeDelete=mutations.length;
  hit("删除所选账号",removal); await until(()=>dialog(),"missing remote deletion confirmation");
  check(dialog().textContent.includes("#31") && dialog().textContent.includes("测试账号"),"confirmation lost account identity");
  hit("取消",dialog()); await until(()=>!dialog(),"cancel did not close");
  check(mutations.length===beforeDelete,"cancel sent a delete");
  hit("删除所选账号",removal); await until(()=>dialog(),"confirmation unavailable"); hit("确认删除",dialog());
  await until(()=>removal.textContent.includes("所选远端账号已删除"),"remote deletion outcome missing");
  check(mutations.slice(beforeDelete).join()==="POST targets/sub2api/delete-account" && button("查看本次记录",removal),"remote deletion not bound to a single confirmed action");
  removal.querySelector("summary").click();
  sub2ObservationOverride=null; await reloadStatus("sub2api");
  await until(()=>observed()?.textContent.includes("110%"),"sum over 100% not displayed");
  const beforeDraft=mutations.length;
  hit("编辑策略");
  const quantity=()=>document.querySelector('input[name="targetCount"]');
  await until(()=>quantity()?.offsetWidth>0,"editor did not open");
  inputValue(scopeSelect(),"project"); inputValue(quantity(),"15");
  await until(()=>!button("保存策略").disabled,"draft not editable");
  hit("收起编辑"); await until(()=>button("编辑策略"),"editor did not collapse");
  check(policySummary().textContent.includes("有未保存的修改") && policySummary().textContent.includes("不限来源") && !policySummary().textContent.includes("仅当前项目上传"),"collapsed draft relabeled saved summary");
  check(button("执行补充").disabled && mutations.length===beforeDraft,"editing triggered remote work");
  targetChoice("CPA"); await until(()=>dialog(),"target change did not guard draft"); hit("取消",dialog());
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
  inputValue(scopeSelect(),"project"); inputValue(cooldown,"0"); inputValue(quantity(),"14");
  const beforeConnectionRead=mutations.length;
  sub2AddressGeneration++;
  await reloadStatus("sub2api");
  await until(()=>one(".policy-target-url")?.textContent===extendedSub2Connection.baseUrl,"extended service address missing");
  check(byLabel("服务配置号池").textContent.includes("#10019"),"long group list is incomplete");
  checkTargetToolbar(true);
  checkNoConnectionRebind();
  check(quantity().value==="14" && !button("保存策略").disabled && !policyEditor().textContent.includes("草稿已保留") && mutations.length===beforeConnectionRead,
    "service configuration change invalidated the rules draft or implicitly saved it");
  hit("保存策略"); await until(()=>policyEditor().textContent.includes("策略已保存并读回确认"),"save readback missing");
  check(policies.sub2api.cooldownMinutes===0 && policies.sub2api.sourceScope==="project" && policies.sub2api.targetCount===14 &&
    policies.sub2api.configRevision===connection("sub2api").revision && policySummary().textContent.includes("无冷却"),"saved rules did not use the current service configuration");
  hit("收起编辑");
  async function previewResult(receipt, expected) {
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
  check(targetSelect().disabled,"target unlocked during execute"); releaseExecute();
  await until(()=>button("核对本地回执"),"lost response not isolated");
  check(button("执行补充").disabled,"lost response allowed replay");
  const lostId=runs.at(-1).operationId;
  root.unmount(); root=mount();
  await until(()=>stock(),"stock did not remount with an outstanding policy run");
  hit("策略设置"); await until(()=>policySummary(),"saved policy did not remount");
  check(button("核对本地回执") && button("执行补充").disabled && one(".policy-pending-id code")?.textContent===lostId,
    "remount lost the original execution ID and enabled another execution");
  hit("核对本地回执"); await until(()=>one(".inventory-page").textContent.includes("操作已受理，等待最终回执"),"ongoing response treated as final");
  await until(()=>!button("核对本地回执").disabled,"receipt read stuck"); hit("核对本地回执");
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
  await until(()=>!button("执行补充").disabled && button("查看本次记录"),"fresh observation did not release the target");
  const observerId=runs.at(-1).operationId;
  hit("查看本次记录");
  await until(()=>one(".rf-active-filter code"),"original execution's history did not open");
  check(one(".rf-active-filter code").textContent===observedRunId && observerId!==observedRunId &&
    mutations.slice(beforeObserver).join()==="POST targets/sub2api/observe","observation replaced the execution's original receipt ID");
  hit("策略设置"); await until(()=>policySummary() && targetSelect().value==="sub2api","return to policy failed after checking original history");
  targetChoice("CPA"); await until(()=>policySummary()?.textContent.includes("不限来源"),"target scope leaked");
  const beforeCPARead=mutations.length;
  cpaAddressGeneration=2; await reloadStatus("cpa");
  checkNoConnectionRebind();
  check(!button("执行补充").disabled && !button("刷新远端观察").disabled && mutations.length===beforeCPARead,
    "configured CPA required a second connection save");
  hit("编辑策略"); await until(()=>scopeSelect()?.offsetWidth>0,"editor unavailable");
  inputValue(quantity(),"9"); await until(()=>!button("保存策略").disabled,"rules save unavailable"); hit("保存策略");
  await until(()=>policyEditor().textContent.includes("策略已保存并读回确认"),"rules save readback missing");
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
  root.unmount();
}
run().then(()=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:true})}),error=>originalFetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:String(error.message).slice(0,120)})}));
