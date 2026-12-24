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
const article=()=>all(".rf-list > section > article").find(x=>x.dataset.operationId===op&&x.querySelector(".rf-target").textContent==="CPA");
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
function verifyGroups() {
  const groups=all(".rf-list > section");
  const dates=[...new Set(items.map(x=>day(x.at)))];
  check(eq(groups.map(x=>x.getAttribute("aria-label")),dates),"incorrect section labels");
  check(groups.every((section,i)=>section.querySelector(":scope > .rf-columns > h3.rf-day")?.textContent===dates[i]),"missing named day heading");
  const rows=all(".rf-list > section > article.rf-item");
  check(rows.length===items.length&&rows.every((entry,i)=>entry.dataset.operationId===items[i].operationId&&
    entry.closest("section").getAttribute("aria-label")===day(items[i].at)&&entry.querySelector(".rf-time").textContent===clock(items[i].at)&&
    entry.querySelector(".rf-target").textContent===(items[i].target==="cpa"?"CPA":"Sub2API")),"changed order or wrong group");
  check(all(".rf-item--open").length===1&&article()?.classList.contains("rf-item--open"),"wrong expanded item");
  const body=article().querySelector(".rf-body");
  check(header().getAttribute("aria-expanded")==="true"&&header().getAttribute("aria-controls")===body.id&&
    body.getAttribute("aria-labelledby")===header().id&&body.getAttribute("role")==="region","lost header/body ARIA link");
  return dates;
}
async function refresh(label) {
  const count=reads+1;
  window.dispatchEvent(new Event("online"));
  await until(()=>reads===count);
  await frame();await frame();await frame();
  check(!bad&&reads===count,"extra API operation");
  const dates=verifyGroups(),rect=button().getBoundingClientRect();
  const at=diag().querySelector("time").textContent;
  const today=new Date(selected.at).toDateString()===new Date().toDateString();
  const expect=new Intl.DateTimeFormat("zh-CN",{...(today?{}:{month:"2-digit",day:"2-digit"}),hour:"2-digit",minute:"2-digit",second:"2-digit",hour12:false}).format(new Date(selected.at));
  check(at===expect,"stale diagnostic clock");
  const row={label,zone:zone(),day:article().closest("section").getAttribute("aria-label"),groups:dates.length,at,
    article:article()===original,header:header()===oldHeader,diagnostics:diag()===oldSummary,button:button()===oldCopy,
    disclosure:diag().open,focus:document.activeElement===oldCopy,copyFeedback:!!button().parentElement.querySelector('[role="status"]'),
    visible:diag().open&&rect.height>0&&rect.top>=0&&rect.bottom<=innerHeight&&button().contains(document.elementFromPoint(rect.left+rect.width/2,rect.top+rect.height/2)),
    topDelta:Math.round(rect.top-baselineTop)};
  await key("Tab");
  row.tab=document.activeElement===config();
  copied="";
  if(row.tab)await key("Enter");
  row.nextCopy=copied===selected.configRevision;
  return row;
}
async function test(){
  await key("New_York");await until(()=>zone()==="America/New_York");
  root.render(<InventoryRuns token={token} initialRun={direct?{target:"cpa",operationId:op}:undefined}/>);
  await until(header);
  if(!direct){header().focus();await key("Enter");}
  await until(diag);verifyGroups();
  const stages=[];
  async function checkRead(label,change){
    await prepare();
    if(change)await change();
    stages.push(await refresh(label));
  }
  await checkRead("same");
  await checkRead("midnight",()=>{now=realDate.parse("2026-07-16T04:00:05Z");});
  await checkRead("winter",()=>{now=realDate.parse("2027-01-10T17:01:01Z");});
  const equalOffset=new Date().getTimezoneOffset();
  await checkRead("move",async()=>{await key("Lima");await until(()=>zone()==="America/Lima");});
  check(equalOffset===new Date().getTimezoneOffset(),"zone change altered current offset");
  const movedHeader=header();
  movedHeader.focus();await key("Enter");
  const movedClosed=!diag()&&movedHeader===header()&&document.activeElement===movedHeader;
  header().focus();await key("Enter");await until(diag);
  const movedReopened=movedHeader===header()&&document.activeElement===header()&&!diag().open;
  let otherTarget=true;
  if(items.includes(peer)){
    const peerArticle=all(".rf-list > section > article").find(x=>x.dataset.operationId===op&&x.querySelector(".rf-target").textContent==="Sub2API");
    const peerHeader=peerArticle.querySelector(".rf-row");
    peerHeader.focus();await key("Enter");
    otherTarget=peerArticle.classList.contains("rf-item--open")&&document.activeElement===peerHeader&&
      !diag()&&peerArticle.querySelector(".rf-diagnostics").textContent.includes(peer.configRevision);
    const old=header();
    old.focus();await key("Enter");await until(diag);
    otherTarget=otherTarget&&old===header()&&document.activeElement===old&&!diag().open;
  }
  if(!direct)await checkRead("prepend",()=>{
    items=[row("2026-08-04T20:00:00Z","newest-00001"),...items];version++;
  });
  await checkRead("return",async()=>{await key("New_York");await until(()=>zone()==="America/New_York");});
  check(stages[0].day!==stages[3].day,"selected record did not change date");
  const anchored=header();anchored.focus();await key("Enter");
  const closed=!diag()&&anchored===header()&&document.activeElement===anchored;
  header().focus();await key("Enter");await until(diag);
  const reopened=anchored===header()&&document.activeElement===header()&&!diag().open;
  verifyGroups();
  check(!bad&&reads===(direct?6:7),"unexpected traffic");
  return {n:4,kind,bytes:new TextEncoder().encode(body()).length,steps:[{scenario,width:innerWidth,stages,closed,reopened,movedClosed,movedReopened,otherTarget,responseCodes}],userAgent:navigator.userAgent};
}
const send=data=>local("/capture",{method:"POST",body:JSON.stringify(data)});
async function testAdjacent(){
  await key("New_York");await until(()=>zone()==="America/New_York");
  now=realDate.parse("2027-01-10T17:01:01Z");
  root.render(<InventoryRuns token={token}/>);
  await until(header);
  header().focus();await key("Enter");await until(diag);verifyGroups();
  const next=()=>all(".rf-list > section > article").find(x=>scenario==="split"?
    x.querySelector(".rf-target").textContent==="Sub2API":x.dataset.operationId===older.operationId)?.querySelector(".rf-row");
  const stages=[];
  for(const name of ["Lima","New_York"]){
    await prepare();
    const start=next();
    start.focus();await frame();
    check(document.activeElement===start,"must start on adjacent header");
    const pos=start.getBoundingClientRect().top;
    const expected=reads+1;
    await key(name);await until(()=>zone()==="America/"+name);
    window.dispatchEvent(new Event("online"));
    await until(()=>reads===expected);
    await frame();await frame();await frame();
    verifyGroups();
    const finish=next();
    const bounds=finish.getBoundingClientRect();
    const row={zone:zone(),peer:finish===start,focus:document.activeElement===finish,diagnostics:diag().open,copyFeedback:!!button().parentElement.querySelector('[role="status"]'),topDelta:Math.round(bounds.top-pos),visible:bounds.bottom>=0&&bounds.top<innerHeight};
    await key("Enter");await frame();
    row.activate=finish.getAttribute("aria-expanded")==="true";
    if(row.activate){header().focus();await key("Enter");await until(diag);}
    stages.push(row);
  }
  // Reappearing in a later response must not steal focus back from search.
  const previousItems=items;
  const away=scenario==="split"?peer:older;
  const input=q('.rf-filter-search input');
  next().focus();
  for(const returning of [false,true]){
    items=returning?previousItems:previousItems.filter(row=>row!==away);
    version++;
    const expected=reads+1;
    window.dispatchEvent(new Event("online"));
    await until(()=>reads===expected);
    await frame();await frame();await frame();
    verifyGroups();
    check(!!next()===returning,"incorrect adjacent operation");
    if(!returning)input.focus();
  }
  check(document.activeElement===input,"stale focus after re-insertion");
  check(!bad&&reads===5,"extra traffic");
  return {n:4,kind,bytes:new TextEncoder().encode(body()).length,steps:[{scenario,width:innerWidth,stages,responseCodes}],userAgent:navigator.userAgent};
}
(ADJACENT ? testAdjacent() : test()).then(send,e=>send({problem:String(e).slice(0,200),steps:[]}));
