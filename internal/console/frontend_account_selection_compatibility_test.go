package console

import "testing"

func TestFrontendAccountPollingRequiresConsistentLoginMode(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountPollingScopeFixture)
	frontendPollingRun(t, vm, `
const next=compactSnapshot([{...compactRow(),loginMode:"future-mode"}]);ok(requests[0],next);`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&presented.selection[0].loginMode==="future-mode","unknown string was rewritten");
const incomplete=[
 {...next,jobs:[{...next.jobs[0],loginMode:"different"}]},
 {...next,jobs:[{...next.jobs[0],loginMode:undefined}]},
 {...next,selection:[{...next.selection[0],loginMode:undefined}]},
 ...[false,null,0,[],{}].map(loginMode=>compactSnapshot([{...compactRow(),loginMode}])),
 {...next,selection:[next.selection[0],{...compactRow("other"),loginMode:null}],pagination:{page:1,pageSize:1,total:2,totalAll:2,totalPages:2}},
];
var n=incomplete.length;`)
	for i := int64(0); i < vm.Get("n").ToInteger(); i++ {
		if err := vm.Set("caseIndex", i); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, `var saved=published;refresh();`)
		frontendPollingRun(t, vm, `ok(requests.at(-1),incomplete[caseIndex]);`)
		frontendPollingRun(t, vm, `assert(!presented.connected&&published===saved&&presented.selection[0].loginMode==="future-mode","inconsistent mode replaced the last complete page, case "+caseIndex);`)
	}
	frontendPollingRun(t, vm, `unmount();assert(timers.size===0,"leaked polling timer");`)
}
