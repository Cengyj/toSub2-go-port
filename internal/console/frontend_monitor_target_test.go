package console

import "testing"

const frontendPoolReady = `
const credentialPolicy={revision:1,configRevision:"synthetic-connection",quotaBasis:"sum",sourceScope:"all",sourcePreference:"credentials_first",advanceVersion:1,
 enabled:false,countEnabled:true,quotaEnabled:false,advanceEnabled:false,refreshEnabled:false,cleanupEnabled:true,
 targetCount:11,thresholdPercent:30,intervalMinutes:5,cooldownMinutes:0,roundLimit:5,totalLimit:100,cleanupLimit:5,
 lifetimeMinutes:0,leadMinutes:0,advancePercent:50,preUploadReview:{enabled:false,count:1,intervalSeconds:10}};
const poolReady={version:3,editorVersion:3,target:"cpa",revision:1,cpaRevision:1,enabled:true,configured:true,running:false,
 pipeline:{revision:0,available:true,active:false,saveBlocked:false,state:"idle",phase:""},
 automationPolicies:{sub2api:{autoReloginEnabled:true,reloginFirst:true,excludedPlanTypes:["free"],cooldownMinutes:10},
   cpa:{autoReloginEnabled:false,reloginFirst:false,excludedPlanTypes:["plus"],cooldownMinutes:20}},
 inventoryPolicies:{sub2api:{...credentialPolicy},cpa:{...credentialPolicy,targetCount:22,intervalMinutes:17,
   cleanupEnabled:false,refreshEnabled:true,sourcePreference:"accounts_first",cpaCleanupMode:"terminal"}},
 targets:{sub2api:{configured:true,running:false,hasError:false,repairCapability:"observe_only",lastCheckAt:"2026-11-13T00:00:00Z",
   lastResult:{checked:9,ineligible:3,outsideGroups:0,autoUploadPaused:0}},
   cpa:{configured:true,running:false,hasError:false,repairCapability:"supported",lastCheckAt:"2026-11-13T00:00:00Z",
   lastResult:{checked:3,started:1,excludedPlan:1,busy:0,cooldown:0,ineligible:1,missing:0,failed:0}}},
 lastCheckAt:"2026-11-13T00:00:00Z",groupIds:[]};
const sub2PoolReady={...poolReady,target:"sub2api"};
function poolWith(base,target,{automation={},inventory={},...root}={}){
 return {...base,...root,automationPolicies:{...base.automationPolicies,[target]:{...base.automationPolicies[target],...automation}},
   inventoryPolicies:{...base.inventoryPolicies,[target]:{...base.inventoryPolicies[target],...inventory}}};
}
function poolAck(index,base=poolReady,root={}){
 const body=JSON.parse(requests[index].options.body),savedPolicy={...body.inventoryPolicy,revision:body.inventoryPolicy.revision+1};
 return poolWith(base,body.target,{...root,version:3,target:body.target,enabled:body.enabled,revision:body.revision+1,
   automation:body.automationPolicy,inventory:savedPolicy,inventoryPolicyTarget:body.target,inventoryPolicy:savedPolicy});
}
function poolCheckAck(base){
 return {...base,pipeline:{revision:4,available:true,active:false,saveBlocked:false,cycleId:"confirmed-inspection",target:base.target,state:"settled",phase:"settled"}};
}
var lastPoolSaveError;
function savePool(value,body=value.inventoryDrafts[value.target]||value.currentTargetPolicy){
 lastPoolSaveError=null;const result=value.savePolicy(body);result.catch(error=>{lastPoolSaveError=error;});return result;
}
function replyPool(index,data,status=200){requests[index].resolve({ok:status<400,status,json:async()=>data});}
`

