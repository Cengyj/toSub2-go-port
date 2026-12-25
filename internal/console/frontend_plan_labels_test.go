package console

import "testing"

func TestFrontendPlanLabelsRequireFullRowsAndKeepSubmittedInstant(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/planLabels.js")
	frontendPollingRun(t, vm, `
const identity = {id:"synthetic-plan", email:"plan@example.test", createdAt:"2026-12-25T00:00:00Z"};
const row = {...identity, rotationAt:"", planDegraded:false, manualExpiresAt:"2032-06-23T00:00:00Z"};
let refreshCount = 0;
function refresh() { refreshCount++; }
refresh.verified = true;
function renderLabels(current) {
  hookCursor = 0;
  const value = Insights.usePlanLabels({token:"synthetic", active:true,
    subjects:new Map([[current.id,current]]), refresh, blocked:()=>""});
  for (const run of effectQueue.splice(0)) run();
  return value;
}
renderLabels(row).forRow(row).onEdit({currentTarget:{}});
const original = renderLabels(row).rotation;
const offPage = renderLabels({...identity, manualExpiresAt:row.manualExpiresAt}).rotation;
assert(offPage.blocked && !offPage.onReview && offPage.error.includes("移出本页"), "compact selection was editable");
original.onSave({rotationAt:""});
assert(requests.length === 0, "stale open dialog cleared a record after it left the page");

// Simulate a device changing zones. The first submission used a zone
// different from the one used by the test process to display the receipt.
const rotationAt = "2030-07-18T09:05";
const shanghai = new Date(rotationAt).getTimezoneOffset() === -480;
const timeZone = shanghai ? "UTC" : "Asia/Shanghai";
const instant = shanghai ? "2030-07-18T09:05:00.000Z" : "2030-07-18T01:05:00.000Z";
renderLabels(row).rotation.onSave({rotationAt, timeZone, instant});
const sent = JSON.parse(requests[0].options.body);
assert(sent.account.rotationAt === "" && !("manualExpiresAt" in sent.account) && !("expiresAt" in sent), "rotation submitted independent expiration metadata");
assert(sent.rotationAt === rotationAt && sent.timeZone === timeZone && !("instant" in sent), "local receipt check leaked into the API");
requests[0].resolve({ok:false,status:503,json:async()=>({uncertain:true})});
`)
	frontendPollingRun(t, vm, `
const missing = renderLabels(identity).rotation.verification;
assert(!missing.current && !missing.retry && missing.unavailable.includes("移出本页"), "missing rotation time was read as a clear");
const confirmed = {...row,rotationAt:instant};
const review = renderLabels(confirmed).rotation.verification;
assert(review.current === confirmed && review.retry && refreshCount === 1, "verified full row couldn't be reconciled");
review.retry();
const retried = JSON.parse(requests[1].options.body);
assert(retried.rotationAt === rotationAt && retried.timeZone === timeZone && retried.account.rotationAt === instant,
  "retry changed the selected wall time or overwrote the wrong version");
ok(requests[1], {job:confirmed});
`)
	frontendPollingRun(t, vm, `
assert(!renderLabels(confirmed).rotation && refreshCount === 2 && timers.size === 0,
  "device time zone change left the confirmed original deadline uncertain");
unmount();
`)
}
