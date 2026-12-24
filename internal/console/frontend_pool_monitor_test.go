package console

import "testing"

const frontendPoolHook = `
var poolOptions={token:"synthetic",enabled:true,active:false};
function renderPool(){hookCursor=0;const value=Insights.usePoolMonitor(poolOptions);for(const run of effectQueue.splice(0))run();return value;}
var hook=renderPool();
`

const frontendUnifiedPolicy = `const unifiedReady=poolReady;`

func TestFrontendPoolMonitorUnifiedSavePreservesOtherTargetDrafts(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"31"}));
hook.setInventoryDraft("sub2api",{...credentialPolicy,targetCount:33});
hook.browse("cpa");hook=renderPool();
assert(hook.draft.cooldownMinutes==="20"&&hook.currentTargetPolicy.targetCount===22,"CPA inherited Sub2API rules");
hook.setDraft(prev=>({...prev,cooldownMinutes:"46"}));hook.setInventoryDraft("cpa",{...hook.currentTargetPolicy,targetCount:44});
hook.browse("sub2api");hook=renderPool();
assert(hook.draft.cooldownMinutes==="31"&&hook.inventoryDrafts.sub2api.targetCount===33&&requests.length===1,"round trip lost independent target edits or wrote");
savePool(hook);
assert(requests.length===2,"complete policy did not use one mutation");
const body=JSON.parse(requests[1].options.body);
assert(Object.keys(body).sort().join()===["version","revision","target","enabled","automationPolicy","inventoryPolicy"].sort().join()&&body.version===3&&body.target==="sub2api"&&body.revision===1,"save was not a complete scoped compare-and-swap");
assert(body.automationPolicy.cooldownMinutes===31&&body.inventoryPolicy.targetCount===33&&!body.inventoryPolicy.enabled&&body.inventoryPolicy.cleanupEnabled,"save omitted edits or enabled independent work");
var firstSaved=poolAck(1,sub2PoolReady);replyPool(1,firstSaved);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.activeDirty&&hook.dirty&&!hook.inventoryDrafts.sub2api&&hook.inventoryDrafts.cpa.targetCount===44,"save discarded another target draft");
hook.browse("cpa");hook=renderPool();assert(hook.draft.cooldownMinutes==="46","save erased the other automation draft");
savePool(hook);const secondBody=JSON.parse(requests[2].options.body);
assert(secondBody.revision===2&&secondBody.target==="cpa"&&secondBody.automationPolicy.cooldownMinutes===46&&secondBody.inventoryPolicy.targetCount===44&&secondBody.inventoryPolicy.sourcePreference==="accounts_first","second target reused another policy");
replyPool(2,poolAck(2,firstSaved));
`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.dirty&&!hook.uncertain&&hook.status.target==="cpa"&&requests.filter(r=>r.options.method==="POST").length===2,"independent saves did not settle");unmount();`)
}

func TestFrontendPoolMonitorIndependentAutomaticSwitches(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		for _, relogin := range []bool{false, true} {
			for _, replenish := range []bool{false, true} {
				vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
				for key, value := range map[string]any{"selectedTarget": target, "reloginEnabled": relogin, "replenishEnabled": replenish} {
					if err := vm.Set(key, value); err != nil {
						t.Fatal(err)
					}
				}
				frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,{...poolReady,target:selectedTarget});`)
				frontendPollingRun(t, vm, `
hook=renderPool();hook.setDraft(prev=>({...prev,autoReloginEnabled:reloginEnabled}));
hook.setInventoryDraft(selectedTarget,{...hook.currentTargetPolicy,enabled:replenishEnabled,cleanupEnabled:false,refreshEnabled:true});hook=renderPool();savePool(hook);
const body=JSON.parse(requests[1].options.body);
assert(body.enabled&&body.automationPolicy.autoReloginEnabled===reloginEnabled&&body.automationPolicy.reloginFirst&&body.inventoryPolicy.enabled===replenishEnabled&&!body.inventoryPolicy.cleanupEnabled&&body.inventoryPolicy.refreshEnabled,"target selection coupled independent automatic switches");
replyPool(1,poolAck(1,{...poolReady,target:selectedTarget}));
`)
				frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.dirty&&!hook.uncertain,"independent switch save did not settle");unmount();`)
			}
		}
	}
}