const frontendMonitorComponents = `
React.cloneElement=(element,props,...children)=>({...element,props:{...element.props,...props,...(children.length?{children}:{})}});
function monitorControls(tree){
 const slot=findMatching(tree,node=>node.props?.controls);
 assert(slot&&typeof slot.props.controls.type==="function","unified editor did not receive production automation controls");
 return slot.props.controls.type(slot.props.controls.props);
}
function monitorPresentation(tree){
 if(!tree||typeof tree!=="object")return tree;
 if(Array.isArray(tree))return tree.map(monitorPresentation);
 if(typeof tree.type==="function"&&["MonitorPipeline","LegacyMonitorResult"].includes(tree.type.name))return monitorPresentation(tree.type(tree.props));
 return {...tree,props:{...tree.props,children:(tree.props?.children||[]).map(monitorPresentation)}};
}
function monitorRecords(tree){const tab=findMatching(tree,node=>node.props?.id==="pool-monitor-records-tab");tab.props.onClick();}
`

func TestFrontendMonitorTargetSelectionKeepsIndependentDraftsWithoutChangingUpload(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, frontendPoolReady+`
location.hash="#monitor";render();appState.setToken("synthetic-console-token");appState.setFeatures({credentialInventory:true,cpaUpload:true,sub2apiUpload:true,sub2apiMonitor:true,bulkActions:true});
find(render(),"MonitorPage").props.policy.reload();replyPool(0,sub2PoolReady);
`)
	frontendPollingRun(t, vm, `
var monitor=find(render(),"MonitorPage");monitor.props.policy.setDraft(current=>({...current,excludedPlanTypes:["free","unknown"],cooldownMinutes:"31"}));
monitor.props.policy.setInventoryDraft("sub2api",{...credentialPolicy,targetCount:33,intervalMinutes:42});monitor.props.onTargetChange("cpa");monitor=find(render(),"MonitorPage");
assert(monitor.props.target==="cpa"&&monitor.props.status.target==="sub2api"&&monitor.props.status.targets.sub2api.lastResult.checked===9,"browsing changed active target or actual counters");
assert(monitor.props.policy.draft.excludedPlanTypes.join()==="plus"&&monitor.props.policy.draft.cooldownMinutes==="20"&&monitor.props.policy.currentTargetPolicy.intervalMinutes===17,"CPA inherited another target's rules");
assert(monitor.props.policy.inventoryDrafts.sub2api.targetCount===33&&!findButton(render(),"继续编辑")&&requests.length===1&&!storage.has("tosub2.upload-target-v1"),"browsing lost draft, prompted discard, wrote, or changed upload preference");
monitor.props.onCheck();assert(requests.length===1,"unapplied target allowed check");savePool(monitor.props.policy);assert(requests[1].url==="/api/pool-monitor"&&JSON.parse(requests[1].options.body).target==="cpa","complete target policy not saved");var saved=poolAck(1,sub2PoolReady);replyPool(1,saved);
`)
	frontendPollingRun(t, vm, `
monitor=find(render(),"MonitorPage");assert(monitor.props.status.target==="cpa"&&!monitor.props.policy.activeDirty&&monitor.props.policy.dirty,"save lost hidden draft or failed to apply current target");
monitor.props.onCheck();assert(requests[2].url==="/api/pool-monitor/check"&&JSON.parse(requests[2].options.body).revision===2,"check not bound to applied revision");
replyPool(2,poolCheckAck({...saved,targets:{...saved.targets,cpa:{...saved.targets.cpa,lastResult:{...saved.targets.cpa.lastResult,checked:8,started:2}}}}));
`)
	frontendPollingRun(t, vm, `
monitor=find(render(),"MonitorPage");assert(monitor.props.status.targets.cpa.lastResult.started===2,"CPA completion not displayed");
monitor.props.inventorySettings.props.onConfigure("cpa");assert(findButton(render(),"放弃更改并离开"),"service navigation discarded hidden target draft");findButton(render(),"放弃更改并离开").props.onClick();
assert(find(render(),"ConfigurationPage").props.section==="cpa"&&!find(render(),"Sub2ApiSettingsDialog"),"CPA service link opened other service");
`)
}

