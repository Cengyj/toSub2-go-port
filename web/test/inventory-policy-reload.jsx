import "../src/main.jsx";

const originalFetch = window.fetch.bind(window);
const button = (label, parent = document) => [...parent.querySelectorAll("button")].find(node => node.textContent.trim() === label);
const policy = () => document.querySelector('[aria-label="已保存的补充策略"]');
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
  await waitFor(() => document.querySelector('section[aria-label="库存"]'), "inventory did not mount");
  await click("策略设置");
  await waitFor(policy, "saved policy did not load");
  const id = window.parent.policyDeletionID;
  if (!id) {
    selectValue(document.querySelector('[aria-label="管理目标"]'), "sub2api");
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
  if (!removal().open || removal().querySelector(".policy-pending-id code")?.textContent !== id || !button("执行补充").disabled) {
    throw new Error("reload lost the pending deletion while its original HTTP request was still open");
  }
  await click("核对本地回执", removal());
  await waitFor(() => removal().textContent.includes("所选远端账号已删除") && button("查看本次记录",removal()) &&
    !button("执行补充").disabled && !removal().querySelector(".policy-pending-id"), "old deletion receipt was not recovered");
  await capture({ok:true});
}
run().catch(error => capture({ok:false,error:error.message}));