func TestFrontendPoolMonitorUnknownSaveNeedsExactCompleteReadbackWithoutReplay(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.setInventoryDraft("sub2api",{...credentialPolicy,targetCount:17});hook=renderPool();savePool(hook);
var committed=poolAck(1,sub2PoolReady);requests[1].reject(new Error("synthetic response lost"));
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.uncertain&&hook.inventoryDrafts.sub2api.targetCount===17,"unknown save discarded draft or claimed completion");
hook.browse("cpa");hook=renderPool();savePool(hook);hook.check();hook.browse("sub2api");hook=renderPool();
assert(requests.length===2,"browsing another target replayed an unknown save");
hook.verify();replyPool(2,{...committed,inventoryPolicies:{...committed.inventoryPolicies,sub2api:{...committed.inventoryPolicies.sub2api,sourcePreference:undefined}}});
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.uncertain&&hook.dirty&&hook.readError,"partial full-policy response verified the save");
hook.verify();replyPool(3,committed);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.uncertain&&!hook.dirty&&!hook.conflict&&hook.status.target==="sub2api","exact full readback did not settle the unknown commit");
assert(requests.length===4&&requests.filter(r=>r.options.method==="POST").length===1&&requests.every(r=>r.url==="/api/pool-monitor"),"verification replayed a write or required a second independent policy snapshot");
hook.refresh();replyPool(4,{...committed,editorVersion:undefined});
`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.readError&&hook.status.revision===2,"known v3 response silently downgraded");unmount();`)
}

func TestFrontendPoolMonitorConflictSurvivesVerificationAndOtherTargetDiscard(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"31"}));hook.refresh();
var concurrent=poolWith(poolReady,"cpa",{revision:2,automation:{cooldownMinutes:9}});replyPool(1,concurrent);
`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.conflict&&hook.draft.cooldownMinutes==="31","external update erased or silently rebased a draft");hook.verify();replyPool(2,concurrent);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.conflict,"verification silently rebased edits");hook.verify();replyPool(3,concurrent);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.browse("sub2api");hook=renderPool();hook.reload();replyPool(4,concurrent);`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.browse("cpa");hook=renderPool();savePool(hook);
assert(hook.conflict&&hook.draft.cooldownMinutes==="31"&&requests.length===5&&requests.every(r=>!r.options.method),"another target's discard permitted stale overwrite");
hook.reload();replyPool(5,concurrent);
`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.conflict&&hook.draft.cooldownMinutes==="9","current target discard failed");hook.setDraft(prev=>({...prev,cooldownMinutes:"10"}));hook=renderPool();savePool(hook);assert(JSON.parse(requests[6].options.body).revision===2,"fresh edit reused stale revision");replyPool(6,poolAck(6,concurrent));`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.conflict&&!hook.dirty&&!hook.uncertain,"fresh save did not settle");unmount();`)
}

func TestFrontendPoolMonitorFirstReadRestoresTargetUnlessAlreadyBrowsed(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
		if err := vm.Set("explicitBrowse", explicit); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`if(explicitBrowse)hook.browse("sub2api");hook=renderPool();hook.reload();replyPool(0,poolReady);`)
		frontendPollingRun(t, vm, `hook=renderPool();assert(hook.status.target==="cpa"&&hook.target===(explicitBrowse?"sub2api":"cpa"),"first read erased explicit default-target browsing or ignored saved target");assert(hook.selectionDirty===explicitBrowse&&requests.length===1&&!requests[0].options.method,"initial restoration wrote or lost draft ownership");unmount();`)
	}
}

func TestFrontendPoolMonitorTargetAndCompleteRulesSaveTogether(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
		if err := vm.Set("selectedTarget", target); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,sub2PoolReady);`)
		frontendPollingRun(t, vm, `
hook=renderPool();hook.browse(selectedTarget);hook=renderPool();hook.setDraft(current=>({...current,enabled:false,excludedPlanTypes:["unknown","free"],cooldownMinutes:"30"}));
hook.setInventoryDraft(selectedTarget,{...hook.currentTargetPolicy,intervalMinutes:10080});hook=renderPool();
hook.check();assert(requests.length===1,"unsaved target or rules allowed a check");savePool(hook);savePool(hook);
assert(requests.length===2&&requests[1].url==="/api/pool-monitor"&&requests[1].options.method==="POST","save misrouted or duplicated");
const body=JSON.parse(requests[1].options.body);
assert(body.enabled===false&&body.target===selectedTarget&&body.automationPolicy.excludedPlanTypes.join()==="free,unknown"&&body.automationPolicy.cooldownMinutes===30&&body.inventoryPolicy.intervalMinutes===10080,"save omitted target or either policy");
assert(!("mode" in body)&&!("intervalMinutes" in body)&&!("cooldownMinutes" in body)&&!JSON.stringify(body).includes("apiKey"),"save retained obsolete fields or credentials");replyPool(1,poolAck(1,sub2PoolReady));
`)
		frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.dirty&&!hook.saving&&!hook.status.enabled&&hook.status.target===selectedTarget,"confirmed complete save did not settle");unmount();`)
	}
}

func TestFrontendPoolMonitorUnknownSaveRequiresExplicitReadWithoutReplay(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.setDraft(current=>({...current,enabled:false}));hook=renderPool();var oldHook=hook;savePool(hook);var committed=poolAck(1,poolReady);requests[1].reject(new Error("synthetic lost response"));`)
	frontendPollingRun(t, vm, `savePool(oldHook);hook=renderPool();assert(hook.uncertain&&hook.error.includes("待核实")&&requests.length===2,"lost write was replayed");hook.resetDraft();hook=renderPool();savePool(hook);hook.check();assert(requests.length===2,"discard bypassed unknown barrier");hook.verify();replyPool(2,committed);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&!hook.dirty&&!hook.status.enabled&&requests.length===3,"verification replayed or retained old policy");hook.setDraft(current=>({...current,enabled:true}));hook=renderPool();savePool(hook);assert(JSON.parse(requests[3].options.body).revision===2,"verified revision not used");unmount();`)
}