func TestFrontendMonitorTargetSwitchBackPreservesSavedRulesAndUploadTarget(t *testing.T) {
	vm := frontendAppCommandVM(t)
	frontendPollingRun(t, vm, frontendPoolReady+`
location.hash="#monitor";render();appState.setToken("synthetic-console-token");appState.setUploadTarget("cpa");appState.setFeatures({credentialInventory:true,cpaUpload:true,sub2apiUpload:true,sub2apiMonitor:true,bulkActions:true});
const job={id:"synthetic-monitor",email:"monitor@example.invalid",status:"completed",canDownload:true};appState.setJobs([job]);appState.setJobSelectionIndex([job]);appState.setSelectedJobIds(new Set([job.id]));
find(render(),"MonitorPage").props.policy.reload();replyPool(0,sub2PoolReady);
`)
	frontendPollingRun(t, vm, `
var monitor=find(render(),"MonitorPage");monitor.props.onTargetChange("cpa");monitor=find(render(),"MonitorPage");assert(monitor.props.policy.draft.cooldownMinutes==="20","CPA saved rules missing");monitor.props.onTargetChange("sub2api");
monitor=find(render(),"MonitorPage");assert(monitor.props.target==="sub2api"&&!monitor.props.policy.dirty&&monitor.props.policy.draft.cooldownMinutes==="10"&&requests.length===1,"switching back failed to restore original target policy");
find(render(),"AppShell").props.onNavigate("accounts");var uploadRow=find(render(),"JobRow");assert(uploadRow?.props.stateVerified,"fixture did not provide verified account");uploadRow.props.onUpload();
assert(find(render(),"ManualUploadDialog").props.action.target==="cpa","monitor changed independent upload target");find(render(),"ManualUploadDialog").props.onClose();
find(render(),"AppShell").props.onNavigate("monitor");find(render(),"MonitorPage").props.onCheck();assert(requests[1].url==="/api/pool-monitor/check"&&JSON.parse(requests[1].options.body).revision===1,"returning to saved target blocked check");replyPool(1,poolCheckAck(sub2PoolReady));
`)
	frontendPollingRun(t, vm, `find(render(),"MonitorPage").props.inventorySettings.props.onConfigure("sub2api");assert(find(render(),"Sub2ApiSettingsDialog"),"Sub2 service link retained CPA editor");assert(requests.filter(r=>r.options.method==="POST").length===1,"browsing performed extra mutation");`)
}

func TestFrontendMonitorCPAPresentationDoesNotInventUploadResults(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+`
var changed="";const cpaResult={checked:19,started:2,excludedPlan:3,cooldown:4,busy:5,ineligible:6,missing:7,failed:8};
var props={target:"cpa",status:{...poolReady,targets:{...poolReady.targets,cpa:{...poolReady.targets.cpa,lastResult:cpaResult}}},policy:{loaded:true,activeDirty:false,draft:{target:"cpa",enabled:true,autoReloginEnabled:false,reloginFirst:false,excludedPlanTypes:["plus"],cooldownMinutes:"20"},setDraft(){}},inventorySettings:{type:"synthetic-policy",props:{}},onTargetChange(value){changed=value;},onCheck(){},onRefresh(){},available:true};
function renderCPA(){hookCursor=0;return RepairUI.MonitorPage(props);}
var tree=renderCPA();const picker=findMatching(tree,node=>node.props?.role==="radiogroup"&&node.props["aria-label"]==="目标服务");
const choice=value=>findMatching(picker,node=>node.type==="input"&&node.props.type==="radio"&&node.props.name==="pool-monitor-target"&&node.props.value===value);
assert(choice("cpa")?.props.checked&&!choice("cpa").props.disabled&&!choice("sub2api").props.checked&&!findMatching(tree,node=>node.props?.["aria-label"]==="监控模式"),"single target selector missing");
choice("sub2api").props.onChange();assert(changed==="sub2api","target selector failed");
monitorRecords(tree);tree=monitorPresentation(renderCPA());assert(content(tree).includes("已排队重登")&&!content(tree).includes("已上传 2")&&!content(tree).includes("已更新账号"),"queued or unsupported counts became uploaded results");
for(const number of [19,2,3,4,5,6,7,8])assert(findMatching(tree,node=>node.type==="strong"&&content(node)===String(number)),"actual CPA counter missing: "+number);
props={...props,status:{...props.status,targets:{...props.status.targets,cpa:{...props.status.targets.cpa,lastCheckAt:"",lastResult:null}}}};tree=monitorPresentation(renderCPA());
assert(!findMatching(tree,node=>node.props?.["aria-label"]==="历史账号巡检统计"),"missing historical evidence invented zero counters");
`)
}

