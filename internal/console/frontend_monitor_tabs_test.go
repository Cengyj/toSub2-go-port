package console

import (
	"path/filepath"
	"testing"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"
)

func TestFrontendMonitorTabsKeepTargetDraftWithoutSubmittingWork(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+frontendMonitorComponents+`
hookSlots=[];var saves=0,checks=0;const draft={target:"cpa",enabled:true,autoReloginEnabled:true,reloginFirst:false,excludedPlanTypes:["free","unknown"],cooldownMinutes:"29"};const before=JSON.stringify(draft);
const props={target:"cpa",status:sub2PoolReady,available:true,policy:{loaded:true,dirty:true,activeDirty:true,targetDrafts:{sub2api:true},draft,setDraft(){},savePolicy(){saves++;}},inventorySettings:{type:"synthetic-policy",props:{draft}},inventoryHistory:{type:"synthetic-ledger",props:{}},onCheck(){checks++;},queryOverview:{type:"synthetic-query-overview",props:{children:["synthetic separate query summary"]}}};
function renderMonitor(){hookCursor=0;return RepairUI.MonitorPage(props);}
function panel(tree,name){return findMatching(tree,node=>node.props?.role==="tabpanel"&&node.props.id==="pool-monitor-"+name+"-panel");}
function tab(tree,name){return findMatching(tree,node=>node.props?.role==="tab"&&node.props.id==="pool-monitor-"+name+"-tab");}
var tree=renderMonitor();assert(tab(tree,"config").props["aria-selected"]&&!tab(tree,"records").props["aria-selected"],"default tab changed");
assert(content(monitorPresentation(tree)).includes("Sub2API 的草稿已保留。"),"other-target draft warning missing from the selector");
for(const name of ["config","records"])assert(tab(tree,name).props["aria-controls"]===panel(tree,name).props.id&&panel(tree,name).props["aria-labelledby"]===tab(tree,name).props.id,"tab accessible linkage missing");
assert(find(panel(tree,"config"),"synthetic-policy").props.active===true&&!find(panel(tree,"records"),"synthetic-ledger"),"initial tab lifecycle wrong");
tab(tree,"records").props.onClick();tree=renderMonitor();
assert(panel(tree,"config").props.hidden&&!panel(tree,"records").props.hidden&&find(panel(tree,"config"),"synthetic-policy").props.active===false,"record tab discarded editor instead of pausing its reads");
assert(find(panel(tree,"records"),"synthetic-ledger")&&find(panel(tree,"records"),"synthetic-query-overview"),"unified records lost history or separate query summary");
tab(tree,"config").props.onClick();tree=renderMonitor();
assert(find(panel(tree,"config"),"synthetic-policy").props.draft===draft&&!find(panel(tree,"records"),"synthetic-ledger"),"returning replaced draft or kept hidden history loop");
assert(findMatching(tree,node=>node.type==="input"&&node.props.name==="pool-monitor-target"&&node.props.checked).props.value==="cpa"&&JSON.stringify(draft)===before&&saves===0&&checks===0&&requests.length===0,"tab navigation wrote or discarded target draft");
`)
}

func frontendMonitorEditorVM(t *testing.T) *sobek.Runtime {
	t.Helper()
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, `
React.useLayoutEffect=React.useEffect;
Intl.DateTimeFormat=function(){return {resolvedOptions:()=>({timeZone:"UTC"}),format:v=>String(v)}};
Intl.NumberFormat=function(){return {format:v=>String(v)}};
`)
	entry, err := filepath.Abs("../../web/src/components/monitorInventory.jsx")
	if err != nil {
		t.Fatal(err)
	}
	built := api.Build(api.BuildOptions{EntryPoints: []string{entry}, Bundle: true, Write: false, Format: api.FormatIIFE, GlobalName: "MonitorEditor", Platform: api.PlatformNeutral,
		External: []string{"react", "lucide-react", "*.css", "*/ui.jsx", "./inventory/runs.jsx"}})
	if len(built.Errors) != 0 || len(built.OutputFiles) != 1 {
		t.Fatal("monitor editor bundle failed", built.Errors)
	}
	frontendPollingRun(t, vm, string(built.OutputFiles[0].Contents))
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const recovery={runs:{}};
function editor(reviewRun){
 hookCursor=0;hook=Insights.usePoolMonitor(poolOptions);
 const view=MonitorEditor.MonitorInventorySettings({token:"synthetic",target:"cpa",policy:hook,recovery,reviewRun});
 const pane=findMatching(view,node=>node.type?.name==="InventoryPolicy");
 const tree=pane.type(pane.props);
 for(const fn of effectQueue.splice(0))fn();
 return tree;
}
`)
	return vm
}

func TestFrontendMonitorDisconnectedMasterAllowsDisabledPolicyOnly(t *testing.T) {
	vm := frontendMonitorEditorVM(t)
	frontendPollingRun(t, vm, `
