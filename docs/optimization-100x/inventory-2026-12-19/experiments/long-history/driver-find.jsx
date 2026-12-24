import React from "react";
import {createRoot} from "react-dom/client";
import "SOURCE/styles.css";
import "SOURCE/components/inventory/inventory.css";
import "SOURCE/components/inventory/manualUpload.css";
import "SOURCE/components/inventory/warehouse.css";
import {ItemDialog} from "SOURCE/components/inventory/item.jsx";
import {InventoryRuns} from "SOURCE/components/inventory/runs.jsx";

const host=document.getElementById("root"), post=window.fetch.bind(window);
const params=new URLSearchParams(location.search), kind=params.get("kind"), search=params.get("search");
const token="synthetic-test-only", id="1".repeat(64), at=i=>new Date(Date.UTC(2026,10,24,0,0,i)).toISOString();
const needle="syntheticlookup12345";
const frame=()=>new Promise(resolve=>requestAnimationFrame(resolve));
const q=selector=>host.querySelector(selector);
const wait=ms=>new Promise(resolve=>setTimeout(resolve,ms));
const check=(ok,reason)=>{if(!ok)throw Error(reason);};
async function until(test) {for(let i=0;i<150;i++){if(test())return;await frame();}throw Error("missing node");}
const events=Array.from({length:4},(_,i)=>({
    at:at(i), state:i%2?"available":"claimed", code:i%2?"account_busy":"CLAIMED", generation:1,
    operationId:i===3?needle:"other-id-"+i,target:"cpa",
}));
const item={id,email:"fixture@example.invalid",state:"available",revision:4,generation:1,compatible:["cpa"],
  actions:{download:true,remove:true},source:"cpa",importedAt:at(0),history:events};
const claims=events.map(({operationId,generation},i)=>({id:String(i+1).repeat(64),operationId,generation}));
const run={schema:1,target:"cpa",operationId:"active-fixture",action:"execute",at:at(0),configRevision:"revision-1",policyRevision:2,
    code:"started",pending:0,accepted:0,planned:1,remaining:1,dispatched:0,claims,
    candidateSkips:claims.slice(0,3).map(({id,operationId})=>({id,operationId,state:"skipped",outcome:"not_sent",code:"account_busy"}))};
let reads=0,bad=false;
const payload=JSON.stringify(kind==="history"?item:{items:[run],total:1});
window.fetch=async(url,options={})=>{
  const here=new URL(url,location.href);
  if(here.origin!==location.origin || here.pathname!=="/api/inventory/"+(kind==="history"?"items/"+id:"runs") ||
     options.method!=="GET" || options.headers["X-Console-Token"]!==token || options.cache!=="no-store") {
    bad=true;throw Error("unplanned request");
  }
  reads++;return new Response(payload,{headers:{"Content-Type":"application/json"}});
};
const outer=()=>q(search==="native"?"details":kind==="history"?".stock-history-disclosure":".rf-diagnostics");
const inner=()=>q(search==="native"?"details details":".stock-history li:first-child > details");
const target=()=>[...host.querySelectorAll("code")].find(code=>code.textContent===needle);
function snapshot() {
  const code=target(), visible=!!outer()?.open && (kind!=="history" || !!inner()?.open);
  return {outer:!!outer()?.open,inner:!!inner()?.open,present:!!code,
    exposed:visible&&!!code&&code.getClientRects().length>0,
    genericTarget:!!q(":target"),selected:getSelection().toString()===needle};
}
async function find() {
  getSelection().removeAllRanges();
  const start=document.createRange();start.setStart(host,0);start.collapse(true);
  getSelection().addRange(start);
  const match=window.find(needle,true,false,true,false,false,false);
  await frame();await frame();await frame();
  return {match,...snapshot()};
}
async function inspect() {
  const out={search,fragmentAPI:!!document.fragmentDirective};
  if(search!=="native"){
    const root=createRoot(host);
    root.render(kind==="history"?<ItemDialog id={id} token={token} onClose={()=>{}} onActivity={()=>{}} onRemove={()=>{bad=true}}/>:
      <InventoryRuns token={token} initialRun={{target:"cpa",operationId:run.operationId}}/>);
  }
  await until(outer);
  if(search==="window"){
    out.collapsed=snapshot();
    check(!out.collapsed.outer,"initially open");
    out.attempt=await find();
    if(!outer().open)outer().querySelector("summary").click();
    if(kind==="history"){
      await until(inner);
      if(inner().open)inner().querySelector("summary").click();
      await frame();await frame();
      out.nestedAttempt=await find();
      if(!inner().open)inner().querySelector("summary").click();
    }
    await until(target);
    await frame();await frame();
    out.openAttempt=await find();
    check(out.openAttempt.match && out.openAttempt.selected && out.openAttempt.exposed,"positive find control");
  }else{
    // Chrome may retry text fragments shortly after the initial load.
    await wait(3500);
    out.fragment=snapshot();
  }
  out.reads=reads;
  check(!bad&&reads===(search==="native"?0:1),"unexpected business call");
  return {kind,n:4,steps:[out],userAgent:navigator.userAgent};
}
const send=data=>post("/capture",{method:"POST",body:JSON.stringify(data)});
inspect().then(send,e=>send({problem:String(e).slice(0,200),steps:[]}));
