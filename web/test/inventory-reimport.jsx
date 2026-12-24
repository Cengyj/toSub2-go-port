import "../src/main.jsx";
import { assertDirectoryType, importShell, visibleImportPane } from "./unified-monitor-controls.js";

const stock = () => document.querySelector('.accounts-section:not([hidden])');
const ready = () => stock()?.getAttribute("aria-busy") === "false";
const pane = visibleImportPane;
const removal = () => document.querySelector(".inventory-removal-dialog");
const row = () => stock()?.querySelector('tbody tr[data-entry-type="credential"]');
const email = "reimport@example.invalid";
const pendingKey = "tosub2.inventory.pending-import";
const send = window.fetch.bind(window);
const writes = [], reads = [];
let holdRead = false, releaseWrite, releaseRead, writeSignal, readSignal;
window.fetch = async (url, options = {}) => {
  const path = new URL(url, location.href).pathname;
  const post = path === "/api/inventory/imports" && options.method === "POST";
  const get = path.startsWith("/api/inventory/imports/") && options.method === "GET";
  if (post) writes.push(options.body.get("operationId"));
  if (get) reads.push(path.split("/").at(-1));
  if (!(post && writes.length === 1 || get && holdRead)) return send(url, options);
  if (get) holdRead = false;
  // Let the real handler finish, then delay delivery even if the viewer
  // stops waiting. A late successful read is stronger than an AbortError.
  const response = await send(url, options);
  const bytes = await response.text();
  return new Promise(resolve => {
    const release = () => resolve(new Response(bytes, {status:response.status, headers:response.headers}));
    if (post) { writeSignal = options.signal; releaseWrite = release; }
    else { readSignal = options.signal; releaseRead = release; }
  });
};
const check = (ok, message) => { if (!ok) throw new Error(message); };
const tick = () => new Promise(resolve => setTimeout(resolve, 20));
async function until(check, message) {
  for (let n = 0; n < 250; n++) {
    const result = check();
    if (result) return result;
    await new Promise(resolve => setTimeout(resolve, 20));
  }
  throw new Error(message);
}
async function click(scope, label) {
  const button = await until(() => [...(scope()?.querySelectorAll("button") || [])].find(el =>
    !el.disabled && el.textContent.trim() === label), "missing control " + label);
  button.click();
}
async function interruptImport() {
  await until(() => releaseWrite && pane()?.dataset.stage === "saving", "save not held");
  const saved = sessionStorage.getItem(pendingKey), original = JSON.parse(saved);
  check(original?.id && original.id === writes[0] && original.count === 1 && original.entries?.join() === "1" &&
    Object.keys(original).sort().join() === "count,entries,id", "wrong pending import evidence");
  const pending = () => pane()?.dataset.stage === "recovery" &&
    pane().querySelector(".inventory-import-batch-id code")?.textContent === original.id &&
    pane().querySelector('[role="alert"]')?.textContent.includes("已结束等待") &&
    pane().querySelector(".inventory-import-state h3") === document.activeElement;
  await click(pane, "结束等待");
  await until(pending, "stopped save lost the pending batch or focus");
  check(!writeSignal?.aborted && !pane().querySelector('input[type="file"]') && !reads.length,
    "stopping cancelled the write, enabled new files or retried");
  holdRead = true;
  await click(pane, "读取批次回执");
  await until(() => releaseRead && pane()?.dataset.stage === "checking", "readback not held");
  releaseWrite();
  await tick();
  check(pane()?.dataset.stage === "checking" && sessionStorage.getItem(pendingKey) === saved,
    "late save displaced the active readback");
  await click(pane, "结束等待");
  await until(pending, "stopped read did not return to verification");
  check(readSignal?.aborted && !writeSignal?.aborted, "only the GET may be aborted");
  releaseRead();
  await tick();
  check(pending() && sessionStorage.getItem(pendingKey) === saved && !pane().querySelector('input[type="file"]'),
    "late read settled a stopped operation or enabled another import");
  await click(pane, "关闭");
  await until(() => !importShell() && !pane(), "cannot close after ending the wait");
  await click(stock, "核对导入回执");
  await until(() => importShell()?.querySelector('select[aria-label="导入格式"]')?.value === "credential-json" &&
    pane()?.querySelector(".inventory-import-batch-id code")?.textContent === original.id,
    "reopening the dialog lost the submitted batch");
  check(writes.length === 1 && reads.join() === original.id, "closing or reopening replayed the operation");
  await click(pane, "读取批次回执");
}
async function importFile(version) {
  const account = {type:"codex", client_id:"app_EMoamEEZ73f0CkXaXp7hrann", email,
    chatgpt_user_id:"reimport-user", account_id:"reimport-workspace", expired:"2099-01-01T00:00:00Z",
    access_token:"synthetic-reimport-access-" + version, refresh_token:"synthetic-reimport-refresh-" + version};
  const files = new DataTransfer();
  files.items.add(new File([JSON.stringify(account)], "same-name.json", {type:"application/json"}));
  stock().dispatchEvent(new DragEvent("drop", {bubbles:true, cancelable:true, dataTransfer:files}));
  await until(() => importShell()?.querySelector('select[aria-label="导入格式"]')?.value === "credential-json" && pane(),
    "drop did not open the shared credential import format");
  await click(pane, "导入 1 个账号");
  if (version === "old") await interruptImport();
  await until(() => !importShell() && !pane() && ready() && row()?.textContent.includes(email), "import did not return to the inventory");
  await assertDirectoryType("all");
}
async function run() {
  await until(() => ready() && stock().textContent.includes("暂无账号或凭证"), "empty stock missing");
  await assertDirectoryType("all");
  await importFile("old");
  check(!sessionStorage.getItem(pendingKey) && writes.length === 1 && reads.join() === [writes[0],writes[0]].join(),
    "verification did not settle the original batch exactly once");
  await click(row, "删除");
  await click(removal, "删除 1 条本地凭证");
  await until(() => !removal() && ready() && stock().textContent.includes("暂无账号或凭证"), "local removal not confirmed");
  await importFile("new");
  if (!stock().textContent.includes("已保存 1 条重新登录后的新凭证") || !row().textContent.includes("待加入") ||
      stock().querySelectorAll('tbody tr[data-entry-type="credential"]').length !== 1) throw new Error("replacement was not clearly identified");
  if (JSON.stringify({...localStorage, ...sessionStorage}).includes("synthetic-reimport-")) throw new Error("private data in browser storage");
  await fetch("/capture", {method:"POST", body:JSON.stringify({ok:true})});
}
run().catch(error => fetch("/capture", {method:"POST", body:JSON.stringify({ok:false, error:error.message})}));
