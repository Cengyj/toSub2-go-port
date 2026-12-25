import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import { selectedMonitorTarget as target, chooseMonitorTarget } from "./unified-monitor-controls.js";

history.replaceState(null,"",location.pathname+location.search+"#monitor");
localStorage.setItem("tosub2.console.theme",new URL(location.href).searchParams.get("theme"));
localStorage.setItem("tosub2.inventory-target-v1","cpa");
createRoot(document.getElementById("root")).render(<ConfirmationProvider><App /></ConfirmationProvider>);
const one=selector=>document.querySelector(selector);
const label=name=>one('[aria-label="'+name+'"]');
const interval=()=>one('[name="intervalMinutes"]');
const records=()=>one("#pool-monitor-records-tab"),config=()=>one("#pool-monitor-config-tab");
const policy=()=>label("统一监控策略");
const historyRows=()=>[...document.querySelectorAll("#pool-monitor-records-panel .rf-item")];
const emptyHistory=()=>one("#pool-monitor-records-panel .rf-empty")?.textContent;
const assert=(ok,issue)=>{if(!ok)throw new Error(issue);};
let targetEdge;
function layout(){
  assert(document.documentElement.scrollWidth<=innerWidth+1,"viewport overflow "+innerWidth);
  const groups=document.querySelectorAll('[role="radiogroup"][aria-label="目标服务"]');
  const choices=[...document.querySelectorAll('input[name="pool-monitor-target"]')];
  assert(groups.length===1&&choices.length===2&&choices.every(node=>node.type==="radio"&&groups[0].contains(node)&&node.labels.length===1),
    "single native target group missing");
  assert(choices.filter(node=>node.checked).length===1&&!label("监控模式")&&!label("管理目标")&&!one('select[aria-label="目标服务"]'),"obsolete or duplicate monitor selector");
  assert(choices.every(node=>node.getBoundingClientRect().width>=56&&node.getBoundingClientRect().height>=28),"both services must be visible and selectable");
  const help=one("#monitor-target-help"),toolbar=one(".monitor-toolbar"),tabs=one(".monitor-toolbar [role=tablist]");
  assert(document.querySelectorAll("#monitor-target-help").length===1&&help.getClientRects().length&&help.textContent.trim()&&
    !help.closest('[aria-hidden="true"]')&&groups[0].getAttribute("aria-describedby")?.split(/\s+/).includes(help.id),"missing, inaccessible or duplicate applied state");
  assert(toolbar?.contains(groups[0])&&tabs?.contains(config())&&tabs.contains(records()),"missing shared monitor toolbar");
  for(const node of document.querySelectorAll(".monitor-toolbar,.monitor-selectors,.monitor-tabs button,#monitor-target-help,.monitor-page .section-card,.monitor-page .policy-sheet,.monitor-page .rf-page,.monitor-record-overview,.monitor-pipeline,.policy-operations,.policy-editor-section,.policy-workspace")){
    if(node.getClientRects().length)assert(node.scrollWidth<=node.clientWidth+1,"overflow "+node.className);
  }
  const bounds=node=>node.getBoundingClientRect();
  if(innerWidth>=1280){
    const bar=bounds(toolbar),left=bounds(tabs),right=bounds(groups[0]),middle=bar.left+bar.width/2;
    assert(left.left<middle&&right.left>middle&&left.right<=right.left,"wide toolbar must show tabs on the left and targets on the right");
    assert(Math.abs((left.top+left.height/2)-(right.top+right.height/2))<3,"wide toolbar tabs and targets are misaligned");
    targetEdge??=right.right;
    assert(Math.abs(right.right-targetEdge)<1,"target selector moved between views");
  }
  const history=records().getAttribute("aria-selected")==="true";
  const cards=document.querySelectorAll('.monitor-pipeline,[aria-label="自动巡检运行状态"]'),runtime=cards[0];
  assert(history?cards.length===0:cards.length===1&&runtime.matches('#pool-monitor-config-panel .monitor-pipeline[aria-label="自动巡检运行状态"]')&&
    runtime.getClientRects().length,"runtime must be mounted exactly once and only on the policy tab");
  const buttons=[...document.querySelectorAll(".monitor-page button")];
  for(const name of ["读取状态","执行已保存巡检"]){
    const matches=buttons.filter(node=>node.textContent.trim()===name);
    assert(history?matches.length===0:matches.length===1&&runtime.contains(matches[0])&&matches[0].getClientRects().length,
      name+" must only appear inside the policy status card");
  }
  if(history){
    const table=one("#pool-monitor-records-panel .rf-page");
    assert(table?.getClientRects().length,"missing history list");
    assert(!label("历史账号巡检统计")&&!one(".monitor-legacy-result"),"unexpected historical scheduler summary");
    {const node=label("账号查询概览");
      assert(node?.getClientRects().length&&bounds(node).bottom<=bounds(table).top,"history list obscured the summary");
      assert(Math.abs(bounds(node).left-bounds(table).left)<=2&&Math.abs(bounds(node).right-bounds(table).right)<=2,
        "history summary does not span the list width: "+node.className);
    }
  }else if(innerWidth>=1280){
    const manual=label("手动操作");
    assert(bounds(policy()).right<bounds(runtime).left&&Math.abs(bounds(policy()).top-bounds(runtime).top)<2,"wide editor lost its status column");
    const service=bounds(one(".policy-context .policy-sheet"));
    const firstGap=service.top-bounds(runtime).bottom,secondGap=bounds(manual).top-service.bottom;
    assert(firstGap>0&&Math.abs(firstGap-secondGap)<1,"uneven or overlapping desktop policy cards");
    assert(Math.abs(bounds(manual).bottom-bounds(policy()).bottom)<1,"manual card and policy editor bottoms are misaligned");
    assert(manual.innerText.includes("预览补充计划")&&manual.innerText.includes("执行补充"),"manual actions split across panels");
    assert(bounds(interval()).top<bounds(policy()).top+65,"interval detached from the master switch");
  }
}
function edit(node,value){
  assert(node&&!node.disabled,"unavailable field");const select=node instanceof HTMLSelectElement;
  Object.getOwnPropertyDescriptor(select?HTMLSelectElement.prototype:HTMLInputElement.prototype,"value").set.call(node,value);
  node.dispatchEvent(new Event(select?"change":"input",{bubbles:true}));
}
async function wait(predicate,message){for(let n=0;n<200;n++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,20));}throw new Error(message);}
async function exercise(){
  await wait(()=>policy()?.dataset.target==="sub2api"&&policy().dataset.fresh==="true"&&interval()&&!interval().disabled,"missing unified editor");
  assert(target().value==="sub2api","browser preference replaced applied target");
  assert(one(".policy-editor-footer").textContent.includes("与已保存策略一致")&&!one(".monitor-page").textContent.includes("升级策略格式"),"fresh v3 settings requested migration");
  const recordsLeft=records().getBoundingClientRect().left;
  if(innerWidth>=1280){
    layout();
    const toggle=one(".monitor-relogin-options > summary");
    toggle.click();layout();
    toggle.click();
  }
  edit(interval(),"42");layout();
  records().click();await wait(()=>label("账号查询概览")&&historyRows().length===15,"Sub2API actual summary or history missing");layout();
  await chooseMonitorTarget("cpa");await wait(()=>label("账号查询概览")&&emptyHistory()?.includes("此目标尚无巡检记录"),"CPA got another target's summary or history");layout();
  config().click();await wait(()=>policy()?.dataset.target==="cpa"&&policy().dataset.fresh==="true"&&interval(),"CPA policy unavailable");
  const cpaInterval=interval().value;assert(cpaInterval!=="42","CPA inherited Sub2API draft");
  assert(!one('input[name="reloginFirst"]'),"legacy editor restored the removed order switch");
  assert(label("自动巡检运行状态").innerText.includes("当前目标未应用")&&one("#monitor-target-help").textContent.includes("已应用：Sub2API"),"browsing CPA looked like a runtime switch");
  assert(one(".policy-editor-footer").textContent.includes("保存后切换至 CPA")&&!one(".monitor-page").textContent.includes("升级策略格式"),"browsing altered the applied state");
  const shift=records().getBoundingClientRect().left-recordsLeft;
  if(innerWidth>=1280)assert(Math.abs(shift)<1,"service selection or draft marker moved the records tab by "+shift+"px");
  assert(one(".monitor-page").innerText.includes("Sub2API 的草稿已保留")&&!one('[name="pool-monitor-interval"]'),"hidden target draft warning or single interval contract missing");layout();
  records().click();await wait(()=>emptyHistory()?.includes("此目标尚无巡检记录"),"CPA history missing");
  assert(label("记录范围")?.value==="current"&&!label("记录目标"),"history did not default to selected target");
  edit(label("记录范围"),"all");await wait(()=>historyRows().length===15&&label("全部目标巡检记录"),"all-target history missing");
  assert(target().value==="cpa"&&historyRows().every(row=>row.querySelector(".rf-target")?.textContent==="Sub2API"),"history scope changed target or dropped old target records");layout();
  await chooseMonitorTarget("sub2api");await wait(()=>historyRows().length===15&&label("记录范围")?.value==="current"&&label("Sub2API 巡检记录"),"scoped history missing");
  assert(historyRows().every(row=>row.dataset.operationId.startsWith("local-")&&row.querySelector(".rf-target")?.textContent==="Sub2API"),"legacy history lost IDs or mixed targets");layout();
  label("下一页").click();await wait(()=>historyRows().length===2,"second history page missing");
  await chooseMonitorTarget("cpa");await wait(()=>emptyHistory()?.includes("此目标尚无巡检记录")&&historyRows().length===0&&label("记录范围")?.value==="current","old target rows leaked");
  await chooseMonitorTarget("sub2api");await wait(()=>historyRows().length===15,"target switch did not reset page");
  config().click();await wait(()=>policy()?.dataset.target==="sub2api"&&policy().dataset.fresh==="true"&&interval()?.value==="42","record navigation erased Sub2API draft");
  assert(!one("#pool-monitor-records-panel .rf-page"),"hidden records kept its request loop mounted");layout();
  await chooseMonitorTarget("cpa");await wait(()=>policy()?.dataset.target==="cpa"&&policy().dataset.fresh==="true"&&interval()?.value===cpaInterval,"CPA saved policy changed");
  await chooseMonitorTarget("sub2api");await wait(()=>policy()?.dataset.target==="sub2api"&&policy().dataset.fresh==="true"&&interval()?.value==="42","A-B-A lost target draft");
  assert(localStorage.getItem("tosub2.inventory-target-v1")==="cpa","browsing changed manual upload preference");layout();
}
exercise().then(()=>({ok:true}),error=>({ok:false,error:error.message})).then(value=>fetch("/capture",{method:"POST",body:JSON.stringify(value)}));
