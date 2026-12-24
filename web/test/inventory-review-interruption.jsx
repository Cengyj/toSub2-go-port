import "../src/main.jsx";
import {monitorTargetChoice, openInventoryPolicy, selectedMonitorTarget} from "./unified-monitor-controls.js";

const find = selector => document.querySelector(selector);
const button = label => [...document.querySelectorAll("button")].find(node => node.getClientRects().length && (node.textContent.trim() === label || node.getAttribute("aria-label") === label));
const check = (value, message) => { if (!value) throw new Error(message); };
async function until(read, message) {
  for (let n = 0; n < 250; n++) {
    const value = await read();
    if (value) return value;
    await new Promise(resolve => setTimeout(resolve, 20));
  }
  throw new Error(message);
}
async function click(label) {
  const node = await until(() => { const value = button(label); return value && !value.disabled && value; }, "control unavailable: " + label);
  node.click();
}
const counts = (review = false) => fetch("/fixture/counts" + (review ? "?wait=review" : ""), {cache:"no-store"}).then(response => response.json());
async function run() {
  await openInventoryPolicy("sub2api");
  await click("执行补充");
  const reviewing = await counts(true);
  check(reviewing.active?.reviewProgress?.attempt === 1, "backend did not enter the first extra review");
  const id = reviewing.active.operationId;
  check(reviewing.creates === 0 && reviewing.deletes === 0, "review already made a target write");
  check(["sub2api","cpa"].every(target=>monitorTargetChoice(target)?.matches(":enabled")) && button("取消本轮执行") && find('[aria-label="统一监控策略"]')?.getClientRects().length,
    "review blocked target browsing, editing, or its original cancellation");
  if (reviewing.mode === "switch") {
    await openInventoryPolicy("cpa");
    const unchanged = await counts();
    check(unchanged.active?.operationId === id && unchanged.target === "sub2api" && unchanged.applies === 0 && !unchanged.creates && !unchanged.deletes,
      "browsing interrupted the original operation or affected remote data");
    await click("保存并应用");
    const rejected = await until(async()=>{const value=await counts(); return value.rejected===1 && value;}, "waiting review did not reject target application");
    check(rejected.active?.operationId===id && rejected.target==="sub2api" && rejected.applies===1 && !rejected.creates && !rejected.deletes,
      "busy save canceled or rebound the review");
    check(selectedMonitorTarget()?.value==="cpa", "busy response discarded target draft");
    await openInventoryPolicy("sub2api");
    check((await counts()).active?.operationId===id, "returning to original target lost the operation");
  }
  // Both paths cancel only through the original in-flight operation's control.
  await click("取消本轮执行");
  await until(() => find(".policy-pending-id code")?.textContent === id, "cancellation lost the original operation number");
  const finished = await until(async () => {
    const value = await counts();
    return value.last?.operationId === id && value.last.finishedAt && value;
  }, "original operation did not finish after explicit cancellation");
  check(finished.creates === 0 && finished.deletes === 0 && finished.last.accepted === 0 && finished.last.dispatched === 0,
    "interrupted review made a target write or invented a success");
  if (reviewing.mode === "cancel") check(finished.running === true, "fixture did not hold the completed operation's target lock");
  await click("核对本地回执");
  await until(() => !find(".policy-pending-id") && !button("执行补充").disabled, "cancelled run could not be recovered by its original receipt");
  if (reviewing.mode === "switch") {
    await until(async()=>!(await counts()).running,"cancelled operation did not release its lease");
    await openInventoryPolicy("cpa");
    await click("保存并应用");
    const applied=await until(async()=>{const value=await counts(); return value.target==="cpa" && value;},"drained target application did not finish");
    check(applied.applies===2 && applied.rejected===1 && applied.last.operationId===id && !applied.creates && !applied.deletes,
      "policy switch after cancellation replayed or replaced the original operation");
  }
  await fetch("/capture", {method:"POST", body:JSON.stringify({ok:true})});
}
run().catch(async error => {
  const state = await counts().catch(() => ({}));
  const diagnostic = {pending:Boolean(find(".policy-pending-id")), disabled:button("执行补充")?.disabled,
    operations:find('[aria-label="手动操作"]')?.textContent, running:state.running, lastCode:state.last?.code};
  return fetch("/capture", {method:"POST", body:JSON.stringify({ok:false, error:error.message + " " + JSON.stringify(diagnostic)})});
});
