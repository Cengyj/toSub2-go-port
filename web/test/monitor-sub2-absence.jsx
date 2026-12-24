import React from "react";
import {createRoot} from "react-dom/client";
import {App} from "../src/app.jsx";
import {ConfirmationProvider} from "../src/components/ui.jsx";

history.replaceState(null, "", location.pathname + location.search + "#monitor");
createRoot(document.getElementById("root")).render(<ConfirmationProvider><App /></ConfirmationProvider>);
async function waitFor(selector) {
  for (let i = 0; i < 250; i++) {
    const node = document.querySelector(selector);
    if (node) return node;
    await new Promise(resolve => setTimeout(resolve, 20));
  }
  throw new Error("Missing " + selector);
}
async function exercise() {
  await waitFor('[aria-label="统一监控策略"][data-target="sub2api"][data-fresh="true"]');
  (await waitFor("#pool-monitor-records-tab")).click();
  const row = await waitFor(".rf-item .rf-row");
  const metrics = [...row.querySelectorAll(".rf-metric")];
  const cleaned = metrics.find(node => node.textContent === "已清理1 条");
  const idle = metrics.filter(node => node.querySelector("b").textContent === "0 条");
  const color = node => getComputedStyle(node).color;
  if (!cleaned || !idle.length || color(cleaned) !== color(cleaned.querySelector("b")) ||
      idle.some(node => color(node) === color(cleaned) || color(node.querySelector("b")) === color(cleaned))) {
    throw new Error("Confirmed cleanup should stand out from zero counts");
  }
  const result = row.querySelector(".rf-status");
  if (color(result) === color(row) || getComputedStyle(result, "::before").backgroundColor !== color(result)) {
    throw new Error("Inspection result needs a distinct, matching dot and text");
  }
  row.click();
  const deleted = await waitFor('[aria-label="逐条清理结果"] [data-remote-id="61"]');
  const retained = await waitFor('[aria-label="逐条清理结果"] [data-remote-id="62"]');
  if (!deleted.textContent.includes("既无账号也无纯凭证") || !deleted.textContent.includes("跳过重登") ||
      !deleted.textContent.includes("已删除") || !deleted.textContent.includes("HTTP 401")) {
    throw new Error("Missing local-absence evidence or deletion acknowledgement");
  }
  if (!retained.textContent.includes("已保留") || !retained.textContent.includes("找到关联的本地纯凭证") ||
      retained.textContent.includes("既无账号也无纯凭证") || retained.textContent.includes("已删除")) {
    throw new Error("Credential protection was lost");
  }
  const detail = document.querySelector(".rf-pipeline-body").textContent;
  if (detail.includes("只有本轮重登明确失败") || detail.includes("Token revoked") || detail.includes("manual-shared") ||
      detail.includes("tosub2-stock-") || detail.includes("tosub2-upload-")) {
    throw new Error("Contradictory explanation or private identity in history");
  }
}
exercise().then(() => ({ok:true}), error => ({ok:false, error:error.message}))
  .then(value => fetch("/capture", {method:"POST", body:JSON.stringify(value)}));
