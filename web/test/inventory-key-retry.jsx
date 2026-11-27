// Isolated narrow-screen scenario with the production app, private local
// material store and a loopback Sub2API endpoint that rejects the first key.
import "../src/main.jsx";

const find = selector => document.querySelector(selector);
const dialog = () => find('.inventory-dialog');
const row = name => [...document.querySelectorAll(".stock-table tbody tr")].find(tr => tr.textContent.includes(name+"@example.test"));
const button = (name, parent) => [...parent.querySelectorAll("button")].find(el => el.textContent.trim() === name);
const wait = async (predicate, description) => {
  for (let i = 0; i < 250; i++) {
    const value = predicate();
    if (value) return value;
    await new Promise(resolve => setTimeout(resolve,20));
  }
  throw new Error(description);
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
async function upload(name, result) {
  await click("上传", await wait(() => row(name), "missing inventory "+name));
  const sheet = await wait(() => find(".inventory-upload-dialog"),"missing upload confirmation");
  edit(sheet.querySelector("select"),"sub2api");
  await click("上传 1 条凭证",sheet);
  await wait(() => sheet.querySelector('[aria-label="逐条上传结果"]')?.textContent.includes(result),"missing individual receipt: "+result);
  await click("关闭",sheet);
}

async function run() {
  const rejected = "Sub2API 管理密钥无效或已失效";
  await wait(() => row("key-remove")?.textContent.includes("待加入自动补充库存"), "old quarantined credential did not recover its pending state");
  await upload("key-remove",rejected);
  await click("删除",row("key-remove"));
  await click("删除 1 条本地凭证",dialog());
  await wait(() => !dialog() && !row("key-remove"),"local removal after 401 did not close and remove the credential");

  await click("详情",row("key-retry"));
  await click("恢复本地记录",dialog());
  await wait(() => dialog()?.textContent.includes("本地恢复操作已读回，当前状态为「已保存，待加入自动补充库存」。"),"interrupted claim did not restore the original queue choice");
  await click("关闭",dialog());
  await upload("key-retry",rejected);
  await wait(() => row("key-retry")?.textContent.includes("待加入自动补充库存"),"wrong key activated or quarantined the credential");
  await click("详情",row("key-retry"));
  await click("下载原始导入材料",dialog());
  await wait(() => dialog()?.textContent.includes("已交给浏览器下载"),"original download after 401 unavailable");
  await click("关闭",dialog());

  await click("策略设置",find(".inventory-page"));
  const select = await wait(() => [...document.querySelectorAll(".inventory-page label")].find(label => label.textContent.startsWith("管理目标"))?.querySelector("select"),"target selector unavailable");
  edit(select,"sub2api");
  await click("服务配置",find(".inventory-page"));
  const editor = await wait(() => find(".sub2api-settings-dialog"),"service configuration did not open");
  const key = await wait(() => {
    const input = editor.querySelector('input[type="password"]');
    return input?.value.startsWith("adm_sc_") && input;
  },"saved connection unavailable");
  edit(key,"adm_sc_"+"2".repeat(24)+"_"+"b".repeat(64));
  await click("保存配置",editor);
  await wait(() => editor.textContent.includes("配置已保存。") && find(".configuration-state")?.textContent.includes("无待保存更改"),"corrected service key did not save");
  await click("凭证管理",find(".sidebar-nav"));
  await wait(() => find(".inventory-page"), "inventory did not reopen");
  await click("库存");
  await upload("key-retry","远端已接受");
  await wait(() => row("key-retry")?.textContent.includes("远端已接受"),"successful retry missing from stock");
  if (document.documentElement.scrollWidth > innerWidth + 1) throw new Error("stock overflowed the narrow screen");
}

run().then(() => fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})}),
  error => fetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message.slice(0,120)})}));