func TestFrontendPoolMonitorValidationPreventsUnsafeWritesAndMalformedAdoption(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `
hook=renderPool();
for(const cooldownMinutes of ["-1","1441","0.5","1e2",""]){hook.setDraft(current=>({...current,cooldownMinutes}));hook=renderPool();savePool(hook);hook.check();assert(requests.length===1,"invalid relogin cooldown wrote or allowed check");}
hook.setDraft(current=>({...current,cooldownMinutes:"20"}));hook=renderPool();
for(const patch of [{intervalMinutes:0},{intervalMinutes:10081},{intervalMinutes:1.5},{sourcePreference:"invented"},{preUploadReview:{enabled:true,count:10,intervalSeconds:60}}]){
 savePool(hook,{...hook.currentTargetPolicy,...patch});assert(requests.length===1,"invalid inventory condition bypassed the final write boundary");
}
hook.reload();replyPool(1,poolWith(poolReady,"cpa",{revision:2,automation:{excludedPlanTypes:["invented-plan"]}}));
`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.status.revision===1&&hook.status.automationPolicies.cpa.excludedPlanTypes.join()==="plus"&&hook.readError,"malformed read silently removed a real policy");unmount();`)
}

func TestFrontendPoolMonitorPollingPreservesDraftAndRejectsStaleResult(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`poolOptions={...poolOptions,active:true};hook=renderPool();`)
	frontendPollingRun(t, vm, `replyPool(0,{...poolReady,running:true});`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.status.running,"active run hidden");fire(1000);`)
	frontendPollingRun(t, vm, `replyPool(1,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.status.running,"completion stayed running");fire(10000);`)
	frontendPollingRun(t, vm, `assert(requests.length===3&&!requests[2].options.method,"idle poll did not begin before explicit check");hook.check();assert(JSON.parse(requests[3].options.body).revision===1,"check lost saved revision");replyPool(3,poolCheckAck({...poolReady,targets:{...poolReady.targets,cpa:{...poolReady.targets.cpa,lastResult:{...poolReady.targets.cpa.lastResult,started:2}}}}));`)
	frontendPollingRun(t, vm, `replyPool(2,{...poolReady,running:true});`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.status.running&&hook.status.targets.cpa.lastResult.started===2,"old GET overwrote a newer check receipt");hook.setDraft(current=>({...current,excludedPlanTypes:["free","unknown"]}));hook=renderPool();fire(10000);`)
	frontendPollingRun(t, vm, `replyPool(4,poolWith(poolReady,"cpa",{revision:2,automation:{excludedPlanTypes:["plus","pro"]}}));`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.draft.excludedPlanTypes.join()==="free,unknown"&&hook.conflict,"poll erased or rebased dirty draft");savePool(hook);assert(requests.length===5,"conflict submitted");document.hidden=true;fireEvent("document:visibilitychange");assert(timers.size===0,"hidden monitor kept timers");document.hidden=false;fireEvent("document:visibilitychange");`)
	frontendPollingRun(t, vm, `assert(requests.length===6&&!requests[5].options.method,"visibility replayed mutation");replyPool(5,poolWith(poolReady,"cpa",{revision:2}));`)
	frontendPollingRun(t, vm, `assert(requests.filter(r=>r.options.method==="POST").length===1,"poll replayed work");poolOptions={...poolOptions,active:false};renderPool();unmount();assert(timers.size===0&&[...events.values()].every(listeners=>listeners.size===0),"leaving leaked timers or listeners");`)
}

