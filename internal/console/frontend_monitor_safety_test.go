package console

import "testing"

func TestFrontendMonitorWriteNeedsMatchingAcknowledgement(t *testing.T) {
	for name, patch := range map[string]string{
		"old revision": "ack.revision=1", "unexpected revision": "ack.revision=3", "different target": `ack.target="sub2api"`,
		"wrong cooldown": "ack.automationPolicies.cpa.cooldownMinutes=5", "missing automation": "delete ack.automationPolicies.cpa.excludedPlanTypes",
		"wrong inventory": "ack.inventoryPolicies.cpa.targetCount++", "missing source priority": "delete ack.inventoryPolicies.cpa.sourcePreference",
		"wrong receipt target": `ack.inventoryPolicyTarget="sub2api"`, "missing receipt": "delete ack.inventoryPolicy",
		"unconfirmed": "ack.uncertain=true", "unverified state": `ack.safety={reason:"untrusted-private-text"}`,
		"uncertain string": `ack.uncertain="true"`, "uncertain null": "ack.uncertain=null",
		"other target automation": "ack.automationPolicies.sub2api.autoReloginEnabled=false",
		"other target inventory":  "ack.inventoryPolicies.sub2api.cleanupEnabled=false",
		"other target revision":   "ack.inventoryPolicies.sub2api.revision++",
	} {
		t.Run(name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
			frontendPollingRun(t, vm, `hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"19"}));hook=renderPool();savePool(hook);var correct=poolAck(1,poolReady),ack=JSON.parse(JSON.stringify(correct));`+patch+`;replyPool(1,ack);`)
			frontendPollingRun(t, vm, `hook=renderPool();assert(hook.uncertain&&hook.dirty&&hook.draft.cooldownMinutes==="19"&&hook.status.revision===1,"HTTP 200 discarded an unconfirmed draft");hook.check();savePool(hook);hook.browse("sub2api");hook=renderPool();assert(hook.target==="sub2api"&&hook.uncertain&&requests.length===2,"browsing replayed mutation");hook.verify();replyPool(2,{...correct,safety:{reason:"untrusted-private-text"}});`)
			frontendPollingRun(t, vm, `hook=renderPool();assert(hook.uncertain&&hook.dirty&&hook.status.safety.saveBlocked&&!hook.status.safety.warning.includes("untrusted"),"malformed confirmation trusted");hook.browse("cpa");hook=renderPool();hook.verify();replyPool(3,correct);`)
			frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&!hook.dirty&&hook.status.revision===2&&requests.filter(r=>r.options.method==="POST").length===1,"verification replayed write or failed to settle");unmount();`)
		})
	}
}

func TestFrontendMonitorKnownCPARevisionCannotDisappear(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
for(const patch of [{cpaRevision:-1},{cpaRevision:0.1},{cpaRevision:"1"},{cpaRevision:null},
    {cpaRevision:Number.MAX_SAFE_INTEGER+1},{uncertain:0},{uncertain:"false"},{uncertain:null}]){
 let refused=false;
 try{ Insights.validatePoolMonitor({...poolReady,...patch}); }catch{ refused=true; }
 assert(refused,"invalid response weakened current monitor guards");
}
hook.reload();replyPool(0,poolReady);
`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.refresh();const degraded={...poolReady};delete degraded.cpaRevision;replyPool(1,degraded);`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"21"}));hook=renderPool();savePool(hook);
assert(hook.readError&&hook.status.cpaRevision===1&&requests.length===2,"known CPA version silently downgraded");
hook.verify();replyPool(2,{...poolReady,cpaRevision:-1});
`)
	frontendPollingRun(t, vm, `
hook=renderPool();savePool(hook);assert(hook.readError&&hook.dirty&&requests.length===3,"invalid CPA revision erased protection or draft");
hook.verify();replyPool(3,poolReady);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();savePool(hook);assert(!hook.readError&&JSON.parse(requests[4].options.body).cpaRevision===1,"verified CPA version not used");
replyPool(4,poolAck(4));unmount();
`)
}

func TestFrontendMonitorOtherConnectionDriftKeepsItsOwnDraftConflict(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"29"}));hook.browse("sub2api");hook=renderPool();savePool(hook);
const changed=poolWith(poolAck(1),"cpa",{inventory:{configRevision:"another-connection"},cpaRevision:2});
replyPool(1,changed);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.uncertain&&!hook.activeDirty&&hook.notice.includes("读回确认"),"independent connection drift invalidated a policy save");
hook.browse("cpa");hook=renderPool();savePool(hook);
assert(hook.targetConflict&&hook.draft.cooldownMinutes==="29"&&requests.length===2,"other draft silently rebased after a connection change");unmount();
`)
}

func TestFrontendMonitorOfflineAfterExplicitReadBlocksMutations(t *testing.T) {
	for _, timing := range []string{"during", "after"} {
		t.Run(timing, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			if err := vm.Set("timing", timing); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
poolOptions={...poolOptions,active:true};hook=renderPool();
function disconnect(){navigator.onLine=false;fireEvent("window:offline");}
`)
			frontendPollingRun(t, vm, `replyPool(0,poolReady);`)
			frontendPollingRun(t, vm, `hook=renderPool();hook.refresh();if(timing==="during")disconnect();replyPool(1,poolReady);`)
			frontendPollingRun(t, vm, `
if(timing==="after")disconnect();
hook=renderPool();hook.check();savePool(hook);
assert(hook.readError.includes("离线")&&requests.length===2,"manual refresh suppressed a later availability failure");
navigator.onLine=true;fireEvent("window:online");hook.check();
`)
			frontendPollingRun(t, vm, `
assert(requests.length===3&&!requests[2].options.method,"reconnection replayed a mutation");replyPool(2,poolReady);
`)
			frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.readError,"a fresh online read failed to clear the offline warning");hook.check();
