package console

import "testing"

const observedAccountSetup = qualityHookSetup + `
var targetOptions={...qualityOptions,ids:["one","two"],subjects:["one","two"].map(id=>({id,email:id+"@example.invalid",authorizationMethod:"chatgpt",createdAt:"2026-12-01T00:00:00.000000001Z",attempt:1,lastOperationAt:"2026-12-02T00:00:00Z"}))};
function renderObserved(){return probe?renderQuality(targetOptions):renderHook(targetOptions)}
function observedPage(version) {
 const snapshots={};
 for(const id of targetOptions.ids) snapshots[id]=probe?{...qualitySnapshot(id),revision:version,authorizationRevision:"rev-"+id,lastResult:{score:1}}:{id,authorizationMethod:"chatgpt",authorizationRevision:"rev-"+id,revision:version,refreshState:"eligible",canQuery:true,usage:{used:version}};
 return {snapshots,status:qualityStatus};
}
var observed=renderObserved();
`

func TestFrontendObservedAccountSnapshotsStayWithOriginalOperation(t *testing.T) {
	for _, entry := range []string{"hooks/accountInsights.js", "hooks/accountQuality.js"} {
		t.Run(entry, func(t *testing.T) {
			vm := frontendInsightsVM(t, entry)
			if err := vm.Set("probe", entry == "hooks/accountQuality.js"); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, observedAccountSetup)
			frontendPollingRun(t, vm, `ok(requests[0],probe?qualityConfig:config);ok(requests[1],observedPage(1));if(!probe)ok(requests[2],availableRefreshStatus());`)
			frontendPollingRun(t, vm, `
observed=renderObserved();
var first=observed.snapshots.one, unaffected=observed.snapshots.two, reads=requests.length;
assert(first&&unaffected,"setup failed to publish both results");
targetOptions={...targetOptions,subjects:targetOptions.subjects.map(s=>({...s,planType:"plus",revision:7}))};
observed=renderObserved();
assert(observed.snapshots.one===first&&requests.length===reads,"metadata invalidated a valid observation");
targetOptions={...targetOptions,subjects:targetOptions.subjects.map(s=>s.id==="one"?{...s,createdAt:"2026-12-01T00:00:00.000000002Z"}:s)};
var retained=observed;observed=renderObserved();
assert(!observed.snapshots.one&&observed.snapshots.two===unaffected,"reused ID adopted another account's observation or discarded an unrelated row");
if(probe)assert(!observed.canSubmit(["one"])&&observed.canSubmit(["two"]),"probe eligibility crossed operation or blocked unrelated account");
retained.submit(["one"]).catch(()=>{});
assert(!requests.some(r=>r.options.method==="POST"),"obsolete page admitted a query");
`)
			frontendPollingRun(t, vm, `
var nextRead=requests.filter(r=>r.url.includes("?ids=")).at(-1);ok(nextRead,observedPage(2));
`)
			frontendPollingRun(t, vm, `
observed=renderObserved();assert(observed.snapshots.one?.revision===2&&(!probe||observed.canSubmit(["one"])),"replacement's own observation did not restore eligibility");
unmount();
`)
		})
	}
}

func TestFrontendObservedAccountCancelCarriesShownReceipt(t *testing.T) {
	for _, entry := range []string{"hooks/accountInsights.js", "hooks/accountQuality.js"} {
		t.Run(entry, func(t *testing.T) {
			vm := frontendInsightsVM(t, entry)
			if err := vm.Set("probe", entry == "hooks/accountQuality.js"); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, observedAccountSetup)
			frontendPollingRun(t, vm, `ok(requests[0],probe?qualityConfig:config);ok(requests[1],observedPage(1));if(!probe)ok(requests[2],availableRefreshStatus());`)
			frontendPollingRun(t, vm, `
observed=renderObserved();
var shown={id:"one",flightAuthorizationRevision:"observed",authorizationRevision:"newer",lastAttempt:{status:"running",queryId:"query-1",checkId:"check-1"}};
if(probe)observed.cancel(["one"],{one:shown});else observed.cancel("one",shown);
var writes=requests.filter(r=>r.options.method==="POST"),body=JSON.parse(writes[0]?.options.body||"{}");
assert(writes.length===1&&(probe?body.checkIds?.one==="check-1"&&body.authorizationRevisions?.one==="observed":body.queryId==="query-1"&&body.authorizationRevision==="observed"),"account cancellation omitted the observed receipt or used a different grant");
ok(writes[0],probe?{cancelled:["one"],unchanged:[]}:{cancelled:true});
`)
			frontendPollingRun(t, vm, `unmount();`)
		})
	}
}

func TestFrontendObservedAccountCancellationNeverFallsBackToBareIDs(t *testing.T) {
	for _, entry := range []string{"hooks/accountInsights.js", "hooks/accountQuality.js"} {
		t.Run(entry, func(t *testing.T) {
			vm := frontendInsightsVM(t, entry)
			if err := vm.Set("probe", entry == "hooks/accountQuality.js"); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, observedAccountSetup)
			frontendPollingRun(t, vm, `ok(requests[0],probe?qualityConfig:config);ok(requests[1],observedPage(1));if(!probe)ok(requests[2],availableRefreshStatus());`)
			frontendPollingRun(t, vm, `
observed=renderObserved();var errors=[];
var alias={id:"one",flightAuthorizationRevision:"owner",authorizationRevision:"row",flightCheckId:"live",lastAttempt:{checkId:"history"}};
var invalid=probe?observed.cancel(["one","two"],{one:alias,two:{id:"two"}}):observed.cancel("one",{id:"one"});
invalid.catch(error=>errors.push(error));
`)
			frontendPollingRun(t, vm, `
assert(errors.length===1&&!requests.some(r=>r.options.method==="POST"),"missing receipt sent a bare-ID cancellation or a partial batch");
if(probe){
 observed.cancel(["one"],{one:alias});
 const sent=JSON.parse(requests.at(-1).options.body);
 assert(sent.checkIds?.one==="live"&&sent.authorizationRevisions?.one==="owner","shared account used a historical check or wrong grant");
 ok(requests.at(-1),{cancelled:["one"],unchanged:[]});
}
`)
			frontendPollingRun(t, vm, `unmount();`)
		})
	}
}
