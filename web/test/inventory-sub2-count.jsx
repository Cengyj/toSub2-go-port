import "../src/main.jsx";
import {openInventoryPolicy} from "./unified-monitor-controls.js";

const pause = () => new Promise(resolve => setTimeout(resolve, 20));
const find = selector => document.querySelector(selector);
const button = (label, parent=document) => [...parent.querySelectorAll("button")].find(node => node.textContent.trim() === label);
const observe = () => find('[aria-label="远端观察"]');
const preview = () => find('[aria-label="本次补充预览"]');
const fact = label => [...(observe()?.querySelectorAll("dt") || [])].find(node => node.textContent === label)?.nextElementSibling?.textContent.trim();
const check = (condition,message) => { if (!condition) throw new Error(message); };
const counts = change => fetch("/fixture/counts"+(change ? "?change="+change : ""), {cache:"no-store"}).then(r=>r.json());
async function until(predicate,message) {
  for (let n=0;n<250;n++) { const result=predicate(); if(result) return result; await pause(); }
  throw new Error(message);
}
async function click(label,parent=document) {
  (await until(()=>{const node=button(label,parent);return node&&!node.disabled&&node;},"missing control "+label)).click();
}
function change(node,value) {
  Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype,"value").set.call(node,value);
  node.dispatchEvent(new Event("change",{bubbles:true}));
}
async function observeCount(eligible,visible) {
  await click("刷新远端观察");
  await until(()=>fact("可用 OAuth 账号")?.startsWith(String(eligible)) && fact("可见 OAuth 账号")?.startsWith(String(visible)),"incorrect eligible and visible account counts");
  await until(()=>button("执行补充")&&!button("执行补充").disabled,"observation did not finish");
}
async function run() {
  await until(()=>find('.accounts-section:not([hidden])'),"inventory not mounted");
  await openInventoryPolicy("sub2api");
  await until(()=>find('[aria-label="服务配置号池"]')?.textContent.includes("#7"),"saved scope missing");
  await observeCount(1,2);
  check(fact("异常")==="1", "error account not shown separately");
  check(!observe().textContent.includes("已达标"),"error account falsely satisfied the quantity rule");
  await click("预览补充计划");
  await until(()=>preview()?.textContent.includes("预计补充 1 条"),"count deficit hidden by unavailable quota");
  check((await counts()).creates===0,"preview created a remote account");

  // A cleared error changes the account status, but an explicitly closed
  // switch still excludes that row from the usable count.
  await counts("cleared-but-off");
  await observeCount(1,2);
  const paused=await until(()=>[...observe().querySelectorAll(".observation-account")].find(row=>
    row.querySelector("summary")?.textContent.includes("rejected-existing") &&
    row.querySelector("summary")?.textContent.includes("调度关闭")),"missing closed switch after clearing the error");
  check(paused.querySelector("summary").textContent.includes("已启用") && !paused.textContent.includes("管理员已停用"),
    "closed switch was confused with an account error or attributed to an administrator");
  paused.querySelector("summary").click();
  await until(()=>paused.open && paused.innerText.includes("调度开关已关闭"),"expanded observation failed to explain the closed switch");
  check(fact("可用 OAuth 账号")?.startsWith("1") && fact("已启用")==="2" && (await counts()).creates===0,
    "clearing an error with scheduling off changed the usable count or triggered a write");

  // Reproduce the user's manual correction: the newly active row fills the
  // gap, even while the original paused row remains visible and undeleted.
  await counts("manual-add");
  await observeCount(2,3);
  await click("预览补充计划");
  await until(()=>preview()?.textContent.includes("预计补充 0 条"),"manual addition did not fill the quantity target");
  await click("执行补充");
  await until(()=>button("执行补充")&&!button("执行补充").disabled,"manual-filled execution did not finish");
  check((await counts()).creates===0,"policy duplicated the user's manual replacement");

  // If that extra row later becomes unusable too, exactly one new account is
  // needed. The old error rows remain counted in the total-capacity guard.
  await counts("manual-unavailable");
  await observeCount(1,3);
  await click("预览补充计划");
  await until(()=>preview()?.textContent.includes("预计补充 1 条"),"new account failure did not reopen count gap");
  await click("执行补充");
  await until(()=>fact("可用 OAuth 账号")?.startsWith("2") && fact("可见 OAuth 账号")?.startsWith("4"),"confirmed replacement did not close count gap");
  check((await counts()).creates===1,"replacement did not create exactly once");
  await click("执行补充");
  await until(()=>button("执行补充")&&!button("执行补充").disabled,"repeated execution did not finish");
  const result=await counts();
  check(result.creates===1&&result.deletes===0,"a repeated evaluation wrote remotely or deleted without proof");
  await fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
}
run().catch(error=>fetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message})}));