func TestFrontendMonitorTargetComesFromServerInsteadOfBrowserPreference(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, frontendPoolReady+`storage.set("tosub2.monitor-target-v1","cpa");location.hash="#monitor";render();appState.setToken("synthetic");appState.setFeatures({credentialInventory:true,cpaUpload:true,sub2apiMonitor:true});find(render(),"MonitorPage").props.policy.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `var monitor=find(render(),"MonitorPage");assert(monitor.props.target==="sub2api","stale browser preference replaced server target");failStorage=true;monitor.props.onTargetChange("cpa");monitor=find(render(),"MonitorPage");assert(monitor.props.target==="cpa"&&monitor.props.policy.selectionDirty&&!monitor.props.policy.configurationDirty&&requests.length===1,"storage failure blocked browsing or changed saved rules");assert(storage.get("tosub2.monitor-target-v1")==="cpa","browsing changed obsolete preference");`)
}

func TestFrontendMonitorTargetEditKeepsRulesWhilePageNavigationGuardsDraft(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, frontendPoolReady+`location.hash="#monitor";render();appState.setToken("synthetic");appState.setFeatures({credentialInventory:true,cpaUpload:true,sub2apiMonitor:true});find(render(),"MonitorPage").props.policy.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `var monitor=find(render(),"MonitorPage");monitor.props.policy.setDraft(current=>({...current,excludedPlanTypes:["free","unknown"]}));monitor.props.onTargetChange("cpa");monitor=find(render(),"MonitorPage");assert(monitor.props.target==="cpa"&&monitor.props.policy.draft.excludedPlanTypes.join()==="plus"&&monitor.props.policy.targetDrafts.sub2api&&!findButton(render(),"继续编辑"),"browsing discarded or copied target rules");monitor.props.inventorySettings.props.onConfigure("cpa");assert(findButton(render(),"放弃更改并离开"),"service navigation bypassed hidden draft");findButton(render(),"继续编辑").props.onClick();monitor=find(render(),"MonitorPage");monitor.props.onTargetChange("sub2api");monitor=find(render(),"MonitorPage");assert(monitor.props.policy.draft.excludedPlanTypes.join()==="free,unknown","continue editing lost original exclusions");monitor.props.onTargetChange("cpa");monitor=find(render(),"MonitorPage");monitor.props.inventorySettings.props.onConfigure("cpa");findButton(render(),"放弃更改并离开").props.onClick();assert(find(render(),"ConfigurationPage").props.section==="cpa"&&!find(render(),"Sub2ApiSettingsDialog"),"discard lost requested service");assert(requests.every(r=>!r.options.method||r.options.method==="GET"),"discard/navigation submitted policy");`)
}