func TestFrontendPoolMonitorUnknownCheckSurvivesTargetSwitch(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.check();requests[1].reject(new Error("synthetic lost check"));`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.uncertain,"check uncertainty missing");hook.browse("sub2api");hook=renderPool();hook.check();savePool(hook);assert(hook.target==="sub2api"&&hook.uncertain&&requests.length===2,"browsing bypassed unknown check barrier");hook.refresh();replyPool(2,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.uncertain,"passive read confirmed unknown check");hook.verify();replyPool(3,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&requests.filter(r=>r.options.method==="POST").length===1,"explicit verification replayed check");unmount();`)
}

func TestFrontendSub2ServiceSavePreservesSeparatelyManagedMonitorPolicy(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
find(render(),"ConfigurationPage").props.onSectionChange("sub2api");
var dialog=find(render(),"Sub2ApiSettingsDialog");
dialog.props.setSub2apiSettingsDraft(current=>({...current,monitorEnabled:false,excludedPlanTypes:["unknown"],priority:"6"}));
dialog=find(render(),"Sub2ApiSettingsDialog");dialog.props.saveSub2ApiSettings({preventDefault(){}});
const body=JSON.parse(requests[0].options.body);
assert(Number(body.config.priority)===6&&body.config.baseUrl==="https://synthetic.invalid","service save lost real upload configuration");
assert(!("enabled" in body)&&!("excludedPlanTypes" in body)&&!("monitorEnabled" in body.config)&&!("excludedPlanTypes" in body.config),"Sub2 service save overwrote hidden stale monitor rules");
`)
}

func TestFrontendMonitorWritingBlocksNavigationBeforeNextRender(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, frontendPoolReady+`
location.hash="#monitor";render();appState.setToken("synthetic");appState.setFeatures({credentialInventory:true,sub2apiMonitor:true,cpaUpload:true});
find(render(),"MonitorPage").props.policy.reload();replyPool(0,sub2PoolReady);
`)
	frontendPollingRun(t, vm, `
find(render(),"MonitorPage").props.policy.setDraft(current=>({...current,enabled:false}));
var tree=render(),monitor=find(tree,"MonitorPage"),navigate=find(tree,"AppShell").props.onNavigate;
savePool(monitor.props.policy);monitor.props.onTargetChange("cpa");navigate("accounts");
assert(find(render(),"MonitorPage")?.props.target==="sub2api"&&!findButton(render(),"放弃更改并离开"),"retained navigation escaped active save");
assert(requests.length===2&&requests[1].url==="/api/pool-monitor","navigation duplicated write");replyPool(1,poolAck(1,sub2PoolReady));
`)
	frontendPollingRun(t, vm, `find(render(),"MonitorPage").props.onTargetChange("cpa");assert(find(render(),"MonitorPage").props.target==="cpa","completed save permanently blocked navigation");`)
}

func TestFrontendPoolMonitorReadPreservesIndependentTargetDrafts(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.setDraft(current=>({...current,cooldownMinutes:"17"}));hook.browse("cpa");hook=renderPool();hook.setDraft(current=>({...current,cooldownMinutes:"27",excludedPlanTypes:["unknown"]}));hook.refresh();replyPool(1,{...sub2PoolReady,targets:{...poolReady.targets,sub2api:{...poolReady.targets.sub2api,lastResult:{...poolReady.targets.sub2api.lastResult,checked:20}}}});`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.loading&&hook.status.target==="sub2api"&&hook.status.targets.sub2api.lastResult.checked===20&&hook.target==="cpa"&&hook.draft.cooldownMinutes==="27"&&!hook.conflict,"progress read changed a target draft");hook.browse("sub2api");hook=renderPool();assert(hook.draft.cooldownMinutes==="17","other target draft lost");hook.resetDraft();hook=renderPool();assert(hook.target==="sub2api"&&hook.draft.cooldownMinutes==="10"&&!hook.dirty,"navigation discard did not restore saved configuration");unmount();`)
}

func TestFrontendPoolMonitorTargetRequiresItsOwnConnectionBeforeEnabling(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`var disconnected={...sub2PoolReady,targets:{...poolReady.targets,cpa:{...poolReady.targets.cpa,configured:false}}};hook.reload();replyPool(0,disconnected);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.browse("cpa");hook=renderPool();savePool(hook);`)
	frontendPollingRun(t, vm, `assert(requests.length===1&&lastPoolSaveError.message.includes("所选目标"),"Sub2 connection authorized unconfigured CPA");hook.setDraft(current=>({...current,enabled:false}));hook=renderPool();savePool(hook);assert(requests.length===2&&!JSON.parse(requests[1].options.body).enabled,"unconfigured target could not save disabled policy");replyPool(1,poolAck(1,disconnected,{configured:false}));`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.target==="cpa"&&hook.draft.excludedPlanTypes.join()==="plus"&&hook.draft.cooldownMinutes==="20"&&!hook.dirty,"disabled target save inherited other target rules");hook.check();assert(requests.length===2,"disabled target ran check");unmount();`)
}

