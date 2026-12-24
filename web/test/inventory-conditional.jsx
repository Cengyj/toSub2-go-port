// Use the browser's native fetch and the authenticated Go handler. A 304
// must remain observable under cache:"no-store", even after a failed poll.
import React, { useLayoutEffect } from "react";
import { createRoot } from "react-dom/client";
import { useInventoryRead } from "../src/hooks/inventory.js";
import { InventoryTime } from "../src/components/inventory/item.jsx";

const send = window.fetch.bind(window);
// Simulate a change of the viewer's default zone, leaving the current
// day and offset unchanged. Format the actual timestamps with native Intl.
const NativeFormat = Intl.DateTimeFormat;
const stamp = "2026-07-15T16:45:05Z";
let zone = "America/New_York";
Intl.DateTimeFormat = function(language, options) {
  return new NativeFormat(language, options || {timeZone:zone});
};
function localLabel() {
  return new NativeFormat("zh-CN",{dateStyle:"short",timeStyle:"medium",hour12:false,timeZone:zone}).format(new Date(stamp));
}
const statuses = [];
let view, releaseRetry, commits = 0;
window.fetch = async (...args) => {
  const response = await send(...args);
  statuses.push(response.status);
  if (statuses.length === 5) await new Promise(resolve => { releaseRetry = resolve; });
  return response;
};
function Fixture() {
  const status = useInventoryRead("synthetic-token","runs?target=sub2api&operationId=&page=1&pageSize=15");
  useLayoutEffect(() => {
    view = status;
    commits++;
  });
  return <main>{status.data?.items?.[0]?.code}<InventoryTime full value={stamp} timeZone={status.timeZone}/></main>;
}
const check = (condition, message) => { if (!condition) throw new Error(message); };
const pause = () => new Promise(resolve => setTimeout(resolve, 25));
const until = async (read, message) => {
  for (let i = 0; i < 120; ++i) {
    if (read()) return;
    await pause();
  }
  throw new Error(message);
};
const poll = () => window.dispatchEvent(new Event("online"));
async function run() {
  createRoot(document.getElementById("root")).render(<Fixture/>);
  await until(() => view?.fresh && view.data.total === 26, "initial read");
  const initial = view.data, first = commits;
  poll();
  await until(() => statuses.length === 2, "second read");
  await pause();
  check(commits === first && view.data === initial && view.fresh, "unchanged poll rendered");
  const time = document.querySelector("main time");
  check(time.textContent === localLabel(), "initial time zone");
  const title = time.title;
  zone = "America/Lima";
  poll();
  await until(() => statuses.length === 3 && time.textContent === localLabel(), "304 kept the old time zone");
  check(view.data === initial && time.title !== title, "zone change discarded data or kept the old title");
  poll();
  await until(() => view.error && !view.fresh, "failed read remained fresh");
  check(view.data === initial && !view.loading, "failure discarded displayed data or never settled");
  poll();
  await until(() => releaseRetry && view.loading, "retry not marked in progress");
  check(!view.fresh && view.error && view.data === initial, "retry hid stale data or claimed fresh evidence");
  releaseRetry();
  await until(() => view.fresh && !view.error && !view.loading && view.data === initial, "304 did not clear error");
  poll();
  await until(() => view.fresh && view.data.items[0].code === "plan_other", "replacement not shown");
  const latest = view.data;
  view.reload();
  await until(() => view.fresh && view.data !== latest && view.data.items[0].code === "plan_other", "reload reused stale scope");
  check(statuses.join(",") === "200,304,304,503,304,200,200", "unexpected HTTP responses");
}
const finish = value => send("/capture", {method:"POST",body:JSON.stringify(value)});
run().then(() => finish({ok:true}), error => finish({ok:false,error:error.message}));
