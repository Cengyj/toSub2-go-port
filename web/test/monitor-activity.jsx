import React from "react";
import {createRoot} from "react-dom/client";
import {App} from "../src/app.jsx";
import {ConfirmationProvider} from "../src/components/ui.jsx";
import {openInventoryRecords} from "./unified-monitor-controls.js";

history.replaceState(null,"",location.pathname+location.search+"#monitor");
localStorage.setItem("tosub2.console.theme",new URL(location.href).searchParams.get("theme"));
createRoot(document.getElementById("root")).render(<ConfirmationProvider><App /></ConfirmationProvider>);
const find = selector => document.querySelector(selector);
const label = name => find('.rf-page [aria-label="'+name+'"]');
const rows = () => [...document.querySelectorAll(".rf-item")];
const check = (condition,issue) => {if (!condition) throw new Error(issue);};
async function wait(test,issue) {
  for (let n=0;n<250;n++) {
    if (test()) return;
    await new Promise(resolve=>setTimeout(resolve,20));
  }
  throw new Error(issue);
}
function select(name,value) {
  const node=label(name);
  node.value=value;
  node.dispatchEvent(new Event("change",{bubbles:true}));
}
function layout() {
  const bar=find(".rf-filter");
  check(bar.scrollWidth<=bar.clientWidth+1 && document.documentElement.scrollWidth<=innerWidth+1,"history filter overflow");
  for(const node of bar.querySelectorAll("select,button,input")) {
    const box=node.getBoundingClientRect();
    check(box.width>0 && box.right<=innerWidth+1,"filter control hidden or clipped");
  }
}
async function exercise() {
  await wait(()=>find('[aria-label="统一监控策略"][data-fresh="true"]'),"policy unavailable");
  await openInventoryRecords("sub2api");
  await wait(()=>rows().length===15,"initial page unavailable");
  check(rows().every(node=>node.dataset.action==="preview") && label("操作筛选")?.value==="","unexpected initial filter");
  layout();
  select("操作筛选","cleanup");
  await wait(()=>rows().length===15 && rows().every(node=>node.dataset.action==="cleanup"),"server did not filter before pagination");
  check(label("清空记录").disabled && find(".rf-overview strong").textContent==="16","incorrect filtered count or unsafe clear");
  label("下一页").click();
  await wait(()=>rows().length===1 && rows()[0].dataset.operationId==="cleanup-seed-00","filtered page lost last record");
  label("读取本地记录").click();
  await Promise.resolve();
  await wait(()=>!label("读取本地记录").disabled && rows().length===1,"refresh lost page");
  select("操作筛选","any");
  await wait(()=>rows().length===15 && rows()[0].dataset.operationId==="cleanup-seed-15","activity did not reset page");
  select("记录范围","all");
  await wait(()=>rows()[0]?.dataset.operationId==="cleanup-seed-16","all-target filter did not include CPA");
  const input=label("按操作编号查找");
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set.call(input,"cleanup-seed-16");
  input.dispatchEvent(new Event("input",{bubbles:true}));
  await wait(()=>label("清除筛选"),"ID draft lost");
  label("查找记录").click();
  await wait(()=>rows().length===1 && find(".rf-body"),"ID and activity did not intersect");
  layout();
  for (const activity of ["replenish","relogin","other"]) {
    select("操作筛选",activity);
    await wait(()=>label("操作筛选").value===activity && find(".rf-empty") && !label("读取本地记录").disabled,"non-matching activity leaked rows");
    check(label("清空记录").disabled && input.value==="cleanup-seed-16","filtered search changed scope");
  }
  select("操作筛选","cleanup");
  await wait(()=>rows().length===1 && find(".rf-body"),"matching operation did not reopen");
  label("清除筛选").click();
  await wait(()=>rows().length===15 && find(".rf-overview strong").textContent==="17","clearing ID discarded activity");
  check(label("清空记录").disabled,"clear became available on filtered history");
  select("操作筛选","");
  await wait(()=>!label("清空记录").disabled && rows()[0]?.dataset.action==="preview","reset did not restore all records");
}
exercise().then(()=>({ok:true}),error=>({ok:false,error:error.message}))
  .then(value=>fetch("/capture",{method:"POST",body:JSON.stringify(value)}));
