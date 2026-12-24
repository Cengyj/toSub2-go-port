import { InventoryWarehouse } from "../src/components/inventory/warehouse.jsx";

let pages = 0, errors = 0, writes = 0, checks = 0, phase = "mount", latest;
const samples = [], work = {render:0, commit:0, visits:0, scans:0};
const pause = () => new Promise(resolve => setTimeout(resolve, 10));
const view = () => stock()?.querySelector('input[type="search"]');
window.addEventListener("error", () => { errors++; });
window.addEventListener("unhandledrejection", () => { errors++; });
window.__sel = {
  scan(array, method, test) {
    work.scans++;
    return array[method](item => { work.visits++; return test(item); });
  },
  render() { work.render++; },
  commit(size, q, pending, reason) { work.commit++; latest = {size, q, pending, reason}; },
};
window.fetch = async (raw, options = {}) => {
  const url = new URL(raw, location.href);
  if ((options.method || "GET") !== "GET") writes++;
  if (writes || url.origin !== location.origin || url.pathname !== "/api/inventory/items" ||
      options.headers?.["X-Console-Token"] !== "fixture" || options.cache !== "no-store" ||
      url.searchParams.get("q")) { errors++; throw new Error("unexpected request"); }
  pages++;
  const page = Number(url.searchParams.get("page")), counts = {};
  for (const item of items) counts[item.state] = (counts[item.state] || 0) + 1;
  return json({items:items.slice((page-1)*25,page*25),total:items.length,page,pageSize:25,counts});
};

function baseline(n) {
  check(latest.size === n && stock().querySelectorAll("tbody tr").length === 25 &&
    !!pickFirst().checked === !!n && !!pickPage().checked === !!n &&
    !!button("手动上传").disabled === (!n || n > 100) &&
    button("加入自动补充库存").disabled && !!button("暂停所选").disabled === !n &&
    !!button("删除所选").disabled === !n && !latest.reason, "controls");
}
function diff(before) {
  return Object.fromEntries(Object.keys(work).map(k => [k,work[k]-before[k]]));
}
async function measure(n) {
  phase = "edit" + n;
  await pause();
  baseline(n);
  const old = {...work}, pageCount = pages;
  for (const c of "abcdefghijkl") {
    const field = view(), q = c + latest.q, before = work.commit;
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set.call(field, q);
    field.dispatchEvent(new Event("input",{bubbles:true}));
    await until(() => work.commit > before && latest.q === q, "edit");
    baseline(n);
  }
  await pause();
  const edit = diff(old), mid = {...work};
  phase = "toggle" + n;
  for (const count of [n ? n-1 : 1, n]) {
    const before = work.commit;
    pickFirst().click();
    await until(() => work.commit > before && latest.size === count, "toggle");
    await pause();
  }
  baseline(n);
  check(pages === pageCount, "unrelated read");
  samples.push({size:n, edit, toggle:diff(mid)});
}

async function runSelection() {
  const root = createRoot(document.querySelector("#root"));
  const mount = (key, recovery) => root.render(React.createElement(ConfirmationProvider, null,
    React.createElement(InventoryWarehouse,{key,token:"fixture",preferredTarget:"cpa",onActivity:()=>{},recovery})));
  mount("plain", {});
  await until(() => pickFirst() && !pickFirst().disabled, "first");
  await measure(0);
  for (let page = 0; page < 80; page++) {
    await until(() => pickFirst()?.getAttribute("aria-label") === "选择 " + items[page*25].email && !pickPage().disabled, "page");
    pickPage().click();
    await until(() => latest.size === (page+1)*25 && pickPage()?.checked, "selected");
    if (page === 0) await measure(25);
    if (page !== 79) await click("下一页");
  }
  await measure(2000);
  phase = "changed";
  items[1975].revision++;
  await click("读取本地状态");
  await until(() => latest.size === 1999 && !pickFirst().checked && !pickFirst().disabled, "stale");
  check(stock().textContent.includes("已取消勾选") && !button("暂停所选").disabled, "stale controls");
  checks++;

  phase = "priority";
  const [a,b,c] = items.map(x => x.id);
  mount("priority", {local:{[a]:1}, activation:{ids:[a,b], results:[], state:"paused"},
    removals:{old:{id:"old", items:items.slice(0,3), outcomes:{}}}});
  await until(() => pages === 82 && latest.size === 0 && pickFirst() && !pickFirst().disabled, "priority mount");
  check(latest.pending(a).includes("本地恢复") && latest.pending(b).includes("启用或暂停") &&
    latest.pending(c).includes("本地删除"), "within item");
  checks++;
  for (const index of [2,0]) {
    stock().querySelectorAll("tbody input")[index].click();
    await until(() => latest.size === (index === 2 ? 1 : 2), "priority selection");
  }
  check(latest.reason.includes("本地删除") && button("删除所选").disabled, "insertion order");
  checks++;
  stock().querySelectorAll("tbody input")[2].click();
  await until(() => latest.size === 1 && latest.reason?.includes("本地恢复"), "remaining blocker");
  check(!errors && !writes, "boundary");
  checks++;
  const response = await originalFetch("/idle",{method:"POST",body:JSON.stringify({samples,pages,errors,writes,checks})});
  check(response.status === 204, "receipt");
}
const terminal = body => originalFetch("/capture",{method:"POST",body:JSON.stringify(body)});
runSelection().then(() => terminal({ok:true}), () => terminal({ok:false,error:"idle-"+phase}));
