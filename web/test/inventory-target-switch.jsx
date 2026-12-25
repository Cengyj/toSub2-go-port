import "../src/main.jsx";
import {openInventoryPolicy, openInventoryRecords, selectedMonitorTarget} from "./unified-monitor-controls.js";

const find = selector => document.querySelector(selector);
const check = (condition, message) => {if (!condition) throw new Error(message);};
const counts = () => fetch("/fixture/counts", {cache:"no-store"}).then(response=>response.json());
const button = name => [...document.querySelectorAll("button")].find(node=>node.getClientRects().length && node.textContent.trim()===name && !node.disabled);
async function waitFor(read, message) {
  for (let n=0;n<250;n++) {const value=await read(); if(value) return value; await new Promise(resolve=>setTimeout(resolve,20));}
  throw new Error(message);
}
async function attemptBusyApply(target) {
  const bootstrap=await fetch("/api/bootstrap",{cache:"no-store"}).then(response=>response.json());
  const headers={"X-Console-Token":bootstrap.token,"Content-Type":"application/json"};
  const saved=await fetch("/api/pool-monitor",{headers,cache:"no-store"}).then(response=>response.json());
  const detail=await fetch("/api/inventory/targets/"+target,{headers,cache:"no-store"}).then(response=>response.json());
  const body={version:3,revision:saved.revision,target,...(target==="cpa"?{cpaRevision:saved.cpaRevision}:{}),enabled:false,automationPolicy:saved.automationPolicies[target],
    inventoryPolicy:{...saved.inventoryPolicies[target],configRevision:detail.connection.revision}};
  const response=await fetch("/api/pool-monitor",{method:"POST",headers,body:JSON.stringify(body)});
  const refusal=await response.json();
  check(response.status===409&&refusal.code==="busy"&&refusal.revision===saved.revision&&refusal.target===saved.target,
    "backend did not reject the current-version complete policy as busy");
}
async function apply() {
  (await waitFor(()=>button("保存并应用"),"unified apply unavailable")).click();
}
async function run() {
  if (!window.parent.inspectionTargetSwitched) {
    await openInventoryPolicy("sub2api");
    const original=await counts();
    check(original.running && original.active?.operationId===original.operationId && original.target==="sub2api", "original scheduled operation missing");
    await openInventoryPolicy("cpa");
    let current=await counts();
    check(current.active?.operationId===original.operationId && current.target==="sub2api" && !current.canceled && current.attempts===0,
      "browsing canceled or changed the original operation");
    const master=await waitFor(()=>find('[name="pool-monitor-enabled"]'),"unified master missing");
    if(master.checked)master.click();
    await waitFor(()=>!find('[name="pool-monitor-enabled"]').checked,"disabled target draft did not update");
    check([...document.querySelectorAll("button")].some(node=>node.textContent.trim()==="保存并应用"&&node.disabled),
      "active pipeline did not disable policy application");
    // A disabled button is not the backend interlock. Submit the same current
    // revision directly to prove a concurrent client cannot bypass it.
    await attemptBusyApply("cpa");
    current=await waitFor(async()=>{const value=await counts(); return value.rejected===1 && value;},"running operation did not reject target application");
    check(current.attempts===1 && current.running && current.active?.operationId===original.operationId && current.target==="sub2api" && !current.canceled,
      "busy refusal changed the active target or operation");
    check(selectedMonitorTarget()?.value==="cpa", "busy refusal discarded the requested target");
    await openInventoryPolicy("sub2api");
    await openInventoryPolicy("cpa");
    current=await counts();
    check(current.attempts===1 && !current.canceled, "browsing retried a rejected save");
    await fetch("/fixture/counts?drain=1",{cache:"no-store"});
    current=await waitFor(async()=>{const value=await counts(); return !value.running && value.last?.finishedAt && value;},"original observation did not drain");
    check(current.last.operationId===original.operationId && !current.canceled && current.last.dispatched===0,
      "draining replaced the original operation or dispatched inventory");
    await apply();
    current=await waitFor(async()=>{const value=await counts(); return value.target==="cpa" && value.attempts===2 && value;},"drained policy switch did not apply");
    check(current.rejected===1 && !current.canceled, "drained save replayed or canceled work");
    window.parent.inspectionTargetSwitched={operationId:original.operationId};
    location.reload(); return;
  }
  await waitFor(()=>selectedMonitorTarget()?.value==="cpa" && !find('select[aria-label="监控模式"]'),
    "fresh document did not restore the unified target selection");
  await openInventoryRecords();
  const id=window.parent.inspectionTargetSwitched.operationId;
  const search=await waitFor(()=>find('[aria-label="按操作编号查找"]'),"original operation search missing");
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set.call(search,id);
  search.dispatchEvent(new Event("input",{bubbles:true}));
  await waitFor(()=>find('[aria-label="按操作编号查找"]').value===id,"original operation filter did not update");
  find('[aria-label="查找记录"]').click();
  const parent=await waitFor(()=>{
    const row=find('.rf-item[data-action="pool-inspection"]');
    return row?.querySelector('.rf-body[data-operation-id="'+id+'"]')&&row;
  },"original maintenance receipt missing from its owning cycle after reload");
  check(document.querySelectorAll(".rf-item").length===1&&parent.dataset.operationId!==id&&parent.querySelector(".rf-row")?.getAttribute("aria-expanded")==="true",
    "maintenance lookup duplicated the owned receipt or failed to open its parent");
  const final=await counts();
  check(final.last.operationId===id && final.last.finishedAt && final.last.dispatched===0 && final.target==="cpa" && !final.canceled,
    "saved target or original completion changed after reload");
  await fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
}
run().catch(error=>fetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message})}));
