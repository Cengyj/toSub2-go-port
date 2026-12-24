import "../src/main.jsx";

const stock = () => document.querySelector('.accounts-section:not([hidden])');
const ready = () => stock()?.getAttribute("aria-busy") === "false";
const dialog = () => document.querySelector(".inventory-removal-dialog");
const row = email => [...(stock()?.querySelectorAll('tbody tr[data-entry-type="credential"]') || [])].find(tr => tr.innerText.includes(email));
const button = (scope, label) => [...(scope?.querySelectorAll("button") || [])].find(el => el.textContent.trim() === label);
async function until(test, message) {
  for (let i = 0; i < 250; i++) {
    const result = test();
    if (result) return result;
    await new Promise(resolve => setTimeout(resolve, 20));
  }
  throw new Error(message);
}
async function click(getScope, label) {
  const control = await until(() => {
    const current = button(getScope(), label);
    return current && !current.disabled && current;
  }, "missing enabled " + label);
  control.click();
}

async function run() {
  const email = "remove-reload@example.test";
  const phase = window.parent.removalReloadPhase || 0;
  await until(() => ready() && row("remove-spare@example.test"), "spare credential missing");
  if (!phase) {
    await click(() => row(email), "删除");
    await click(dialog, "删除 1 条本地凭证");
    await until(() => dialog()?.textContent.includes("提交结果待核实") && !button(dialog(), "关闭").disabled,
      "lost delete reply unavailable");
    window.parent.removalReloadPhase = 1;
    location.reload();
    return;
  }
  if (JSON.stringify({...localStorage, ...sessionStorage}).includes("synthetic-")) throw new Error("stored private material");
  if (phase === 1) {
    const stillPresent = Boolean(row(email));
    await click(stock, "查看删除结果");
    await click(dialog, "核对删除结果");
    if (stillPresent) {
      await click(dialog, "重试本地删除（1 条）");
    }
    await until(() => !dialog() && ready() && !row(email) && !button(stock(), "查看删除结果"), "confirmed deletion did not close and clear recovery");
    window.parent.removalReloadPhase = 2;
    location.reload();
    return;
  }
  if (row(email) || button(stock(), "查看删除结果")) throw new Error("settled deletion persisted after reload");
  await fetch("/capture", {method:"POST", body:JSON.stringify({ok:true})});
}
run().catch(error => fetch("/capture", {method:"POST", body:JSON.stringify({ok:false, error:error.message})}));
