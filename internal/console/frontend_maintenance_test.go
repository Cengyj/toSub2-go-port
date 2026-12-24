package console

import "testing"

const maintenanceHarness = `
var maintenanceOptions={token:"A",enabled:true,active:true};
function renderMaintenance(){hookCursor=0;const value=Insights.useMaintenance(maintenanceOptions);for(const run of effectQueue.splice(0))run();return value;}
function maintenanceSnapshot(enabled=false,revision=0,uncertain=false){return {schema:1,revision,enabled,uncertain,activeRequests:0,jobs:{admissionPaused:enabled,queued:0,running:0,queries:0,accountChanges:0,drained:true},insights:0,probes:0,sms:0,recycleRunning:false,inventory:0,pipeline:0,drained:enabled&&!uncertain};}
`

func TestFrontendMaintenanceUnknownTakesPriorityOverConflict(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/maintenance.js")
	frontendPollingRun(t, vm, maintenanceHarness+`renderMaintenance();`)
	frontendPollingRun(t, vm, `ok(requests[0],maintenanceSnapshot());`)
	frontendPollingRun(t, vm, `
var hook=renderMaintenance();hook.change(true);
requests[1].resolve({ok:false,status:409,json:async()=>({code:"MAINTENANCE_CONFLICT",outcome:"failed",uncertain:true})});
`)
	frontendPollingRun(t, vm, `
hook=renderMaintenance();hook.change(true);
assert(!hook.canChange&&hook.verificationRequired&&hook.error.includes("未确认")&&!hook.error.includes("未应用"),"unknown result was presented as a refusal");
assert(requests.length===2,"replayed uncertain change");hook.reload();ok(requests[2],maintenanceSnapshot(true,1));
`)
	frontendPollingRun(t, vm, `hook=renderMaintenance();assert(hook.canChange&&hook.status.enabled&&requests.length===3,"readback failed to recover");unmount();`)
}

func TestFrontendMaintenanceUnknownWriteNeedsExplicitReadback(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/maintenance.js")
	frontendPollingRun(t, vm, maintenanceHarness+`renderMaintenance();`)
	frontendPollingRun(t, vm, `assert(requests.length===1&&!requests[0].options.method,"maintenance mount mutated state");ok(requests[0],maintenanceSnapshot());`)
	frontendPollingRun(t, vm, `var maintenance=renderMaintenance(),oldChange=maintenance.change;oldChange(true);oldChange(true);assert(requests.length===2,"maintenance double submit");requests[1].reject(new Error("lost response"));`)
	frontendPollingRun(t, vm, `oldChange(true);maintenance=renderMaintenance();assert(maintenance.verificationRequired&&!maintenance.canChange&&requests.length===2,"maintenance unknown replayed");fire(3000);`)
	frontendPollingRun(t, vm, `ok(requests[2],maintenanceSnapshot(true,1));`)
	frontendPollingRun(t, vm, `maintenance=renderMaintenance();assert(maintenance.verificationRequired&&!maintenance.canChange,"passive poll cleared explicit verification barrier");maintenance.reload();maintenance.reload();assert(requests.length===4,"explicit read duplicated");ok(requests[3],maintenanceSnapshot(true,1));`)
	frontendPollingRun(t, vm, `maintenance=renderMaintenance();assert(!maintenance.verificationRequired&&maintenance.canChange&&maintenance.status.drained,"explicit read failed to settle actual state");maintenance.change(false);assert(JSON.parse(requests[4].options.body).revision===1,"exit used stale revision");ok(requests[4],maintenanceSnapshot(false,2));`)
	frontendPollingRun(t, vm, `maintenance=renderMaintenance();assert(!maintenance.status.enabled&&!maintenance.status.drained&&requests.filter(r=>r.options.method==="POST").length===2,"exit replayed or claimed drained while open");unmount();assert(timers.size===0,"maintenance leaked timers");`)
}