func TestFrontendPoolMonitorStaleCheckRevisionRequiresReadWithoutReplay(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.check();replyPool(1,{error:"target updated elsewhere",outcome:"failed",uncertain:false},409);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.conflict&&!hook.uncertain,"revision refusal became unknown or success");hook.check();savePool(hook);assert(requests.length===2,"stale revision replayed");hook.verify();replyPool(2,{...poolReady,revision:2});`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.conflict&&hook.status.target==="cpa"&&hook.target==="sub2api"&&hook.selectionDirty,"readback erased browsing ownership");hook.browse("cpa");hook=renderPool();hook.check();assert(requests.length===4&&JSON.parse(requests[3].options.body).revision===2,"subsequent user check reused stale revision");unmount();`)
}

func TestFrontendPoolMonitorUnknownSaveCanRepairServerPauseAfterReadback(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.setDraft(current=>({...current,excludedPlanTypes:["free","unknown"]}));hook=renderPool();savePool(hook);var committed=poolAck(1,sub2PoolReady,{uncertain:true,configurationError:"配置持久化尚未确认，请核实后重新保存"});requests[1].reject(new Error("synthetic lost commit response"));`)
	frontendPollingRun(t, vm, `hook=renderPool();savePool(hook);hook.check();assert(hook.uncertain&&requests.length===2,"unknown save replayed");hook.verify();replyPool(2,committed);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&hook.repairRequired&&!hook.dirty&&hook.status.uncertain&&hook.error.includes("重新保存"),"client uncertainty and server durability pause conflated");hook.check();assert(requests.length===3,"server pause allowed check");savePool(hook);const body=JSON.parse(requests[3].options.body);assert(body.revision===2&&body.automationPolicy.excludedPlanTypes.join()==="free,unknown"&&body.inventoryPolicy.targetCount===11,"explicit repair changed verified rules");replyPool(3,poolAck(3,committed,{uncertain:false,configurationError:""}));`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&!hook.repairRequired&&!hook.dirty&&!hook.error&&requests.filter(r=>r.options.method==="POST").length===2,"repair did not settle or readback replayed");unmount();`)
}

