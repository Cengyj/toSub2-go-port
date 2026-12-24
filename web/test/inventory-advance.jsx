import "../src/main.jsx";
import {openInventoryPolicy} from "./unified-monitor-controls.js";

const originalFetch = window.fetch.bind(window);
const find = selector => document.querySelector(selector);
const check = (condition, message) => { if (!condition) throw new Error(message); };
const button = (label, parent = document) => [...parent.querySelectorAll("button")]
  .find(node => node.textContent.trim() === label || node.getAttribute("aria-label") === label);
const policy = () => find('[aria-label="统一监控策略"]');
const advance = () => find('[aria-label="提前补充观察"]');
const preview = () => find('[aria-label="本次补充预览"]');
const counts = change => originalFetch("/fixture/counts" + (change ? "?change=" + change : ""), {cache:"no-store"}).then(response => response.json());
let executionResponses = 0, lastExecution = null, lastStatusRun = "";

window.fetch = async (url, options) => {
  const response = await originalFetch(url, options);
  const path = new URL(url, location.href).pathname;
  if (options?.method === "POST" && path.endsWith("/targets/sub2api/execute")) {
    lastExecution = await response.clone().json();
    executionResponses++;
  }
  if ((!options?.method || options.method === "GET") && path.endsWith("/targets/sub2api")) {
    const value = await response.clone().json();
    lastStatusRun = value.lastRun?.operationId || "";
  }
  return response;
};

async function until(predicate, message) {
  for (let n = 0; n < 350; n++) {
    const result = predicate();
    if (result) return result;
    await new Promise(resolve => setTimeout(resolve, 20));
  }
  throw new Error(message);
}
async function click(label, parent = document) {
  (await until(() => {
    const node = button(label, parent);
    return node && !node.disabled && node;
  }, "missing control " + label)).click();
}
function fact(label, parent = advance()) {
  return [...(parent?.querySelectorAll("dt") || [])]
    .find(node => node.textContent === label)?.nextElementSibling?.textContent.trim();
}
async function openPolicy() {
  await openInventoryPolicy("sub2api");
  await until(() => policy()?.dataset.target==="sub2api" && policy()?.dataset.fresh==="true" && find('[aria-label="服务配置号池"]')?.textContent.includes("#7"),
    "Sub2API policy or saved scope missing");
}
async function execute(expectedCreates) {
  const before = executionResponses;
  await click("执行补充");
  await until(() => executionResponses > before && lastExecution?.operationId && lastStatusRun === lastExecution.operationId &&
    button("执行补充") && !button("执行补充").disabled, "execution did not finish and read its local status");
  const result = await counts();
  check(result.creates === expectedCreates && result.deletes === 0,
    "unexpected remote writes: " + result.creates + "/" + result.deletes);
  return lastExecution;
}

async function run() {
  await until(() => (find('.accounts-section:not([hidden])') || find('.monitor-page')), "inventory did not mount");
  await openPolicy();
  const recoveryID = window.parent.advanceRecoveryID;
  if (!recoveryID) {
    check((await counts()).creates === 2, "fixture did not start with A and B");
    check(policy().querySelector('[name="lifetimeMinutes"]')?.value==="120" && policy().querySelector('[name="leadMinutes"]')?.value==="30",
      "saved advance settings were not shown");
    await click("预览补充计划");
    await until(() => preview()?.textContent.includes("预计补充 1 条") && !button("执行补充").disabled,
      "two imminent accounts did not share one preview slot");
    check((await counts()).creates === 2 && fact("本批上限") === "1 条", "advance preview wrote remotely or miscomputed the limit");
    await click("执行补充");
    const pending = await until(() => find(".policy-pending-id code")?.textContent, "lost acknowledgement did not retain the operation ID");
    const committed = await counts();
    check(committed.creates === 3 && committed.firstOperation === pending && button("执行补充").disabled,
      "lost response was treated as no write or lost its original operation");
    const remembered = JSON.parse(sessionStorage.getItem("tosub2.inventory.policy-run.sub2api"));
    check(remembered.id === pending && !Object.hasOwn(remembered, "members") && !Object.hasOwn(remembered, "credentials"),
      "browser did not retain only recovery identifiers");
    window.parent.advanceRecoveryID = pending;
    location.reload();
    return;
  }

  await until(() => find(".policy-pending-id code")?.textContent === recoveryID, "document reload lost the original operation ID");
  check((await counts()).creates === 3, "document reload repeated an upload");
  await click("核对本地回执");
  await until(() => !find(".policy-pending-id") && button("执行补充") && !button("执行补充").disabled,
    "read-only receipt check did not finish");
  check((await counts()).creates === 3 && fact("已用名额") === "1 条", "receipt lookup added an upload or lost the shared slot");
  await click("查看本次记录");
  const details = await until(() => find('.rf-body[data-operation-id="' + recoveryID + '"]'), "original advance record not found");
  const members = details.querySelector('[aria-label="本批标记账号"]');
  check(members?.querySelectorAll("li").length === 2 && members.textContent.includes("advance-a@example.test") &&
    members.textContent.includes("advance-b@example.test") && members.textContent.includes("预计到期"),
    "the one reserve did not mark both original accounts in the same run");
  const uploads = details.querySelector('[aria-label="提前上传回执"]');
  check(uploads?.querySelectorAll("li").length === 1 && uploads.textContent.includes("上传成功"),
    "the original run did not show its single saved advance upload");
  check(document.documentElement.scrollWidth <= innerWidth + 1, "advance receipt overflowed the viewport");
  await openPolicy();

  await counts("fail-a");
  const afterA = await execute(3);
  check(afterA.accepted === 0 && fact("已用名额") === "1 条", "A failure freed the batch slot while B and C filled the target");
  await counts("fail-b");
  const afterB = await execute(4);
  check(afterB.accepted === 1 && !afterB.advanceUploads?.length && (await counts()).eligible === 2,
    "A/B failure did not replenish the ordinary quantity gap with D");

  await counts("age-next");
  await click("预览补充计划");
  await until(() => preview()?.textContent.includes("预计补充 1 条") && !button("执行补充").disabled,
    "C/D could not enter a new advance batch");
  check((await counts()).creates === 4, "new-batch preview made a write");
  const next = await execute(5);
  check(next.advanceBatch?.members?.length === 2 && next.advanceUploads?.length === 1 &&
    next.advanceBatch.members.every(member => member.remoteId !== "1" && member.remoteId !== "2"),
    "the new batch reused A/B or did not mark C/D together");
  await execute(5);
  check(fact("本批上限") === "1 条" && fact("已用名额") === "1 条" &&
    document.documentElement.scrollWidth <= innerWidth + 1, "the new batch lost its cap or overflowed");
  await originalFetch("/capture", {method:"POST", body:JSON.stringify({ok:true})});
}
run().catch(error => originalFetch("/capture", {method:"POST", body:JSON.stringify({ok:false, error:error.message})}));
