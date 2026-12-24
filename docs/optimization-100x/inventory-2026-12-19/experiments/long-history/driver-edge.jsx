import React from "react";
import {createRoot} from "react-dom/client";
import "SOURCE/styles.css";
import "SOURCE/components/inventory/inventory.css";
import "SOURCE/components/inventory/warehouse.css";
import {ItemDialog} from "SOURCE/components/inventory/item.jsx";

const host=document.getElementById("root"), root=createRoot(host), post=window.fetch.bind(window);
const token="synthetic-test-only", id="1".repeat(64), at=i=>new Date(Date.UTC(2026,10,24,0,0,i)).toISOString();
const frame=()=>new Promise(resolve=>requestAnimationFrame(resolve));
const node=selector=>host.querySelector(selector);
const check=(ok,reason)=>{if(!ok)throw Error(reason);};
let reads=0, bad=false;
const events=["CLAIMED","account_busy","LOCAL_REMOVAL_PENDING","LOCAL_REMOVED"].map((code,index)=>({
    at:at(index), state:index===0?"claimed":"available", code, generation:1,
    ...(index<2?{operationId:"synthetic-lookup-12345",target:"cpa"}:{}),
}));
const item={id,email:"fixture@example.invalid",state:"available",revision:2,generation:1,compatible:["cpa"],
  actions:{download:true,remove:true},source:"cpa",importedAt:at(0),history:events.slice(0,2)};
const updated={...item,revision:4,actions:{},removalRequestedAt:at(2),removedAt:at(3),code:"LOCAL_REMOVED",history:events};
let payload=JSON.stringify(item);
window.fetch=async(url,options={})=>{
  const here=new URL(url,location.href);
  if(here.origin!==location.origin || here.pathname!=="/api/inventory/items/"+id || options.method!=="GET" ||
    options.headers["X-Console-Token"]!==token || options.cache!=="no-store") {
    bad=true;throw Error("unplanned request");
  }
  reads++;return new Response(payload,{headers:{"Content-Type":"application/json"}});
};
async function until(predicate) {
  for(let tries=0;tries<180;tries++) {if(predicate())return; await frame();}
  throw Error("no fixture readiness");
}
async function press(from,key) {
  from.focus({preventScroll:true});
  check(document.activeElement===from,"focus setup failed");
  check((await post("/key/"+key,{method:"POST"})).ok,"no key");
  await frame();await frame();
}
async function run() {
  root.render(<ItemDialog id={id} token={token} onClose={()=>{}} onActivity={()=>{}} onRemove={()=>{bad=true}}/>);
  await until(()=>node(".stock-detail-downloads")&&node(".stock-remove"));
  const refresh=node('[aria-label="读取本地状态"]'), close=node('[aria-label="关闭凭证详情"]');
  const meta=node(".stock-identifiers > summary"), outer=node(".stock-history-disclosure > summary");
  const out={};
  await press(close,"Tab");
  out.fromCloseBeforeRemoval=document.activeElement===meta;
  payload=JSON.stringify(updated);
  refresh.click();
  await until(()=>!node(".stock-detail-downloads")&&!node(".stock-remove")&&outer.textContent.includes("4 条"));
  await press(close,"Tab");
  out.fromCloseAfterRemoval=document.activeElement===meta;
  out.closeSkippedToRefresh=document.activeElement===refresh;
  await press(meta,"Tab");
  out.fromMetadataToHistory=document.activeElement===outer;
  await press(outer,"Enter");
  await until(()=>node(".stock-history li:nth-child(4) summary"));
  const first=node(".stock-history li:first-child summary"), last=node(".stock-history li:nth-child(4) summary");
  await press(outer,"Tab");
  out.fromOpenHistoryToFirstEvent=document.activeElement===first;
  await press(last,"Tab");
  out.wrapAfterLastEvent=document.activeElement===refresh;
  await press(outer,"Enter");
  await until(()=>!node(".stock-history-disclosure").open);
  await press(outer,"Tab");
  out.wrapAfterCollapsedHistory=document.activeElement===refresh;
  check(!bad&&reads===2,"unexpected business call");
  out.reads=reads;
  return {kind:"history",n:4,steps:[out],bytes:new TextEncoder().encode(payload).length,userAgent:navigator.userAgent};
}
const send=data=>post("/capture",{method:"POST",body:JSON.stringify(data)});
run().then(send,e=>send({problem:String(e).slice(0,200),steps:[]}));
