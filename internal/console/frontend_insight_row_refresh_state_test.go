package console

import (
	"strconv"
	"testing"
)

func TestFrontendInsightRowRefreshUsesProjectedFlightActivity(t *testing.T) {
	for _, test := range []struct {
		name, fields, expected string
	}{
		{"active terminal", `refreshState:"active",lastAttempt:{status:"success"}`, "执行中 1 个"},
		{"active cancelled", `refreshState:"active",lastAttempt:{status:"cancelled"}`, "执行中 1 个"},
		{"active new grant", `refreshState:"active",lastAttempt:{status:"never"}`, "执行中 1 个"},
		{"queued new grant", `refreshState:"queued",lastAttempt:{status:"never"}`, "排队 1 个"},
		{"missing activity projection", `lastAttempt:{status:"running"}`, "不可查询 1 个"},
		{"missing queue projection", `lastAttempt:{status:"pending"}`, "不可查询 1 个"},
	} {
		t.Run(test.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountInsights.js")
			frontendPollingRun(t, vm, `var hook=renderHook(options),error;var row={...observedAccount("one"),...observationProof("one"),canQuery:false,usage:{observedAt:"2026-11-02T12:00:00Z",windows:[{usedPercent:37}]},`+test.fields+`};var before=JSON.stringify(row);`)
			frontendPollingRun(t, vm, `ok(requests[0],config);ok(requests[1],{snapshots:{one:row}});ok(requests[2],availableRefreshStatus());`)
			frontendPollingRun(t, vm, `hook=renderHook(options);hook.submit(["one"]).catch(value=>error=value);`)
			frontendPollingRun(t, vm, `
assert(error?.message.includes(`+strconv.Quote(test.expected)+`),"row action ignored actual flight state: "+error?.message);
assert(!requests.some(request=>request.options.method==="POST"),"live or queued row submitted duplicate work");
assert(JSON.stringify(hook.snapshots.one)===before,"row eligibility changed the historical observation");
unmount();assert(timers.size===0,"row eligibility leaked polling timers");
`)
		})
	}
}

func TestFrontendInsightRowEligibleProjectionOverridesOldAttemptAndCooldown(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, `
var hook=renderHook(options),error,receipt,duplicate;
var row={...observedAccount("one"),...observationProof("one"),canQuery:true,refreshState:"eligible",lastAttempt:{status:"running"},nextAllowedAt:new Date(Date.now()+60000).toISOString(),usage:{observedAt:"2026-11-02T12:00:00Z",windows:[{usedPercent:0},{usedPercent:73}]}};var before=JSON.stringify(row);
`)
	frontendPollingRun(t, vm, `ok(requests[0],config);ok(requests[1],{snapshots:{one:row}});ok(requests[2],availableRefreshStatus());`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);hook.submit(["one"]).then(value=>receipt=value).catch(value=>error=value);hook.submit(["one"]).then(value=>duplicate=value);
var writes=requests.filter(request=>request.options.method==="POST");
assert(writes.length===1&&JSON.stringify(JSON.parse(writes[0].options.body))===JSON.stringify({ids:["one"],...observationVersions(["one"])}),"eligible projection was blocked by obsolete attempt or cooldown");
ok(writes[0],{queryId:"synthetic-row",accepted:["one"],merged:[],skipped:[]});
`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);hook.submit(["one"]);
assert(!error&&receipt.accepted[0]==="one"&&duplicate===null&&hook.refreshPending,"row refresh lost admission or reconciliation guard");
assert(requests.filter(request=>request.options.method==="POST").length===1,"projected eligibility bypassed fresh-status reconciliation");
assert(JSON.stringify(hook.snapshots.one)===before,"refresh replaced cached values or observation time");
unmount();assert(timers.size===0,"accepted row refresh leaked resources");
`)
}

