package console

import (
	"encoding/json"
	"net/http"
	"testing"
)

// Round-trip the browser's own body through the real handler. An unconfigured
// target can still save a disabled policy. Its empty connection revision is
// omitted in both Go responses, unlike an ordinary configured fixture.
func TestFrontendMonitorDisabledSaveWithoutConnection(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			s, _ := sharedMonitorFixture(t)
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			reply := func(method string, body any) {
				t.Helper()
				r := frontendRequest(s, method, "/api/pool-monitor", body, s.token)
				if r.Code != http.StatusOK {
					t.Fatalf("%s returned HTTP %d", method, r.Code)
				}
				if err := vm.Set("responseText", r.Body.String()); err != nil {
					t.Fatal(err)
				}
				frontendPollingRun(t, vm, `replyPool(requests.length-1, JSON.parse(responseText));`)
			}
			if err := vm.Set("chosen", target); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();`)
			reply(http.MethodGet, nil)
			frontendPollingRun(t, vm, `
hook=renderPool();hook.browse(chosen);hook=renderPool();
assert(!hook.status.targets[chosen].configured && !hook.draft.enabled,"fixture unexpectedly configured");
hook.setDraft(prev=>({...prev,cooldownMinutes:"29"}));hook=renderPool();savePool(hook);
assert(requests.length===2 && requests[1].options.method==="POST","disabled policy could not be saved");
var submittedBody=requests[1].options.body;
`)
			reply(http.MethodPost, json.RawMessage(vm.Get("submittedBody").String()))
			frontendPollingRun(t, vm, `
hook=renderPool();
assert(!hook.uncertain && !hook.dirty && !hook.error && !hook.status.enabled && hook.status.target===chosen &&
  hook.draft.cooldownMinutes==="29" && hook.currentTargetPolicy.configRevision==="" && requests.length===2,
  "successful disabled save was treated as an unknown write");unmount();
`)
		})
	}
}

func TestFrontendMonitorHiddenDraftPreservesOnlyExplicitMasterEdit(t *testing.T) {
	for _, scenario := range []string{"switch-off", "switch-on", "explicit-off", "same-edit"} {
		t.Run(scenario, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			if err := vm.Set("scenario", scenario); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const initial={...poolReady,enabled:scenario!=="switch-on"};
hook.reload();replyPool(0,initial);
`)
			frontendPollingRun(t, vm, `
hook=renderPool();
hook.setDraft(prev=>scenario==="same-edit" ? {...prev,enabled:false}
  : {...prev,cooldownMinutes:"31",enabled:scenario==="explicit-off"?false:prev.enabled});
hook.browse("sub2api");hook=renderPool();
const enabled=scenario==="switch-on"||scenario==="explicit-off";
hook.setDraft(prev=>({...prev,enabled}));hook=renderPool();savePool(hook);
const applied=poolAck(1,initial);
if(scenario==="switch-on") requests[1].reject(new Error("lost response")); else replyPool(1,applied);
`)
			frontendPollingRun(t, vm, `
hook=renderPool();
if(scenario==="switch-on"){assert(hook.uncertain,"lost response was trusted");hook.verify();replyPool(2,applied);}
`)
			frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.conflict && !hook.uncertain && hook.status.enabled===enabled,"active save did not settle");
if(scenario==="explicit-off") assert(!hook.notice.includes("暂停"),"a normal enabled save claimed automation was paused");
if(scenario==="same-edit") assert(!hook.dirty && !hook.targetDrafts.cpa,"a satisfied master-only edit remained dirty");
hook.browse("cpa");hook=renderPool();
assert(hook.draft.enabled===(scenario==="switch-on") && hook.draft.cooldownMinutes===(scenario==="same-edit"?"20":"31"),
  "a hidden relogin edit silently overrode the master or lost an explicit choice");
