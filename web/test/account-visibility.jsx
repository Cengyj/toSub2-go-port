// Behavioral checks only. The independent account-page-scope driver owns
// real-clock measurements. This page may advance the isolated virtual clock.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";

const send = window.fetch.bind(window);
const one = query => document.querySelector(query);
const rows = () => [...document.querySelectorAll('.accounts-section .job-row[data-entry-type="account"]')];
const selected = () => one(".selection-count strong")?.textContent;
const table = () => one(".accounts-table-frame");
const ready = () => one('.accounts-section[aria-busy="false"]') && table().getAttribute("aria-busy")==="false" &&
  !table().inert && rows().every(row=>!row.inert);
// The scrollable table stays focusable. Each account and its bulk actions
// must remain inert until the returned directory page is verified.
const locked = () => one('.accounts-section[aria-busy="true"]') && table().getAttribute("aria-busy")==="true" &&
  rows().length===20 && rows().every(row=>row.inert) && one(".selection-summary")?.inert && one(".account-batch-actions")?.inert;
const menu = () => one(".mobile-menu-button");
const total = () => one(".nav-count")?.textContent;
const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
let stage = "mount";
function check(value, label) {
  if (!value) throw new Error(label);
}
async function until(test, label) {
  stage = label;
  parent.document.documentElement.dataset.inventoryCheck = label;
  for (let i=0; i<300; i++) {
    if (test()) return;
    await wait(20);
  }
  throw new Error(label);
}
function input(node, value) {
  const type = node instanceof HTMLTextAreaElement ? HTMLTextAreaElement : HTMLInputElement;
  Object.getOwnPropertyDescriptor(type.prototype, "value").set.call(node, value);
  node.dispatchEvent(new Event("input",{bubbles:true}));
}
function click(node) {
  check(node && !node.disabled && !node.closest("[inert]"), "control cannot receive an action");
  node.focus();
  node.click();
}
async function navigate(title) {
  if (menu().getClientRects().length) {
    click(menu());
    await until(() => one(".mobile-nav-open") && one("#main-navigation").contains(document.activeElement), "mobile navigation focus");
  }
  click(one('.nav-link[title="'+title+'"]'));
  await until(() => one(".nav-link.active")?.title === title && !one(".mobile-nav-open"), "navigation");
}
let online=true, hidden=false, reads=0, summaries=0, logs=0, filters=0, monitorReads=0, unexpected=0;
let hold, release, invalid=false, oldResponse;
Object.defineProperty(navigator,"onLine",{get:()=>online, configurable:true});
Object.defineProperty(document,"hidden",{get:()=>hidden, configurable:true});
const fake = data => new Response(JSON.stringify(data), {headers:{"Content-Type":"application/json"}});
window.fetch = async (path, options={}) => {
  const url = new URL(path, location.href);
  const query = options.method==="POST" && url.pathname==="/api/account-directory/query" && !url.search;
  if (url.origin!==location.origin || !url.pathname.startsWith("/api/") ||
      (options.method || "GET") !== "GET" && !query) {
    unexpected++;
    throw new Error("unexpected command");
  }
  if (url.pathname==="/api/pool-monitor") monitorReads++;
  if (url.pathname==="/api/account-directory/summary") {
    summaries++;
    if (hold==="summary") {
      hold=null;
      // Ignore abort deliberately. A late result from the old scope must
      // never set the current count, connection or freshness.
      const source={included:true,available:true};
      return new Promise(resolve => {oldResponse=()=>resolve(fake({type:"all",total:777,
        counts:{accounts:777,credentials:0,total:777},sources:{accounts:source,credentials:source}}));});
    }
  }
  if (url.pathname.endsWith("/logs")) logs++;
  if (query) {
    const body=JSON.parse(options.body);
    if (body.type!=="all" || body.page!==1 || body.pageSize!==20 ||
        body.emails?.join()!=="scale-0001@example.test,scale-0002@example.test") {
      unexpected++;
      throw new Error("invalid directory filter");
    }
    filters++;
  }
  if (url.pathname==="/api/account-directory") {
    reads++;
    if (hold==="page") {
      hold=null;
      await new Promise(resolve => {release=resolve;});
    }
    if (invalid) {
      invalid=false;
      const data=await (await send(path,options)).json();
      delete data.selection[0].account.canRetry;
      return fake(data);
    }
  }
  return send(path,options);
};

