import "../src/main.jsx";
import {openInventoryPolicy, openInventoryRecords} from "./unified-monitor-controls.js";

const find = selector => document.querySelector(selector);
const check = (condition,message) => { if (!condition) throw new Error(message); };
const button = (label,parent=document) => [...parent.querySelectorAll("button")].find(node => node.textContent.trim() === label || node.getAttribute("aria-label") === label);
async function until(predicate,message) {
  for (let n=0;n<250;n++) { const result=predicate(); if(result) return result; await new Promise(resolve=>setTimeout(resolve,20)); }
  throw new Error(message);
}
async function click(label,parent=document) {
  (await until(()=>{const node=button(label,parent);return node&&!node.disabled&&node;},"missing control "+label)).click();
}
async function openRun(id, parentId=id) {
  const search=await until(()=>find('[aria-label="按操作编号查找"]'),"missing history search");
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set.call(search,id);
  search.dispatchEvent(new Event("input",{bubbles:true}));
  await click("查找记录");
  const row=await until(()=>document.querySelectorAll(".rf-item").length===1 &&
    find('.rf-active-filter')?.textContent.includes(id) &&
    find('.rf-item[data-operation-id="'+parentId+'"]'),"run receipt not found by number");
  const heading=row.querySelector(".rf-row");
  // Unified exact-ID searches already expand their owning record. Clicking
  // an open row would hide the historical receipt that this test must inspect.
  if(heading.getAttribute("aria-expanded")!=="true") heading.click();
  await until(()=>row.querySelector('.rf-row[aria-expanded="true"]'),"run receipt did not expand");
  return row;
}
async function readObservation(fixture) {
  if (!window.parent.removedObservationReloaded) {
    await openInventoryPolicy("sub2api");
    await until(()=>find('[aria-label="服务配置号池"]')?.textContent.includes("#7"),"saved group missing");
    await click("刷新远端观察");
    const fact=label=>[...(find('[aria-label="远端观察"]')?.querySelectorAll("dt") || [])]
      .find(node=>node.textContent===label)?.nextElementSibling?.textContent.trim();
    await until(()=>fact("可用 OAuth 账号")?.startsWith("1") && fact("可见 OAuth 账号")?.startsWith("2"),
      "the complete list did not show one available account out of two visible accounts");
    await until(()=>button("刷新远端观察")&&!button("刷新远端观察").disabled,"observation still running");
  }
  const counts=await fetch("/fixture/counts",{cache:"no-store"}).then(r=>r.json());
  check(counts.lists===1 && counts.details===0 && counts.writes===1,
    "observation or reload consulted a removed account or made another write: "+JSON.stringify([counts.lists,counts.details,counts.writes]));
  await openInventoryRecords();
  const row=await openRun(fixture.original);
  const receipt=await until(()=>row.querySelector('[aria-label="逐条上传结果"]'),"missing original delivery details");
  check(receipt.textContent.includes(fixture.id) && receipt.textContent.includes("上传成功"),"original saved item no longer readable");
  if (!window.parent.removedObservationReloaded) {
    window.parent.removedObservationReloaded=true;
    location.reload();
    return;
  }
  await fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
}
async function run() {
  await until(()=>find('.accounts-section:not([hidden])') || find('.monitor-page'),"inventory did not mount");
  const fixture=await fetch("/fixture/counts",{cache:"no-store"}).then(r=>r.json());
  if (fixture.scenario==="observe") {
    await readObservation(fixture);
    return;
  }
  check(fixture.priorCreates===fixture.priorCount && fixture.creates===1 && fixture.scopeReads===0 && fixture.browserWrites===0,
    "old receipts or a stale listing caused extra calls");
  await openInventoryRecords();
  const current=await openRun(fixture.operationId,fixture.cycleId);
  check(current.dataset.action==="pool-inspection","maintenance search returned a standalone operation");
  const child=await until(()=>current.querySelector('.rf-body[data-operation-id="'+fixture.operationId+'"]'),"wrong original maintenance operation");
  const phase=await until(()=>child.querySelector('[aria-label="补号阶段"]'),"missing replenishment stage");
  check(!phase.querySelector('[aria-label="逐条历史上传核对"]') && phase.textContent.includes("确认保存1") &&
    phase.textContent.includes("待核实操作"+fixture.pending),"the cycle mixed historical receipts with its own delivery");
  const results=phase.querySelectorAll('[aria-label="逐条上传结果"] li');
  check(results.length===1 && results[0].textContent.includes(fixture.replacement) && results[0].textContent.includes("上传成功"),
    "the cycle did not identify the newly saved credential");
  check(document.documentElement.scrollWidth<=innerWidth+1,"new cycle details overflow the narrow viewport");
  const original=await openRun(fixture.oldAttempt,fixture.original);
  const items=await until(()=>original.querySelector('[aria-label="逐条上传结果"]'),"prior upload receipt not readable");
  check(items.querySelectorAll("li").length===fixture.priorCount && items.textContent.includes(fixture.oldItem) &&
    [...items.querySelectorAll("strong")].every(node=>node.textContent==="上传成功"),"original saved deliveries changed");
  const archive=await openRun(fixture.scopeCheck);
  const previous=await until(()=>archive.querySelector('[aria-label="逐条历史上传核对"] [data-operation-id="'+fixture.oldAttempt+'"]'),
    "archived scope check unreadable");
  check(previous.dataset.checkState==="accounted" && previous.textContent.includes(fixture.email) &&
    previous.textContent.includes("远端账号 #101") && previous.textContent.includes("当前范围不可见"),
    "archived receipt lost its original identity or scope outcome");
  if (!window.parent.historicalReceiptReloaded) {
    window.parent.historicalReceiptReloaded={requests:fixture.requests};
    location.reload();
    return;
  }
  await click("读取本地记录");
  await until(()=>button("读取本地记录")&&!button("读取本地记录").disabled,"local history reload did not finish");
  const final=await fetch("/fixture/counts",{cache:"no-store"}).then(r=>r.json());
  check(final.creates===1 && final.priorCreates===fixture.priorCount && final.scopeReads===0 &&
    final.requests===window.parent.historicalReceiptReloaded.requests && final.browserWrites===0,"history reload contacted the target");
  await fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
}
run().catch(error=>fetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message})}));