func TestFrontendPoolMonitorMalformedStoredPolicyCanResaveDisabledDefaults(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`var fallback=poolWith(sub2PoolReady,"sub2api",{version:1,revision:0,enabled:false,configured:false,targets:{sub2api:{configured:false},cpa:{configured:false}},automation:{autoReloginEnabled:false,reloginFirst:false,excludedPlanTypes:[],cooldownMinutes:5},configurationError:"巡检配置文件格式无效，请重新保存配置"});hook.reload();replyPool(0,fallback);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&hook.repairRequired&&!hook.dirty&&!hook.draft.enabled,"safe defaults or migration state lost");hook.check();assert(requests.length===1,"malformed stored policy allowed check");savePool(hook);const body=JSON.parse(requests[1].options.body);assert(body.version===3&&body.revision===0&&!body.enabled&&!body.automationPolicy.autoReloginEnabled&&body.automationPolicy.excludedPlanTypes.length===0&&body.automationPolicy.cooldownMinutes===5,"repair invented rules or required unrelated connection");replyPool(1,poolAck(1,fallback,{configurationError:""}));`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.repairRequired&&!hook.dirty&&!hook.error,"fallback repair did not settle");unmount();`)
}

func TestFrontendPoolMonitorServerUncertaintyAloneRequiresRepairBeforeCheck(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,{...sub2PoolReady,uncertain:true});`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.repairRequired&&!hook.uncertain&&!hook.dirty,"server uncertainty lost");hook.check();assert(requests.length===1,"server uncertainty allowed check");savePool(hook);assert(JSON.parse(requests[1].options.body).revision===1,"explicit repair blocked");replyPool(1,poolAck(1,sub2PoolReady,{uncertain:false}));`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.repairRequired&&!hook.error&&!hook.dirty,"server repair did not settle");unmount();`)
}

func TestFrontendPoolMonitorTargetRoundTripRejectsLateReadsAndOldCallbacks(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();var oldA=hook;poolOptions={...poolOptions,active:true};hook=renderPool();`)
	frontendPollingRun(t, vm, `assert(requests.length===2,"passive A read missing");hook.browse("cpa");hook=renderPool();hook.setInventoryDraft("cpa",{...hook.currentTargetPolicy,targetCount:72});hook.verify();var newer=poolWith(sub2PoolReady,"sub2api",{revision:2,inventory:{targetCount:35}});replyPool(2,newer);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.target==="cpa"&&hook.inventoryDrafts.cpa.targetCount===72&&hook.currentTargetPolicy.targetCount===22,"A completion replaced B's policy or draft");hook.browse("sub2api");hook=renderPool();oldA.setDraft(prev=>({...prev,cooldownMinutes:"99"}));oldA.setInventoryDraft("sub2api",{...credentialPolicy,targetCount:99});savePool(oldA);oldA.check();oldA.reload();oldA.verify();oldA.refresh();assert(requests.length===3,"A-B-A revived retained mutation or read callbacks");replyPool(1,sub2PoolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.target==="sub2api"&&hook.status.revision===2&&hook.currentTargetPolicy.targetCount===35&&hook.draft.cooldownMinutes==="10"&&!hook.inventoryDrafts.sub2api&&hook.inventoryDrafts.cpa.targetCount===72,"late A read or callback corrupted current A/B state");unmount();`)
}

func TestFrontendPoolMonitorTokenChangeRejectsOldReadsWritesAndCallbacks(t *testing.T) {
	for _, write := range []bool{false, true} {
		vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
		if err := vm.Set("pendingWrite", write); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,sub2PoolReady);`)
		frontendPollingRun(t, vm, `hook=renderPool();var previous=hook;if(pendingWrite){hook.setDraft(prev=>({...prev,cooldownMinutes:"31"}));hook=renderPool();previous=hook;savePool(hook);}else hook.refresh();poolOptions={...poolOptions,token:"new-session"};hook=renderPool();hook.reload();replyPool(2,{...poolReady,revision:9});`)
		frontendPollingRun(t, vm, `hook=renderPool();assert(hook.target==="cpa"&&hook.status.revision===9&&!hook.isSaving(),"new session inherited old state or busy lock");previous.setDraft(prev=>({...prev,cooldownMinutes:"99"}));previous.setInventoryDraft("sub2api",{...credentialPolicy,targetCount:99});previous.resetDraft();previous.browse("sub2api");previous.check();previous.reload();previous.verify();previous.refresh();previous.setInventoryActivity(true);savePool(previous);assert(requests.length===3,"old session callback started a request");replyPool(1,pendingWrite?poolAck(1,sub2PoolReady):sub2PoolReady);`)
		frontendPollingRun(t, vm, `hook=renderPool();assert(hook.target==="cpa"&&hook.status.revision===9&&hook.draft.cooldownMinutes==="20"&&!hook.dirty&&!hook.uncertain&&!hook.inventoryBusy&&!hook.isSaving(),"old session completion replaced new state or lock");unmount();`)
	}
}
