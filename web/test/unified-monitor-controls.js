// Test-only navigation helpers. All rendered controls are the production App.
const find = selector => document.querySelector(selector);
const button = (name, parent=document) => [...parent.querySelectorAll("button")].find(node =>
  node.textContent.trim() === name || node.getAttribute("aria-label") === name || node.title === name);
async function until(read, message) {
  for (let n=0;n<300;n++) { const value=read(); if(value) return value; await new Promise(resolve=>setTimeout(resolve,20)); }
  throw new Error(message);
}
function select(node, value) {
  Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype,"value").set.call(node,value);
  node.dispatchEvent(new Event("change",{bubbles:true}));
}
const monitorTargetInputs = '[role="radiogroup"][aria-label="目标服务"] input[type="radio"][name="pool-monitor-target"]';
export const monitorTargetChoice = target => find(monitorTargetInputs + '[value="'+target+'"]');
export const selectedMonitorTarget = () => find(monitorTargetInputs + ':checked');
export async function chooseMonitorTarget(target, message="monitor target unavailable") {
  const radio=await until(()=>{
    const node=monitorTargetChoice(target);
    return node?.matches(":enabled") && node;
  },message);
  if(!radio.checked) radio.click();
  await until(()=>selectedMonitorTarget()?.value===target,"monitor target did not update");
  return monitorTargetChoice(target);
}
export const credentialStock = () => find('.accounts-section[aria-label="账号管理"]:not([hidden])');
export const accountBulkActions = () => credentialStock()?.querySelector('[aria-label="账号批量操作"]');
// A scroll event still queued when a menu opens will legitimately dismiss
// it. A fixed timer in virtual time does not guarantee a rendered frame.
export async function waitForMenuLayout() {
  const frame = () => new Promise(resolve => requestAnimationFrame(resolve));
  await frame();
  await frame();
}
export async function focusMenuTrigger(trigger) {
  if (!trigger?.isConnected || trigger.disabled || !trigger.checkVisibility() || trigger.closest("[inert]")) {
    throw new Error("menu trigger is not interactive");
  }
  trigger.scrollIntoView({block: "center", inline: "nearest", behavior: "instant"});
  await waitForMenuLayout();
  const rect = trigger.getBoundingClientRect();
  if (rect.top < 0 || rect.bottom > innerHeight || rect.left < 0 || rect.right > innerWidth ||
      !trigger.contains(document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2))) {
    throw new Error("menu trigger is not reachable in the viewport");
  }
  trigger.focus({preventScroll: true});
  if (document.activeElement !== trigger) throw new Error("menu trigger did not receive focus");
}
export const importShell = () => find('[role="dialog"][aria-labelledby="batch-title"]');
export const visibleImportPane = () => {
  const pane=find(".inventory-import-panel:not([hidden])") || find(".inventory-import-dialog:not([hidden])");
  return pane?.checkVisibility() ? pane : null;
};
export async function openAccountBulkMenu() {
  const trigger=await until(()=>accountBulkActions()?.querySelector('[aria-label="打开其他批量操作菜单"]:enabled'),"shared bulk menu unavailable");
  if(trigger.getAttribute("aria-expanded")!=="true") {
    // Selecting a row can leave a scroll queued on narrow screens. Settle it
    // before clicking, since an outside scroll closes the production menu.
    await focusMenuTrigger(trigger);
    trigger.click();
  }
  return await until(()=>find('.floating-action-menu[aria-label="打开其他批量操作菜单"]'),"shared bulk menu did not open");
}
export async function closeAccountBulkMenu() {
  find('.floating-action-menu[aria-label="打开其他批量操作菜单"]')?.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape",bubbles:true}));
  await until(()=>!find('.floating-action-menu[aria-label="打开其他批量操作菜单"]'),"shared bulk menu did not close");
}
export async function openCredentialDetails(row) {
  (await until(()=>row?.querySelector(".row-logs-button:enabled"),"credential log/details action unavailable")).click();
  return await until(()=>find('[role="dialog"][aria-labelledby="inventory-item-title"]'),"credential details did not open");
}
export async function openDirectoryFilters() {
  if (!find(".filter-dialog")) {
    (await until(()=>{
      const trigger=credentialStock() && button("筛选账号",credentialStock());
      return trigger && !trigger.disabled && trigger;
    },"account filter entry unavailable")).click();
  }
  const dialog=await until(()=>find('.filter-dialog[role="dialog"]'),"account filter dialog missing");
  const disclosure=[...dialog.querySelectorAll("summary")].find(node=>node.textContent.trim()==="类型与库存筛选");
  if(disclosure && !disclosure.parentElement.open) disclosure.click();
  await until(()=>dialog.querySelector('select[aria-label="记录类型"]')?.checkVisibility(),"directory type filter is not visible");
  return dialog;
}
export async function closeDirectoryFilters() {
  const dialog=find(".filter-dialog");
  if(dialog) button("取消",dialog).click();
  await until(()=>!find(".filter-dialog"),"account filter dialog did not close");
}
export async function assertDirectoryType(expected) {
  const dialog=await openDirectoryFilters();
  if(dialog.querySelector('select[aria-label="记录类型"]').value!==expected) throw new Error("saved directory type differs: "+expected);
  await closeDirectoryFilters();
}
export async function applyDirectoryFilters(values) {
  const dialog=await openDirectoryFilters();
  const labels={type:"记录类型",q:"搜索账号与凭证",source:"凭证来源",state:"凭证库存状态",batchId:"凭证导入批次"};
  for(const [key,value] of Object.entries(values)) {
    const node=key==="emails" ? dialog.querySelector("#filter-input") : dialog.querySelector('[aria-label="'+labels[key]+'"]');
    if(!node || node.disabled || !node.checkVisibility()) throw new Error("directory filter unavailable: "+key);
    const prototype=node instanceof HTMLSelectElement ? HTMLSelectElement.prototype : node instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(prototype,"value").set.call(node,value);
    node.dispatchEvent(new Event(node instanceof HTMLSelectElement ? "change" : "input",{bubbles:true}));
    await new Promise(resolve=>setTimeout(resolve,0));
  }
  const apply=button("应用筛选",dialog);
  if(!apply || apply.disabled) throw new Error("directory filters cannot apply");
  apply.click();
  await until(()=>!find(".filter-dialog") && credentialStock()?.getAttribute("aria-busy")==="false","directory filters did not apply");
}
export async function openCredentialInventory() {
  if (!credentialStock()) {
    (await until(()=>find('.sidebar-nav .nav-link[title="账号管理"]'),"account directory navigation missing")).click();
  }
  // This compatibility helper navigates to the one account list. It must not
  // preselect a record type and hide an import or navigation regression.
  await until(()=>credentialStock()?.getAttribute("aria-busy")==="false" &&
    find(".accounts-table") && !find(".inventory-page"),"credential directory did not load");
  return credentialStock();
}
export async function importCredentialFiles(files) {
  const stock=await openCredentialInventory();
  (await until(()=>button("批量导入",stock),"batch import entry missing")).click();
  const accountImport=await until(importShell,"account import dialog missing");
  const format=await until(()=>accountImport.querySelector("select:enabled"),"import format selector missing");
  select(format,"credential-json");
  const input=await until(()=>visibleImportPane()?.querySelector('input[type="file"]'),"credential file control missing");
  const transfer=new DataTransfer();
  files.forEach(file=>transfer.items.add(file));
  input.files=transfer.files;
  input.dispatchEvent(new Event("change",{bubbles:true}));
  return stock;
}
export async function openInventoryPolicy(target="sub2api") {
  if (!find(".monitor-page")) {
    (await until(()=>button("号池监控"),"monitor navigation missing")).click();
  }
  const picker=await chooseMonitorTarget(target,"monitor target missing");
  const config=await until(()=>find("#pool-monitor-config-tab"),"monitor configuration tab missing");
  if(config.getAttribute("aria-selected")!=="true") config.click();
  await until(()=>selectedMonitorTarget()?.value===target &&
    (find('[aria-label="统一监控策略"][data-target="'+target+'"][data-fresh="true"]') ||
      find(".inventory-policy-card [role=alert]")),"selected credential policy did not load");
  return picker;
}
export async function openInventoryRecords(target="sub2api") {
  if(!find(".monitor-page")) {
    (await until(()=>button("查看巡检记录") || button("号池监控"),"unified history navigation missing")).click();
  }
  await chooseMonitorTarget(target,"history target selector missing");
  await until(()=>selectedMonitorTarget()?.value===target,"history target did not update");
  const records=await until(()=>find("#pool-monitor-records-tab"),"unified records tab missing");
  records.click();
  await until(()=>find('[aria-label="按操作编号查找"]'),"full inventory records missing");
}
