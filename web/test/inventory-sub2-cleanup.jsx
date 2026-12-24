import "../src/main.jsx";
import {openInventoryPolicy} from "./unified-monitor-controls.js";

const nativeFetch = window.fetch.bind(window);
let cleanupRequest, cleanupReceipt, latestCleanupReceipt, policySaveState, releaseTargetRead;
window.fetch = async (url, options={}) => {
  const path = new URL(url, location.href).pathname;
  if (policySaveState && !releaseTargetRead && path === "/api/inventory/targets/sub2api" && options.method === "GET") {
    await new Promise(resolve => { releaseTargetRead=resolve; });
  }
  const response = await nativeFetch(url, options);
  if (path === "/api/pool-monitor" && options.method === "POST") {
    const body = await response.clone().json();
    policySaveState = {status:response.status, version:body.version, target:body.target, code:body.code,
      cleanupEnabled:body.inventoryPolicies?.sub2api?.cleanupEnabled};
  }
  if (path === "/api/inventory/targets/sub2api/cleanup" && options.method === "POST") {
    const receipt = await response.clone().json();
    latestCleanupReceipt = receipt;
    if (!cleanupRequest) {
      cleanupRequest = {url, options:{...options}};
      cleanupReceipt = receipt;
    }
  }
  return response;
};
const find = selector => document.querySelector(selector);
const button = (label, parent=document) => [...parent.querySelectorAll("button")].find(node => node.textContent.trim() === label || node.getAttribute("aria-label") === label);
const pause = () => new Promise(resolve => setTimeout(resolve, 20));
const check = (condition,message) => { if (!condition) throw new Error(message); };
const counts = () => nativeFetch("/fixture/counts", {cache:"no-store"}).then(r=>r.json());
async function until(predicate,message) {
  for(let n=0;n<300;n++) { const value=predicate(); if(value) return value; await pause(); }
  throw new Error(message);
}
async function click(label,parent=document) {
  (await until(()=>{const node=button(label,parent);return node&&!node.disabled&&node;},"missing control "+label)).click();
}
function changeSelect(node,value) {
  Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype,"value").set.call(node,value);
  node.dispatchEvent(new Event("change",{bubbles:true}));
}
async function cleanupSection() {
  const section=await until(()=>find('[aria-label="远端清理"]'),"cleanup section missing");
  if (!section.open) section.querySelector("summary").click();
  return section;
}
async function run() {
  const lost=(await counts()).mode==="lost";
  await until(()=>find('.accounts-section:not([hidden])'),"inventory not mounted");
  await openInventoryPolicy("sub2api");
  await until(()=>find('[aria-label="服务配置号池"]')?.textContent.includes("#7"),"saved scope missing");
  const toggle=await until(()=>find('[name="cleanupEnabled"]'),"Sub2API cleanup switch missing");
  const settings=toggle.closest("details");
  if(settings&&!settings.open) settings.querySelector("summary").click();
  check(!toggle.checked,"cleanup started enabled");
  toggle.click();
  await click("保存并应用");
  await until(()=>find('.inventory-policy-card')?.textContent.includes("策略已保存并读回确认"),"cleanup switch did not save");
  check(policySaveState?.status===200 && policySaveState.version===3 && policySaveState.target==="sub2api" &&
    policySaveState.cleanupEnabled===true,"save receipt did not confirm Sub2API cleanup");
  // The unified save receipt and the fresh local target view arrive separately.
  // A stale target must never authorize cleanup, even after the policy is saved.
  const editor=()=>find('[aria-label="统一监控策略"][data-target="sub2api"]');
  await until(()=>releaseTargetRead && editor()?.dataset.fresh==="false","missing target refresh after Sub2API policy save");
  const section=await cleanupSection();
  check(button("执行清理",section)?.disabled===true,"cleanup became actionable before target verification");
  releaseTargetRead();
  await until(()=>editor()?.dataset.fresh==="true","Sub2API target did not refresh after the confirmed policy save");
  await until(()=>button("执行清理",section)?.disabled===false,"saved cleanup switch did not enable execution on the fresh target");
  check(section.textContent.includes("额度耗尽")&&section.textContent.includes("保留普通限流")&&["401","402","403","429"].every(code=>section.textContent.includes(code)),"cleanup rule omitted one of the requested status codes");
  await click("预览清理",section);
  await until(()=>button("执行清理",section)&&!button("执行清理",section).disabled,"cleanup preview did not finish");
  check((await counts()).deletes===0,"cleanup preview deleted accounts");
  await click("执行清理",section);
  if (lost) {
    await until(()=>cleanupReceipt?.code==="delete_unknown","missing unknown-delete receipt");
    await until(()=>button("执行清理",section)&&!button("执行清理",section).disabled,"unknown delete did not finish");
    check(cleanupReceipt.pending===1 && cleanupReceipt.cleanupResults?.[0].outcome==="unknown" && section.textContent.includes("待核实"),"page misreported uncertain deletion");
    const replay=await nativeFetch(cleanupRequest.url,cleanupRequest.options).then(r=>r.json());
    check(replay.operationId===cleanupReceipt.operationId&&replay.code==="delete_unknown"&&(await counts()).deletes===1,"uncertain operation replay resent deletion");
    await click("执行清理",section);
    await until(()=>latestCleanupReceipt?.code==="cleanup_verification_pending","next cleanup ignored the unknown-delete fence");
    check((await counts()).deletes===1,"next operation resent an uncertain deletion");
    await nativeFetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
    return;
  }
  await until(()=>cleanupReceipt?.cleaned===4,"configured cleanup did not remove four error accounts");
  await until(()=>button("执行清理",section)&&!button("执行清理",section).disabled,"cleanup receipt did not settle");
  const after=await counts();
  check(after.deletes===4&&after.creates===0&&after.visible===2,"cleanup affected healthy/outside-scope accounts or created material");
  check(cleanupReceipt.cleanupResults?.length===5&&cleanupReceipt.cleanupResults.some(row=>row.remoteId==="5"&&row.outcome==="retained"&&row.code==="cleanup_quota_unconfirmed")&&[401,402,403,429].every(code=>cleanupReceipt.cleanupResults.some(row=>row.upstreamStatus===code&&row.outcome==="deleted")),"cleanup receipt did not retain per-account status codes");

  // Replay the exact admitted operation: it may read its journal, but it must
  // never send the DELETE requests again, even if the caller lost its response.
  const replay=await nativeFetch(cleanupRequest.url,cleanupRequest.options).then(r=>r.json());
  check(replay.operationId===cleanupReceipt.operationId&&replay.cleaned===4&&(await counts()).deletes===4,"operation replay repeated cleanup");
  check(replay.cleanupResults.every(row=>row.email==="cleanup-"+row.remoteId+"@example.invalid"),
    "original cleanup receipt lost the deleted account email");
  await click("查看本次记录",section);
  const receiptRow=await until(()=>find('.rf-item[data-operation-id="'+cleanupReceipt.operationId+'"]'),"cleanup history row missing");
  await until(()=>receiptRow.querySelector(".rf-body"),"cleanup history not expanded");
  check(["401","402","403","429"].every(code=>receiptRow.textContent.includes(code)),"page hid individual cleanup trigger codes");
  for (const row of replay.cleanupResults) {
    const item=receiptRow.querySelector('[aria-label="逐条清理结果"] [data-remote-id="'+row.remoteId+'"]');
    check(item?.querySelector("bdi")?.textContent===row.email && item.textContent.includes("远端账号 #"+row.remoteId) &&
      item.textContent.includes("账号错误 HTTP "+row.upstreamStatus) && (row.remoteId==="5"?item.textContent.includes("普通限流不删除"):item.textContent.includes("已删除")),
      "history did not show the deleted account email with its trigger and result");
  }
  check(!receiptRow.textContent.includes("synthetic-private-detail"),"page exposed raw account error details");
  await openInventoryPolicy("sub2api");
  const nextSection=await cleanupSection();
  await click("执行清理",nextSection);
  await until(()=>button("执行清理",nextSection)&&!button("执行清理",nextSection).disabled,"new cleanup did not finish");
  check((await counts()).deletes===4,"fresh cleanup deleted healthy/out-of-scope accounts");
  await nativeFetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
}
run().catch(error=>nativeFetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message+" "+JSON.stringify(policySaveState)+" "+
  [...document.querySelectorAll(".monitor-page [role=alert]")].map(node=>node.textContent).join(" ").slice(0,600)})}));
