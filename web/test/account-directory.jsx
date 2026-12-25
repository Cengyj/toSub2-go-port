// Production App and native Go APIs. The only test control changes one local
// fixture file so the normal directory handler must report and recover a 503.
import React from "react";
import { createRoot } from "react-dom/client";
import { App } from "../src/app.jsx";
import { ConfirmationProvider } from "../src/components/ui.jsx";
import { openCredentialInventory, credentialStock, openDirectoryFilters, closeDirectoryFilters, applyDirectoryFilters, assertDirectoryType, accountBulkActions, openAccountBulkMenu, closeAccountBulkMenu, openCredentialDetails, waitForMenuLayout } from "./unified-monitor-controls.js";

const native=window.fetch.bind(window);
const one=selector=>document.querySelector(selector);
const all=selector=>[...document.querySelectorAll(selector)];
const button=(name,parent=document)=>[...parent.querySelectorAll("button")].find(node=>node.textContent.trim()===name || node.getAttribute("aria-label")===name || node.title===name);
const rows=()=>all(".accounts-table tbody tr[data-entry-type]");
const ready=()=>credentialStock()?.getAttribute("aria-busy")==="false" && !one(".accounts-table-frame")?.inert;
const selected=()=>Number(one(".selection-count strong")?.textContent || 0);
let phase="initial", step="mount", token="", reads=0;
const pause=ms=>new Promise(resolve=>setTimeout(resolve,ms));
const check=(value,message)=>{if(!value)throw new Error(message);};
window.fetch=async(path,options={})=>{
  const url=new URL(path,location.href), headers=new Headers(options.headers);
  if(url.origin!==location.origin)throw new Error("external request from directory fixture");
  headers.set("X-Directory-Test-Phase",phase);
  const response=await native(path,{...options,headers});
  if(url.pathname==="/api/bootstrap" && response.ok)token=(await response.clone().json()).token;
  if(url.pathname==="/api/account-directory")reads++;
  return response;
};
async function until(test,label) {
  step=label;
  parent.document.documentElement.dataset.inventoryCheck=label;
  for(let n=0;n<300;n++){const value=test();if(value)return value;await pause(20);}
  throw new Error(label);
}
function press(node,focusOptions) {
  check(node&&!node.disabled&&!node.closest("[inert]"),"unavailable control during "+step);
  node.focus(focusOptions);node.click();
}
async function credentialSelectionMenu(trigger) {
  let opened=false;
  const changes=new MutationObserver(records=>{
    opened ||= trigger.getAttribute("aria-expanded")==="true" || records.some(record=>record.oldValue==="true");
  });
  changes.observe(trigger,{attributes:true,attributeFilter:["aria-expanded"],attributeOldValue:true});
  try {
    const menu=await openAccountBulkMenu();
    await waitForMenuLayout();
    check(menu.isConnected&&trigger.getAttribute("aria-expanded")==="true","shared bulk menu closed before interaction");
    return menu;
  } catch(error) {
    throw new Error(error.message+"; opened="+opened+" connected="+trigger.isConnected+" focus="+document.activeElement?.tagName);
  } finally {
    changes.disconnect();
  }
}
function edit(node,value) {
  check(node&&!node.disabled,"unavailable field during "+step);
  const prototype=node instanceof HTMLSelectElement?HTMLSelectElement.prototype:node instanceof HTMLTextAreaElement?HTMLTextAreaElement.prototype:HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(prototype,"value").set.call(node,value);
  node.dispatchEvent(new Event(node instanceof HTMLSelectElement?"change":"input",{bubbles:true}));
}
function layout() {
  check(document.documentElement.scrollWidth<=innerWidth+1,"directory overflow at "+innerWidth);
  check(all(".accounts-table").length===1&&!one(".stock-table")&&!one(".stock-view"),"directory rendered a second inventory table");
  check(!one('.nav-link[title="凭证管理"]')&&!one(".inventory-page"),"independent inventory page remains");
  check(!one(".directory-filter")&&!credentialStock()?.querySelector('select[aria-label="记录类型"]'),"directory filters changed the established main layout");
  check(button("批量导入",credentialStock())&&button("筛选账号",credentialStock()),"established import or filter entry changed");
  check(all('[aria-label="账号批量操作"]').length===1&&!one('[aria-label="纯凭证批量操作"]')&&!one(".quality-toolbar"),"directory split its shared toolbar or restored the extra probe row");
}
async function type(value,count) {
  await applyDirectoryFilters({type:value});
  await until(()=>ready()&&(count===undefined||rows().length===count),"type "+value);
}
async function search(value,count) {
  await applyDirectoryFilters({q:value});
  await until(()=>ready()&&rows().length===count,"search "+value);
}
async function page(number,count) {
  const current=Number(one(".pagination strong")?.textContent);
  press(one('.pagination button[title="'+(number>current?"下一页":"上一页")+'"]'));
  await until(()=>ready()&&Number(one(".pagination strong")?.textContent)===number&&rows().length===count,"page "+number);
}
async function fixtureState(state) {
  const response=await native("/api/test-fixture/directory-storage",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({state})});
  check(response.ok,"storage fixture failed");
}
async function verifyRead() {
  const dialog=await openDirectoryFilters();
  const before=reads;
  press(button("读取状态",dialog));
  await until(()=>reads>before,"directory verification request missing");
  await closeDirectoryFilters();
}
async function run() {
  localStorage.setItem("tosub2.console.theme",new URL(location.href).searchParams.get("theme"));
  history.replaceState(null,"","#accounts");
  let root=createRoot(one("#root"));
  const mount=()=>root.render(<ConfirmationProvider><App/></ConfirmationProvider>);
  mount();
  const fixture=await native("/fixture/counts").then(response=>response.json());
  await until(()=>ready()&&rows().length===20,"account directory did not load");
  await assertDirectoryType("all");
  check(location.hash==="#accounts"&&new Set(rows().map(row=>row.dataset.entryType)).size===2,"account directory did not show both entry types");
  layout();

  // The familiar filter dialog owns all new draft fields. Editing or cancelling
  // them must leave the published page, selected evidence and reads unchanged.
  press(rows()[0].querySelector('input[type="checkbox"]'));
  await until(()=>selected()===1,"selection before filter draft");
  const savedKeys=rows().map(row=>row.dataset.entryKey).join("|");
  const draft=await openDirectoryFilters(), draftReads=reads;
  edit(draft.querySelector('select[aria-label="记录类型"]'),"credentials");
  edit(draft.querySelector('input[aria-label="搜索账号与凭证"]'),"unapplied-directory-draft");
  edit(draft.querySelector("#filter-input"),"unapplied@example.invalid");
  await pause(0);
  check(reads===draftReads&&rows().map(row=>row.dataset.entryKey).join("|")===savedKeys&&selected()===1,"editing filter draft queried or replaced the active directory");
  await closeDirectoryFilters();
  check(rows().map(row=>row.dataset.entryKey).join("|")===savedKeys&&selected()===1,"cancelled filter draft changed rows or selected evidence");
  const restored=await openDirectoryFilters();
  check(restored.querySelector('select[aria-label="记录类型"]').value==="all"&&!restored.querySelector('input[aria-label="搜索账号与凭证"]').value&&!restored.querySelector("#filter-input").value,"cancelled filter draft became the next saved filter");
  await closeDirectoryFilters();

  // Both independent sources fill one globally ordered page.
  press(button("清除选择",credentialStock()));
  await until(()=>selected()===0,"clear selection after cancelled filter");
  check(new Set(rows().map(row=>row.dataset.entryType)).size===2,"directory concatenated source first pages");
  const firstKeys=rows().map(row=>row.dataset.entryKey||"credential:"+row.dataset.credentialId);
  check(new Set(firstKeys).size===20,"duplicate mixed row key");
  press(one('input[aria-label="选择当前页全部记录"]'));
  await until(()=>selected()===20,"first page selection");
  await page(2,20);
  check(rows().every(row=>!firstKeys.includes(row.dataset.entryKey||"credential:"+row.dataset.credentialId)),"mixed pagination repeated first-page rows");
  const second=rows()[0].querySelector('input[type="checkbox"]');
  press(second);
  await until(()=>selected()===21,"cross-page selection");
  check(one(".selection-count").textContent.includes("账号")&&one(".selection-count").textContent.includes("纯凭证"),"selection hid its type boundary");
  await page(1,20);
  check(rows().every(row=>row.querySelector('input[type="checkbox"]').checked),"returning to first page lost selections");
  press(button("清除选择",credentialStock()));
  await until(()=>selected()===0,"clear mixed selection");

  // One email may identify an account and two different grants. A shared raw
  // ID still has two different checkbox and React identities.
  await search(fixture.sharedEmail,3);
  const account=rows().find(row=>row.dataset.entryType==="account");
  const credentials=rows().filter(row=>row.dataset.entryType==="credential");
  check(account&&credentials.length===2&&new Set(credentials.map(row=>row.dataset.credentialId)).size===2,"same-email identities were merged");
  check(account.dataset.entryKey==="account:"+fixture.sharedRawId&&credentials.some(row=>row.dataset.credentialId===fixture.sharedRawId),"raw ID collision fixture not represented");
  // Moving focus to the row must not queue a scroll behind the toolbar click.
  const choice=credentials[0].querySelector('input[type="checkbox"]');
  press(choice,{preventScroll:true});
  const trigger=await until(()=>{
    const tools=accountBulkActions(), node=tools?.querySelector('[aria-label="打开其他批量操作菜单"]:enabled');
    return ready()&&choice.isConnected&&choice.checked&&selected()===1&&node?.checkVisibility()&&!node.closest("[inert]")&&
      tools.querySelector('[aria-label="刷新所选账号用量"][aria-busy="false"]')&&node;
  },"credential-only selection");
  check(!account.querySelector('input[type="checkbox"]').checked,"credential raw ID selected an account");
  const accountActions=accountBulkActions();
  check(accountActions&&button("重登授权",accountActions)?.disabled&&button("重置 2FA",accountActions)?.disabled&&button("删除",accountActions)&&button("上传",accountActions),
    "credential selection changed the shared toolbar or enabled an account-only command");
  const more=await credentialSelectionMenu(trigger);
  for(const name of ["批量下载","导出原始信息","批量重新授权","批量设置 2FA","批量添加密码"]){
    const action=button(name,more);
    if(action)check(action.disabled,"credential enabled "+name);
  }
  for(const name of ["全部账号探针","所选账号探针","探针设置"])check(button(name,more),"shared more menu lost "+name);
  await closeAccountBulkMenu();
  for(const row of credentials){
    check([...row.querySelectorAll(".row-primary-actions button")].map(node=>node.textContent.trim()).join(",")==="重登授权,重置 2FA,删除"&&
      [...row.querySelectorAll(".row-utility-actions button")].map(node=>node.textContent.trim()).join(",")==="上传,日志,更多","credential row uses a different action layout");
    for(const selector of [".row-primary-actions .relogin",".row-totp-button"]){const action=row.querySelector(selector);check(action?.disabled,"credential account-only row action is absent or active");action.click();}
    check(row.querySelector(".operation-type-cell")?.textContent.trim()==="—","credential invented an account operation type");
    check(row.querySelector(".usage-cell button")&&row.querySelector(".quality-cell button"),"credential observation details are unavailable");
    check(!row.querySelector(".usage-cell progress")&&!row.querySelector(".quality-cell [data-probe-id]"),"unqueried credential fabricated measured usage or probe history");
  }
  press(account.querySelector('input[type="checkbox"]'));
  await until(()=>selected()===2&&one('[aria-label="账号批量操作"]')&&!button("重登授权",one('[aria-label="账号批量操作"]')).disabled,"mixed selection preserves eligible account actions");
  press(button("重登授权",accountBulkActions()));
  const scope=await until(()=>one('[aria-labelledby="batch-scope-title"]'),"mixed account action skipped its scope confirmation");
  check(scope.textContent.includes("1 条账号")&&scope.textContent.includes("1 条纯凭证")&&scope.textContent.includes("保持勾选"),"mixed action did not explain the untouched credential scope");
  press(button("取消",scope));
  await until(()=>!one('[aria-labelledby="batch-scope-title"]')&&selected()===2,"scope cancellation changed selection");
  press(button("删除",accountBulkActions()));
  const deletionScope=await until(()=>one('[aria-labelledby="batch-scope-title"]'),"mixed delete scope missing");
  press(button("删除本地凭证（1 条）",deletionScope));
  const deletion=await until(()=>one(".inventory-removal-dialog"),"credential delete choice opened the wrong domain");
  check(deletion.querySelectorAll(".inventory-removal-items li").length===1,"credential delete inherited an account selection");
  press(button("取消",deletion));
  await until(()=>!one(".inventory-removal-dialog")&&selected()===2,"cancelled credential delete lost the account selection");
  press(button("清除选择",credentialStock()));

  // Exact email filtering remains a read-only POST and includes both types.
  await search("",20);
  press(button("筛选账号",credentialStock()));
  await until(()=>one("#filter-input"),"exact-email filter dialog");
  edit(one("#filter-input"),fixture.sharedEmail.toUpperCase());
  await pause(0);
  press(button("应用筛选",one(".filter-dialog")));
  await until(()=>ready()&&rows().length===3,"exact email read across types");
  check(rows().filter(row=>row.dataset.entryType==="credential").length===2,"exact email query dropped credential identities");
  press(button("清除筛选",credentialStock()));
  await until(()=>ready()&&rows().length===20,"clear exact-email filter");

  // A real unreadable inventory file must not create a partial successful
  // mixed page. Keep last rows and selected evidence, but make them inert.
  const pick=rows().find(row=>row.dataset.entryType==="credential");
  press(pick.querySelector('input[type="checkbox"]'));
  await until(()=>selected()===1,"selection before failed source");
  const beforeKeys=rows().map(row=>row.dataset.entryKey||"credential:"+row.dataset.credentialId).join("|");
  await fixtureState("unreadable");
  await verifyRead();
  await until(()=>one(".accounts-table-frame")?.getAttribute("aria-busy")==="true"&&credentialStock()?.textContent.includes("凭证目录暂不可读"),"source failure did not revoke the directory evidence");
  check(rows().map(row=>row.dataset.entryKey||"credential:"+row.dataset.credentialId).join("|")===beforeKeys&&selected()===1,"source failure replaced rows or discarded selected evidence");
  const stale=rows().find(row=>row.dataset.credentialId===pick.dataset.credentialId);
  check(!one(".accounts-table-frame").inert&&!stale.closest("[inert]")&&stale.querySelector('input[type="checkbox"]').disabled&&
    stale.querySelector(".row-upload-button").disabled&&stale.querySelector(".row-delete-button").disabled&&!stale.querySelector(".row-logs-button").disabled,"unverified credential state blocked details or allowed writes");
  const readonly=await openCredentialDetails(stale);
  const originalDownload=await until(()=>{const control=button("下载原始导入材料",readonly);return control&&!control.disabled&&control;},"unverified directory blocked independent detail download");
  press(originalDownload);
  await until(()=>readonly.textContent.includes("已交给浏览器下载"),"credential read-only download did not complete");
  press(button("关闭",readonly)||button("关闭窗口",readonly));
  await until(()=>!one('[aria-labelledby="inventory-item-title"]'),"read-only detail did not close");
  check(selected()===1,"read-only detail cleared selected evidence");
  await type("accounts",20);
  check(rows().every(row=>row.dataset.entryType==="account"),"account-only fallback still depended on unreadable credentials");
  await fixtureState("restored");
  await type("credentials",20);
  await until(()=>!one(".global-notice.error"),"source repair did not recover");

  phase="credentials";
  // Credential subjects may read their observation caches. They must never
  // fall back to raw account identities or start work while browsing details.
  const detailID=rows()[0].dataset.credentialId;
  press(rows()[0].querySelector("[data-stock-details]"));
  await until(()=>one(".inventory-dialog")?.textContent.includes("凭证详情"),"credential detail missing");
  check(button("下载原始导入材料",one(".inventory-dialog"))&&button("下载本地当前授权",one(".inventory-dialog")),"credential downloads removed from original detail");
  layout();
  press(button("关闭",one(".inventory-dialog"))||button("关闭窗口",one(".inventory-dialog")));
  await until(()=>!one(".inventory-dialog"),"credential detail did not close");
  check(rows().some(row=>row.dataset.credentialId===detailID),"detail read changed inventory membership");
  await pause(100);

  phase="navigation";
  root.unmount();
  root=createRoot(one("#root"));
  mount();
  await until(()=>ready()&&rows().length===20,"normalized route reload lost credential filter");
  await assertDirectoryType("all");
  layout();
  phase="navigation";
  press(one('.nav-link[title="号池监控"]'));
  await until(()=>one(".monitor-page"),"monitor navigation missing");
  await openCredentialInventory();
  await assertDirectoryType("all");
  check(new Set(rows().map(row=>row.dataset.entryType)).size===2,"monitor return opened a second inventory view");
  layout();
  const final=await native("/fixture/counts").then(response=>response.json());
  check(final.writes===0&&final.legacyLists===0&&final.credentialAccountRequests===0,"directory navigation crossed the domain request boundary");
  root.unmount();
}
run().then(()=>native("/capture",{method:"POST",body:JSON.stringify({ok:true})}),error=>native("/capture",{method:"POST",body:JSON.stringify({ok:false,error:step+": "+error.message})}));