const disconnected=poolWith({...poolReady,configured:false,targets:{...poolReady.targets,cpa:{...poolReady.targets.cpa,configured:false}}},"cpa",{inventory:{enabled:true,cleanupEnabled:true,configRevision:""}});
function submit(tree){findMatching(tree,n=>n.type==="form"&&n.props.className==="policy-editor-form").props.onSubmit({preventDefault(){}});}
hook.reload();replyPool(0,disconnected);
`)
	frontendPollingRun(t, vm, `
const prompt="请先在服务配置中保存目标地址和管理密钥";
const loading=editor();
assert(!content(loading).includes(prompt),"pending target read was presented as a missing connection");
assert(findMatching(loading,n=>n.type?.name==="PolicyFields").props.disabled,"editor opened before the target read finished");
const beforeSubmit=requests.length;
submit(loading);assert(requests.length===beforeSubmit,"pending target read authorized a write");
`)
	frontendPollingRun(t, vm, `
assert(requests.length===2&&requests[1].url==="/api/inventory/targets/cpa","expected only the pending target read");
ok(requests[1],{running:false,policy:disconnected.inventoryPolicies.cpa,connection:{configured:false}});
`)
	frontendPollingRun(t, vm, `
const confirmed=editor();
assert(content(confirmed).includes(prompt)&&!findMatching(confirmed,n=>n.type?.name==="PolicyFields").props.disabled,
 "confirmed missing connection lost its warning or prevented disabling the master");
hook.setDraft(prev=>({...prev,cooldownMinutes:"21"}));
let tree=editor();assert(findButton(tree,"保存并应用").props.disabled,"disconnected target allowed an enabled master");
submit(tree);assert(requests.length===2,"form bypassed disconnected master check");
hook.setDraft(prev=>({...prev,enabled:false}));tree=editor();
assert(!findButton(tree,"保存并应用").props.disabled,"unable to stop disconnected monitor without erasing independent switches");
assert(findButton(tree,"执行补充").props.disabled,"disabled save unlocked manual work");submit(tree);
assert(requests.length===3&&requests[2].options.method==="POST","disabled master save missing");
const body=JSON.parse(requests[2].options.body);
assert(body.enabled===false&&body.inventoryPolicy.enabled&&body.inventoryPolicy.cleanupEnabled&&body.revision===1&&body.cpaRevision===1&&body.inventoryPolicy.revision===1&&body.inventoryPolicy.configRevision==="","disabled master lost policy or connection binding");
replyPool(2,poolAck(2,disconnected));
`)
	frontendPollingRun(t, vm, `editor();assert(!hook.status.enabled&&!hook.uncertain&&!hook.activeDirty,"disabled save was not confirmed");unmount();`)
}

func TestFrontendMonitorPageOwnsTheSingleEmbeddedQueryOverview(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `location.hash="#monitor";const tree=render(),monitor=find(tree,"MonitorPage");assert(monitor&&monitor.props.queryOverview?.type==="AccountInsightsMonitor"&&monitor.props.queryOverview.props.embedded===true,"query summary not embedded in monitor records");assert(!find(tree,"AccountInsightsMonitor")&&requests.length===0,"query summary remained duplicate or started work");`)
}

func TestFrontendInventoryReceiptNavigationKeepsTargetDraftsAndScopesHistory(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, frontendPoolReady+`location.hash="#monitor";render();appState.setFeatures({credentialInventory:true,cpaUpload:true,sub2apiMonitor:true});find(render(),"MonitorPage").props.policy.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `
var monitor=find(render(),"MonitorPage");monitor.props.policy.setDraft(previous=>({...previous,cooldownMinutes:"37"}));monitor.props.policy.setInventoryDraft("sub2api",{...credentialPolicy,targetCount:61});
monitor.props.onTargetChange("cpa");monitor=find(render(),"MonitorPage");monitor.props.policy.setInventoryDraft("cpa",{...monitor.props.policy.currentTargetPolicy,targetCount:72});
inventoryWorkspaceProps.onViewRun("synthetic-existing-receipt","sub2api");monitor=find(render(),"MonitorPage");
assert(monitor.props.target==="sub2api"&&monitor.props.recordRequest.operationId==="synthetic-existing-receipt"&&!Object.hasOwn(monitor.props,"inventoryMode"),"receipt did not open mode-free unified history");
assert(monitor.props.inventoryHistory.type==="MonitorInventoryHistory"&&monitor.props.inventoryHistory.props.target==="sub2api"&&monitor.props.inventoryHistory.props.selectedRun.operationId==="synthetic-existing-receipt","history lost target or operation filter");
assert(monitor.props.policy.draft.cooldownMinutes==="37"&&monitor.props.policy.inventoryDrafts.sub2api.targetCount===61&&monitor.props.policy.inventoryDrafts.cpa.targetCount===72&&!findButton(render(),"放弃更改并离开")&&requests.length===1,"receipt navigation saved, discarded, or confirmed a target draft");
monitor.props.inventorySettings.props.onViewRun("synthetic-cpa-receipt","cpa");monitor=find(render(),"MonitorPage");
assert(monitor.props.target==="cpa"&&monitor.props.inventoryHistory.props.selectedRun.target==="cpa"&&monitor.props.inventoryHistory.props.selectedRun.operationId==="synthetic-cpa-receipt"&&monitor.props.policy.inventoryDrafts.sub2api.targetCount===61&&requests.length===1,"other target receipt reused filter or changed draft");
const priorRecord=monitor.props.recordRequest,oldInventory=inventoryWorkspaceProps,oldPolicy=monitor.props.inventorySettings;monitor.props.policy.setInventoryActivity(true);
oldInventory.onViewRun("synthetic-busy-stock-receipt","sub2api");oldPolicy.props.onViewRun("synthetic-busy-policy-receipt","sub2api");monitor=find(render(),"MonitorPage");
assert(monitor.props.target==="cpa"&&monitor.props.recordRequest===priorRecord&&requests.length===1,"retained receipt callback escaped active mutation");
monitor.props.policy.setInventoryActivity(false);monitor=find(render(),"MonitorPage");monitor.props.onTargetChange("sub2api");monitor=find(render(),"MonitorPage");
assert(monitor.props.recordRequest===null&&monitor.props.target==="sub2api"&&monitor.props.policy.draft.cooldownMinutes==="37","target browsing retained old filter or lost draft");
monitor.props.onTargetChange("cpa");monitor=find(render(),"MonitorPage");assert(monitor.props.recordRequest===null&&monitor.props.inventoryHistory.props.selectedRun===null&&requests.length===1,"A-B-A revived receipt filter or wrote");
`)
}