func TestFrontendMaintenanceSuspendsReadPollingAndRejectsOldToken(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/maintenance.js")
	frontendPollingRun(t, vm, maintenanceHarness+`renderMaintenance();`)
	frontendPollingRun(t, vm, `ok(requests[0],maintenanceSnapshot());`)
	frontendPollingRun(t, vm, `var previous=renderMaintenance();document.hidden=true;fireEvent("document:visibilitychange");assert(timers.size===0,"hidden maintenance page kept polling");maintenanceOptions={...maintenanceOptions,token:"B"};renderMaintenance();maintenanceOptions={...maintenanceOptions,token:"A"};renderMaintenance();previous.change(true);previous.reload();assert(requests.length===1,"old token handler dispatched");document.hidden=false;fireEvent("document:visibilitychange");`)
	frontendPollingRun(t, vm, `assert(requests.length===2&&!requests[1].options.method,"visibility restore issued mutation");navigator.onLine=false;fireEvent("window:offline");assert(requests[1].options.signal.aborted,"offline did not cancel read");unmount();assert(timers.size===0,"unmount leaked polling");`)
}

func TestFrontendMaintenanceRejectsIncompleteSnapshot(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/maintenance.js")
	frontendPollingRun(t, vm, maintenanceHarness+`renderMaintenance();`)
	frontendPollingRun(t, vm, `ok(requests[0],{schema:1,revision:1,enabled:true,uncertain:false,drained:true});`)
	frontendPollingRun(t, vm, `var maintenance=renderMaintenance();assert(!maintenance.canChange&&!maintenance.status&&maintenance.error.includes("不完整"),"partial state was accepted as drained");unmount();`)
}

func TestFrontendMaintenanceDrainRequiresEveryActivityToStop(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/maintenance.js")
	frontendPollingRun(t, vm, maintenanceHarness+`
const validate=Insights.validateMaintenanceStatus, invalid=value=>{let threw=false;try{validate(value)}catch{threw=true}assert(threw,"accepted contradictory maintenance state "+JSON.stringify(value))};
const jobs=["queued","running","queries","accountChanges"], counts=["activeRequests","insights","probes","sms","inventory","pipeline"];
for(let mask=0;mask<2048;mask++){
  const state=maintenanceSnapshot(true,7);
  jobs.forEach((key,i)=>state.jobs[key]=(mask>>i)&1);
  state.jobs.drained=!(mask&15);
  counts.forEach((key,i)=>state[key]=(mask>>(4+i))&1);
  state.recycleRunning=!!(mask&1024);
  if(mask)invalid(state);else assert(validate(state).drained,"idle drain receipt rejected");
  // A CLI work lease may block draining even with every local counter idle.
  state.drained=false;assert(!validate(state).drained,"browser inferred a drain without server confirmation");
}
for(const patch of [{enabled:false},{uncertain:true},{revision:0},{error:"unavailable"},{ok:false},{outcome:"failed"},{outcome:"unknown"}])invalid({...maintenanceSnapshot(true,1),...patch});
for(const drainUnavailable of [true,"false",null,1])invalid({...maintenanceSnapshot(true,1),drainUnavailable});
invalid({...maintenanceSnapshot(false,2),drainUnavailable:true});
const noLease=validate({...maintenanceSnapshot(true,1),drainUnavailable:true,drained:false});
assert(noLease.enabled&&!noLease.drained&&!noLease.uncertain,"lease failure hid the confirmed maintenance setting");
for(const key of ["inventory","pipeline"])for(const value of [null,"0",false,-1,1.5,Number.MAX_SAFE_INTEGER+1])invalid({...maintenanceSnapshot(true,1),[key]:value});
for(const patch of [{admissionPaused:false},{admissionPaused:null},{queued:1},{running:1},{queries:1},{accountChanges:1},{drained:false}]){
  const current=maintenanceSnapshot(true,1);Object.assign(current.jobs,patch);invalid(current);
}
const legacy=maintenanceSnapshot(true,1);delete legacy.pipeline;
assert(validate(legacy).drained,"inventory-only schema 1 rejected");invalid({...legacy,inventory:1});
delete legacy.inventory;assert(validate(legacy).drained,"pre-inventory schema 1 rejected");invalid({...legacy,activeRequests:1});
assert(validate(maintenanceSnapshot(true,0,true)).uncertain,"a failed first pause must support explicit reconfirmation");
`)
}

