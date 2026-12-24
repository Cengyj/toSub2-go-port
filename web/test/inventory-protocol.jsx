// Entire inventory workflow uses native fetch, FormData, HTML controls, the
// production Go API, local test storage and HTTP CPA and scoped Sub2API fixtures.
import "../src/main.jsx";
import { accountBulkActions, assertDirectoryType, chooseMonitorTarget, closeAccountBulkMenu, closeDirectoryFilters, credentialStock, importShell,
  openAccountBulkMenu, openCredentialDetails, openCredentialInventory, openDirectoryFilters, openInventoryRecords, selectedMonitorTarget, visibleImportPane } from "./unified-monitor-controls.js";

const pause = () => new Promise(resolve=>setTimeout(resolve,20));
const find = selector => document.querySelector(selector);
const button = (label, parent=document) => [...(parent?.querySelectorAll("button") || [])].find(node=>node.textContent.trim()===label || node.getAttribute("aria-label")===label || node.title===label);
const counts = () => fetch("/fixture/counts",{cache:"no-store"}).then(r=>r.json());
const section = () => find(".monitor-page") || credentialStock();
const itemDialog = () => find('[role="dialog"][aria-labelledby="inventory-item-title"]');
let viewedPolicyTarget = "sub2api";
function check(value, message) { if (!value) throw new Error(message); }
async function until(predicate, message) {
  for (let n=0;n<250;n++) { const value=predicate(); if(value) return value; await pause(); }
  throw new Error(message);
}
async function click(label, parent=document) {
  const node=await until(()=>{const element=button(label,parent);return element&&!element.matches(":disabled")&&element;},"missing control "+label);
  node.focus();node.click();
  if (["服务配置","账号管理","号池监控"].includes(label)) {
    await pause();
    // Browsing another target is a draft. This scenario deliberately leaves it
    // to edit the connection, then restores its viewed target on return.
    const discard = button("放弃更改并离开");
    if (discard) { discard.click(); await pause(); }
  }
}
function change(node, value) {
  const select=node instanceof HTMLSelectElement;
  Object.getOwnPropertyDescriptor(select?HTMLSelectElement.prototype:HTMLInputElement.prototype,"value").set.call(node,value);
  node.dispatchEvent(new Event(select?"change":"input",{bubbles:true}));
}
async function openPolicies() {
  if (!find(".monitor-page")) await click("号池监控",find(".sidebar-nav"));
  await chooseMonitorTarget(viewedPolicyTarget,"monitor target selector unavailable");
  const tab = await until(()=>find("#pool-monitor-config-tab"),"unified policy tab unavailable");
  tab.click();
  await until(()=>section()?.querySelector('[aria-label="统一监控策略"][data-target="'+viewedPolicyTarget+'"][data-fresh="true"]'),"unified inventory policy did not open");
}
async function editPolicy() {
  // A final preview is rendered before its local status reread completes.
  // Wait for the same editable controls a user can operate; an input's own
  // .disabled property does not include its disabled parent fieldset.
  await until(()=>{
    const editor=section()?.querySelector('[aria-label="统一监控策略"][data-target="'+viewedPolicyTarget+'"][data-fresh="true"]');
    const control=editor?.querySelector('input[name="targetCount"]:enabled');
    return control?.getClientRects().length && control;
  },"policy editor did not become editable");
}
async function openInventory() {
  if (!credentialStock()) await click("账号管理",find(".sidebar-nav"));
  await openCredentialInventory();
  check(!find(".stock-table") && document.querySelectorAll(".accounts-table").length===1,"credential inventory mounted a second table");
}
async function test() {
  await openCredentialInventory();
  await assertDirectoryType("all");
  await until(()=>section()?.querySelector(".empty-state")?.textContent.includes("暂无账号或凭证"),"empty credential directory not loaded");
  const select = name => name === "管理目标" ? selectedMonitorTarget() : [...section().querySelectorAll("label")].find(label => label.textContent.startsWith(name))?.querySelector("select");
  const policySummary = () => section().querySelector(".inventory-policy-card");
  async function browsePolicyTarget(target) {
    viewedPolicyTarget=target;
    await chooseMonitorTarget(target,"target selector unavailable");
    await until(() => select("管理目标")?.value === target && section().querySelector('[aria-label="统一监控策略"]')?.dataset.target===target && section().querySelector('[aria-label="统一监控策略"]')?.dataset.fresh==="true",
      (target==="cpa"?"CPA":"Sub2API") + " policy did not open after switching targets");
  }
  async function readCurrentRun(action, ...expectedText) {
    const target=select("管理目标").value;
    await click("查看本次记录",section());
    const detail=await until(()=>section().querySelector(".rf-body"),"operation did not open its history detail");
    const id=detail.dataset.operationId;
    check(id && section().querySelectorAll(".rf-item").length===1 && detail.closest(".rf-item").dataset.action===action &&
      section().querySelector(".rf-active-filter code")?.textContent===id && expectedText.every(text=>detail.textContent.includes(text)),
      "history detail does not match the operation and its saved result");
    await openPolicies();
    await until(()=>select("管理目标")?.value===target && policySummary(),"return to policy lost the active target");
    return id;
  }
  check(!find('[role="radiogroup"][aria-label="目标服务"]') && !select("管理目标") && !select("统计数据来源"),"shared stock exposed policy-specific settings");
  check(!section().querySelector('[role="tablist"]') && !section().querySelector(".rf-page") &&
    !find('.nav-link[title="凭证管理"]') && button("批量导入",section()) && !find(".stock-table"),
    "credential directory retained a duplicate inventory, policy or history page");
  const part=n=>({type:"oauth",platform:"openai",concurrency:1,priority:0,rate_multiplier:0,auto_pause_on_expired:false,credentials:{
    access_token:"synthetic-browser-access-"+n,refresh_token:"synthetic-browser-refresh-"+n,
    client_id:"app_EMoamEEZ73f0CkXaXp7hrann",email:"browser-"+n+"@example.invalid",chatgpt_user_id:"user-"+n,
    chatgpt_account_id:"shared-workspace",expires_at:"2099-01-01T00:00:00Z"},extra:{openai_long_context_billing_enabled:false}});
  const transfer=new DataTransfer();
  transfer.items.add(new File([JSON.stringify({exported_at:"2026-11-25T02:22:00Z",proxies:[],accounts:[part(1),part(2)]})],"synth.json",{type:"application/json"}));
  const drop = new DragEvent("drop",{bubbles:true,cancelable:true,dataTransfer:transfer});
  credentialStock().dispatchEvent(drop);
  check(drop.defaultPrevented,"file drop would open a local document");
  const firstImportPane=await until(()=>importShell()?.querySelector('select[aria-label="导入格式"]')?.value==="credential-json" &&
    visibleImportPane(),"file drop did not open the credential format in the shared import dialog");
  check(importShell().contains(firstImportPane) && !firstImportPane.hasAttribute("role"),"credential import mounted a second dialog");
  await until(()=>firstImportPane.querySelector('[aria-label="待导入文件"] li')?.textContent.includes("synth.json") &&
    firstImportPane.querySelector('[aria-label="待导入文件"] li')?.textContent.includes("2 个账号") &&
    firstImportPane.querySelector(".inventory-import-queue-heading")?.textContent.includes("2 个账号"),"dropped file and total did not preview its two accounts");
  const staged = await counts();
  check(staged.imports === 0 && staged.targetRequests === 0, "preview submitted credentials or contacted a target");
  check(!firstImportPane.textContent.includes("synthetic-browser-"), "preview exposed credential material");
  await click("导入 2 个账号",firstImportPane);
  await until(()=>!importShell() && !visibleImportPane() && section()?.querySelectorAll(".credential-row").length===2,
    "successful import did not close and show both credentials");
  await assertDirectoryType("all");
  check(section().textContent.includes("新增 2 条") && !section().textContent.includes("最近导入批次") &&
    !/[a-f\d]{8}-(?:[a-f\d]{4}-){3}[a-f\d]{12}/i.test(section().textContent),
    "stock did not summarize the saved imports without their batch ID");
  const noNetwork=await counts();check(noNetwork.imports===1 && noNetwork.targetRequests===0,"explicit save did not perform one local import");
  await openCredentialDetails(section().querySelector(".credential-row"));
  await click("下载原始导入材料",itemDialog());
  await until(()=>itemDialog()?.textContent.includes("已交给浏览器下载"),"source export not delivered to browser");
  await click("关闭",itemDialog());
  check([...section().querySelectorAll(".credential-row .credential-state")].every(node => node.textContent.includes("可领取")), "new imports are not available");
  await openPolicies();
  await until(()=>select("管理目标")?.value==="sub2api","default policy target missing");
  await browsePolicyTarget("sub2api");
  const inlinePreview = () => policySummary()?.querySelector('#policy-preview-feedback [role="status"][aria-label="本次补充预览"]');
  await until(()=>select("统计数据来源")?.value==="all" &&
    find('.policy-target-url')?.textContent.includes("127.0.0.1"),"Sub2API policy or source did not load");
  const observationFact = label => [...section().querySelectorAll('[aria-label="远端观察"] dt')]
    .find(node => node.textContent === label)?.nextElementSibling?.textContent;
  const visibleOAuthIDs = () => [...section().querySelectorAll(".inventory-observed-list .inventory-record > summary")]
    .filter(node => node.getClientRects().length).map(node => node.firstElementChild.textContent).sort();
  const savedPools = () => section().querySelector('[aria-label="服务配置号池"]')?.textContent;
  check(savedPools()?.includes("未分组") && !section().querySelector('[aria-label="服务配置号池"] input'), "saved empty group selection was not shown as read-only ungrouped scope");
  await click("刷新远端观察");
  await until(()=>observationFact("可见 OAuth 账号")==="1 条","empty saved group selection should count only the ungrouped OAuth record");
  check(visibleOAuthIDs().join(",")==="账号 #41", "grouped OAuth or API Key counted in ungrouped scope");
  const ungroupedRunId=await readCurrentRun("observe","未分组");
  await click("服务配置",section());
  const editor=await until(()=>find(".sub2api-settings-dialog"),"policy service link did not open Sub2API settings");
  await until(()=>editor.querySelector('input[type="url"]')?.value.includes("127.0.0.1"),"stored service did not load");
  await click("读取配置",editor);
  const choices=await until(()=>{
    const nodes=[...editor.querySelectorAll('[aria-label="目标号池"] input[type="checkbox"]')];
    return nodes.length===2 && nodes;
  },"saved connection could not read group options");
  check(choices.every(input=>!input.checked),"service editor invented a selected group");
  choices.forEach(input=>input.click());
  await click("保存配置",editor);
  await until(()=>editor.textContent.includes("配置已保存。") && find(".configuration-state")?.textContent.includes("无待保存更改"),"service group settings did not commit");
  // A saved group can disappear from a later authorized options response. It
  // must remain visible and selectable until the user explicitly removes it.
  await click("读取配置",editor);
  const unlisted = await until(()=>editor.querySelector('[data-unlisted] input[aria-label="号池 #8"]'),"saved group missing from current options disappeared from the picker");
  check(unlisted.checked && unlisted.closest("label").textContent.includes("当前列表未返回") &&
    editor.querySelectorAll('[aria-label="目标号池"] input:checked').length===2 &&
    editor.querySelector('[aria-label="号池选择操作"]').textContent.includes("已选 2 个") &&
    find(".configuration-state")?.textContent.includes("无待保存更改"),
    "options read concealed a selection, changed the draft, or disagreed with the count");
  unlisted.focus();unlisted.click();
  await until(()=>editor.querySelectorAll('[aria-label="目标号池"] input:checked').length===1 &&
    editor.querySelector('[aria-label="号池选择操作"]').textContent.includes("已选 1 个"),"missing group could not be explicitly unchecked");
  await click("保存配置",editor);
  await until(()=>find(".configuration-state")?.textContent.includes("无待保存更改"),"explicit removal did not commit");
  await openInventory();
  await until(()=>section(),"inventory did not reopen after group removal");
  if (!select("管理目标")) await openPolicies();
  await until(()=>savedPools()?.includes("#7") && !savedPools()?.includes("#8"),"removed hidden group remained in the applied service scope");
  await click("服务配置",section());
  const restoredEditor=await until(()=>find(".sub2api-settings-dialog"),"service editor did not reopen");
  await click("读取配置",restoredEditor);
  const returned=await until(()=>{
    const node=restoredEditor.querySelector('input[aria-label="号池 #8"]');
    return node && !node.closest("label").hasAttribute("data-unlisted") && node;
  },"available group did not return with the new options response");
  check(!returned.checked && restoredEditor.querySelector('[aria-label="号池选择操作"]').textContent.includes("已选 1 个"),"options response silently reselected the removed group");
  returned.focus();returned.click();
  await click("保存配置",restoredEditor);
  await until(()=>find(".configuration-state")?.textContent.includes("无待保存更改"),"explicit reselection did not commit");
  await openInventory();
  await until(()=>section(),"inventory did not reopen after group save");
  if (!select("管理目标")) await openPolicies();
  await until(()=>savedPools()?.includes("#7") && savedPools()?.includes("#8"),"policy did not inherit both saved group IDs");
  check(!observationFact("可见 OAuth 账号") && visibleOAuthIDs().length===0,"observation for the old ungrouped scope remained after saving groups");
  await click("刷新远端观察");
  await until(()=>observationFact("可见 OAuth 账号")==="2 条","saved group union did not yield exactly two OAuth records");
  check(visibleOAuthIDs().join(",")==="codex-123456@example.invalid,账号 #32","remote account names and the unnamed account's ID were not immediately visible");
  const firstRecord = find(".inventory-observed-list .inventory-record");
  const summaries = [...section().querySelectorAll(".inventory-observed-list .inventory-record > summary")].map(node=>node.innerText);
  check(summaries[0].includes("已启用") && summaries[0].includes("调度开启") &&
    summaries[1].includes("已停用") && summaries[1].includes("调度关闭"),
    "collapsed account rows hid known Sub2API account or scheduling status");
  firstRecord.querySelector("summary").click();
  const accountFact = label => [...firstRecord.querySelectorAll("dt")].find(node => node.textContent === label)?.nextElementSibling?.textContent;
  check(firstRecord.open && firstRecord.querySelector("dl")?.offsetHeight>0 && accountFact("远端编号")==="31" &&
    accountFact("号池")==="#7、#8" && accountFact("账号状态")==="已启用" && accountFact("调度开关")==="开启" &&
    accountFact("授权健康")==="未核实" && accountFact("额度窗口")==="接口未提供" && accountFact("并发数")==="3" && accountFact("优先级")==="0" && accountFact("证据来源")==="Sub2API 账号列表",
    "an observed OAuth account did not show the settings returned by its manager");
  check(observationFact("已启用")==="1" && observationFact("已停用")==="1" && !observationFact("状态未知") &&
    observationFact("可用 OAuth 账号")==="1" && !observationFact("可见 OAuth 数量") && !observationFact("远端 OAuth 记录") && observationFact("合计剩余额度")==="接口未提供",
    "visible OAuth total, available count, unknown health or missing quota was reported incorrectly");
  check((await counts()).sub2Creates===0,"reviewing the saved group scope sent a credential");
  const scopeRunId=await readCurrentRun("observe","#7、#8","已启用 1 条","已停用 1 条");
  const quantity=()=>section().querySelector('input[name="targetCount"]');
  const threshold=()=>section().querySelector('input[name="thresholdPercent"]');
  const countSwitch=()=>section().querySelector('input[name="countEnabled"]');
  const quotaSwitch=()=>section().querySelector('input[name="quotaEnabled"]');
  await editPolicy();
  await until(()=>quantity()?.offsetWidth>0,"Sub2API rule editor did not open");
  change(quantity(),"2"); change(threshold(),"10"); quotaSwitch().click();
  await click("保存并应用");
  await click("预览补充计划",policySummary());
  await until(()=>inlinePreview()?.innerText.includes("1 条") && inlinePreview().innerText.includes("数量") && !inlinePreview().innerText.includes("达标"),
    "inactive account falsely satisfied the available-account target");
  check(observationFact("合计剩余额度")==="接口未提供" && !find('[aria-label="远端观察"]').innerText.includes("汇总额度无法确认"),
    "unavailable scoped quota hid a verified count decision");
  await editPolicy();
  countSwitch().click();
  await click("保存并应用");
  await click("预览补充计划",policySummary());
  await until(()=>inlinePreview()?.innerText.includes("额度条件不可用") && !/\d+\s*条/.test(inlinePreview().innerText),
    "a quota-only preview with no quota endpoint claimed a measured zero");
  await editPolicy();
  countSwitch().click(); change(quantity(),"3");
  await click("保存并应用");
  await click("预览补充计划",policySummary());
  await until(()=>inlinePreview()?.innerText.includes("2 条") && inlinePreview().innerText.includes("数量"),
    "unsupported quota blocked planning to fill the two-account availability deficit");
  check((await counts()).sub2Creates===0,"previewing scoped conditions dispatched a credential");
  check(quantity()?.getClientRects().length,"unified rule fields disappeared after save");
  await browsePolicyTarget("cpa");
  await until(()=>find('.policy-target-url')?.textContent.includes("127.0.0.1"),"CPA connection unavailable");
  await editPolicy();
  await until(()=>quantity()?.offsetWidth>0 && select("统计数据来源")?.offsetWidth>0,"policy editor did not open its controls");
  change(quantity(),"3");
  [...section().querySelectorAll("label")].find(node=>node.textContent.includes("按汇总剩余额度补充")).querySelector("input").click();
  await click("保存并应用");await until(()=>section().textContent.includes("策略已保存并读回确认"),"policy commit missing");
  await click("预览补充计划",policySummary());
  const observedPercent = () => [...find('[aria-label="远端观察"]').querySelectorAll("dt")].find(node => node.textContent === "合计剩余额度")?.nextElementSibling?.textContent;
  await until(()=>observedPercent()==="23%","three independent accounts did not display 23%");
  await until(()=>inlinePreview()?.offsetHeight > 0 && /1\s*条/.test(inlinePreview().innerText),"policy settings omitted the one-credential plan from the CPA service");
  check(inlinePreview().innerText.includes("额度") && button("查看本次记录",policySummary()),"the saved policy omitted the quota shortfall or preview history shortcut");
  const previewRunId=await readCurrentRun("preview","预览已生成");
  // The unified monitor keeps the editor mounted while its record tab is
  // open, so the current preview may remain visible. It must remain a preview
  // and reading its history must not execute it.
  check(!inlinePreview() || inlinePreview().innerText.includes("额度"),"returning from history changed the saved preview explanation");
  const preview=await counts();check(preview.lists>0 && preview.creates===0,"preview created an account");
  await click("执行补充");await until(()=>observedPercent()==="30%","accepted credential not counted");
  const dispatchRunId=await readCurrentRun("execute","已启用的条件均已达标");
  check((await counts()).creates===1,"target dispatched a different number of credentials than reported");
  await click("执行补充");await until(()=>!button("执行补充").disabled,"second complete observation missing");
  check((await counts()).creates===1,"satisfied target dispatched again");
  await editPolicy();
  change(select("统计数据来源"),"project");
  change(quantity(),"4");
  change(threshold(),"29");
  await click("保存并应用");
  await until(()=>section().textContent.includes("策略已保存并读回确认") && section().textContent.includes("尚无远端观察"),"new source scope displayed the previous all-source observation");
  await click("刷新远端观察"); await until(()=>observedPercent()==="7%","project-only observation did not isolate the uploaded account");
  const normal = [...find('[aria-label="远端观察"]').querySelectorAll("dt")].find(node=>node.textContent==="正常凭证")?.nextElementSibling?.textContent;
  check(normal === "1" && (await counts()).creates===1,"project-only observation miscounted independent credentials or issued another create");
  await editPolicy();
  change(select("统计数据来源"),"all");
  await click("保存并应用");
  await until(()=>section().textContent.includes("尚无远端观察"),"all-source policy was not committed");
  await click("刷新远端观察");
  await until(()=>observedPercent()==="30%","target was not at the saved quota threshold");
  await openInventory();await until(()=>[...section().querySelectorAll(".credential-row")].some(row=>row.querySelector(".credential-state")?.textContent.includes("远端状态已核实")),"dispatch did not close ownership in inventory");
  const states=[...section().querySelectorAll(".credential-row")].map(tr=>tr.querySelector(".credential-state").textContent);
  check(states.some(value=>value.includes("可领取")) && states.some(value=>value.includes("已使用")),"unused inventory was consumed");
  const used = [...section().querySelectorAll(".credential-row")].find(tr=>tr.querySelector(".credential-state").textContent.includes("已使用"));
  await openCredentialDetails(used);
  await until(()=>itemDialog()?.textContent.includes("已使用，远端状态已核实"),"used item not updated");
  check(button("下载原始导入材料",itemDialog()) && button("下载本地当前授权",itemDialog()),"remote save blocked local exports");
  await click("关闭",itemDialog());
  const beforeManual=await counts();
  const remainingStock=[...section().querySelectorAll(".credential-row")].find(row=>row.querySelector(".credential-state").textContent.includes("可领取"));
  remainingStock.querySelector('input[type="checkbox"]').click();
  await click("上传",accountBulkActions());
  const dialog=await until(()=>find(".inventory-upload-dialog"),"manual upload confirmation did not open");
  const destination=dialog.querySelector("select");
  if (destination.value!=="cpa") change(destination,"cpa");
  await until(()=>dialog.textContent.includes("127.0.0.1") && !button("上传 1 条凭证",dialog)?.disabled,"saved destination unavailable");
  check((await counts()).targetRequests===beforeManual.targetRequests,"upload dialog contacted the remote before confirmation");
  await click("上传 1 条凭证",dialog);
  await until(()=>dialog.textContent.includes("确认保存 1 条") && dialog.textContent.includes("已核实远端身份、健康状态和额度"),"selected pending identity did not receive a verified receipt");
  const manualId=dialog.querySelector(".inventory-upload-operation code").textContent;
  await click("关闭",dialog);
  await until(()=>[...section().querySelectorAll(".credential-row")].filter(row=>row.querySelector(".credential-state").textContent.includes("已使用")).length===2,"uploaded inventory did not retain its used state");
  await openInventoryRecords("cpa");
  await until(()=>find(".monitor-page") && !find('select[aria-label="监控模式"]') &&
    find("#pool-monitor-records-tab")?.getAttribute("aria-selected")==="true", "monitor navigation did not open unified credential history");
  const historyTarget = selectedMonitorTarget;
  async function selectHistoryTarget(target) {
    await chooseMonitorTarget(target,"history target unavailable");
    await until(()=>historyTarget()?.value===target && section().querySelector('select[aria-label="记录范围"]')?.value==="current" &&
      section().querySelector(".rf-list") && [...section().querySelectorAll(".rf-target")].every(node=>node.textContent===(target==="cpa"?"CPA":"Sub2API")),
      "target-specific history did not reset its scope or isolate destinations");
    check(!section().querySelector('select[aria-label="记录目标"]'),"history duplicated the service selector");
  }
  await selectHistoryTarget("cpa");
  const historyEntries = () => [...section().querySelectorAll(".rf-item")];
  const selectedDetail = () => section().querySelector(".rf-body");
  async function selectRun(id) {
    const entry=await until(()=>historyEntries().find(row=>row.dataset.operationId===id),"history entry not found: "+id);
    const toggle=entry.querySelector(".rf-row");
    toggle.focus(); if (toggle.getAttribute("aria-expanded")!=="true") toggle.click();
    const detail=await until(()=>selectedDetail()?.dataset.operationId===id && selectedDetail().getClientRects().length && selectedDetail(),"expanded history detail did not appear");
    check(toggle instanceof HTMLButtonElement && toggle.type==="button" && toggle.getAttribute("aria-expanded")==="true" &&
      document.getElementById(toggle.getAttribute("aria-controls"))===detail,"history expansion is not an accessible control for its detail");
    return detail;
  }
  const history=await selectRun(manualId);
  check(history.closest(".rf-item").querySelector(".rf-action")?.textContent==="手动上传" && history.closest(".rf-item").textContent.includes("CPA") &&
    history.textContent.includes("已核实远端身份、健康状态和额度") && (await counts()).creates===2,"history lost the per-item receipt or sent an additional credential");
  check(history.querySelector('[aria-label="逐条上传结果"]').getBoundingClientRect().height > 0,
    "manual receipt required another disclosure before per-item results were visible");
  check(!history.querySelector(".rf-obs-table"),"manual receipt displayed the automatic thresholds");
  const previewDetail = await selectRun(previewRunId);
  check(previewDetail.querySelector(".rf-preview")?.textContent.includes("未执行上传") &&
    !previewDetail.querySelector('[aria-label="执行结果"]'),"preview was presented as an executed upload");
  const dispatch = await selectRun(dispatchRunId);
  const latestMetrics = dispatch.closest(".rf-item").querySelector(".rf-metrics");
  check(latestMetrics.textContent.includes("30%") && !latestMetrics.textContent.includes("23%"),
    "history summary presented the starting shortfall as the final observation");
  const comparison = dispatch.querySelector('[aria-label="数量与额度对照"]');
  const cells = kind => [...comparison.querySelectorAll('tr[data-metric="'+kind+'"] td')];
  const fact = (parent, label) => [...parent.querySelectorAll("dt")].find(node=>node.textContent===label)?.nextElementSibling?.textContent;
  check(comparison?.getBoundingClientRect().height>0 && [...comparison.querySelectorAll("thead th")].map(node=>node.firstChild.textContent).join(",")==="观察项,起始观察,派发后核实,当时设定" &&
    cells("records")[0]?.textContent==="3 条" && cells("records")[1]?.textContent==="4 条" &&
    cells("count")[0]?.querySelector("span")?.textContent==="3 条" && cells("count")[0]?.querySelector("small")?.textContent==="已达标" &&
    cells("count")[1]?.querySelector("span")?.textContent==="4 条" && cells("count")[1]?.querySelector("small")?.textContent==="已达标" &&
    cells("count")[2]?.textContent==="目标 3 条" &&
    cells("quota")[0]?.querySelector("span")?.textContent==="23%" && cells("quota")[0]?.querySelector("small")?.textContent==="未达标 · 还差 7 个百分点" &&
    cells("quota")[1]?.querySelector("span")?.textContent==="30%" && cells("quota")[1]?.querySelector("small")?.textContent==="已达标" &&
    cells("quota")[2]?.textContent==="阈值 30%" &&
    fact(dispatch.querySelector('[aria-label="执行结果"]'),"确认保存")==="1",
    "selected history did not explain its starting shortfall, historical rules, and verified result");
  check(cells("count")[0]?.querySelector("small")?.getBoundingClientRect().height>0 &&
    cells("quota")[0]?.querySelector("small")?.getBoundingClientRect().height>0,"rule verdicts were not visible in selected detail");
  const historyWritesBefore=(await counts()).policySaves;
  const scopePicker=()=>section().querySelector('select[aria-label="记录范围"]');
  change(scopePicker(),"all");
  await until(()=>new Set([...section().querySelectorAll(".rf-target")].map(node=>node.textContent)).size===2,
    "all-target history did not preserve records from both services");
  check(historyTarget().value==="cpa","history scope changed the monitor destination draft");
  const search=section().querySelector('input[aria-label="按操作编号查找"]');
  change(search,scopeRunId);
  section().querySelector('button[aria-label="查找记录"]').click();
  await until(()=>historyEntries().length===1 && historyEntries()[0].dataset.operationId===scopeRunId,
    "all-target operation lookup failed to find the other service's original receipt");
  check(historyEntries()[0].querySelector(".rf-target").textContent==="Sub2API" && scopePicker().value==="all",
    "all-target lookup changed scope or relabeled its destination");
  section().querySelector('button[aria-label="清除筛选"]').click();
  await until(()=>!section().querySelector(".rf-active-filter") && historyEntries().length>1,"all-target lookup did not clear");
  change(scopePicker(),"current");
  await selectHistoryTarget("cpa");
  check((await counts()).policySaves===historyWritesBefore,"browsing or searching history applied a policy");
  change(scopePicker(),"all");
  await until(()=>scopePicker().value==="all" && new Set([...section().querySelectorAll(".rf-target")].map(node=>node.textContent)).size===2,
    "all-target scope did not reopen before switching services");
  await selectHistoryTarget("sub2api");
  const ungroupedRun=await selectRun(ungroupedRunId);
  check(ungroupedRun.querySelector(".rf-observation .rf-section-heading")?.textContent.includes("未分组") &&
    ungroupedRun.querySelector('[data-metric="count"] td > span')?.textContent==="1 条" &&
    ungroupedRun.querySelector('[data-metric="records"] td > span')?.textContent==="1 条",
    "changing current groups relabeled the earlier ungrouped run");
  const scopeRun=await selectRun(scopeRunId);
  check(scopeRun.querySelector(".rf-observation .rf-section-heading")?.textContent.includes("#7、#8") &&
    scopeRun.textContent.includes("已启用 1 条") && scopeRun.textContent.includes("已停用 1 条") &&
    scopeRun.querySelector('[data-metric="records"] td > span')?.textContent==="2 条" &&
    scopeRun.querySelector('[data-metric="count"] th')?.textContent==="可用 OAuth 账号" &&
    scopeRun.querySelector('[data-metric="count"] td > span')?.textContent==="1 条" &&
    scopeRun.querySelector('[data-metric="quota"] td > span')?.textContent==="接口未提供",
    "scoped history conflated available and visible OAuth counts or lost unavailable quota");
  await openInventory();
  const stockRows = () => [...section().querySelectorAll(".credential-row")];
  const cell = (row,label) => label === "上传时间"
    ? [...row.querySelectorAll(".time-entry")].find(node=>node.querySelector("span")?.textContent === "上传")
    : row.querySelector(label === "最近发现问题时间" ? ".credential-problem" : ".credential-state");
  await until(()=>stockRows().length===2 && stockRows().every(row=>cell(row,"上传时间")?.querySelector("time[datetime]")), "confirmed uploads missing their times");
  check(stockRows().every(row=>!cell(row,"最近发现问题时间")?.querySelector("time") && cell(row,"自动巡检状态")?.textContent.includes("无巡检记录")),
    "manual upload or observation created an automatic inspection");
  await openPolicies();
  await editPolicy();
  const enabled=await until(()=>section().querySelector('input[aria-label="启用自动补充"]'),"policy switch unavailable");
  enabled.click();
  const master=section().querySelector('[name="pool-monitor-enabled"]');
  check(master&&!master.disabled,"unified automatic master unavailable");if(!master.checked)master.click();
  await click("保存并应用");
  await until(()=>section().textContent.includes("策略已保存并读回确认") && enabled.checked,"automatic policy was not enabled");
  await openInventory();
  const inspectionFilters=await openDirectoryFilters();
  const inspected=await until(()=>{
    if (button("放弃并切换")) throw new Error("confirmed policy was treated as an unsaved draft");
    const row=stockRows().find(row=>cell(row,"自动巡检状态")?.textContent.includes("已停用"));
    if (row) return row;
    button("读取状态",inspectionFilters)?.click();
    return null;
  },"automatic scheduler did not project the paused credential into inventory");
  await closeDirectoryFilters();
  const issue=cell(inspected,"最近发现问题时间").querySelector("time")?.dateTime;
  check(Date.parse(issue)>=Date.parse(cell(inspected,"上传时间").querySelector("time").dateTime),"first issue preceded the confirmed upload");
  check(stockRows().some(row=>cell(row,"自动巡检状态").textContent.includes("正常") && !cell(row,"最近发现问题时间")?.querySelector("time")),"issue incorrectly assigned to another user sharing the workspace");
  await openCredentialDetails(inspected);
  await until(()=>itemDialog()?.textContent.includes("已停用或不参与调度") && [...itemDialog().querySelectorAll("time")].some(time=>time.dateTime===issue),"detail disagreed with the list inspection");
  await click("关闭",itemDialog());

  const sub2Files = new DataTransfer();
  sub2Files.items.add(new File([JSON.stringify({...part(3),rate_multiplier:1})],"manual-sub2.json",{type:"application/json"}));
  credentialStock().dispatchEvent(new DragEvent("drop",{bubbles:true,cancelable:true,dataTransfer:sub2Files}));
  const sub2ImportPane=await until(()=>importShell()?.querySelector('select[aria-label="导入格式"]')?.value==="credential-json" &&
    visibleImportPane(),"Sub2API sample did not open the shared credential import format");
  await click("导入 1 个账号",sub2ImportPane);
  await until(()=>!importShell() && !visibleImportPane() && section().textContent.includes("新增 1 条"),"new Sub2API import did not close and confirm the saved credential");
  await assertDirectoryType("all");
  const sub2Row = await until(()=>stockRows().find(row=>row.textContent.includes("browser-3@example.invalid")),"new sample not found in stock");
  const beforeSub2 = await counts();
  await click("上传",sub2Row);
  const sub2Dialog = await until(()=>find(".inventory-upload-dialog"),"Sub2API manual upload did not open");
  change(sub2Dialog.querySelector("select"),"sub2api");
  const uploadSub2 = "上传 1 条凭证";
  await until(()=>sub2Dialog.textContent.includes("新增账号") && button(uploadSub2,sub2Dialog)?.disabled===false,"Sub2API create-only option unavailable");
  const settings = sub2Dialog.querySelector(".inventory-upload-settings");
  check(settings?.textContent.includes("#7、#8"),"review missing both saved upload groups");
  settings.querySelector("summary").click();
  check(fact(settings, "并发数")==="6" && fact(settings, "优先级")==="0","review lost the configured concurrency or explicit zero priority");
  check((await counts()).targetRequests===beforeSub2.targetRequests,"reviewing the destination contacted Sub2API");
  await click(uploadSub2,sub2Dialog);
  await until(()=>sub2Dialog.textContent.includes("确认保存 1 条") && sub2Dialog.textContent.includes("远端已接受"),"Sub2API did not show its acceptance receipt");
  const afterSub2 = await counts();
  check(afterSub2.sub2Creates===1 && afterSub2.targetRequests===beforeSub2.targetRequests+1 && !sub2Dialog.textContent.includes("远端状态已核实"),
    "manual Sub2API create replayed, checked the wrong scope, or declared health verified");
  const sub2ManualId=sub2Dialog.querySelector(".inventory-upload-operation code").textContent;
  await click("查看巡检记录",sub2Dialog);
  await until(()=>!find(".inventory-upload-dialog") && find(".monitor-page") &&
    historyTarget()?.value==="sub2api" && section().querySelector(".rf-body")?.dataset.operationId===sub2ManualId,
    "manual upload shortcut lost its destination or original operation receipt");
  check(section().querySelector(".rf-active-filter code")?.textContent===sub2ManualId && section().querySelectorAll(".rf-item").length===1,
    "manual upload shortcut opened an unrelated record set");
  const deepLinkWritesBefore=(await counts()).policySaves;
  await selectHistoryTarget("cpa");
  await selectHistoryTarget("sub2api");
  check(!section().querySelector(".rf-active-filter") && section().querySelector('input[aria-label="按操作编号查找"]').value==="" &&
    historyEntries().length>1 && historyEntries().some(row=>row.dataset.operationId===sub2ManualId),
    "returning to the original destination resurrected the old single-receipt filter");
  change(scopePicker(),"all");
  await until(()=>scopePicker().value==="all","all-target scope did not open before directory navigation");
  await openInventory();
  await openInventoryRecords("sub2api");
  await until(()=>find(".monitor-page") && find("#pool-monitor-records-tab")?.getAttribute("aria-selected")==="true" &&
    section().querySelector(".rf-list"),"ordinary monitor navigation did not open records");
  check(!section().querySelector(".rf-active-filter") && section().querySelector('input[aria-label="按操作编号查找"]').value==="" &&
    scopePicker().value==="current", "ordinary monitor navigation reused an old operation or all-target scope");
  check((await counts()).policySaves===deepLinkWritesBefore,"record deep-link navigation applied a policy");
  await openInventory();
  const savedSub2 = await until(()=>stockRows().find(row=>row.textContent.includes("browser-3@example.invalid") && row.textContent.includes("已保存，远端状态待核实")),"accepted Sub2API state missing");
  savedSub2.querySelector('input[type="checkbox"]').click();
  const usedMenu=await openAccountBulkMenu();
  await until(()=>button("上传",accountBulkActions())?.disabled===false && button("加入自动补充库存",usedMenu)?.disabled && button("删除",accountBulkActions())?.disabled===false,
    "used selection lost local deletion or a deliberate manual upload");
  await closeAccountBulkMenu();
  await click("清除选择",section());
  // Stop the synthetic scheduler before asserting that local removal sends no
  // target requests. The remote fixture remains populated after local purge.
  await openPolicies();
  await editPolicy();
  const autoSwitch = await until(()=>section().querySelector('input[aria-label="启用自动补充"]'),"automatic policy unavailable");
  const stopMaster=section().querySelector('[name="pool-monitor-enabled"]');
  if(autoSwitch.checked||stopMaster.checked){if(autoSwitch.checked)autoSwitch.click();if(stopMaster.checked)stopMaster.click();await click("保存并应用");await until(()=>section().textContent.includes("策略已保存并读回确认"),"automatic policy did not stop");}
  await browsePolicyTarget("sub2api");
  await until(()=>savedPools()?.includes("#7") && savedPools()?.includes("#8"),"saved deletion scope did not load");
  await click("刷新远端观察");
  await until(()=>visibleOAuthIDs().includes("browser-3@example.invalid"),"accepted Sub2API account was not listed for removal");
  const remoteRemoval=find('[aria-label="远端清理"]');
  remoteRemoval.querySelector("summary").click();
  const remotePicker=remoteRemoval.querySelector('select[aria-label="要删除的远端账号"]');
  check([...remotePicker.options].some(option=>option.value==="36" && option.textContent.includes("browser-3@example.invalid")) &&
    ![...remotePicker.options].some(option=>option.value==="40"),"remote picker lost the selected account or included a foreign pool");
  change(remotePicker,"36");
  await click("删除所选账号",remoteRemoval);
  const confirmation=()=>find('[role="dialog"][aria-labelledby="confirmation-title"]');
  const review=await until(()=>confirmation(),"remote delete confirmation did not open");
  check(review.textContent.includes("#36") && review.textContent.includes("browser-3@example.invalid"),"confirmation did not identify the selected account");
  await click("取消",review);
  await until(()=>!confirmation(),"remote delete cancellation did not close");
  check((await counts()).sub2Deletes===0,"opening the picker or cancelling removed the account");
  await click("删除所选账号",remoteRemoval);
  await click("确认删除",await until(()=>confirmation(),"confirmation did not reopen"));
  await until(()=>remoteRemoval.textContent.includes("所选远端账号已删除") && !visibleOAuthIDs().includes("browser-3@example.invalid") &&
    observationFact("可见 OAuth 账号")==="2 条","confirmed remote removal did not show its receipt and updated accounts");
  check((await counts()).sub2Deletes===1,"confirmed selection did not send exactly one remote deletion");
  await readCurrentRun("delete-account","远端账号 #36","所选远端账号已删除");
  check((await counts()).sub2Deletes===1,"opening the deletion receipt repeated the mutation");
  await openInventory();
  const beforeRemoval=await counts();
  const removable=await until(()=>stockRows().find(row=>row.textContent.includes("browser-3@example.invalid")),"accepted inventory missing");
  await click("删除",removable);
  const removalDialog=await until(()=>find(".inventory-removal-dialog"),"single removal dialog unavailable");
  await click("删除 1 条本地凭证",removalDialog);
  await until(()=>!find(".inventory-removal-dialog") && stockRows().length===2 && !stockRows().some(row=>row.textContent.includes("browser-3@example.invalid")),
    "successful local deletion did not close and remove the credential");
  check(section().textContent.includes("已删除 1 条本地凭证"),"stock omitted the deletion confirmation");
  check((await counts()).targetRequests===beforeRemoval.targetRequests,"local removal modified or queried a remote target");
  check(!document.body.textContent.includes("synthetic-browser-") && !JSON.stringify({...localStorage,...sessionStorage}).includes("synthetic-browser-"),"browser disclosed material");
}
test().then(()=>fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})}),error=>fetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message.slice(0,120)})}));
