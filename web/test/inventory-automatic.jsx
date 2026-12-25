import "../src/main.jsx";
import {openInventoryRecords} from "./unified-monitor-controls.js";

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
async function run() {
  await until(()=>find('.accounts-section:not([hidden])') || find('.monitor-page'),"inventory did not mount");
  const fixture=await fetch("/fixture/counts",{cache:"no-store"}).then(r=>r.json());
  check(fixture.writes.join()==="delete,create" && fixture.browserWrites===0,"automatic mutations were not ordered cleanup then replenish");
  await openInventoryRecords("sub2api");
  const row=await until(()=>find('.rf-item[data-operation-id="'+fixture.cycleId+'"]'),"automatic history receipt missing");
  check(document.querySelectorAll(".rf-item").length===1 && row.dataset.action==="pool-inspection" &&
    row.querySelector(".rf-action").textContent==="号池巡检" && row.querySelector(".rf-metrics").textContent.includes("已清理1 条") &&
    row.querySelector(".rf-metrics").textContent.includes("已补充1 条"),"one cycle was split or lost its counters");
  const cleaned = row.querySelector('.rf-metric[data-metric="cleanup"]');
  const added = row.querySelector('.rf-metric[data-metric="replenish"]');
  check(getComputedStyle(cleaned).color !== getComputedStyle(added).color &&
    [cleaned, added].every(metric => getComputedStyle(metric).color === getComputedStyle(metric.querySelector("b")).color),
    "cleanup and replenishment should have distinct label and count colors");
  row.querySelector(".rf-row").click();
  const child=await until(()=>row.querySelector('.rf-body[data-operation-id="'+fixture.operationId+'"]'),"original maintenance receipt missing");
  const cleanup=await until(()=>child.querySelector('[aria-label="清理阶段"]'),"cleanup phase missing");
  const replenish=child.querySelector('[aria-label="补号阶段"]');
  check(cleanup.textContent.includes("removed@example.invalid") && cleanup.textContent.includes("账号错误 HTTP 401") &&
    cleanup.textContent.includes("已删除") && replenish?.textContent.includes("确认保存1") &&
    row.querySelectorAll('[aria-label="逐条上传结果"] li').length===1,"combined history lost account identity or upload receipt");
  check(document.documentElement.scrollWidth<=innerWidth+1,"combined record overflows narrow viewport");
  if (!window.parent.automaticCycleReloaded) {
    window.parent.automaticCycleReloaded=true;
    location.reload();
    return;
  }
  const bootstrap=await fetch("/api/bootstrap",{cache:"no-store"}).then(r=>r.json());
  const receipt=await fetch("/api/inventory/runs?"+new URLSearchParams({target:"sub2api",operationId:fixture.operationId,page:1,pageSize:1}),
    {headers:{"X-Console-Token":bootstrap.token},cache:"no-store"}).then(r=>r.json());
  check(receipt.total===1 && receipt.items[0].action==="auto-maintain" && receipt.items[0].operationId===fixture.operationId &&
    receipt.items[0].cleanupStage.cleaned===1 && receipt.items[0].replenishStage.accepted===1,
    "read-only operation lookup lost the original phases");
  await click("读取本地记录");
  await until(()=>button("读取本地记录")&&!button("读取本地记录").disabled,"history refresh did not finish");
  const final=await fetch("/fixture/counts",{cache:"no-store"}).then(r=>r.json());
  check(final.cycleId===fixture.cycleId && final.operationId===fixture.operationId && final.writes.join()==="delete,create" && final.browserWrites===0,
    "reloading or reading the original cycle repeated a mutation");
  await fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
}
run().catch(error=>fetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message})}));
