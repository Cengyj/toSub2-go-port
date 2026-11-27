// Exercise full document reloads with the production API and a committed import
// whose HTTP response was lost. Only the fixture phase is held by the parent.
import "../src/main.jsx";

const stock = () => document.querySelector('section[aria-label="库存"]');
const dialog = () => document.querySelector(".inventory-import-dialog");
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
    await waitFor(() => stock()?.textContent.includes("还没有导入凭证"), "empty stock missing");
    const files = new DataTransfer();
    files.items.add(new File([JSON.stringify(account)], "reload.json", {type:"application/json"}));
    stock().dispatchEvent(new DragEvent("drop", {bubbles:true, cancelable:true, dataTransfer:files}));
    (await waitFor(() => button(dialog(), "导入 1 个账号"), "import button missing")).click();
    await waitFor(() => dialog()?.dataset.stage === "recovery", "lost response not shown");
    window.parent.importTestPhase = 1;
    location.reload();
    return;
  }
  await waitFor(() => stock()?.textContent.includes("还没有导入凭证") || stock()?.querySelector("tbody")?.querySelector("tr"), "inventory not restored after reload");
  const wasSaved = Boolean(stock().querySelector("tbody")?.textContent.includes(account.email));
  if (JSON.stringify({...sessionStorage, ...localStorage}).includes("synthetic-reload-")) throw new Error("browser stored original authorization");
  if (phase === 1) {
    (await waitFor(() => button(stock(), "核对导入回执"), "reload lost the pending batch")).click();
    (await waitFor(() => button(dialog(), "读取批次回执"), "receipt lookup unavailable")).click();
    if (wasSaved) {
      await waitFor(() => !dialog() && !button(stock(), "核对导入回执"), "confirmed import recovery did not close");
    } else {
      await waitFor(() => dialog()?.textContent.includes("暂未找到"), "missing batch was not explained");
      (await waitFor(() => button(dialog(), "开始新批次"), "missing original files blocked subsequent imports")).click();
      await waitFor(() => dialog()?.querySelector('input[type="file"]') && dialog()?.dataset.stage === "choose", "new import draft unavailable");
      const replacement = new DataTransfer();
      replacement.items.add(new File([JSON.stringify({...account, email:"replacement@example.invalid"})], "new.json", {type:"application/json"}));
      dialog().dispatchEvent(new DragEvent("drop", {bubbles:true, cancelable:true, dataTransfer:replacement}));
      (await waitFor(() => button(dialog(), "导入 1 个账号"), "new batch could not submit")).click();
      await waitFor(() => !dialog() && stock()?.querySelector("tbody")?.textContent.includes("replacement@example.invalid"), "replacement import did not close and update stock");
    }
    const ids = window.parent.importBatchIds;
    if (ids.length !== (wasSaved ? 1 : 2) || new Set(ids).size !== ids.length || ids.some(id => !id || stock().textContent.includes(id))) {
      throw new Error("recovery reused or exposed a completed batch ID");
    }
    window.parent.importTestPhase = 2;
    location.reload();
    return;
  }
  if (stock().querySelectorAll("tbody tr").length !== 1) throw new Error("unexpected final inventory count");
  if (button(stock(), "核对导入回执")) throw new Error("settled batch still awaiting confirmation");
  await fetch("/capture", {method:"POST", body:JSON.stringify({ok:true})});
}
run().catch(error => fetch("/capture", {method:"POST", body:JSON.stringify({ok:false,error:error.message})}));