func TestFrontendMaintenanceWriteChecksExactAcknowledgementBeforeAdoption(t *testing.T) {
	for _, tc := range []struct{ name, patch string }{
		{"stale", "revision:0"}, {"jump", "revision:7"}, {"error", "error:'unavailable'"}, {"refused", "ok:false"},
		{"contradiction", "outcome:'unknown'"}, {"active", "pipeline:1"}, {"unconfirmed", "uncertain:true,drained:false"},
		{"conflict", "code:'MAINTENANCE_CONFLICT'"}, {"storage", "code:'MAINTENANCE_UNAVAILABLE'"}, {"unknown", "code:'MAINTENANCE_UNCERTAIN'"},
		{"opposite", "enabled:false,jobs:maintenanceSnapshot().jobs,drained:false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/maintenance.js")
			frontendPollingRun(t, vm, maintenanceHarness+`renderMaintenance();`)
			frontendPollingRun(t, vm, `ok(requests[0],maintenanceSnapshot());`)
			frontendPollingRun(t, vm, `
var hook=renderMaintenance(),result,oldChange=hook.change;hook.change(true).then(ok=>result=ok);
ok(requests[1],{...maintenanceSnapshot(true,1),`+tc.patch+`});
`)
			frontendPollingRun(t, vm, `
hook=renderMaintenance();assert(result===false&&hook.verificationRequired&&!hook.canChange&&hook.status.revision===0&&!hook.status.enabled,"contradictory POST became authoritative");
oldChange(true);assert(requests.length===2,"unverified POST was replayed");hook.reload();ok(requests[2],maintenanceSnapshot(true,1));
`)
			frontendPollingRun(t, vm, `hook=renderMaintenance();assert(hook.canChange&&hook.status.revision===1&&hook.status.drained,"bad response poisoned explicit recovery");unmount();`)
		})
	}
}

func TestFrontendMaintenanceStaleHandlersAndIncompletePollCannotAuthorizeChanges(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/maintenance.js")
	frontendPollingRun(t, vm, maintenanceHarness+`renderMaintenance();`)
	frontendPollingRun(t, vm, `ok(requests[0],maintenanceSnapshot());`)
	frontendPollingRun(t, vm, `var previous=renderMaintenance();fire(3000);`)
	frontendPollingRun(t, vm, `ok(requests[1],maintenanceSnapshot(true,1));`)
	frontendPollingRun(t, vm, `
previous.change(true);assert(requests.length===2,"old handler rebound to a policy the user had not seen");
var current=renderMaintenance(),withoutPipeline=maintenanceSnapshot(true,1);delete withoutPipeline.pipeline;
fire(3000);
`)
	frontendPollingRun(t, vm, `ok(requests[2],withoutPipeline);`)
	frontendPollingRun(t, vm, `
var hook=renderMaintenance();assert(hook.error&&!hook.canChange&&hook.status.pipeline===0,"partial poll silently downgraded the last good authority");
current.change(false);assert(requests.length===3,"obsolete callback authorized a change after read failure");
hook.reload();ok(requests[3],{...maintenanceSnapshot(true,1),pipeline:1,drained:false});
`)
	frontendPollingRun(t, vm, `
hook=renderMaintenance();assert(hook.canChange&&!hook.error&&!hook.status.drained,"a valid busy state was treated as unverified");
hook.change(false);assert(JSON.parse(requests[4].options.body).revision===1,"fresh change used the wrong revision");ok(requests[4],maintenanceSnapshot(false,2));
`)
	frontendPollingRun(t, vm, `hook=renderMaintenance();assert(hook.canChange&&!hook.status.enabled,"confirmed exit remained blocked");unmount();`)
}