assert(requests.length===4&&requests[3].url==="/api/pool-monitor/check","explicit check did not resume");replyPool(3,poolCheckAck(poolReady));unmount();
`)
		})
	}
}

func TestFrontendMonitorInterlockPresentation(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const off={readable:true,saved:false,busy:false,enabled:false,cleanupEnabled:false,refreshEnabled:false,intervalMinutes:5,revision:0};
const inventory={selection:{target:"cpa",revision:1},targets:{cpa:{...off,saved:true,revision:4,cleanupEnabled:true},sub2api:off}};
hook.reload();replyPool(0,{...poolReady,inventoryTarget:"cpa",inventoryTargetRevision:1,safety:{reason:"maintenance",inventory}});
`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.status.safety.warning.includes("维护")&&!hook.status.safety.saveBlocked&&hook.status.safety.targets.cpa.cleanupEnabled,"interlock lost independent switch or local message");hook.check();hook.refresh();assert(requests.length===2&&!requests[1].options.method,"paused check submitted");replyPool(1,{...poolReady,inventoryTarget:"cpa",inventoryTargetRevision:1,safety:{reason:"account_unconfirmed",saveBlocked:true,inventory}});`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.status.safety.saveBlocked&&hook.status.safety.warning.includes("阻止保存"),"disk drift not visible");hook.setDraft(prev=>({...prev,cooldownMinutes:"15"}));hook=renderPool();savePool(hook);hook.check();assert(requests.length===2,"disk drift allowed stale write");unmount();`)
}

func TestFrontendMonitorPipelineBlocksWritesUntilAllChildrenSettle(t *testing.T) {
	for _, state := range []string{"queued", "running", "waiting_input", "finalizing", "attention"} {
		t.Run(state, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			if err := vm.Set("childState", state); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,{...poolReady,pipeline:{revision:1,available:true,active:childState!=="attention",saveBlocked:true,target:"cpa",phase:"repair",state:childState,children:[{childId:"original-child",jobId:"original-job",purpose:"automatic_relogin",state:childState,settled:false,persistenceConfirmed:false}]}});`)
			frontendPollingRun(t, vm, `hook=renderPool();hook.browse("sub2api");hook=renderPool();savePool(hook);hook.check();assert(requests.length===1&&hook.status.pipeline.children[0].childId==="original-child"&&hook.status.pipeline.saveBlocked,"target browsing bypassed unfinished child or lost original identity");unmount();`)
		})
	}
}

func TestFrontendMonitorBrowsingStopsRetainedCallbacks(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();const previous=hook;previous.browse("sub2api");previous.check();previous.setDraft(prev=>({...prev,enabled:false}));savePool(previous);hook=renderPool();assert(requests.length===1&&!hook.configurationDirty&&hook.selectionDirty&&hook.draft.enabled,"old target callbacks changed rules or submitted");hook.setDraft(prev=>({...prev,cooldownMinutes:"31"}));hook=renderPool();previous.reload();previous.verify();assert(requests.length===1,"old target verification started a read");hook.refresh();hook.resetDraft();hook=renderPool();assert(!hook.dirty&&hook.target==="cpa","in-flight GET blocked navigation discard");replyPool(1,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.dirty&&requests.length===2,"reading restored discarded draft or submitted");unmount();`)
}

func TestFrontendMonitorKnownGuardSurvivesPartialResponses(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`const off={readable:true,saved:false,busy:false,enabled:false,cleanupEnabled:false,refreshEnabled:false,intervalMinutes:5,revision:0};const targets={sub2api:off,cpa:off};hook.reload();replyPool(0,{...poolReady,safety:{reason:"account_unconfirmed",saveBlocked:true,inventory:{selection:null,targets}}});`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.status.safety.warning,"unreadable safety looked normal");hook.setDraft(prev=>({...prev,cooldownMinutes:"29"}));hook.refresh();replyPool(1,{...poolReady,safety:{}});`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.status.safety.saveBlocked,"partial guard accepted");hook.reload();replyPool(2,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.dirty&&hook.draft.cooldownMinutes==="29"&&hook.status.safety.saveBlocked&&hook.readError,"missing guard silently discarded draft");savePool(hook);hook.check();assert(requests.length===3,"degraded reads permitted write");unmount();`)
}

func TestFrontendMonitorInvalidReadCannotVerifyUnknownSave(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.setDraft(prev=>({...prev,enabled:false}));hook=renderPool();savePool(hook);var committed=poolAck(1,poolReady);requests[1].reject(new Error("lost"));`)
	for i, value := range []string{"null", "undefined"} {
		if err := vm.Set("requestIndex", i+2); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, `hook=renderPool();hook.verify();replyPool(requestIndex,poolWith(committed,"cpa",{automation:{excludedPlanTypes:`+value+`}}));`)
		frontendPollingRun(t, vm, `hook=renderPool();assert(hook.uncertain&&hook.dirty&&!hook.draft.enabled&&hook.status.revision===1&&hook.status.automationPolicies.cpa.excludedPlanTypes.join()==="plus"&&hook.readError,"partial GET cleared unknown result or exclusions");savePool(hook);hook.check();assert(requests.length===requestIndex+1,"invalid verification permitted replay");`)
	}
	frontendPollingRun(t, vm, `unmount();`)
}
