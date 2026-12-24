package console

import "testing"

// During a layout effect the browser can still report a newly disabled or
// inert control as active. Only repair focus for the initiating control.
func TestFrontendRemovedRowFocusBeforeDeferredBlur(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/removalFocus.js")
	frontendPollingRun(t, vm, frontendRemovalFocusHarness)
	frontendPollingRun(t, vm, `
for (const state of ["disabled","inert","hidden"]) {
  focused=0;
  owner.activeElement=trigger;
  trigger.disabled=false;
  trigger.closest=()=>null;
  trigger.getClientRects=()=>[{}];
  const guard=Insights.createRemovalFocusGuard(trigger,()=>fallback);
  if(state==="disabled")trigger.disabled=true;
  if(state==="inert")trigger.closest=selector=>selector==="[inert]"?{}:null;
  if(state==="hidden")trigger.getClientRects=()=>[];
  assert(!guard.check()&&focused===0&&listeners()===3,"connected action settled before the row update");
  assert(guard.check(true)&&owner.activeElement===fallback&&focused===1&&listeners()===0,"lost deferred focus: "+state);
  guard.check(true);
  assert(focused===1,"repeated focus repair: "+state);
}
`)
}

func TestFrontendRemovedRowFocusRespectsInertFallbackAndOtherFocus(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/removalFocus.js")
	frontendPollingRun(t, vm, frontendRemovalFocusHarness)
	frontendPollingRun(t, vm, `
var guard=Insights.createRemovalFocusGuard(trigger,()=>fallback);
owner.activeElement=owner.body;
trigger.disabled=true;
fallback.closest=selector=>selector==="[inert]"?{}:null;
guard.check(true);
assert(focused===0&&triggerFocused===0&&listeners()===0,"tried to focus inside an inert subtree");
fallback.closest=()=>null;
owner.activeElement=trigger;
guard=Insights.createRemovalFocusGuard(trigger,()=>fallback);
owner.activeElement={isConnected:true,disabled:true};
guard.check(true);
assert(focused===0&&triggerFocused===0&&listeners()===0,"stole focus from a different control before its blur");
`)
}
