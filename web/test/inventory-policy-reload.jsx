import "../src/main.jsx";
import {openInventoryPolicy} from "./unified-monitor-controls.js";

const originalFetch = window.fetch.bind(window);
const button = (label, parent = document) => [...parent.querySelectorAll("button")].find(node => node.textContent.trim() === label);
const policy = () => document.querySelector('[aria-label="统一监控策略"][data-fresh="true"]');
const removal = () => document.querySelector('[aria-label="远端清理"]');
const capture = message => originalFetch("/capture", {method:"POST", body:JSON.stringify(message)});

async function waitFor(find, message) {
  for (let n = 0; n < 250; n++) {
    const result = find();
    if (result) return result;
    await new Promise(resolve => setTimeout(resolve, 20));
  }
  throw new Error(message);
}
async function click(label, parent = document) {
  const control = await waitFor(() => {
    const node = button(label, parent);
    return node && !node.disabled && node;
  }, "missing control " + label);
  control.click();
}
function selectValue(node, value) {
  Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype,"value").set.call(node,value);
  node.dispatchEvent(new Event("change",{bubbles:true}));
}

// Reload the document after the real API commits, before the initiating
// component can see the reply. The parent remembers the ID for assertions.
window.fetch = async (url, options) => {
  const response = await originalFetch(url, options);
  if (options?.method === "POST" && String(url).endsWith("/delete-account")) {
    const receipt = await response.clone().json();
    if (receipt.code !== "delete_confirmed") {
      await capture({ok:false,error:"synthetic remote deletion was not confirmed"});
    } else {
      window.parent.policyDeletionID = receipt.operationId;
      location.reload();
    }
    return new Promise(() => {});
  }
  return response;
};

async function run() {
  await waitFor(() => (document.querySelector('.accounts-section:not([hidden])') || document.querySelector('.monitor-page')), "inventory did not mount");
  const id = window.parent.policyDeletionID;
  await openInventoryPolicy("sub2api");
  if (!id) {
    await waitFor(() => document.querySelector('[aria-label="服务配置号池"]')?.textContent.includes("#7"), "saved group missing");
    await click("刷新远端观察");
    const picker = await waitFor(() => {
      const select = document.querySelector('[aria-label="要删除的远端账号"]');
      return select && !select.disabled && select.querySelector('option[value="42"]') && select;
    }, "synthetic account was not observed");
    removal().querySelector("summary").click();
    selectValue(picker,"42");
    await click("删除所选账号", removal());
    await click("确认删除", await waitFor(() => document.querySelector('[role="dialog"]'), "missing confirmation"));
    return;
  }
  const blocked = () => [...document.querySelectorAll(".monitor-page [role=alert]")].some(
    alert => alert.textContent.includes("已阻止保存和新的自动任务") || alert.textContent.includes("自动任务状态无法核实")
  );
  const card = await waitFor(() => document.querySelector(".inventory-policy-card"), "missing policy card");
  await waitFor(() => (policy() || blocked()) && card.querySelector(".policy-pending-id code")?.textContent === id,
    "reload lost the pending deletion or the current monitor guard");
  const panel = removal() || card;
  if (blocked()) {
    // The server reports a specific admission block on the damaged policy.
    // The numbered local receipt must still be readable through this block.
    const locked = label => !button(label) || button(label).matches(":disabled");
    if (!locked("执行已保存巡检") || !locked("保存并应用") || !locked("执行补充"))
      throw new Error("unreadable policy enabled a new run or policy write");
  } else if (!removal()?.open || !button("执行补充")?.disabled) {
    throw new Error("original deletion did not block a second write");
  }
  await click("核对本地回执", panel);
  await waitFor(() => panel.textContent.includes("所选远端账号已删除") && button("查看本次记录",panel) &&
    (blocked() || !button("执行补充").disabled) && !panel.querySelector(".policy-pending-id"), "original deletion receipt was not recovered");
  if (blocked() && button("执行补充") && !button("执行补充").disabled)
    throw new Error("receipt read lifted the damaged policy guard");
  await capture({ok:true});
}
run().catch(error => capture({ok:false,error:error.message}));
