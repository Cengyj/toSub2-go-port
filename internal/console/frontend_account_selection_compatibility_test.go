package console

import "testing"

// Earlier compact indexes have no loginMode, even when a full row carries
// one. Preserve that form, but never accept conflicting published modes.
func TestFrontendAccountPollingLoginModeCompatibility(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, compactAccountSelectionFixture+accountPollingScopeFixture)
	frontendPollingRun(t, vm, `
const older=compactSnapshot();older.jobs[0].loginMode="email_otp";ok(requests[0],older);`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&presented.jobs[0].loginMode==="email_otp"&&!("loginMode" in presented.selection[0]),"legacy compact index changed");
refresh();`)
	frontendPollingRun(t, vm, `const next=compactSnapshot([{...compactRow(),loginMode:"future-mode"}]);ok(requests.at(-1),next);`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&presented.selection[0].loginMode==="future-mode","unknown string was rewritten");
const incomplete=[
 {...next,jobs:[{...next.jobs[0],loginMode:"different"}]},
 {...next,jobs:[compactRow()]},
 {...older,jobs:[{...older.jobs[0],loginMode:false}]},
 ...[false,null,0,[],{}].map(loginMode=>compactSnapshot([{...compactRow(),loginMode}])),
 {...next,selection:[next.selection[0],{...compactRow("other"),loginMode:null}],pagination:{page:1,pageSize:1,total:2,totalPages:2}},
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
