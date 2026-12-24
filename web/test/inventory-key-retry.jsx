// Isolated narrow-screen scenario with the production app, private local
// material store and a loopback Sub2API endpoint that rejects the first key.
import "../src/main.jsx";
import {accountBulkActions, openCredentialDetails, openCredentialInventory, credentialStock, openInventoryPolicy} from "./unified-monitor-controls.js";

const find = selector => document.querySelector(selector);
const dialog = () => find('.inventory-dialog[role="dialog"]');
const row = name => [...(credentialStock()?.querySelectorAll(".credential-row") || [])].find(tr => tr.textContent.includes(name+"@example.test"));
const button = (name, parent) => [...(parent?.querySelectorAll("button") || [])].find(el => el.textContent.trim() === name || el.getAttribute("aria-label") === name || el.title === name);
const wait = async (predicate, description) => {
  for (let i = 0; i < 250; i++) {
    const value = predicate();
    if (value) return value;
    await new Promise(resolve => setTimeout(resolve,20));
  }
  const context=description.startsWith("local removal") ? " ["+(dialog()?.textContent.replace(/\s+/g," ").slice(-180) || (row("key-remove") ? "credential row remains" : "no dialog or credential row"))+"]" : "";
  throw new Error(description+context);
};
async function click(name, parent) {
  const el = await wait(() => {
    const btn = button(name, parent || document);
    return btn && !btn.disabled && btn;
  }, "unavailable action " + name);
  el.focus(); el.click();
}
function edit(input, value) {
  const select = input instanceof HTMLSelectElement;
  Object.getOwnPropertyDescriptor(select ? HTMLSelectElement.prototype : HTMLInputElement.prototype,"value").set.call(input,value);
  input.dispatchEvent(new Event(select ? "change" : "input",{bubbles:true}));
}
async function page(number) {
  const current = () => Number(credentialStock()?.querySelector("nav.pagination strong")?.textContent || 1);
  await wait(() => credentialStock()?.getAttribute("aria-busy")==="false","directory page not current");
  if(current()!==number) await click(current()<number ? "下一页" : "上一页",credentialStock());
  await wait(() => current()===number && credentialStock()?.getAttribute("aria-busy")==="false","directory page did not change");
}
async function upload(name, result, batch = false) {
  if (batch) await click("上传",accountBulkActions());
  else await click("上传", await wait(() => row(name), "missing inventory "+name));
  const sheet = await wait(() => find(".inventory-upload-dialog"),"missing upload confirmation");
  if (batch) {
    const selected = [...sheet.querySelectorAll(".inventory-upload-selection bdi")].map(node => node.textContent);
    if (selected.join(",") !== "key-retry@example.test,key-next@example.test") throw new Error("cross-page upload selection or its order changed");
  }
  edit(sheet.querySelector("select"),"sub2api");
  await click(batch ? "上传 2 条凭证" : "上传 1 条凭证",sheet);
  await wait(() => sheet.querySelector('[aria-label="逐条上传结果"]')?.textContent.includes(result),"missing individual receipt: "+result);
  await click("关闭",sheet);
}

async function run() {
  const rejected = "Sub2API 管理密钥无效或已失效";
  await openCredentialInventory();
  if(document.querySelectorAll(".accounts-table").length!==1 || find(".stock-table")) throw new Error("credential retry used a duplicate inventory table");
  await wait(() => row("key-remove")?.textContent.includes("待加入自动补充库存"), "old quarantined credential did not recover its pending state");
  await upload("key-remove",rejected);
  await click("删除",row("key-remove"));
  await click("删除 1 条本地凭证",dialog());
  await wait(() => !dialog() && !row("key-remove"),"local removal after 401 did not close and remove the credential");

  await page(2);
  await openCredentialDetails(await wait(() => row("key-retry"), "missing second-page credential"));
  await click("恢复本地记录",dialog());
  await wait(() => dialog()?.textContent.includes("本地恢复回执显示「已保存，待加入自动补充库存」。"),"interrupted claim did not restore the original queue choice");
  await click("关闭",dialog());
  for (const name of ["key-retry", "key-next"]) {
    if (name === "key-next") await page(1);
    (await wait(() => row(name)?.querySelector("input:enabled"), "selection unavailable: "+name)).click();
    await wait(() => row(name)?.querySelector("input:checked"), "selection not applied: "+name);
  }
  await upload("key-retry",rejected,true);
  await wait(() => find(".selection-count")?.textContent.includes("已选 2 条"),"cross-page rejection did not retain the whole batch");
  await wait(() => row("key-next")?.querySelector("input:checked"),"definite rejection lost the unattempted selection");
  await page(2);
  await wait(() => row("key-retry")?.textContent.includes("待加入自动补充库存"),"wrong key activated or quarantined the credential");
  await wait(() => row("key-retry")?.querySelector("input:checked"),"definite rejection lost the selected credential");
  await openCredentialDetails(row("key-retry"));
  await click("下载原始导入材料",dialog());
  await wait(() => dialog()?.textContent.includes("已交给浏览器下载"),"original download after 401 unavailable");
  await click("关闭",dialog());

  await openInventoryPolicy("sub2api");
  await click("服务配置",find(".monitor-page"));
  const leave = await wait(() => find(".sub2api-settings-dialog") || button("放弃更改并离开", document), "service navigation did not settle");
  if (leave instanceof HTMLButtonElement) leave.click();
  const editor = await wait(() => find(".sub2api-settings-dialog"),"service configuration did not open");
  const key = await wait(() => {
    const input = editor.querySelector('input[type="password"]');
    return input?.value.startsWith("adm_sc_") && input;
  },"saved connection unavailable");
  edit(key,"adm_sc_"+"2".repeat(24)+"_"+"b".repeat(64));
  await click("保存配置",editor);
  await wait(() => editor.textContent.includes("配置已保存。") && find(".configuration-state")?.textContent.includes("无待保存更改"),"corrected service key did not save");
  await openCredentialInventory();
  await wait(() => find(".selection-count")?.textContent.includes("已选 2 条"),"correcting target settings lost the off-page selection");
  await page(1);
  await wait(() => row("key-next")?.querySelector("input:checked"),"correcting target settings lost the unattempted selection");
  await upload("key-retry","远端已接受",true);
  await page(2);
  await wait(() => row("key-retry")?.textContent.includes("已保存，远端状态待核实"),"successful retry missing from stock");
  if (document.documentElement.scrollWidth > innerWidth + 1) throw new Error("stock overflowed the narrow screen");
}

run().then(() => fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})}),
  error => fetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message.slice(0,400)})}));
