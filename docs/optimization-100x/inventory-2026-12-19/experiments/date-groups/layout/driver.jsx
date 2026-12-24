import React from "react";
import {createRoot} from "react-dom/client";
import "SOURCE/styles.css";
import "SOURCE/components/inventory/inventory.css";
import "SOURCE/components/inventory/manualUpload.css";
import "SOURCE/components/inventory/warehouse.css";
import {InventoryRuns} from "SOURCE/components/inventory/runs.jsx";

const realDate=Date;
let now=realDate.parse("2026-07-16T03:59:50Z");
window.Date=class extends realDate {
  constructor(...args){super(...(args.length?args:[now]));}
  static now(){return now;}
};
const host=document.getElementById("root"), root=createRoot(host), local=window.fetch.bind(window);
const kind=new URLSearchParams(location.search).get("kind");
const scenario={history:"split",receipt:"merge",claim:"existing",vary:"direct"}[kind];
const token="synthetic-only", op="same-run-001", direct=scenario==="direct";
const day=stamp=>new Intl.DateTimeFormat("zh-CN",{year:"numeric",month:"long",day:"numeric"}).format(new Date(stamp));
const clock=stamp=>new Intl.DateTimeFormat("zh-CN",{hour:"2-digit",minute:"2-digit",second:"2-digit",hourCycle:"h23"}).format(new Date(stamp));
const zone=()=>new Intl.DateTimeFormat().resolvedOptions().timeZone;
const frame=()=>new Promise(resolve=>requestAnimationFrame(resolve));
const q=selector=>host.querySelector(selector);
const all=(selector,base=host)=>[...base.querySelectorAll(selector)];
const check=(ok,msg)=>{if(!ok)throw Error(scenario+" / "+msg);};
async function until(predicate){for(let i=0;i<150;i++){if(predicate())return;await frame();}throw Error("unsettled fixture");}
async function key(name){check((await local("/key/"+name,{method:"POST"})).ok,"key");await frame();await frame();}
function row(at,operationId,target="cpa"){
  return {schema:1,target,operationId,at,finishedAt:at,action:"execute",configRevision:target+"-revision-"+operationId,
    policyRevision:2,code:"verification_pending",pending:1,accepted:0,planned:0,remaining:0,dispatched:0};
}
const selected=row("2026-07-15T04:31:20Z",op);
selected.receiptChecks=Array.from({length:10},(_,i)=>({id:String(i+1).padStart(64,"0"),operationId:"receipt-0000"+i,
  state:"pending",code:"cpa_saved_waiting_listing",deliveryOutcome:"saved",observedAt:selected.at,email:"test"+i+"@example.invalid",remoteId:"example"+i+".json"}));
