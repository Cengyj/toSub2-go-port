import React from "react";
import {createRoot} from "react-dom/client";
import "SOURCE/styles.css";
import "SOURCE/components/inventory/inventory.css";
import "SOURCE/components/inventory/manualUpload.css";
import "SOURCE/components/inventory/warehouse.css";
import {ItemDialog} from "SOURCE/components/inventory/item.jsx";
import {InventoryRuns} from "SOURCE/components/inventory/runs.jsx";

const nativeDate=Date;
let simulated=Date.parse("2026-01-11T04:59:50Z");
window.Date=class extends nativeDate {
  constructor(...args) {super(...(args.length ? args : [simulated]));}
  static now() {return simulated;}
};
const host=document.getElementById("root"), root=createRoot(host), post=window.fetch.bind(window);
const kind=new URLSearchParams(location.search).get("kind");
const token="synthetic-test-only", id="1".repeat(64), tag='"'+"b".repeat(64)+'"';
const frame=()=>new Promise(resolve=>requestAnimationFrame(resolve));
const q=selector=>host.querySelector(selector);
const all=selector=>[...host.querySelectorAll(selector)];
const check=(ok,reason)=>{if(!ok)throw Error(reason);};
async function until(test) {for(let i=0;i<120;i++){if(test())return;await frame();}throw Error("missing DOM update");}
const winter="2026-01-10T19:12:13Z", summer="2026-07-15T16:45:05Z", seam="2026-07-15T04:31:20Z";
const dates=[winter,winter,summer,seam];
const events=dates.map((at,i)=>({at,state:i%2?"available":"claimed",code:i%2?"account_busy":"CLAIMED",generation:1,operationId:"op-000000000"+i,target:"cpa"}));
const item={id,email:"fixture@example.invalid",state:"available",revision:4,generation:1,compatible:["cpa"],
  actions:{download:true,remove:true},source:"cpa",importedAt:winter,history:events};
const checks=events.map(({operationId,at},i)=>({id:String(i+1).repeat(64),operationId,observedAt:at,state:"pending",code:"cpa_saved_waiting_listing",
  deliveryOutcome:"saved",email:"test"+i+"@example.invalid",remoteId:"fixture"+i+".json"}));
const run={schema:1,target:"cpa",operationId:"active-fixture",action:"execute",at:summer,configRevision:"revision-1",policyRevision:2,
  code:"verification_pending",pending:4,accepted:0,planned:0,remaining:0,dispatched:0,finishedAt:summer,receiptChecks:checks,
  observation:{at:summer,complete:true,eligibleRecords:2,observedRecords:2,countComplete:true,quotaComplete:true,percent:50}};
