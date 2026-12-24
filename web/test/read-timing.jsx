// Wall-clock measurements against the loopback Go handlers. No fixture
// request may change business state. The server rejects any unexpected route.
import React, { useLayoutEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { InventoryRuns } from "../src/components/inventory/runs.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import { JobRow } from "../src/components/accounts.jsx";
import { useAccountPolling } from "../src/hooks/serverState.js";
import { useAccountCollection } from "../src/hooks/accountCollection.js";
import "../src/styles.css";
import "../src/components/inventory/inventory.css";

const token = "synthetic-token";
const root = createRoot(document.querySelector("#root"));
const one = selector => document.querySelector(selector);
const all = selector => [...document.querySelectorAll(selector)];
const frame = () => new Promise(resolve => requestAnimationFrame(resolve));
const micros = duration => Math.round(duration * 1000);
const rawFetch = window.fetch.bind(window);
const requests = [], byRows = new WeakMap();
let phase = 1, published, selection;
function check(value) { if (!value) throw new Error("read fixture assertion"); }
async function ready(test) {
  const end = performance.now() + 12000;
  do {
    await frame();
    if (test()) return;
  } while (performance.now() < end);
  throw new Error("read fixture timeout");
}

window.fetch = async (url, options = {}) => {
  const sample = { url: new URL(url, location.href).href, start: performance.now() };
  requests.push(sample);
  const response = await rawFetch(url, options);
  const parse = response.json.bind(response);
  response.json = async () => {
    const start = performance.now();
    const value = await parse();
    sample.done = performance.now();
    sample.parse = micros(sample.done - start);
    if (value.jobs) byRows.set(value.jobs, sample);
    if (value.items) {
      const offset = (Number(new URL(sample.url).searchParams.get("page")) - 1) * 15;
      sample.valid = value.total === 10000 && value.items.length === 15 && value.items.every((r, i) =>
        r.operationId === "local-" + String(9999 - offset - i).padStart(8, "0") && r.target === "sub2api" && r.code === "plan_ready");
    }
    return value;
  };
  return response;
};

function Accounts() {
  const a = useAccountCollection();
  const [connected, setConnected] = useState(false);
  const [error, setConnectionError] = useState("");
  const refresh = useAccountPolling({ token, page: a.page, emailFilter: [], ...a, setConnected, setConnectionError });
  useLayoutEffect(() => {
    const sample = byRows.get(a.jobs);
    if (sample && sample !== published) {
      sample.commit = performance.now();
      sample.valid = connected && !error && a.jobs.length === 20 && a.jobSelectionIndex.length === 1000;
      published = sample;
    }
    if (selection && selection.on === a.canReauthorizeSelected && !selection.end) selection.end = performance.now();
  });
  return <main>
    <button id="refresh" onClick={refresh}>刷新</button>
    <button id="available" disabled={!a.canReauthorizeSelected}>已选账号可操作</button>
    <table><tbody>{a.jobs.map(job => <JobRow key={job.id} token={token} job={job} selectionSupported
      selected={a.selectedJobIds.has(job.id)} onToggleSelected={() => a.toggleJobSelection(job.id)}/>)}</tbody></table>
  </main>;
}

function bytes(sample) {
  const timing = performance.getEntriesByName(sample.url).at(-1);
  check(timing?.encodedBodySize > 0 && timing.transferSize >= timing.encodedBodySize);
  return timing.encodedBodySize;
}

async function run() {
  const result = { history: [], parse: [], accounts: [], accountParse: [], render: [], select: [] };
  root.render(<main className="inventory-page"><InventoryRuns token={token} initialRun={{target:"sub2api"}}/></main>);
  const historyReady = n => requests.length === n && requests[n-1].done && one('.rf-list[aria-busy="false"]') && one(".rf-reload:enabled");
  for (let i = 0; i <= 40; i++) {
    phase = 100 + i;
    if (i) one(".rf-reload").click();
    await ready(() => historyReady(i+1));
    const sample = requests[i], duration = micros(performance.now() - sample.start);
    check(sample.valid && all(".rf-item").every((row,index) => row.dataset.operationId === "local-" + String(9999-index).padStart(8,"0")));
    check(all(".rf-row:enabled").length === 15 && one(".rf-row").getBoundingClientRect().width > 0);
    if (!i) {
      result.cold = duration;
      result.historyBytes = bytes(sample);
    } else {
      check(result.historyBytes === bytes(sample));
      result.history.push(duration);
      result.parse.push(sample.parse);
    }
  }
  phase = 200;
  const first = one(".rf-row");
  first.focus();
  first.click();
  await ready(() => first.getAttribute("aria-expanded") === "true" && document.getElementById(first.getAttribute("aria-controls")));
  check(document.activeElement === first);
  one('.rf-footer [aria-label="下一页"]').click();
  await ready(() => historyReady(42));
  check(requests[41].valid && one(".rf-item").dataset.operationId === "local-00009984" && !one(".rf-item--open"));
  phase = 201;
  one(".rf-reload").click();
  await ready(() => one('.rf-error [role="alert"]'));
  check(one(".rf-error").textContent.includes("上次读取") && one(".rf-item").dataset.operationId === "local-00009984");
  one(".rf-error button").click();
  await ready(() => historyReady(44) && !one(".rf-error"));
  check(requests[43].valid);
  phase = 202;
  for (const [width,theme] of [[320,"light"],[390,"dark"],[1280,"light"],[1440,"dark"]]) {
    window.frameElement.width = width;
    document.documentElement.dataset.theme = theme;
    await frame();
    check(window.innerWidth === width && document.documentElement.scrollWidth <= width);
    check(one(".rf-row").getBoundingClientRect().right <= width && one(".rf-reload").getBoundingClientRect().right <= width);
  }
  window.frameElement.width = 1280;
  root.render(<ConfirmationProvider><Accounts/></ConfirmationProvider>);
  for (let i = 0; i <= 40; i++) {
    phase = 300 + i;
    if (i) one("#refresh").click();
    await ready(() => requests.length === 45+i && published === requests[44+i] && published.commit);
    check(published.valid && all(".job-row").length === 20);
    if (i) {
      check(result.accountBytes === bytes(published));
      result.accounts.push(micros(published.commit - published.start));
      result.accountParse.push(published.parse);
      result.render.push(micros(published.commit - published.done));
    } else result.accountBytes = bytes(published);
    if (!i) continue;
    const box = one('.job-row input[type="checkbox"]');
    selection = { on: !box.checked, start: performance.now() };
    box.click();
    await ready(() => selection.end && one("#available").disabled === !selection.on);
    result.select.push(micros(selection.end - selection.start));
  }
  phase = 400;
  root.unmount();
  check(requests.length === 85);
  return result;
}
run().then(data => rawFetch("/capture", {method:"POST",body:JSON.stringify(data)}))
  .catch(() => rawFetch("/capture", {method:"POST",body:JSON.stringify({failed:phase})}));