selected.pending=selected.receiptChecks.length;
const peer=row("2026-07-15T16:45:05Z",op,"sub2api");
const older=row("2026-07-14T21:43:20Z","yesterday-0002");
const oldest=row("2026-07-13T20:20:20Z","earlier-00003");
let items=direct?[selected]:scenario==="split"?[peer,selected,oldest]:scenario==="merge"?[selected,older,oldest]:[peer,selected,older,oldest];
const body=()=>JSON.stringify({items,total:items.length});
let reads=0,bad=false,copied="",previous,version=1;
const responseCodes=[];
Object.defineProperty(navigator,"clipboard",{value:{writeText:async value=>{copied=value;}}});
window.fetch=async(url,options={})=>{
  const u=new URL(url,location.href),h=options.headers;
  if(u.origin!==location.origin||u.pathname!=="/api/inventory/runs"||options.method!=="GET"||
    h["X-Console-Token"]!==token||options.cache!=="no-store"||h["X-Inventory-Validate"]!=="1"||
    h["If-None-Match"]!==previous||u.searchParams.get("operationId")!==(direct?op:"")||u.searchParams.get("target")!==(direct?"cpa":"")){
    bad=true;throw Error("unexpected API request");
  }
  reads++;
  const tag='"'+String(version).repeat(64)+'"',cached=previous===tag;
  previous=tag;
  responseCodes.push(cached?304:200);
  return new Response(cached?null:body(),{status:cached?304:200,headers:{"Content-Type":"application/json","Cache-Control":"no-store","ETag":tag}});
};
const article=()=>all(".rf-list article.rf-item").find(x=>x.dataset.operationId===op&&x.querySelector(".rf-target").textContent==="CPA");
const diag=()=>article()?.querySelector("details.rf-diagnostics");
const button=()=>diag()?.querySelector(".rf-operation-id button");
const header=()=>article()?.querySelector(".rf-row");
const config=()=>all(".rf-id-value button",diag())[1];
const eq=(a,b)=>JSON.stringify(a)===JSON.stringify(b);
let original,oldSummary,oldCopy,oldHeader,baselineTop;
async function prepare(){
  if(!diag()?.open)diag().querySelector("summary").click();
  await until(()=>diag()?.open&&button());
  original=article();oldSummary=diag();oldCopy=button();oldHeader=header();
  oldCopy.scrollIntoView({block:"center",behavior:"instant"});
  oldCopy.focus({preventScroll:true});copied="";await key("Enter");
  check(copied===op&&document.activeElement===oldCopy,"initial copy");
  baselineTop=oldCopy.getBoundingClientRect().top;
}
async function observe() {
  const headings=all(".rf-day");
  const dates=[...new Set(items.map(x=>day(x.at)))];
  check(eq(headings.map(x=>x.textContent),dates),"wrong dates");
  const rows=all(".rf-list article.rf-item");
  const sections=all(".rf-list > section");
  check(rows.length===items.length && rows.every((x,i)=>x.dataset.operationId===items[i].operationId &&
    x.querySelector(".rf-time").textContent===clock(items[i].at) &&
    x.querySelector(".rf-target").textContent===(items[i].target==="cpa"?"CPA":"Sub2API")),"order changed");
  const expected={};
  for(const item of items)expected[day(item.at)]=(expected[day(item.at)]||0)+1;
  const named=rows.filter((x,i)=>x.closest(".rf-list > section")?.getAttribute("aria-label")===day(items[i].at)).length;
  const describes=rows.filter((x,i)=>document.getElementById(x.querySelector(".rf-row").getAttribute("aria-describedby"))?.textContent===day(items[i].at)).length;
  const owned=rows.filter((x,i)=>sections.some(s=>s.getAttribute("aria-label")===day(items[i].at)&&s.getAttribute("aria-owns")?.split(" ").includes(x.id))).length;
  check([named,describes,owned].some(n=>n===rows.length),"incorrect row to date mapping");
  const layout=rows.map(x=>{let r=x.querySelector(".rf-row").getBoundingClientRect();return [Math.round(r.left),Math.round(r.width),Math.round(r.height)];});
  const r=button().getBoundingClientRect();
  const visible=diag().open && r.top>=0 && r.bottom<=innerHeight && button().contains(document.elementFromPoint(r.left+r.width/2,r.top+r.height/2));
  const topDelta=Math.round(r.top-baselineTop);
  await key("AX");
  return {zone:zone(),expected,named,describes,owned,sections:sections.length,layout,visible,topDelta,overflow:host.scrollWidth>innerWidth,focus:document.activeElement===oldCopy,diagnostic:diag().open,feedback:!!button().parentElement.querySelector('[role="status"]')};
}
async function test() {
  now=realDate.parse("2027-01-10T17:01:01Z");
  await key("New_York");await until(()=>zone()==="America/New_York");
  root.render(<InventoryRuns token={token}/>);
  await until(header);header().focus();await key("Enter");await until(diag);
  await prepare();
  const before=await observe();
  await key("Lima");await until(()=>zone()==="America/Lima");
  window.dispatchEvent(new Event("online"));
  await until(()=>reads===2);await frame();await frame();await frame();
  const after=await observe();
  await key("Tab");
  after.next=document.activeElement===config();
  check(!bad&&reads===2,"extra calls");
  return {n:4,kind,bytes:new TextEncoder().encode(body()).length,steps:[{scenario,width:innerWidth,before,after,responseCodes}],userAgent:navigator.userAgent};
}
const send=data=>local("/capture",{method:"POST",body:JSON.stringify(data)});
test().then(send,e=>send({problem:String(e).slice(0,200),steps:[]}));
