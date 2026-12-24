package console

import "testing"

func TestFrontendQualityButtonsUsePublishedEligibility(t *testing.T) {
	for _, phase := range []string{"before-render", "after-render", "failed-read", "unrelated"} {
		t.Run(phase, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountQuality.js")
			if err := vm.Set("phase", phase); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `var probe=true;`+observedAccountSetup)
			frontendPollingRun(t, vm, `ok(requests[0],qualityConfig);ok(requests[1],observedPage(1));`)
			frontendPollingRun(t, vm, `
const retained=renderObserved();assert(retained.canSubmit(["one"]),"first eligibility missing");
fire(5000);`)
			frontendPollingRun(t, vm, `
const read=requests.at(-1), changed=observedPage(2);
assert(requests.length===3&&read.url.includes("?ids="),"no new status read");
changed.snapshots.one={...changed.snapshots.one,state:"active",canCheck:false,lastAttempt:{status:"running",checkId:"running"}};
if(phase==="failed-read")read.reject(new Error("synthetic read failure"));else ok(read,changed);`)
			frontendPollingRun(t, vm, `
if(phase==="after-render"||phase==="unrelated")observed=renderObserved();
const selected=phase==="unrelated"?["two"]:["one"];
assert(retained.canSubmit(selected)===(phase==="unrelated"),"retained eligibility ignored newer evidence or blocked an unrelated row");
retained.submit(selected);
assert(requests.filter(request=>request.options.method==="POST").length===(phase==="unrelated"?1:0),"retained callback started an ineligible probe");
unmount();`)
		})
	}
}

func TestFrontendQualityButtonsDoNotRescanEveryRow(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountQuality.js")
	frontendPollingRun(t, vm, qualityHookSetup+`
let touches=0;
const ids=Array.from({length:40},(_,i)=>"fixture-"+i);
qualityOptions={...qualityOptions,ids,subjects:ids.map(id=>({id,get email(){touches++;return id+"@example.invalid";},authorizationMethod:"chatgpt",createdAt:"2026-12-01T00:00:00Z"}))};
renderQuality(qualityOptions);`)
	frontendPollingRun(t, vm, `ok(requests[0],qualityConfig);ok(requests[1],qualityList(ids));`)
	frontendPollingRun(t, vm, `
const page=renderQuality(qualityOptions);
touches=0;
for(const id of ids)assert(page.canSubmit([id]),"confirmed action not available");
assert(touches<=ids.length,"one eligibility check traversed unrelated records, email reads="+touches);
assert(requests.length===2,"reading eligibility started a probe");unmount();`)
}
