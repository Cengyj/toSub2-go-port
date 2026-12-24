import React from "react";
import {createRoot} from "react-dom/client";
import {flushSync} from "react-dom";
import "SOURCE/styles.css";
import "SOURCE/components/inventory/inventory.css";
import "SOURCE/components/inventory/manualUpload.css";
import "SOURCE/components/inventory/warehouse.css";
import {ItemDialog} from "SOURCE/components/inventory/item.jsx";
import {InventoryRuns} from "SOURCE/components/inventory/runs.jsx";

const params = new URLSearchParams(location.search);
const n = Number(params.get("n")), samples = Number(params.get("samples")), kind = params.get("kind");
const host = document.getElementById("root"), root = createRoot(host);
const node = query => host.querySelector(query);
const post = window.fetch.bind(window);
const now = () => performance.now();
const frame = () => new Promise(resolve => requestAnimationFrame(resolve));
let stage = "initial", reads = 0, bad = false, payload, active;
const result = {kind,n,steps:[],userAgent:navigator.userAgent};
const check = (ok, message) => { if (!ok || bad) throw Error(stage+" / "+message); };
const op = i => ("op-" + String(i).padStart(15, "0"));
const id = i => String(i + 1).padStart(64, "0");
const at = i => new Date(Date.UTC(2026,10,24,0,0,i)).toISOString();
const token = "synthetic-test-only";
let copied = "";
Object.defineProperty(navigator,"clipboard",{value:{writeText:async value => {copied = value;}}});
const key = async name => check((await post("/key/"+name,{method:"POST"})).ok,"key event refused");
window.fetch = async (url,options={}) => {
  const local = new URL(url,location.href);
  if (local.origin !== location.origin || local.pathname !== "/api/inventory/"+(kind==="history" ? "items/"+id(0) : "runs")
    || options.method !== "GET" || options.headers["X-Console-Token"] !== token || options.cache!=="no-store") {
    bad=true; throw Error("unexpected request");
  }
  ++reads;
  return new Response(payload,{headers:{"Content-Type":"application/json","Cache-Control":"no-store"}});
};

