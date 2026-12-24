// Real clock, full production App. This driver never sends a business command.
// The Go fixture counts response bodies by endpoint and request-start phase.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";

const nativeFetch = window.fetch.bind(window);
const one = selector => document.querySelector(selector);
const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
const frame = () => new Promise(resolve => requestAnimationFrame(resolve));
const us = start => Math.round((performance.now() - start) * 1000);
const params = new URLSearchParams(location.search);
const count = Number(params.get("count"));
const pages = params.get("pages").split(",");
const changeCount = Number(params.get("changes"));
const labels = { accounts:"账号管理", settings:"服务配置", trash:"回收站", monitor:"号池监控" };
const views = { accounts:".accounts-section", settings:".configuration-page", monitor:'.monitor-page [aria-label="统一监控策略"][data-fresh="true"]',
  records:'.monitor-page [data-history="pool"] .rf-reload:enabled', trash:".trash-page" };
const route = page => page === "records" ? "monitor" : page;
const visible = page => location.hash === "#" + route(page) && one(views[page])?.getClientRects().length
  && one(".nav-link.active")?.title === labels[route(page)] && !document.hidden && navigator.onLine;
const connected = total => one(".connection-status.connected") && one(".nav-count")?.textContent.trim() === String(total);
const navigate = page => one('.nav-link[title="' + labels[page] + '"]').click();
let phase = "0-start", rejected = 0, reads = 0, full = 0, stage = 1;
const results = [];
const validators = new Map();
window.fetch = async (req, options = {}) => {
  const url = new URL(req, location.href);
  if (url.origin !== location.origin || (options.method || "GET") !== "GET" || !url.pathname.startsWith("/api/")) {
    rejected++;
    throw new Error("unexpected request");
  }
  const headers = new Headers(options.headers);
  const issued = phase;
  headers.set("X-Fixture-Phase", issued);
  const reply = await nativeFetch(req, {...options, headers});
  const inventory = (url.pathname.startsWith("/api/inventory/targets/") || url.pathname === "/api/pool-monitor/runs") && headers.get("X-Inventory-Validate") === "1";
  if (inventory && reply.status === 200) validators.set(url.href, reply.headers.get("ETag"));
  const inventoryTag = validators.get(url.href);
  const unchanged = inventory && reply.status === 304 &&
    /^"[0-9a-f]{64}"$/.test(inventoryTag) && headers.get("If-None-Match") === inventoryTag &&
    reply.headers.get("ETag") === inventoryTag && reply.headers.get("Cache-Control") === "no-store" &&
    (await reply.clone().arrayBuffer()).byteLength === 0;
  if (!reply.ok && !unchanged) rejected++;
  if (["/api/account-directory","/api/account-directory/summary"].includes(url.pathname)) {
    const parse = reply.json.bind(reply);
    reply.json = async () => {
      const data = await parse();
      if (issued === phase) {
        reads++;
        if (url.pathname === "/api/account-directory") full++;
      }
      return data;
    };
  }
  return reply;
};
async function until(check) {
  const start = performance.now();
  while (!check()) {
    if (us(start) > 8000000 || rejected) throw new Error("incomplete");
    await frame();
  }
}
async function run() {
  const root = createRoot(one("#root"));
  const initial = performance.now();
  root.render(<ConfirmationProvider><App/></ConfirmationProvider>);
  for (let i=0; i<count*pages.length; i++) {
    const page = pages[i % pages.length];
    const start = i ? performance.now() : initial;
    const before = reads;
    phase = i+"-start";
    if (i) navigate(route(page));
    stage = 2;
    if (page === "records") {
      await until(() => visible("monitor"));
      one("#pool-monitor-records-tab").click();
    }
    await until(() => visible(page) && connected(1000) && reads > before);
    const startupUS = us(start);
    phase = i+"-idle";
    stage = 3;
    const idle = performance.now();
    await wait(10000);
    const windowUS = us(idle);
    if (!visible(page) || !connected(1000) || rejected) throw new Error("left page");
    phase = i+"-return";
    stage = 4;
    const prior = full, click = performance.now();
    navigate("accounts");
    await frame();
    await until(() => visible("accounts"));
    const frameUS = us(click);
    await until(() => full > prior && connected(1000) && one(".accounts-section").getAttribute("aria-busy") !== "true"
      && document.querySelectorAll(".accounts-section .job-row").length === 20);
    const verifiedUS = us(click);
    // Include the effects initiated by the verified account rows in this phase.
    await frame();
    await frame();
    results.push({ page, startupUS, windowUS, frameUS, verifiedUS });
  }
  // Only after the final undisturbed window, exercise external local discovery
  // and a move/restore from a second local operator. No request is replayed.
  phase = "change";
  stage = 5;
  navigate("monitor");
  await until(() => visible("monitor") && connected(1000));
  const changes = [];
  for (let i=0; i<changeCount; i++) {
    // Distinct accounts keep a repeated trial independent of prior imports.
    // These trials start only after the fixed 1,000-account idle windows.
    for (const [name, total] of [["discover",1001+i],["move",1000+i],["restore",1001+i]]) {
      stage++;
      const start = performance.now();
      const reply = await nativeFetch("/fixture/"+name,{method:"POST"});
      if (!reply.ok) throw new Error("fixture");
      await until(() => connected(total));
      changes.push(us(start));
    }
  }
  stage = 9;
  const prior = full;
  navigate("accounts");
  await until(() => visible("accounts") && full > prior && connected(1000+changeCount)
    && one(".accounts-section").getAttribute("aria-busy") !== "true"
    && one(".accounts-section .job-row")?.textContent.includes("local-browser-"+String(changeCount-1).padStart(4,"0")+"@example.test"));
  root.unmount();
  if (rejected) throw new Error("rejected");
  return {results, changes, failed:0};
}
const finish = data => nativeFetch("/capture",{method:"POST", body:JSON.stringify(data)});
run().then(finish, () => finish({results, failed:stage, changes:[]}));