func TestFrontendInsightRowProjectedUnavailableAndUnknownFailClosed(t *testing.T) {
	for _, test := range []struct {
		name, fields, expected string
	}{
		{"projected cooldown without deadline", `canQuery:true,refreshState:"coolingDown",lastAttempt:{status:"running"}`, "冷却 1 个"},
		{"projected cooldown elapsed deadline", `canQuery:true,refreshState:"coolingDown",nextAllowedAt:"2000-01-01T00:00:00Z"`, "冷却 1 个"},
		{"projected unavailable", `canQuery:true,refreshState:"unavailable",lastAttempt:{status:"running"}`, "不可查询 1 个"},
		{"unknown projection", `canQuery:true,refreshState:"synthetic-future-state"`, "不可查询 1 个"},
		{"empty projection", `canQuery:true,refreshState:""`, "不可查询 1 个"},
		{"null projection", `canQuery:true,refreshState:null`, "不可查询 1 个"},
		{"eligible without permission", `canQuery:false,refreshState:"eligible"`, "不可查询 1 个"},
		{"eligible without known permission", `refreshState:"eligible"`, ""},
		{"eligible with null permission", `canQuery:null,refreshState:"eligible"`, ""},
		{"eligible with string permission", `canQuery:"true",refreshState:"eligible"`, ""},
		{"missing projection", `canQuery:true`, "不可查询 1 个"},
		{"missing cooldown projection", `canQuery:true,nextAllowedAt:new Date(Date.now()+60000).toISOString()`, "不可查询 1 个"},
	} {
		t.Run(test.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountInsights.js")
			frontendPollingRun(t, vm, `var hook=renderHook(options),error;var row={...observedAccount("one"),...observationProof("one"),`+test.fields+`};var before=JSON.stringify(row);`)
			frontendPollingRun(t, vm, `ok(requests[0],config);ok(requests[1],{snapshots:{one:row}});ok(requests[2],availableRefreshStatus());`)
			frontendPollingRun(t, vm, `hook=renderHook(options);hook.submit(["one"]).catch(value=>error=value);`)
			frontendPollingRun(t, vm, `
assert(error?.message&&(!`+strconv.Quote(test.expected)+`||error.message.includes(`+strconv.Quote(test.expected)+`)),"row action did not respect projected eligibility: "+error?.message);
assert(!requests.some(request=>request.options.method==="POST"),"unavailable, unknown or denied row submitted refresh");
hook=renderHook(options);assert(!hook.actionBusy&&!hook.refreshPending&&JSON.stringify(hook.snapshots.one)===before,"blocked row invented admission or changed its permission evidence");
unmount();assert(timers.size===0,"blocked row leaked resources");
`)
		})
	}
}

func TestFrontendInsightRowProjectionRequiresCurrentStatusAuthority(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	// An action matching the current selection requires that selection's status.
	// A different row scope uses independently verified snapshots instead.
	frontendPollingRun(t, vm, `options={...options,selectedIds:["one"]};var hook=renderHook(options),errors=[];var row={...observedAccount("one"),...observationProof("one"),canQuery:true,refreshState:"eligible"};`)
	frontendPollingRun(t, vm, `ok(requests[0],config);ok(requests[1],{snapshots:{one:row}});`)
	frontendPollingRun(t, vm, `hook=renderHook(options);hook.submit(["one"]).catch(error=>errors.push(error));`)
	frontendPollingRun(t, vm, `
assert(requests[2].url==="/api/account-insights/status?ids=one","selection fixture did not request its own authority");
assert(hook.selectedRefreshControl.disabled&&hook.selectedRefreshControl.phase==="checking"&&errors.length===1&&!requests.some(request=>request.options.method==="POST"),"row projection bypassed unread selected-scope status");
requests[2].resolve({ok:false,status:503,json:async()=>({error:"synthetic status failure"})});
`)
	frontendPollingRun(t, vm, `hook=renderHook(options);hook.submit(["one"]).catch(error=>errors.push(error));`)
	frontendPollingRun(t, vm, `
assert(hook.selectedRefreshControl.disabled&&hook.selectedRefreshControl.phase==="unknown"&&errors.length===2&&!requests.some(request=>request.options.method==="POST"),"row projection bypassed failed selected-scope status verification");
assert(hook.snapshots.one.canQuery===true&&!hook.actionBusy&&!hook.refreshPending,"failed scoped authority erased history or invented admission");
unmount();assert(timers.size===0,"unknown row authority leaked timers");
`)
}

