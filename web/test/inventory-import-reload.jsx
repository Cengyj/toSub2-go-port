// Exercise full document reloads with the production API and a committed import
// whose HTTP response was lost. Only the fixture phase is held by the parent.
import "../src/main.jsx";
import { assertDirectoryType, importShell, visibleImportPane } from "./unified-monitor-controls.js";

const stock = () => document.querySelector('.accounts-section:not([hidden])');
const ready = () => stock()?.getAttribute("aria-busy") === "false";
const row = email => [...(stock()?.querySelectorAll('tbody tr[data-entry-type="credential"]') || [])].find(node => node.textContent.includes(email));
const pane = visibleImportPane;
const button = (parent, label) => [...(parent?.querySelectorAll("button") || [])].find(node => node.textContent.trim() === label && !node.disabled);
const fetchRequest = window.fetch.bind(window);
window.fetch = (url, options) => {
  if (new URL(url, location.href).pathname === "/api/inventory/imports" && options?.method === "POST") {
    (window.parent.importBatchIds ||= []).push(options.body.get("operationId"));
  }
  return fetchRequest(url, options);
};
async function waitFor(check, message) {
  for (let i = 0; i < 250; i++) {
    const result = check();
    if (result) return result;
    await new Promise(resolve => setTimeout(resolve, 20));
  }
  throw new Error(message);
}

async function run() {
  const account = {type:"codex", client_id:"app_EMoamEEZ73f0CkXaXp7hrann", email:"reload@example.invalid",
    chatgpt_user_id:"reload-user", account_id:"reload-workspace", access_token:"synthetic-reload-access",
    refresh_token:"synthetic-reload-refresh", expired:"2099-01-01T00:00:00Z"};
  const phase = window.parent.importTestPhase || 0;
  if (phase === 0) {
    await waitFor(() => ready() && stock().textContent.includes("暂无账号或凭证"), "empty stock missing");
    await assertDirectoryType("all");
    const files = new DataTransfer();
    files.items.add(new File([JSON.stringify(account)], "reload.json", {type:"application/json"}));
    stock().dispatchEvent(new DragEvent("drop", {bubbles:true, cancelable:true, dataTransfer:files}));
    await waitFor(() => importShell()?.querySelector('select[aria-label="导入格式"]')?.value === "credential-json" && pane(),
      "drop did not open the shared credential import format");
    const submit = await waitFor(() => button(pane(), "导入 1 个账号"), "import button missing");
    submit.click(); submit.click();
    await waitFor(() => pane()?.dataset.stage === "recovery", "lost response not shown");
    if (window.parent.importBatchIds.length !== 1 ||
        pane().querySelector(".inventory-import-batch-id code")?.textContent !== window.parent.importBatchIds[0]) {
      throw new Error("rapid import submission lost the original recovery identifier");
    }
    const key = "tosub2.inventory.pending-import";
    const record = JSON.parse(sessionStorage.getItem(key));
    if (record?.count !== 1 || record.entries?.join() !== "1" || record.id !== window.parent.importBatchIds[0]) {
      throw new Error("recovery did not bind the submitted file and entry count");
    }
    window.parent.importTestPhase = 1;
    location.reload();
    return;
  }
  await waitFor(ready, "inventory not restored after reload");
  await assertDirectoryType("all");
  const wasSaved = Boolean(row(account.email));
  if (JSON.stringify({...sessionStorage, ...localStorage}).includes("synthetic-reload-")) throw new Error("browser stored original authorization");
  if (phase === 1) {
    (await waitFor(() => button(stock(), "核对导入回执"), "reload lost the pending batch")).click();
    await waitFor(() => importShell()?.querySelector('select[aria-label="导入格式"]')?.value === "credential-json" && pane(),
      "recovery did not reopen the shared credential format");
    (await waitFor(() => button(pane(), "读取批次回执"), "receipt lookup unavailable")).click();
    if (wasSaved) {
      await waitFor(() => !importShell() && !pane() && !button(stock(), "核对导入回执"), "confirmed import recovery did not close");
    } else {
      await waitFor(() => pane()?.textContent.includes("暂未找到"), "missing batch was not explained");
      (await waitFor(() => button(pane(), "开始新批次"), "missing original files blocked subsequent imports")).click();
      await waitFor(() => pane()?.querySelector('input[type="file"]') && pane()?.dataset.stage === "choose", "new import draft unavailable");
      const replacement = new DataTransfer();
      replacement.items.add(new File([JSON.stringify({...account, email:"replacement@example.invalid"})], "new.json", {type:"application/json"}));
      pane().dispatchEvent(new DragEvent("drop", {bubbles:true, cancelable:true, dataTransfer:replacement}));
      (await waitFor(() => button(pane(), "导入 1 个账号"), "new batch could not submit")).click();
      await waitFor(() => !importShell() && !pane() && ready() && row("replacement@example.invalid"), "replacement import did not close and update stock");
    }
    const ids = window.parent.importBatchIds;
    if (ids.length !== (wasSaved ? 1 : 2) || new Set(ids).size !== ids.length || ids.some(id => !id || stock().textContent.includes(id))) {
      throw new Error("recovery reused or exposed a completed batch ID");
    }
    window.parent.importTestPhase = 2;
    location.reload();
    return;
  }
  if (stock().querySelectorAll('tbody tr[data-entry-type="credential"]').length !== 1) throw new Error("unexpected final inventory count");
  if (stock().textContent.includes("核对导入回执")) throw new Error(phase === 3
    ? "batch without per-file entry counts restored a pending submission" : "settled batch still awaiting confirmation");
  if (phase === 2 && wasSaved) {
    // Exercise the obsolete shape separately, after recovery with complete evidence.
    sessionStorage.setItem("tosub2.inventory.pending-import", JSON.stringify({id:window.parent.importBatchIds[0], count:1}));
    window.parent.importTestPhase = 3;
    location.reload();
    return;
  }
  await fetch("/capture", {method:"POST", body:JSON.stringify({ok:true})});
}
run().catch(error => fetch("/capture", {method:"POST", body:JSON.stringify({ok:false,error:error.message})}));