savePool(hook);
const posts=requests.filter(r=>r.options.method==="POST");
assert(posts.length===2 && JSON.parse(posts[1].options.body).enabled===hook.draft.enabled,"wrong master sent or replayed");
replyPool(requests.length-1,poolAck(requests.length-1,applied));unmount();
`)
		})
	}
}

func TestFrontendMonitorRequiresCompletePolicyAtEveryBoundary(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const malformed=[{preUploadReview:undefined},{preUploadReview:null},{preUploadReview:false},{configRevision:null},
  {sourceScope:""},{cpaCleanupMode:undefined},{sourcePreference:"unknown"},{advanceEnabled:true,lifetimeMinutes:5,leadMinutes:5}];
hook.reload();replyPool(0,poolReady);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();
for(const inventory of malformed){
  let rejected=false;
  try { Insights.validatePoolMonitor(poolWith(poolReady,"cpa",{inventory})); } catch { rejected=true; }
  assert(rejected,"partial policy became a usable draft: "+Object.keys(inventory));
  savePool(hook,{...hook.currentTargetPolicy,...inventory});
  assert(requests.length===1,"partial policy reached the write endpoint");
}
hook.setDraft(prev=>({...prev,cooldownMinutes:"31"}));hook=renderPool();savePool(hook);
const applied=poolAck(1),receipt={...applied.inventoryPolicy};delete receipt.preUploadReview;
replyPool(1,{...applied,inventoryPolicy:receipt});
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.uncertain && hook.dirty,"partial POST receipt confirmed a full save");
hook.verify();replyPool(2,poolWith(applied,"cpa",{inventory:{preUploadReview:null}}));
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.uncertain && hook.dirty && hook.readError,"partial readback cleared pending save");
hook.verify();replyPool(3,applied);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();
assert(!hook.uncertain && !hook.dirty && !hook.readError && requests.filter(r=>r.options.method==="POST").length===1,
  "complete readback did not settle the original submission exactly once");unmount();
`)
}

func TestFrontendMonitorUnifiedSelectionCanRetainInitialRevision(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+`
const off={readable:true,saved:true,busy:false,enabled:false,cleanupEnabled:false,refreshEnabled:false,intervalMinutes:5,revision:0};
const safety={inventory:{selection:{target:"cpa",revision:0},targets:{cpa:off,sub2api:off}}};
const selected={...poolReady,inventoryTarget:"cpa",inventoryTargetRevision:0,safety};
for(const version of [2,3])assert(!Insights.validatePoolMonitor({...selected,version}).safety.saveBlocked,
  "valid named unified target at revision zero permanently blocked the editor");
for(const change of [{version:1},{inventoryTarget:"sub2api"},{inventoryTargetRevision:1},{target:"sub2api"}])
  assert(Insights.validatePoolMonitor({...selected,...change}).safety.saveBlocked,"legacy or contradictory selection accepted");
`)
}

func TestFrontendMonitorCPASavesBindOriginalConnectionRevision(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const initial={...poolReady,version:2,cpaRevision:0};
hook.reload();replyPool(0,initial);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"31"}));hook=renderPool();savePool(hook);
assert(JSON.parse(requests[1].options.body).cpaRevision===0,"migration dropped the initial CPA connection revision");
const correct=poolAck(1,initial);replyPool(1,{...correct,cpaRevision:1});
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.uncertain&&hook.dirty,"a different connection confirmed the original CPA transaction");
hook.verify();replyPool(2,correct);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.uncertain&&!hook.dirty,"exact CPA connection readback did not settle");
hook.setDraft(prev=>({...prev,cooldownMinutes:"32"}));hook.browse("sub2api");hook=renderPool();
hook.refresh();replyPool(3,{...correct,cpaRevision:2});
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.conflict,"CPA revision change blocked an unrelated target");
savePool(hook);assert(!Object.hasOwn(JSON.parse(requests[4].options.body),"cpaRevision"),"Sub2API sent a CPA binding");
const applied=poolAck(4,{...correct,cpaRevision:2});replyPool(4,applied);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.browse("cpa");hook=renderPool();savePool(hook);
assert(hook.targetConflict&&hook.draft.cooldownMinutes==="32"&&requests.length===5,"hidden CPA draft silently adopted another connection");
hook.reload();replyPool(5,applied);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();savePool(hook);assert(JSON.parse(requests[6].options.body).cpaRevision===2,"explicit reload failed to replace CPA binding");
replyPool(6,poolAck(6,applied));unmount();
`)
}

func TestFrontendMonitorOlderStatusWithoutCPAConnectionRevision(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const legacy={...poolReady};delete legacy.cpaRevision;hook.reload();replyPool(0,legacy);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.setDraft(prev=>({...prev,enabled:false}));hook=renderPool();savePool(hook);
assert(!Object.hasOwn(JSON.parse(requests[1].options.body),"cpaRevision"),"invented an unknown CPA revision");
replyPool(1,poolAck(1,legacy));
`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&!hook.dirty,"legacy response lost compatibility");unmount();`)
}
