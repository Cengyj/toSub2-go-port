import React from "react";
import {createRoot} from "react-dom/client";
import {App} from "../src/app.jsx";
import {ConfirmationProvider} from "../src/components/ui.jsx";
import {chooseMonitorTarget} from "./unified-monitor-controls.js";

history.replaceState(null,"",location.pathname+location.search+"#monitor");
createRoot(document.getElementById("root")).render(<ConfirmationProvider><App /></ConfirmationProvider>);
const find = selector => document.querySelector(selector);
const clearButton = () => find(".rf-clear");
const check = (ok,message) => { if (!ok) throw new Error(message); };
async function wait(test,message) {
  for (let i=0;i<250;i++) {
    const value = test();
    if (value) return value;
    await new Promise(resolve=>setTimeout(resolve,20));
  }
  throw new Error(message);
}
async function confirmClear(accept) {
  (await wait(()=>find(".rf-clear:enabled"),"clear unavailable")).click();
  const dialog = await wait(()=>find('[aria-labelledby="confirmation-title"]'),"missing confirmation");
  check(dialog.textContent.includes("Sub2API") && dialog.textContent.includes("所有页"),"unclear scope");
  if (!accept) return dialog.querySelector(".cancel-button").click();
  const submit=dialog.querySelector(".primary-button");
  submit.click();
  submit.click();
}
async function exercise() {
  await wait(()=>find('[aria-label="统一监控策略"][data-fresh="true"]'),"policy missing");
  await chooseMonitorTarget("sub2api");
  find("#pool-monitor-records-tab").click();
  (await wait(()=>find('.rf-page [aria-label="下一页"]:enabled'),"no second page")).click();
  await wait(()=>document.querySelectorAll(".rf-item").length===2,"second page missing");
  const ended = find('.rf-item[data-operation-id="ended-wait"] .rf-row');
  check(ended?.querySelector(".rf-status").textContent.includes("本轮等待已结束") &&
    ended.querySelector(".rf-metrics").textContent.includes("重登失败1 条"), "failed login shown as unresolved");
  ended.click();
  const repair = await wait(()=>find('[data-child-id="ended-repair"]'),"ended repair missing");
  check(repair.textContent.includes("重登失败，未上传"), "failed login lost in child details");
  ended.click();
  check(document.documentElement.scrollWidth<=innerWidth+1,"history controls overflow");
  await confirmClear(false);
  await wait(()=>!find("#confirmation-title"),"cancel failed");
  await confirmClear(true);
  await wait(()=>find(".rf-clear-feedback") && find(".rf-clear:enabled"),"refusal did not release action");
  check(document.querySelectorAll(".rf-item").length===2,"refusal cleared records");
  await confirmClear(true);
  await wait(()=>find(".rf-clear-feedback")?.textContent.includes("待核实") && find(".rf-clear:enabled"),"conflicting counts accepted");
  check(document.querySelectorAll(".rf-item").length===2,"uncertain response hid unarchived records");
  await confirmClear(true);
  await wait(()=>find(".rf-empty") && find(".rf-clear-feedback"),"cleared page not refreshed");
  check(clearButton().disabled && find(".rf-clear-feedback").textContent.includes(innerWidth===320?"待核实":"17 条"),"incorrect receipt");
  const input=find('[aria-label="按操作编号查找"]');
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set.call(input,"local-00000000");
  input.dispatchEvent(new Event("input",{bubbles:true}));
  await wait(()=>find('[aria-label="清除筛选"]'),"missing search draft");
  find('[aria-label="查找记录"]').click();
  await wait(()=>find('.rf-item[data-operation-id="local-00000000"]'),"exact receipt unavailable");
  check(clearButton().disabled,"search permits clearing the entire target");
  for (const [id,count] of [["probe-no-backup",0],["probe-with-backup",1]]) {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set.call(input,id);
    input.dispatchEvent(new Event("input",{bubbles:true}));
    (await wait(()=>find('[aria-label="查找记录"]:enabled'),"exact query unavailable")).click();
    const row=await wait(()=>find('.rf-item[data-operation-id="'+id+'"]'),"probe receipt unavailable");
    const heading=row.querySelector(".rf-row");
    check(heading.querySelector(".rf-status").textContent.includes("未上传") &&
      heading.querySelector(".rf-metrics").textContent.includes("已补充"+count+" 条"),"login counted as an upload");
    if (heading.getAttribute("aria-expanded")!=="true") heading.click();
    const detail=await wait(()=>row.querySelector('[aria-label="补号阶段"]'),"probe details missing");
    check(detail.textContent.includes("登录授权已保存") && detail.textContent.includes("检查未通过") &&
      detail.textContent.includes("未上传") && !detail.textContent.includes("库存为 0") &&
      row.querySelector('[aria-label="逐项账号补号回执"]').textContent.includes("未上传"),"probe refusal lost in expanded history");
    check(document.documentElement.scrollWidth<=innerWidth+1,"upload outcome overflow");
  }
}
exercise().then(()=>({ok:true}),error=>({ok:false,error:error.message}))
  .then(value=>fetch("/capture",{method:"POST",body:JSON.stringify(value)}));