func TestFrontendMaintenanceTimeoutAndOldPollCannotReplaceConfirmedState(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/maintenance.js")
	frontendPollingRun(t, vm, maintenanceHarness+`renderMaintenance();`)
	frontendPollingRun(t, vm, `ok(requests[0],maintenanceSnapshot());`)
	frontendPollingRun(t, vm, `var hook=renderMaintenance();fire(3000);`)
	frontendPollingRun(t, vm, `hook.change(true);ok(requests[2],{...maintenanceSnapshot(true,1),inventory:1,drained:false});`)
	frontendPollingRun(t, vm, `requests[1].reject(new Error("obsolete poll"));`)
	frontendPollingRun(t, vm, `
hook=renderMaintenance();assert(!hook.error&&hook.status.enabled&&!hook.status.drained&&hook.canChange,"old poll failure displaced a valid busy acknowledgement");
hook.change(false);fire(15000);
`)
	frontendPollingRun(t, vm, `
hook=renderMaintenance();assert(hook.verificationRequired&&requests[3].options.signal.aborted,"timeout did not fence an unacknowledged change");
ok(requests[3],maintenanceSnapshot(false,2));hook.reload();ok(requests[4],maintenanceSnapshot(false,1));
`)
	frontendPollingRun(t, vm, `
hook=renderMaintenance();assert(!hook.canChange&&hook.verificationRequired&&hook.status.enabled,"same-revision contradiction or late write released the verification barrier");
hook.reload();ok(requests[5],maintenanceSnapshot(false,2));
`)
	frontendPollingRun(t, vm, `hook=renderMaintenance();assert(hook.canChange&&!hook.status.enabled&&requests.filter(r=>r.options.method==="POST").length===2,"readback replayed a change or did not recover");unmount();`)
}

func TestFrontendMaintenanceConnectionChangeRetiresPendingWrite(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/maintenance.js")
	frontendPollingRun(t, vm, maintenanceHarness+`renderMaintenance();`)
	frontendPollingRun(t, vm, `ok(requests[0],maintenanceSnapshot());`)
	frontendPollingRun(t, vm, `
var old=renderMaintenance(),result;old.change(true).then(ok=>result=ok);
maintenanceOptions={...maintenanceOptions,token:"B"};renderMaintenance();
`)
	frontendPollingRun(t, vm, `
assert(requests[1].options.signal.aborted&&result===false,"unresponsive old transport retained its pending change");
ok(requests[2],maintenanceSnapshot());ok(requests[1],maintenanceSnapshot(true,1));
`)
	frontendPollingRun(t, vm, `
const next=renderMaintenance();assert(!next.status.enabled&&next.canChange&&!next.verificationRequired,"old connection published into the new session");
unmount();assert(timers.size===0,"pending maintenance timer leaked across sessions");
`)
}

func TestFrontendMaintenanceDisplaysIndependentActivityAndPendingExit(t *testing.T) {
	vm := frontendInsightsVM(t, "components/maintenance.jsx")
	frontendPollingRun(t, vm, maintenanceHarness+`
{
const state=maintenanceSnapshot(true,5);
let maintenance={enabled:true,status:state,canChange:true};
const view=()=>content(renderComponent("MaintenanceSettings",{maintenance}));
assert(view().includes("当前工作已排空"),"confirmed drain hidden");
maintenance={enabled:true,canChange:true,status:{...state,drained:false,drainUnavailable:true}};
assert(view().includes("无法核实排空")&&view().includes("退出维护并恢复准入")&&!view().includes("等待已受理工作排空"),"lease failure looked like running work or blocked exit");
maintenance={enabled:true,status:state,canChange:true};
maintenance={...maintenance,saving:true,canChange:false};assert(!view().includes("当前工作已排空"),"in-flight exit continued to claim a drain");
maintenance={enabled:true,canChange:true,status:{...state,drained:false,inventory:2,pipeline:1,insights:3,jobs:{...state.jobs,drained:false,queries:1,accountChanges:4}}};
const busy=view();assert(busy.includes("库存 2")&&busy.includes("号池巡检 1")&&busy.includes("账号变更 4")&&busy.includes("用量查询 3")&&busy.includes("查询占用 1")&&!busy.includes("当前工作已排空"),"independent activity was hidden or the same query counted twice");
delete maintenance.status.pipeline;delete maintenance.status.inventory;
assert(!view().includes("库存 0")&&!view().includes("号池巡检 0"),"legacy response invented idle counters");unmount();
}
`)
}