func TestFrontendMonitorCPAConnectionRevisionRefreshesServiceEditor(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, frontendCPASetup+frontendPoolReady)
	frontendPollingRun(t, vm, `cpaState().reload();respondCPA(0,cpaReady);`)
	frontendPollingRun(t, vm, `appState.setFeatures({credentialInventory:true,cpaUpload:true,sub2apiMonitor:true});find(render(),"AppShell").props.onNavigate("monitor");find(render(),"MonitorPage").props.policy.reload();replyPool(1,{...poolReady,cpaRevision:2});`)
	frontendPollingRun(t, vm, `find(render(),"MonitorPage").props.inventorySettings.props.onConfigure("cpa");assert(requests.length===3&&requests[2].url==="/api/cpa/settings"&&!requests[2].options.method,"known new connection revision did not refresh editor");respondCPA(2,{...cpaReady,revision:2});`)
	frontendPollingRun(t, vm, `cpaState().setDraft(current=>({...current,priority:"8"}));cpaState().save();assert(requests[3].url==="/api/cpa/settings"&&JSON.parse(requests[3].options.body).revision===2,"service save used stale revision");`)
}

func TestFrontendMonitorPendingTargetKeepsActualRunningTargetAndIndependentControls(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+`
var browsedTarget;
const props={target:"cpa",status:{...sub2PoolReady,pipeline:{revision:1,available:true,active:true,saveBlocked:true,target:"sub2api",state:"running",phase:"maintain",children:[]}},policy:{loaded:true,activeDirty:true,draft:{target:"cpa",enabled:true,autoReloginEnabled:true,reloginFirst:true,excludedPlanTypes:["plus"],cooldownMinutes:"27"},setDraft(){}},inventorySettings:{type:"synthetic-policy",props:{}},onTargetChange(value){browsedTarget=value;},onCheck(){},onRefresh(){},available:true};
var tree=RepairUI.MonitorPage(props),fields=monitorControls(tree);tree=monitorPresentation(tree);
const running=findMatching(tree,node=>node.props?.["aria-label"]==="自动巡检运行状态");
assert(content(running).includes("Sub2API 有尚未结案的巡检")&&!content(running).includes("CPA 有尚未结案的巡检")&&content(running).includes("浏览本目标不会取消原任务"),"draft target relabeled or canceled active run");
findButton(running,"查看原目标状态").props.onClick();assert(browsedTarget==="sub2api"&&requests.length===0,"original-cycle navigation targeted the draft or mutated work");
const cooldown=findMatching(fields,node=>node.type==="input"&&node.props["aria-label"]==="重登冷却（分钟）");
assert(cooldown.props.value==="27"&&!cooldown.props.disabled&&!findMatching(fields,node=>node.props?.name==="pool-monitor-interval"),"target controls lost independent cooldown or added second clock");
assert(content(fields).includes("从本次重登和回传结束后计时")&&content(fields).includes("0 表示不限制")&&content(fields).includes("不会重复派发"),"missing cooldown and in-flight rules");
assert(findButton(tree,"执行已保存巡检").props.disabled,"pending target exposed check");
`)
}

func TestFrontendMonitorRepairRequiredKeepsCheckPaused(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+`
var props={target:"sub2api",status:{...sub2PoolReady,uncertain:true,configurationError:"持久化未确认，请重新保存"},policy:{loaded:true,repairRequired:true,uncertain:false,activeDirty:false,error:"持久化未确认，请重新保存",draft:{target:"sub2api",enabled:true,autoReloginEnabled:false,reloginFirst:false,excludedPlanTypes:["free"],cooldownMinutes:"10"}},available:true};
var tree=RepairUI.MonitorPage(props);assert(content(tree).includes("重新保存")&&findButton(tree,"执行已保存巡检").props.disabled,"repair state enabled check or hid recovery instruction");
hookCursor=0;tree=RepairUI.MonitorPage({...props,policy:{...props.policy,error:"",uncertain:true}});assert(findButton(tree,"执行已保存巡检").props.disabled&&findButton(tree,"读取并核实"),"local unknown save bypassed readback barrier");
`)
}