const other={...run,operationId:"previous-date",at:seam,receiptChecks:undefined};
const payload=JSON.stringify(kind==="history"?item:{items:[run,other],total:2});
let reads=0,bad=false,copied="";
const conditional="READER_MODE"==="conditional";
Object.defineProperty(navigator,"clipboard",{value:{writeText:async value=>{copied=value;}}});
window.fetch=async(url,options={})=>{
  const here=new URL(url,location.href);
  const h=options.headers;
  if(here.origin!==location.origin || here.pathname!=="/api/inventory/"+(kind==="history"?"items/"+id:"runs") ||
     options.method!=="GET" || h["X-Console-Token"]!==token || options.cache!=="no-store" || h["X-Inventory-Validate"]!==(conditional?"1":undefined) ||
     h["If-None-Match"]!==(reads&&conditional?tag:undefined)) {
    bad=true;throw Error("unplanned request");
  }
  const cached=reads++>0&&conditional;
  return new Response(cached?null:payload,{status:cached?304:200,headers:{"Content-Type":"application/json","Cache-Control":"no-store","ETag":tag}});
};
const intl=(value,opts)=>new Intl.DateTimeFormat("zh-CN",opts).format(new Date(value));
const full=value=>intl(value,{dateStyle:"short",timeStyle:"medium",hour12:false});
const zone=()=>new Intl.DateTimeFormat().resolvedOptions().timeZone;
const day=value=>intl(value,{year:"numeric",month:"long",day:"numeric"});
const clock=value=>intl(value,{hour:"2-digit",minute:"2-digit",second:"2-digit",hourCycle:"h23"});
const brief=value=>intl(value,{...(new Date(value).toDateString()===new Date().toDateString()?{}:{month:"2-digit",day:"2-digit"}),hour:"2-digit",minute:"2-digit",second:"2-digit",hour12:false});
const eq=(a,b)=>JSON.stringify(a)===JSON.stringify(b);
const entries=()=>all('[aria-label="逐条库存凭证回执核对"] li');
let target,container;
function snapshot(){
  const base={zone:zone(),today:new Date().toDateString(),offset:new Date().getTimezoneOffset(),reads,
    focus:document.activeElement===target,disclosure:container.open,copy:copied};
  check(base.focus&&base.disclosure&&copied,"focus, copy or disclosure state lost");
  if(kind==="history"){
    const rows=all(".stock-history li time"), expected=dates.slice().reverse();
    return {...base,labels:rows.map(row=>row.textContent),order:eq(rows.map(row=>row.dateTime),expected),
      history:eq(rows.map(row=>row.textContent),expected.map(full)),tooltip:rows.every((row,i)=>row.title===intl(expected[i],{dateStyle:"medium",timeStyle:"long"}))};
  }
  const rows=entries();
  const actual=all(".rf-time").map(row=>row.textContent);
  const labels=all(".rf-day").map(row=>row.textContent);
  const observed=q(".rf-obs-table time");
  return {...base,labels,actual,expected:[summer,seam].map(clock),
    group:eq(labels,[...new Set([summer,seam].map(day))]),clock:eq(actual,[summer,seam].map(clock)),
    observed:!!observed&&observed.textContent===clock(summer),observedActual:observed?.textContent,
    receipt:rows.length===4&&rows.every((row,i)=>row.textContent.includes("核对时间 "+brief(dates[i]))),
    example:rows[0]?.textContent.match(/核对时间 ([\d\s:/-]+)/)?.[1],
    order:eq(rows.map(row=>row.dataset.operationId),checks.map(row=>row.operationId))};
}
async function reread() {
  const expected=reads+1;
  window.dispatchEvent(new Event("online"));
  await until(()=>reads===expected);
  await frame();await frame();await frame();
  check(!bad&&reads===expected,"unexpected conditional read");
  return snapshot();
}
async function runTest(){
  check(zone()==="America/New_York","initial browser zone");
  root.render(kind==="history"?<ItemDialog id={id} token={token} onClose={()=>{}} onActivity={()=>{}} onRemove={()=>{bad=true}}/>:
    <InventoryRuns token={token} initialRun={{target:"cpa",operationId:run.operationId}}/>);
  if(kind==="history"){
    await until(()=>q(".stock-history-disclosure"));
    q(".stock-history-disclosure > summary").click();
    await until(()=>q(".stock-history li details"));
    container=q(".stock-history li details");
    container.querySelector("summary").click();
    await until(()=>container.querySelector("button"));
    target=container.querySelector("button");
  }else{
    await until(()=>q(".rf-diagnostics")&&entries().length===4);
    container=q(".rf-diagnostics");
    container.querySelector("summary").click();
    target=entries()[0].querySelector("button");
  }
  target.focus({preventScroll:true});target.click();await frame();await frame();
  const initial=snapshot(), unchanged=await reread();
  check((await post("/key/Lima",{method:"POST"})).ok,"setting independent browser zone");
  await until(()=>zone()==="America/Lima");
  const zoneChange=await reread();
  check(initial.today===zoneChange.today&&initial.offset===zoneChange.offset,"current offset must stay equal");
  simulated=Date.parse("2026-01-11T05:00:05Z");
  const nextDay=await reread();
  check(nextDay.today!==initial.today&&nextDay.zone===zoneChange.zone,"local midnight was not crossed");
  check(reads===4&&!bad,"unexpected browser activity");
  return {kind,n:4,bytes:new TextEncoder().encode(payload).length,steps:[{conditional,initial,unchanged,zoneChange,nextDay}],userAgent:navigator.userAgent};
}
const send=data=>post("/capture",{method:"POST",body:JSON.stringify(data)});
runTest().then(send,e=>send({problem:String(e).slice(0,200),steps:[]}));
