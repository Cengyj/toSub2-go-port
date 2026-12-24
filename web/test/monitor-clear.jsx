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
  check(document.documentElement.scrollWidth<=innerWidth+1,"history controls overflow");
  await confirmClear(false);
  await wait(()=>!find("#confirmation-title"),"cancel failed");
  await confirmClear(true);
  await wait(()=>find(".rf-clear-feedback") && find(".rf-clear:enabled"),"refusal did not release action");
  check(document.querySelectorAll(".rf-item").length===2,"refusal cleared records");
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
}
exercise().then(()=>({ok:true}),error=>({ok:false,error:error.message}))
  .then(value=>fetch("/capture",{method:"POST",body:JSON.stringify(value)}));