func TestFrontendInsightRowVerifiedSnapshotKeepsIndependentGlobalScope(t *testing.T) {
	for _, global := range []string{"unread", "failed", "unavailable"} {
		t.Run(global, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountInsights.js")
			if err := vm.Set("globalRead", global); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
options={...options,subjects:[observedAccount("one")]};
var hook=renderHook(options),receipt,error;
var row={...observedAccount("one"),...observationProof("one"),authorizationMethod:"chatgpt",canQuery:true,refreshState:"eligible",usage:{observedAt:"2026-11-02T12:00:00Z",windows:[{usedPercent:0}]}};
`)
			frontendPollingRun(t, vm, `
ok(requests[0],config);ok(requests[1],{snapshots:{one:row}});
if(globalRead==="failed")requests[2].resolve({ok:false,status:503,json:async()=>({error:"synthetic unrelated global failure"})});
if(globalRead==="unavailable")ok(requests[2],{...availableRefreshStatus(),refreshAvailable:false,refresh:null,lastError:"synthetic unrelated global failure"});
`)
			frontendPollingRun(t, vm, `
hook=renderHook(options);
assert(hook.refreshSummary.disabled&&hook.refreshSummary.phase===(globalRead==="unread"?"checking":"unknown"),"independent row evidence invented global authority");
hook.submit(["one"]).then(value=>receipt=value).catch(value=>error=value);
var writes=requests.filter(request=>request.options.method==="POST");
assert(writes.length===1&&JSON.stringify(JSON.parse(writes[0].options.body))===JSON.stringify({ids:["one"],...observationVersions(["one"])}),"verified row borrowed an unrelated global status failure");
ok(writes[0],{queryId:"synthetic-independent-row",accepted:["one"],merged:[],skipped:[]});
`)
			frontendPollingRun(t, vm, `
hook=renderHook(options);assert(!error&&receipt?.accepted[0]==="one"&&hook.snapshots.one.usage.windows[0].usedPercent===0,"independent row lost its exact receipt or valid cached zero");
assert(requests.filter(request=>request.options.method==="POST").length===1,"independent authority replayed its refresh");
unmount();assert(timers.size===0,"independent row authority leaked timers");
`)
		})
	}
}

func TestFrontendInsightRowUnverifiedSnapshotNeverBorrowsGlobalAuthority(t *testing.T) {
	for _, evidence := range []string{"unread", "failed-after-success", "wrong-subject", "missing-method", "wrong-method", "old-authorization", "unrequested-account", "old-account-authorization"} {
		t.Run(evidence, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountInsights.js")
			if err := vm.Set("rowEvidence", evidence); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
var target="credential:"+"a".repeat(64),authorization="b".repeat(64);
var subject={id:target,type:"credential",authorizationMethod:"chatgpt",authorizationRevision:authorization};
if(rowEvidence==="old-account-authorization"){target="one";subject={id:target,authorizationMethod:"chatgpt",authorizationRevision:authorization};}
options={...options,ids:[target],subjects:[subject],selectedIds:[]};
var hook=renderHook(options),errors=[],row={id:target,authorizationMethod:"chatgpt",authorizationRevision:authorization,canQuery:true,refreshState:"eligible",usage:{observedAt:"2026-11-02T12:00:00Z",windows:[{usedPercent:0}]}};
`)
			frontendPollingRun(t, vm, `
ok(requests[0],config);
if(rowEvidence!=="unread") {
 const supplied={...row};
 if(rowEvidence==="wrong-subject")supplied.id="credential:"+"c".repeat(64);
 if(rowEvidence==="missing-method")delete supplied.authorizationMethod;
 if(rowEvidence==="wrong-method")supplied.authorizationMethod="unsupported";
 if(rowEvidence==="old-authorization"||rowEvidence==="old-account-authorization")supplied.authorizationRevision="c".repeat(64);
 const returned={[target]:supplied};
 if(rowEvidence==="unrequested-account")returned.unrequested={id:"unrequested",authorizationMethod:"chatgpt",canQuery:true,refreshState:"eligible"};
 ok(requests[1],{snapshots:returned});
}
ok(requests[2],availableRefreshStatus());
`)
			frontendPollingRun(t, vm, `
hook=renderHook(options);var retainedHook=hook;
if(rowEvidence==="failed-after-success") {
 assert(hook.snapshots[target]?.canQuery===true,"failed-read fixture never acquired its own prior authority");
 fire(5000);
}
`)
			if evidence == "failed-after-success" {
				frontendPollingRun(t, vm, `requests.filter(request=>request.url.startsWith("/api/account-insights?ids=")).at(-1).resolve({ok:false,status:503,json:async()=>({error:"synthetic own snapshot failure"})});`)
			}
			frontendPollingRun(t, vm, `hook=renderHook(options);retainedHook.submit([target]).catch(error=>errors.push(error));if(rowEvidence==="unrequested-account")retainedHook.submit(["unrequested"]).catch(error=>errors.push(error));`)
			frontendPollingRun(t, vm, `
assert(!hook.refreshSummary.disabled,"fixture did not retain independent verified global authority");
assert(errors.length===(rowEvidence==="unrequested-account"?2:1)&&errors.every(error=>error.message)&&!requests.some(request=>request.options.method==="POST")&&!hook.actionBusy&&!hook.refreshPending,"unverified row borrowed global counts, old history or another subject's authority");
assert(!hook.snapshots.unrequested,"response published an account outside its requested scope");
if(rowEvidence==="failed-after-success")assert(hook.summaryError&&hook.snapshots[target].usage.windows[0].usedPercent===0,"own snapshot failure erased valid historical zero");
else assert(!hook.snapshots[target],"unread or mismatched evidence became a visible current subject snapshot");
unmount();assert(timers.size===0,"unverified row authority leaked timers");
`)
		})
	}
}