async function run() {
  const theme = new URL(location.href).searchParams.get("theme");
  localStorage.setItem("tosub2.console.theme",theme);
  history.replaceState(null, "", "#accounts");
  const root=createRoot(one("#root"));
  root.render(<ConfirmationProvider><App/></ConfirmationProvider>);
  await until(()=>ready() && rows().length===20 && total()==="45", "first full snapshot");
  check(document.documentElement.dataset.theme===theme, "theme");
  check(document.documentElement.scrollWidth<=innerWidth+1, "account page overflow");
  // These are buttons in adjacent cells. Check the effective cascade and
  // actual hit area, including the scrollable layout on narrow screens.
  for (const selector of [".operation-summary.operation-status", ".account-usage.insight-summary"]) {
    const button = rows()[0].querySelector(selector);
    check(button && getComputedStyle(button).alignContent === "center" &&
      button.getBoundingClientRect().height >= 68, "account indicator alignment and hit area");
  }
  table().focus();
  check(document.activeElement===table(),"table keyboard focus");
  if (innerWidth<600) {
    table().scrollLeft=table().scrollWidth;
    check(table().scrollLeft>0,"cannot reach hidden columns");
    table().scrollLeft=0;
    click(menu());
    await until(()=>one(".mobile-nav-open"),"drawer open");
    document.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape", bubbles:true}));
    await until(()=>!one(".mobile-nav-open") && document.activeElement===menu(),"drawer focus return");
  }
  const email=one('.account-add-form input[type="email"]');
  input(email,"unsent-draft@example.test");
  click(rows()[0].querySelector('input[type="checkbox"]'));
  await until(()=>selected()==="1","first selection");
  click(one('.pagination [title="下一页"]'));
  await until(()=>ready() && one(".pagination strong")?.textContent==="2","second page");
  click(rows()[0].querySelector('input[type="checkbox"]'));
  await until(()=>selected()==="2","cross-page selection");
  click(rows()[0].querySelector(".row-logs-button"));
  await until(()=>logs>0 && one(".job-log-panel"),"expanded logs");
  await navigate("号池监控");
  await until(()=>summaries>0 && monitorReads>0 && one('.monitor-page [aria-label="统一监控策略"][data-fresh="true"]') && total()==="45","monitor and global count");
  const before=[reads,logs,summaries];
  await wait(5500);
  check(before[0]===reads && before[1]===logs && summaries>before[2], "hidden detail continued polling");
  hidden=true;
  document.dispatchEvent(new Event("visibilitychange"));
  const stopped=summaries;
  await wait(2100);
  check(stopped===summaries,"hidden page read");
  hidden=false;
  document.dispatchEvent(new Event("visibilitychange"));
  await until(()=>summaries>stopped,"visible page refresh");
  online=false;
  window.dispatchEvent(new Event("offline"));
  await until(()=>one(".connection-status.offline") && document.body.textContent.includes("已离线"),"offline notice");
  hold="summary";
  online=true;
  window.dispatchEvent(new Event("online"));
  await until(()=>oldResponse,"pending summary");
  hold="page";
  await navigate("账号管理");
  await until(()=>release && locked(), "unverified page was actionable");
  check(email.value==="unsent-draft@example.test" && selected()==="2", "lost draft or selection");
  release();
  await until(()=>ready() && logs>before[1] && total()==="45","returned snapshot and logs");
  oldResponse();
  await wait(100);
  check(total()==="45" && ready() && selected()==="2","late summary polluted page");
  invalid=true;
  await until(()=>locked() && one('[aria-label="重新核实账号状态"]'),"invalid page was published");
  check(total()==="45" && rows().length===20 && selected()==="2","partial snapshot overwrote rows");
  click(one('[aria-label="重新核实账号状态"]'));
  await until(()=>ready() && !one('[aria-label="重新核实账号状态"]'),"manual recovery");
  const filter=[...document.querySelectorAll(".account-add-form button")].find(item=>item.textContent.includes("筛选账号"));
  click(filter);
  await until(()=>one("#filter-input") && document.activeElement===one("#filter-input"),"filter autofocus");
  input(one("#filter-input")," SCALE-0001@EXAMPLE.TEST \nscale-0001@example.test\nscale-0002@example.test");
  await until(()=>!one('.filter-dialog button[type="submit"]').disabled,"filter draft ready");
  click(one('.filter-dialog button[type="submit"]'));
  await until(()=>ready() && filters>0 && rows().length===2 && total()==="45", "deduplicated filter and global count");
  const queries=filters, pageReads=reads, priorSummaries=summaries;
  await navigate("服务配置");
  await until(()=>one(".configuration-page") && summaries>priorSummaries && total()==="45","settings and global count");
  await wait(1900);
  check(filters===queries && reads===pageReads && email.value==="unsent-draft@example.test","filtered detail continued or draft lost");
  await navigate("账号管理");
  await until(()=>ready() && filters>queries && rows().length===2,"filtered return");
  click(one(".clear-filter-button"));
  await until(()=>ready() && rows().length===20 && selected()==="0","clear filter");
  check(unexpected===0 && document.documentElement.scrollWidth<=innerWidth+1, "command or viewport overflow");
  root.unmount();
  const atEnd = reads+summaries+filters+logs+monitorReads;
  await wait(1900);
  check(atEnd===reads+summaries+filters+logs+monitorReads,"unmounted page still polling");
}
const capture = (ok,error="")=>send("/capture",{method:"POST",body:JSON.stringify({ok,error})});
run().then(()=>capture(true),error=>capture(false,stage+" / "+(error.message.length<80 ? error.message : "fixture failure")));