func TestFrontendCredentialDirectoryRetainsSingleMonitorHistoryEntry(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `location.hash="#accounts";render();appState.setFeatures({accountDirectory:true,credentialInventory:true,cpaUpload:true,sub2apiMonitor:true});const tree=render();assert(find(tree,"AppShell").props.page==="accounts"&&!find(tree,"InventoryPage")&&inventoryWorkspaceProps.active&&accountPollingProps.directoryFilter.type==="all","account route did not preserve unified directory");inventoryWorkspaceProps.onViewRun("synthetic-directory-receipt","cpa");const monitor=find(render(),"MonitorPage");assert(monitor?.props.target==="cpa"&&monitor.props.recordRequest.target==="cpa"&&monitor.props.recordRequest.operationId==="synthetic-directory-receipt"&&!Object.hasOwn(monitor.props,"inventoryMode"),"directory receipt did not open unified ledger");assert(!inventoryWorkspaceProps.active&&!find(render(),"InventoryPage")&&requests.length===0,"history link duplicated active page or started work");`)
}

func TestFrontendCredentialHistoryNeverCarriesOperationFilterAcrossTargets(t *testing.T) {
	vm := frontendAppVM(t)
	entry, err := filepath.Abs("../../web/src/components/monitorInventory.jsx")
	if err != nil {
		t.Fatal(err)
	}
	built := api.Build(api.BuildOptions{EntryPoints: []string{entry}, Bundle: true, Write: false, Format: api.FormatIIFE, GlobalName: "HistoryAdapter", Platform: api.PlatformNeutral, External: []string{"react", "./inventory/policy.jsx", "./inventory/runs.jsx"}})
	if len(built.Errors) != 0 || len(built.OutputFiles) != 1 {
		t.Fatal("history adapter bundle failed", built.Errors)
	}
	frontendPollingRun(t, vm, string(built.OutputFiles[0].Contents))
	frontendPollingRun(t, vm, frontendPoolReady+`
const original={target:"sub2api",operationId:"synthetic-original-receipt"};function ledger(tree){return find(tree,"InventoryRuns");}
let tree=HistoryAdapter.MonitorInventoryHistory({token:"synthetic",target:"sub2api",selectedRun:original});assert(ledger(tree).props.fixedTarget==="sub2api"&&ledger(tree).props.initialRun===original&&!Object.hasOwn(ledger(tree).props,"unified"),"history lost original target/filter or requested a second history mode");
tree=HistoryAdapter.MonitorInventoryHistory({token:"synthetic",target:"cpa",selectedRun:original});assert(ledger(tree).props.fixedTarget==="cpa"&&ledger(tree).props.initialRun.target==="cpa"&&ledger(tree).props.initialRun.operationId===undefined,"CPA reused Sub2 operation filter");
const controls={type:"synthetic-controls",props:{}},reload=()=>{},savePolicy=()=>{};
const policy={loaded:true,repairRequired:true,targetConflict:true,targetDrafts:{cpa:true},inventoryDrafts:{},status:sub2PoolReady,currentTargetPolicy:credentialPolicy,reload,savePolicy,setInventoryActivity(){},setInventoryDraft(){}};
tree=HistoryAdapter.MonitorInventorySettings({token:"synthetic",target:"sub2api",policy,recovery:{},controls});const editor=find(tree,"InventoryPolicy");
assert(editor.props.unified.selectionDirty&&editor.props.unified.targetConflict&&editor.props.unified.discardCurrent===reload&&editor.props.unified.savePolicy===savePolicy&&editor.props.unified.controls===controls&&editor.props.automaticRevision===sub2PoolReady.revision,"repair/conflict lost explicit save/discard or current target revision");
assert(requests.length===0,"constructing views submitted work");
`)
}