function createFixture() {
  const stamp = at(0);
  if (kind==="history") {
    const events = Array.from({length:n+1},(_,i)=>({at:at(i),state:i%2 ? "available":"claimed",
      code:i%2 ? "account_busy":"CLAIMED",target:"cpa",generation:1,operationId:op((i/2)|0),
      configVersion:3,policyVersion:2,instance:"https://example.invalid"}));
    const item={id:id(0),email:"user@example.invalid",state:"available",revision:n,generation:1,compatible:["cpa"],
      actions:{download:true},source:"cpa",importedAt:stamp,history:events.slice(0,n)};
    return [JSON.stringify(item),JSON.stringify({...item,history:events,state:"claimed",revision:n+1}),events];
  }
  const run={schema:1,target:"cpa",operationId:"active-fixture",action:"execute",at:stamp,configRevision:"revision-1",policyRevision:2,
    code:"verification_pending",finishedAt:at(n+10),pending:n,accepted:0,planned:0,remaining:0,dispatched:0};
  const checks = Array.from({length:n+1},(_,i)=>({id:id(i),operationId:op(i),state:"pending",code:"cpa_saved_waiting_listing",
    deliveryOutcome:"saved",observedAt:kind==="vary" ? at(i):stamp,email:"user"+i+"@example.invalid",remoteId:"user"+i+".json"}));
  function doc(size) {
    const record = kind==="claim" ? {...run, code:"started", finishedAt:undefined, planned:1, pending:0, remaining:1,
      claims:checks.slice(0,size).map(({id,operationId})=>({id,operationId,generation:1})),
      candidateSkips:checks.slice(0,size-1).map(({id,operationId})=>({id,operationId,state:"skipped",outcome:"not_sent",code:"account_busy"}))} :
      {...run,pending:size,receiptChecks:checks.slice(0,size)};
    return JSON.stringify({items:[record],total:1});
  }
  return [doc(n),doc(n+1),checks];
}
const click = button => {check(button && !button.disabled,"no control");button.focus({preventScroll:true});button.click();};
async function until(act, ready) {
  await new Promise((resolve,reject)=>{
    const observer = new MutationObserver(probe);
    const timer = setTimeout(()=>finish(new Error(stage+" timeout")),40000);
    function finish(error) {observer.disconnect();clearTimeout(timer);error?reject(error):resolve();}
    function probe() {try{if(ready())finish();}catch(e){finish(e);}}
    observer.observe(host,{subtree:true,childList:true,attributes:true,characterData:true});
    try {act();probe();}catch(e){finish(e);}
  });
}
async function measure(name,act,ready) {
  stage=name;
  const start=now();
  await until(act,ready);
  const readyUS = Math.round((now()-start)*1000);
  await frame();
  await frame();
  active[name]=[readyUS,Math.round((now()-start)*1000)];
  check(!document.hidden && ready(),"unstable commitment");
}
const outer = () => node(".stock-history-disclosure");
const list = () => node(".stock-history");
const panel = () => node(".rf-diagnostics");
const toggler = d => d.querySelector(":scope > summary");
const stats = d => [d.querySelectorAll("*").length,d.querySelectorAll("button").length];
function verifyHistory(events,size) {
  const rows=list().children;
  check(rows.length===size && list().getAttribute("aria-label")==="最近操作在前","history size/label");
  for(let i=0;i<size;i++)check(rows[i].querySelector("time")?.dateTime===events[size-1-i].at,"history order");
}
async function history(fixture, i) {
  const [original,changed,events]=fixture;
  const show=()=>root.render(<ItemDialog key={i} token={token} id={id(0)} onActivity={()=>{}} onClose={()=>root.render(null)}/>);
  const mounted=()=>outer()&&!outer().open&&toggler(outer()).textContent.includes(n+" 条");
  await measure("detail",show,mounted);
  active.initial=stats(outer());
  const button=toggler(outer());
  check(button.tagName==="SUMMARY" && button.tabIndex===0,"native summary focus");
  await measure("open",()=>click(button),()=>outer().open&&list()?.childElementCount===n);
  active.expanded=stats(outer());
  verifyHistory(events,n);
  const nested=list().firstElementChild.querySelector("details"), head=toggler(nested), selected=events[n-1].operationId;
  check(!nested.open && head.tabIndex===0,"nested initial state");
  const inspecting=()=>nested.open && nested.querySelector("code")?.textContent===selected;
  await measure("event",()=>click(head),inspecting);
  const copy=nested.querySelector("button");
  copied=""; click(copy);
  await frame();
  check(copied===selected && document.activeElement===copy,"copy binding");
  payload=changed;
  await measure("refresh",()=>node('[aria-label="读取本地状态"]').click(),()=>list()?.childElementCount===n+1);
  verifyHistory(events,n+1);
  check(nested===list().children[1].querySelector("details")&&inspecting()&&document.activeElement===copy,"append lost disclosure or focus");
  await measure("close",()=>click(button),()=>!outer().open);
  active.folded=stats(outer());
  await measure("reopen",()=>click(button),()=>outer().open && list()?.childElementCount===n+1 &&
    list().children[1].querySelector("details").open && list().children[1].querySelector("code")?.textContent===selected);
  check(document.activeElement===button,"reopen button lost focus");
  if(i===0 && n<=1000) {
    stage="keys";
    await key("Space");await frame();await frame();check(!outer().open,"space");
    await key("Enter");await frame();await frame();check(outer().open,"enter");
    const rectangles = Element.prototype.getClientRects;
    let measurements=0, hidden=0, spent=0;
    Element.prototype.getClientRects = function() {
      measurements++;
      if(this.closest(".stock-event-detail:not([open])"))hidden++;
      const start=now(), answer=rectangles.call(this);
      spent+=now()-start;
      return answer;
    };
    const started=now();
    try {await key("Tab");} finally {Element.prototype.getClientRects=rectangles;}
    active.tab={elapsed_ms:now()-started,rect_ms:spent,measurements,hidden};
    await frame();check(document.activeElement===toggler(list().firstElementChild.querySelector("details")),"tab order");
    await key("Enter");await frame();await frame();
    check(list().firstElementChild.querySelector("details").open && list().firstElementChild.querySelector("code")?.textContent===events[n].operationId,"inner enter");
  }
  await measure("dismiss",()=>click(node('[aria-label="关闭凭证详情"]')),()=>!node(".stock-detail"));
  payload=original;
  await measure("return",show,mounted);
  check(!outer().open && !outer().querySelector("details[open]"),"dialog inherited old disclosure");
  flushSync(()=>root.render(null));
}
async function runDetails(fixture,i) {
  const [,changed]=fixture;
  const feed=()=>node(".rf-row"), body=()=>node(".rf-body");
  const ready=()=>body() && panel() && !panel().open && (kind==="claim" ?
    node('[aria-label="本轮候选跳过原因"] ul')?.childElementCount===n-1 :
    node('[aria-label="逐条库存凭证回执核对"]')?.childElementCount===n);
  await measure("detail",()=>root.render(<InventoryRuns key={i} token={token}/>),()=>feed()?.getAttribute("aria-expanded")==="false");
  active.initial=stats(host);
  await measure("open",()=>click(feed()),ready);
  active.expanded=stats(body());
  active.diagnostics=stats(panel());
  const table=()=>node(".rf-claim-list tbody");
  const diagnosticReady=()=>panel().open && (kind==="claim"?table()?.childElementCount===n:node(".rf-operation-id code")?.textContent==="active-fixture");
  const button=toggler(panel());
  await measure("event",()=>click(button),diagnosticReady);
  const rowCount=()=>kind==="claim" ? table()?.childElementCount : node('[aria-label="逐条库存凭证回执核对"]')?.childElementCount;
  const text=()=>kind==="claim" ? table()?.firstElementChild?.cells[1].querySelector("code") : node('[aria-label="逐条库存凭证回执核对"] li code');
  check(text()?.textContent===op(0),"receipt identity");
  const input=node(".rf-filter-search input");
  await measure("edit",()=>{
    input.focus({preventScroll:true});
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set.call(input,"value");
    input.dispatchEvent(new Event("input",{bubbles:true}));
  },()=>input.value==="value"&&node(".rf-filter-search button[type=button]"));
  check(rowCount()===n && panel().open && document.activeElement===input,"edit lost open diagnostic");
  const copy=text().parentElement.querySelector("button");
  copied="";click(copy);await frame();check(copied===op(0),"wrong copy target");
  payload=changed;
  await measure("refresh",()=>node(".rf-reload").click(),()=>rowCount()===n+1 && !!node(".rf-reload:enabled"));
  check(panel().open && document.activeElement===copy,"refresh lost focus or disclosure");
  const rows=kind==="claim"?table().children:node('[aria-label="逐条库存凭证回执核对"]').children;
  for(let j=0;j<=n;j++)check((kind==="claim"?rows[j].cells[1].querySelector("code").textContent:rows[j].dataset.operationId)===op(j),"original sequence");
  await measure("close",()=>click(button),()=>!panel().open);
  active.folded=stats(panel());
  await measure("reopen",()=>click(button),()=>panel().open && rowCount()===n+1);
  if(i===0 && n<=1000) {
    stage="run keys";
    await key("Space");await frame();await frame();check(!panel().open,"space");
    await key("Enter");await frame();await frame();check(panel().open&&rowCount()===n+1,"enter");
  }
  await measure("dismiss",()=>click(feed()),()=>!body());
  await measure("return",()=>click(feed()),()=>body()&&panel()&&!panel().open);
  flushSync(()=>root.render(null));
}
async function run() {
  const fixture=createFixture();
  result.bytes=new TextEncoder().encode(fixture[1]).length;
  check(result.bytes+4096 < (kind==="history"?4:32)*1024*1024,"metadata exceeded");
  await frame();
  for(let i=0;i<samples;i++){
    active={};reads=0;payload=fixture[0];await frame();
    if(kind==="history")await history(fixture,i);else await runDetails(fixture,i);
    active.reads=reads;
    check(reads===(kind==="history"?3:2),"extra mocked call "+reads);
    result.steps.push(active);
  }
  return result;
}
const send = data => post("/capture",{method:"POST",body:JSON.stringify(data)});
run().then(send,e=>send({problem:String(e).slice(0,200),steps:result.steps}));
