// Entire inventory workflow uses native fetch, FormData, HTML controls, the
// production Go API, encrypted test storage and HTTP CPA and scoped Sub2API fixtures.
import "../src/main.jsx";

const pause = () => new Promise(resolve=>setTimeout(resolve,20));
const find = selector => document.querySelector(selector);
const button = (label, parent=document) => [...parent.querySelectorAll("button")].find(node=>node.textContent.trim()===label);
const counts = () => fetch("/fixture/counts",{cache:"no-store"}).then(r=>r.json());
const section = () => find(".inventory-page");
function check(value, message) { if (!value) throw new Error(message); }
async function until(predicate, message) {
  for (let n=0;n<250;n++) { const value=predicate(); if(value) return value; await pause(); }
  throw new Error(message);
}
async function click(label, parent=document) {
  const node=await until(()=>{const element=button(label,parent);return element&&!element.disabled&&element;},"missing control "+label);
  node.focus();node.click();
}
function change(node, value) {
  const select=node instanceof HTMLSelectElement;
  Object.getOwnPropertyDescriptor(select?HTMLSelectElement.prototype:HTMLInputElement.prototype,"value").set.call(node,value);
  node.dispatchEvent(new Event(select?"change":"input",{bubbles:true}));
}
async function test() {
  await until(()=>section()?.textContent.includes("还没有导入凭证"),"empty inventory not loaded");
  const recordedOperation = () => section().querySelector(".inventory-run-diagnostics .inventory-facts code")?.textContent;
  const select = name => [...section().querySelectorAll("label")].find(label => label.textContent.startsWith(name))?.querySelector("select");
  check(!select("管理目标") && !select("统计数据来源"),"shared stock exposed policy-specific settings");
  const part=n=>({type:"oauth",platform:"openai",concurrency:1,priority:0,rate_multiplier:0,auto_pause_on_expired:false,credentials:{
    access_token:"synthetic-browser-access-"+n,refresh_token:"synthetic-browser-refresh-"+n,
    client_id:"app_EMoamEEZ73f0CkXaXp7hrann",email:"browser-"+n+"@example.invalid",chatgpt_user_id:"user-"+n,
    chatgpt_account_id:"shared-workspace",expires_at:"2099-01-01T00:00:00Z"},extra:{openai_long_context_billing_enabled:false}});
  const transfer=new DataTransfer();
  transfer.items.add(new File([JSON.stringify({exported_at:"2026-11-25T02:22:00Z",proxies:[],accounts:[part(1),part(2)]})],"synth.json",{type:"application/json"}));
  const drop = new DragEvent("drop",{bubbles:true,cancelable:true,dataTransfer:transfer});
  section().querySelector('section[aria-label="库存"]').dispatchEvent(drop);
  check(drop.defaultPrevented,"file drop would open a local document");
  await until(()=>find('[aria-label="待导入文件"] li')?.textContent.includes("synth.json") &&
    find('[aria-label="待导入文件"] li')?.textContent.includes("2 个账号") &&
    find(".inventory-import-queue-heading")?.textContent.includes("2 个账号"),"dropped file and total did not preview its two accounts");
  const staged = await counts();
  check(staged.imports === 0 && staged.targetRequests === 0, "preview submitted credentials or contacted a target");
  check(!find(".inventory-dialog").textContent.includes("synthetic-browser-"), "preview exposed credential material");
  await click("导入 2 个账号");
  const receipt=await until(()=>find(".inventory-batch"),"saved batch did not open its receipt");
  const details=receipt.querySelector("details");
  check(details && !details.open && !find('.inventory-dialog input[type="file"]'),"successful batch did not show a distinct, concise receipt");
  check(receipt.querySelector('[aria-label="批次处理摘要"]')?.textContent.includes("已保存") &&
    receipt.querySelector('[aria-label="批次处理摘要"]')?.textContent.includes("2"),"saved total missing from receipt");
  details.querySelector("summary").click();
  const rows=receipt.querySelector('[aria-label="逐项导入回执"]');
  check(details.open && rows?.children.length===2 && [...rows.children].every(li=>
    li.getClientRects().length && li.textContent.includes("已保存，待加入自动补充库存")),"two visible, pending-activation item receipts expected");
  await click("关闭",find(".inventory-dialog"));
  await until(()=>section()?.querySelectorAll("tbody tr").length===2,"list not updated");
  const noNetwork=await counts();check(noNetwork.imports===1 && noNetwork.targetRequests===0,"explicit save did not perform one local import");
  await click("详情", section().querySelector("tbody tr"));
  await click("私密下载授权文件",find(".inventory-dialog"));
  await until(()=>find(".inventory-dialog")?.textContent.includes("已交给浏览器下载"),"source export not delivered to browser");
  await click("关闭",find(".inventory-dialog"));
  section().querySelector("tbody input").click();
  await click("加入自动补充库存");await until(()=>section().textContent.includes("已读取 1 条回执"),"activation failed");
  const untouched=await counts();check(untouched.imports===1 && untouched.targetRequests===0,"activation contacted the service");
  await click("补充策略");
  await until(()=>select("管理目标")?.value==="cpa","default policy target missing");
  change(select("管理目标"),"sub2api");
  const policySummary = () => section().querySelector('[aria-label="已保存的补充策略"]');
  await until(()=>policySummary()?.textContent.includes("不限来源") &&
    find('[aria-label="Sub2API 补充策略设置"] .inventory-connection strong')?.textContent.includes("127.0.0.1"),"Sub2API policy or source did not load");
  const observationFact = label => [...section().querySelectorAll('[aria-label="远端观察"] dt')]
    .find(node => node.textContent === label)?.nextElementSibling?.textContent;
  const visibleOAuthIDs = () => [...section().querySelectorAll(".inventory-observed-list .inventory-record > summary")]
    .filter(node => node.getClientRects().length).map(node => node.firstElementChild.textContent).sort();
  const savedPools = () => section().querySelector('[aria-label="服务配置号池"]')?.textContent;
  check(savedPools()?.includes("未分组") && !section().querySelector('[aria-label="服务配置号池"] input'), "saved empty group selection was not shown as read-only ungrouped scope");
  await click("刷新远端观察");
  await until(()=>observationFact("远端 OAuth 记录")==="1 条","empty saved group selection should count only the ungrouped OAuth record");
  check(visibleOAuthIDs().join(",")==="账号 #41", "grouped OAuth or API Key counted in ungrouped scope");
  const ungroupedRunId=await until(()=>section().querySelector(".inventory-run-context")?.textContent.includes("未分组") && recordedOperation(),"ungrouped observation receipt missing");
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
  await click("凭证管理",find(".sidebar-nav"));
  await until(()=>section(),"inventory did not reopen after group removal");
  if (!select("管理目标")) await click("补充策略",section());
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
  await click("凭证管理",find(".sidebar-nav"));
  await until(()=>section(),"inventory did not reopen after group save");
  if (!select("管理目标")) await click("补充策略",section());
  await until(()=>savedPools()?.includes("#7") && savedPools()?.includes("#8"),"policy did not inherit both saved group IDs");
  check(!observationFact("远端 OAuth 记录") && visibleOAuthIDs().length===0,"observation for the old ungrouped scope remained after saving groups");
  await click("刷新远端观察");
  await until(()=>observationFact("远端 OAuth 记录")==="2 条","saved group union did not yield exactly two OAuth records");
  check(visibleOAuthIDs().join(",")==="codex-123456@example.invalid,账号 #32","remote account names and the unnamed account's ID were not immediately visible");
  const firstRecord = find(".inventory-observed-list .inventory-record");
  firstRecord.querySelector("summary").click();
  const accountFact = label => [...firstRecord.querySelectorAll("dt")].find(node => node.textContent === label)?.nextElementSibling?.textContent;
  check(firstRecord.open && firstRecord.querySelector("dl")?.offsetHeight>0 && accountFact("远端编号")==="31" &&
    accountFact("号池")==="#7、#8" && accountFact("账号状态")==="已启用" && accountFact("调度开关")==="开启" &&
    accountFact("并发数")==="3" && accountFact("优先级")==="0" && accountFact("证据来源")==="Sub2API 账号列表",
    "an observed OAuth account did not show the settings returned by its manager");
  check(observationFact("状态未知")==="2" && observationFact("正常凭证")==="待核实" && observationFact("合计剩余额度")==="待核实",
    "a complete list of two OAuth accounts was presented as proof of health or quota");
  check((await counts()).sub2Creates===0,"reviewing the saved group scope sent a credential");
  const scopeRunId=await until(()=>section().querySelector(".inventory-run-context")?.textContent.includes("#7、#8") && recordedOperation(),"grouped observation receipt missing");
  change(select("管理目标"),"cpa");
  await until(()=>find('[aria-label="CPA 补充策略设置"] .inventory-connection strong')?.textContent.includes("127.0.0.1"),"CPA connection unavailable");
  await click("编辑策略",section());
  const quantity=[...section().querySelectorAll("label")].find(node=>node.textContent.includes("目标正常数量")).querySelector("input");
  await until(()=>quantity.offsetWidth>0 && select("统计数据来源")?.offsetWidth>0,"policy editor did not open its controls");
  change(quantity,"3");
  [...section().querySelectorAll("label")].find(node=>node.textContent.includes("按汇总剩余额度补充")).querySelector("input").click();
  await click("保存策略");await until(()=>section().textContent.includes("策略已保存并读回确认"),"policy commit missing");
  await click("预览补充计划");await until(()=>find(".inventory-run")?.textContent.includes("预览已生成"),"fresh preview did not plan");
  const observedPercent = () => [...find('[aria-label="远端观察"]').querySelectorAll("dt")].find(node => node.textContent === "合计剩余额度")?.nextElementSibling?.textContent;
  await until(()=>observedPercent()==="23%","three independent accounts did not display 23%");
  const preview=await counts();check(preview.lists>0 && preview.creates===0,"preview created an account");
  await click("执行补充");await until(()=>find(".inventory-run")?.textContent.includes("已启用的条件均已达标"),"could not verify new remote identity and capacity");
  check((await counts()).creates===1 && observedPercent()==="30%","accepted credential not counted");
  const dispatchRunId=recordedOperation();
  check(dispatchRunId,"verified dispatch receipt missing");
  await click("执行补充");await until(()=>!button("执行补充").disabled,"second complete observation missing");
  check((await counts()).creates===1,"satisfied target dispatched again");
  change(select("统计数据来源"),"project");
  change(quantity,"4");
  const threshold=[...section().querySelectorAll("label")].find(node=>node.textContent.includes("合计剩余额度阈值")).querySelector("input");
  change(threshold,"29");
  await click("保存策略");
  await until(()=>section().textContent.includes("策略已保存并读回确认") && section().textContent.includes("尚无远端观察"),"new source scope displayed the previous all-source observation");
  await click("刷新远端观察"); await until(()=>observedPercent()==="7%","project-only observation did not isolate the uploaded account");
  const normal = [...find('[aria-label="远端观察"]').querySelectorAll("dt")].find(node=>node.textContent==="正常凭证")?.nextElementSibling?.textContent;
  check(normal === "1" && (await counts()).creates===1,"project-only observation miscounted independent credentials or issued another create");
  change(select("统计数据来源"),"all");
  await click("保存策略");
  await until(()=>section().textContent.includes("尚无远端观察"),"all-source policy was not committed");
  await click("刷新远端观察");
  await until(()=>observedPercent()==="30%","target was not at the saved quota threshold");
  await click("库存");await until(()=>[...section().querySelectorAll("tbody tr")].some(row=>row.children[2]?.textContent.includes("远端状态已核实")),"dispatch did not close ownership in inventory");
  const states=[...section().querySelectorAll("tbody tr")].map(tr=>tr.children[2].textContent);
  check(states.some(value=>value.includes("待加入")) && states.some(value=>value.includes("已使用")),"pending item was consumed");
  const used = [...section().querySelectorAll("tbody tr")].find(tr=>tr.children[2].textContent.includes("已使用"));
  await click("详情",used);
  await until(()=>find(".inventory-dialog")?.textContent.includes("已使用，远端状态已核实"),"used item not updated");
  check(!button("私密下载授权文件",find(".inventory-dialog")),"used grant remained exportable");
  await click("关闭",find(".inventory-dialog"));
  const beforeManual=await counts();
  const pending=[...section().querySelectorAll("tbody tr")].find(row=>row.children[2].textContent.includes("待加入"));
  pending.querySelector('input[type="checkbox"]').click();
  await click("手动上传",section());
  const dialog=await until(()=>find(".inventory-upload-dialog"),"manual upload confirmation did not open");
  const destination=dialog.querySelector("select");
  if (destination.value!=="cpa") change(destination,"cpa");
  await until(()=>dialog.textContent.includes("127.0.0.1") && !button("上传 1 条凭证",dialog)?.disabled,"saved destination unavailable");
  check((await counts()).targetRequests===beforeManual.targetRequests,"upload dialog contacted the remote before confirmation");
  await click("上传 1 条凭证",dialog);
  await until(()=>dialog.textContent.includes("确认保存 1 条") && dialog.textContent.includes("远端状态已核实"),"selected pending identity did not receive a verified receipt");
  const manualId=dialog.querySelector(".inventory-upload-operation code").textContent;
  await click("关闭",dialog);
  await until(()=>[...section().querySelectorAll("tbody tr")].filter(row=>row.children[2].textContent.includes("已使用")).length===2,"uploaded inventory did not retain its used state");
  await click("运行记录");
  const historyEntries = () => [...section().querySelectorAll(".inventory-run-entry")];
  const selectedDetail = () => section().querySelector(".inventory-run-inspector");
  async function selectRun(id) {
    const entry=await until(()=>historyEntries().find(row=>row.dataset.operationId===id),"history entry not found: "+id);
    if (!entry.getClientRects().length) {
      await click("返回运行列表",selectedDetail());
      await until(()=>entry.getClientRects().length,"mobile history list did not return");
    }
    entry.focus();entry.click();
    const detail=await until(()=>selectedDetail()?.dataset.operationId===id && selectedDetail().getClientRects().length && selectedDetail(),"selected history detail did not appear");
    check(entry instanceof HTMLButtonElement && entry.type==="button" && entry.getAttribute("aria-pressed")==="true" &&
      document.getElementById(entry.getAttribute("aria-controls"))===detail,"history selection is not an accessible control for its detail");
    return detail;
  }
  const history=await selectRun(manualId);
  check(history.querySelector("h2")?.textContent==="手动上传" && history.textContent.includes("CPA") &&
    history.textContent.includes("远端状态已核实") && (await counts()).creates===2,"history lost the per-item receipt or sent an additional credential");
  check(history.querySelector('[aria-label="逐条上传结果"]').getBoundingClientRect().height > 0,
    "manual receipt required another disclosure before per-item results were visible");
  check(!history.querySelector(".inventory-run-metrics, .inventory-run-comparison"),"manual receipt displayed the automatic thresholds");
  const dispatch = await selectRun(dispatchRunId);
  const comparison = dispatch.querySelector('[aria-label="数量与额度对照"]');
  const cells = kind => [...comparison.querySelectorAll('tr[data-metric="'+kind+'"] td')];
  const fact = (parent, label) => [...parent.querySelectorAll("dt")].find(node=>node.textContent===label)?.nextElementSibling?.textContent;
  check(comparison?.getBoundingClientRect().height>0 && [...comparison.querySelectorAll("thead th")].map(node=>node.textContent).join(",")==="观察项,起始观察,派发后核实,设定" &&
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
  const ungroupedRun=await selectRun(ungroupedRunId);
  check(ungroupedRun.querySelector(".inventory-run-context")?.textContent.includes("未分组") &&
    ungroupedRun.querySelector('[data-metric="records"] td > span')?.textContent==="1 条",
    "changing current groups relabeled the earlier ungrouped run");
  const scopeRun=await selectRun(scopeRunId);
  check(scopeRun.querySelector(".inventory-run-context")?.textContent.includes("#7、#8") && scopeRun.textContent.includes("未知 2 条") &&
    scopeRun.querySelector('[data-metric="records"] td > span')?.textContent==="2 条" &&
    scopeRun.querySelector('[data-metric="count"] td > span')?.textContent==="待核实" &&
    scopeRun.querySelector('[data-metric="quota"] td > span')?.textContent==="待核实",
    "incomplete run claimed zero or substituted the monitor total for OAuth records");
  await click("库存");
  const stockRows = () => [...section().querySelectorAll("tbody tr")];
  const cell = (row,label) => row.querySelector('[data-label="'+label+'"]');
  await until(()=>stockRows().length===2 && stockRows().every(row=>cell(row,"上传时间")?.querySelector("time[datetime]")), "confirmed uploads missing their times");
  check(stockRows().every(row=>!cell(row,"最近发现问题时间")?.querySelector("time") && cell(row,"自动巡检状态")?.textContent.includes("无巡检记录")),
    "manual upload or observation created an automatic inspection");
  await click("补充策略");
  await click("编辑策略",section());
  const enabled=await until(()=>section().querySelector('input[aria-label="启用自动补充"]'),"policy switch unavailable");
  enabled.click();
  await click("保存策略");
  await until(()=>policySummary()?.querySelector('[data-enabled="true"]'),"automatic policy was not enabled");
  await click("库存");
  const inspected=await until(()=>{
    if (button("放弃并切换")) throw new Error("confirmed policy was treated as an unsaved draft");
    const row=stockRows().find(row=>cell(row,"自动巡检状态")?.textContent.includes("已停用"));
    if (row) return row;
    section().querySelector('button[aria-label="读取本地状态"]')?.click();
    return null;
  },"automatic scheduler did not project the paused credential into inventory");
  const issue=cell(inspected,"最近发现问题时间").querySelector("time")?.dateTime;
  check(Date.parse(issue)>=Date.parse(cell(inspected,"上传时间").querySelector("time").dateTime),"first issue preceded the confirmed upload");
  check(stockRows().some(row=>cell(row,"自动巡检状态").textContent.includes("正常") && !cell(row,"最近发现问题时间").querySelector("time")),"issue incorrectly assigned to another user sharing the workspace");
  await click("详情",inspected);
  await until(()=>find(".inventory-dialog")?.textContent.includes("已停用或不参与调度") && [...find(".inventory-dialog").querySelectorAll("time")].some(time=>time.dateTime===issue),"detail disagreed with the list inspection");
  await click("关闭",find(".inventory-dialog"));

  const sub2Files = new DataTransfer();
  sub2Files.items.add(new File([JSON.stringify({...part(3),rate_multiplier:1})],"manual-sub2.json",{type:"application/json"}));
  section().querySelector('section[aria-label="库存"]').dispatchEvent(new DragEvent("drop",{bubbles:true,cancelable:true,dataTransfer:sub2Files}));
  await click("导入 1 个账号");
  await until(()=>find(".inventory-batch [data-status='saved']"),"new Sub2API sample was not saved");
  await click("关闭",find(".inventory-dialog"));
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
  await click("关闭",sub2Dialog);
  const savedSub2 = await until(()=>stockRows().find(row=>row.textContent.includes("browser-3@example.invalid") && row.textContent.includes("远端已接受")),"accepted Sub2API state missing");
  savedSub2.querySelector('input[type="checkbox"]').click();
  await until(()=>button("手动上传",section())?.disabled && button("加入自动补充库存",section())?.disabled && button("删除所选",section())?.disabled===false,
    "used selection was not restricted to local deletion");
  await click("清除选择",section());
  // Stop the synthetic scheduler before asserting that local removal sends no
  // target requests. The remote fixture remains populated after local purge.
  await click("补充策略");
  await click("编辑策略",section());
  const autoSwitch = await until(()=>section().querySelector('input[aria-label="启用自动补充"]'),"automatic policy unavailable");
  if (autoSwitch.checked) { autoSwitch.click(); await click("保存策略"); await until(()=>section().textContent.includes("策略已保存并读回确认"),"automatic policy did not stop"); }
  await click("库存");
  const beforeRemoval=await counts();
  const removable=await until(()=>stockRows().find(row=>row.textContent.includes("browser-3@example.invalid")),"accepted inventory missing");
  await click("删除",removable);
  const removalDialog=await until(()=>find(".inventory-removal-dialog"),"single removal dialog unavailable");
  await click("删除 1 条本地凭证",removalDialog);
  await until(()=>removalDialog.textContent.includes("已删除 1 条本地凭证"),"local deletion was not confirmed");
  await click("关闭",removalDialog);
  await until(()=>stockRows().length===2 && !stockRows().some(row=>row.textContent.includes("browser-3@example.invalid")),"deleted material remained in stock list");
  check((await counts()).targetRequests===beforeRemoval.targetRequests,"local removal modified or queried a remote target");
  check(!document.body.textContent.includes("synthetic-browser-") && !JSON.stringify({...localStorage,...sessionStorage}).includes("synthetic-browser-"),"browser disclosed material");
}
test().then(()=>fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})}),error=>fetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message.slice(0,120)})}));