func TestFrontendMonitorTabsKeyboardMovesSelectionAndFocusWithoutRequests(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, `
hookSlots=[];var focused=[],prevented=0;
function renderTabs(){hookCursor=0;const tree=RepairUI.MonitorPage({available:true,policy:{loaded:true,draft:{enabled:false}},status:{configured:false,enabled:false}});for(const name of ["config","records"])findMatching(tree,node=>node.props?.id==="pool-monitor-"+name+"-tab").props.ref({focus(){focused.push(name);}});return tree;}
function getTab(tree,name){return findMatching(tree,node=>node.props?.id==="pool-monitor-"+name+"-tab");}
var tree=renderTabs();for(const [from,key,to] of [["config","ArrowRight","records"],["records","ArrowRight","config"],["config","ArrowLeft","records"],["records","Home","config"],["config","End","records"]]){getTab(tree,from).props.onKeyDown({key,preventDefault(){prevented++;}});tree=renderTabs();assert(getTab(tree,to).props["aria-selected"]===true&&getTab(tree,to).props.tabIndex===0&&focused.at(-1)===to,"keyboard did not move selection and focus: "+key);assert(getTab(tree,to==="config"?"records":"config").props.tabIndex===-1,"inactive tab in normal order");}getTab(tree,"records").props.onKeyDown({key:"Tab",preventDefault(){prevented++;}});tree=renderTabs();assert(prevented===5&&focused.length===5&&getTab(tree,"records").props["aria-selected"]&&requests.length===0,"tab trapped unrelated key or wrote");
`)
}

func TestFrontendMonitorEmbeddedQuerySummaryKeepsIndependentCountsAndWarnings(t *testing.T) {
	vm := frontendInsightsVM(t, "components/account-insights.jsx")
	frontendPollingRun(t, vm, `
var configures=0;
const insights={status:{enabled:true,automatic:false,active:2,queued:3,counts:{success:11,partial:7,failed:5,skipped:4,cancelled:1},lastError:"合成查询服务暂不可读"},statusError:""};
var tree=renderComponent("AccountInsightsMonitor",{embedded:true,insights,onConfigure(){configures++;}});
assert(!findMatching(tree,node=>node.props?.className?.split(" ").includes("section-card")),"embedded query summary retained a second card inside the merged record card");
assert(content(tree).includes("账号查询概览")&&content(tree).includes("合成查询服务暂不可读")&&content(tree).includes("保留已保存的历史结果"),"merging query records hid its label or retained-result warning");
const counts=findMatching(tree,node=>node.props?.["aria-label"]==="最近查询批次统计");
assert(counts,"merged query record lost its independently labelled statistics");
for(const [count,label] of [[11,"已完成"],[7,"部分更新"],[5,"查询失败"],[4,"已跳过"],[1,"已取消"]])assert(findMatching(counts,node=>node.type==="div"&&content(node)===String(count)+label),"query statistics were added to inspection metrics or dropped: "+label);
findButton(tree,"查询配置").props.onClick();assert(configures===1&&requests.length===0,"embedded configuration entry changed behavior or started a query");
tree=renderComponent("AccountInsightsMonitor",{embedded:true,insights:{status:null,statusError:"合成状态读取失败"}});
assert(content(tree).includes("查询状态暂不可读")&&!content(tree).includes("账号查询已关闭"),"merged unread query status became a confirmed disabled state");
`)
}
