package console

import "testing"

func TestFrontendInventoryItemStates(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, `
const ids = Array.from({length:2000}, (_,i) => i.toString(16).padStart(64,"0"));
const projected = id => ({id,revision:7,generation:2,email:"synthetic@example.invalid",state:"paused",
  compatible:["cpa","sub2api"], scopedReferences:true, useTargetSettings:false,
  actions:{upload:true, repeatUpload:false, activate:true, download:true, remove:true}});
const prefix = "/api/inventory/item-states?ids=";
const privateText = "synthetic-private-diagnostic";
var mode = "ok", requests = [], settled, failure, signal;
function read(modeName, selections) {
  mode = modeName; requests = []; settled = undefined; failure = undefined; signal = {aborted:false};
  Browser.readInventoryItems("console-fixture",selections,signal).then(rows=>{settled = rows;},err=>{failure=err;});
}
function response(status, body) {
  return {ok:status === 200, status, json:async()=>body, text:async()=>JSON.stringify(body)};
}
var fetch = async (url, options) => {
  requests.push({url,options});
  if (url.startsWith("/api/inventory/items/")) {
    if (mode === "expired") return response(403, {code:"console_unauthorized",error:privateText});
    if (mode === "origin" && requests.length===3) return response(403, {code:"console_origin_denied"});
    if (mode === "individual" && requests.length===4) return response(403, {error:privateText});
    return response(200, projected(url.split("/").pop()));
  }
  if (mode === "denied") return response(403, {code:"console_unauthorized",error:privateText});
  if (mode === "missing") return response(404, {error:"unknown inventory route"});
  if (mode === "offline") throw new Error(privateText);
  if (mode === "cancel") signal.aborted = true;
  if (mode === "shape") return response(200, {items:privateText});
  const rows = url.slice(prefix.length).split(",").map(projected);
  if (mode === "late404" && requests.length === 2) return response(404, {error:privateText});
  if (mode === "partial") {
    rows[1] = {id:rows[1].id,readError:"inventory_not_found"};
    rows[2].readError = privateText;
    rows[3].id = rows[4].id;
    rows[5].revision = 0;
    rows[6].generation = 1e22;
    rows[7].state = "synthetic_unknown";
    rows[8].removedAt = "tomorrow";
    rows[9] = null;
    rows[10] = null;
    rows[11].actions.remove = "true";
    rows[12].removalRequestedAt = "2026-01-02T00:00:00Z";
    rows[12].removedAt = "2026-01-01T00:00:00Z";
    rows[13].scopedReferences = null;
    rows[14].compatible = "cpa";
    rows[15].id = "wrong-item";
    rows[16].removalRequestedAt = "2026-01-02T00:00:00Z";
    rows[16].removedAt = "2026-01-03T00:00:00Z";
    rows[16].actions = {download:false,activate:false,remove:false,upload:false,repeatUpload:false};
    rows[17].removalRequestedAt = "2026-01-02T00:00:00Z";
    rows[17].actions = {...rows[16].actions,remove:true};
    rows[18].removalRequestedAt = rows[17].removalRequestedAt;
    rows[18].removedAt = rows[16].removedAt;
  }
  return response(200,{items:rows});
};
function verify(count, reads) {
  assert(!failure && settled?.length === count && requests.length === reads,"unexpected reads or unresolved request for " + mode);
  assert(requests.every(({url,options}) => options.signal === signal && options.method === "GET" && !options.body &&
    options.redirect === "error" && options.cache === "no-store" && options.credentials === "same-origin" &&
    options.headers["X-Console-Token"] === "console-fixture" && !url.includes("console-fixture")),"request escaped the authenticated read boundary");
  assert(!JSON.stringify(settled).includes(privateText), "raw error was returned as an item");
}
read("ok",ids);
`)
	frontendPollingRun(t, vm, `
verify(2000,20);
assert(requests.every(({url},i)=>url===prefix+ids.slice(i*100,i*100+100).join(",")),"selection was reordered or not chunked by 100");
assert(settled.every((row,i)=>row.id===ids[i] && row.revision===7 && row.generation===2 && row.actions.remove),"lost a valid selection");
read("partial",ids.slice(0,23));
`)
	frontendPollingRun(t, vm, `
verify(23,1);
assert(settled.every((row,i)=>row.id===ids[i] && (!!row.readError === (i>=1 && i<=15 || i===18))),"ambiguous, malformed or conflicting row was accepted");
assert(settled[1].readError.includes("未找到") && settled[16].removedAt && !settled[17].removedAt && settled[17].actions.remove,"individual read outcome lost");
assert(settled.filter(row=>row.readError).every(row=>Object.keys(row).length===2),"unverified item retained actionable metadata");
read("missing",ids.slice(0,201));
`)
	frontendPollingRun(t, vm, `
verify(201,3);
assert(requests.every(({url})=>url.startsWith(prefix)) && settled.every((row,i)=>row.id===ids[i] &&
  row.readError && Object.keys(row).length===2),"missing batch route triggered individual reads or promoted a selection");
read("expired",ids.slice(0,8));
`)
	frontendPollingRun(t, vm, `
verify(8,8);
assert(settled.every((row,i)=>row.id===ids[i] && row.readError?.includes("授权") &&
  Object.keys(row).length===2),"console denial exposed a pending item");
read("origin",ids.slice(0,8));
`)
	frontendPollingRun(t, vm, `
verify(8,8);
assert(settled.every((row,i)=>row.id===ids[i] && (i===2 ? row.readError?.includes("访问来源") :
  row.state==="paused" && !row.readError)), "denial dropped a sibling");
read("individual",ids.slice(0,8));
`)
	frontendPollingRun(t, vm, `
verify(8,8);
assert(settled.every((row,i)=>row.id===ids[i] && !!row.readError===(i===3)), "an individual refusal stopped other reads");
read("late404",ids.slice(0,201));
`)
	frontendPollingRun(t, vm, `
verify(201,3);
assert(settled.every((row,i)=>!!row.readError===(i>=100 && i<=199)),"a later failure erased a confirmed chunk or triggered individual retries");
read("denied",ids);
`)
	frontendPollingRun(t, vm, `
verify(2000,1);
assert(settled.every(row=>row.readError?.includes("授权")),"authorization failure promoted a selection");
read("offline",ids.slice(0,9));
`)
	frontendPollingRun(t, vm, `
verify(9,1);
assert(settled.every(row=>!!row.readError),"network failure verified a selection");
read("shape",ids.slice(0,9));
`)
	frontendPollingRun(t, vm, `
verify(9,1);
assert(settled.every(row=>!!row.readError),"malformed batch response verified a selection");
read("cancel",ids);
`)
	frontendPollingRun(t, vm, `
verify(0,1);
read("individual",ids.slice(0,8));
`)
	frontendPollingRun(t, vm, `
verify(8,8);
assert(requests.every(({url},i)=>url==="/api/inventory/items/"+ids[i]),"small selection did not use the individual item route");
read("malformed",["../targets/sub2api", ...ids.slice(0,8)]);
`)
	frontendPollingRun(t, vm, `
verify(9,0);
assert(settled.every(row=>row.readError),"invalid input changed request scope");
read("duplicate",[ids[0], ...ids.slice(0,8)]);
`)
	frontendPollingRun(t, vm, `
verify(9,0);
assert(settled.every(row=>row.readError),"a repeated selection could be replayed");
`)
}

func TestFrontendInventorySelectedDeletionMatchesObservation(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, `
const expected = {id:"deletion-op",target:"sub2api",action:"delete-account",remoteId:"9223372036854775807",
  observedAt:"2026-12-20T05:44:59.1234567+05:45",policyRevision:4,configRevision:"config-4"};
const selectedAt = "2026-12-19T23:59:59.123456700Z";
const row = {operationId:expected.id, remoteId:expected.remoteId, observedAt:selectedAt, outcome:"deleted", code:"delete_confirmed"};
const receipt = {operationId:expected.id, target:expected.target, action:expected.action, remoteId:expected.remoteId, selectedAt,
  policyRevision:expected.policyRevision, configRevision:expected.configRevision, cleaned:1, cleanupDispatched:1, pending:0, code:"delete_confirmed",
  cleanupResults:[row], finishedAt:"2026-12-20T00:00:01.012345678Z"};
const matches = (changes={}, original=expected) => Browser.matchesRun({...receipt,...changes},original);
assert(matches() && Browser.runFinished(receipt),"UTC and offset representations of the same nanosecond disagree");
assert(matches({selectedAt:"2026-12-19T19:59:59.12345670-04:00"}),"negative offset not normalized");
const old = {...receipt}; delete old.selectedAt; delete old.cleanupResults; delete old.pending;
assert(!Browser.matchesRun(old,expected) && !Browser.runFinished(old),"a counter-only deletion receipt was accepted");
for (const missing of ["cleanupDispatched","cleanupResults","selectedAt","pending","cleaned"]) {
 const incomplete={...receipt};delete incomplete[missing];
 assert(!Browser.matchesRun(incomplete,expected)&&!Browser.runFinished(incomplete),"missing "+missing+" confirmed a deletion");
}
assert(!matches({cleanupResults:[{...row,observedAt:undefined}]}),"missing per-account observation matched");
assert(!matches({selectedAt:"2026-12-19T23:59:59.123456701Z"}),"different nanosecond within one millisecond matched");
assert(!matches({selectedAt:"2026-12-19T23:59:59.123Z"}),"precision loss accepted as the same observation");
assert(!matches({}, {...expected,observedAt:undefined}),"receipt timestamp ignored when the original was absent");
for (const value of ["",null,0,"2026-12-19T23:59:59.1234567001Z","2026-12-20T05:44:59.1234567","2026-02-30T01:00:00Z","0001-01-01T00:00:00Z"]) {
  assert(!matches({selectedAt:value},{...expected,observedAt:value}),"invalid paired selection timestamps matched");
}
for (const changes of [{remoteId:"9223372036854775806"},{remoteId:9223372036854775807},{target:"cpa"},
    {operationId:"other"},{policyRevision:5},{configRevision:"new"},{pending:1},{cleaned:0},{cleanupResults:null},
    {cleanupResults:[row,row]},{cleanupResults:[{...row,outcome:"unknown"}]},{cleanupResults:[{...row,code:"delete_unknown"}]},
    {cleanupResults:[{...row,operationId:"other"}]},{cleanupResults:[{...row,remoteId:"42"}]},
    {cleanupResults:[{...row,observedAt:"2026-12-19T23:59:59.123456699Z"}]}]) {
  assert(!matches(changes),"contradictory deletion confirmation matched");
}
assert(!Browser.runFinished({...receipt,finishedAt:undefined}) && !Browser.runFinished({...receipt,finishedAt:"2026-02-30T01:00:00Z"}),
  "restart without a valid completion time reported success");
for (const code of ["delete_unknown","delete_unsent"]) {
  const interrupted = {...old,selectedAt,code,cleaned:0,pending:code==="delete_unknown" ? 1 : 0,finishedAt:undefined};
  const pending = code === "delete_unknown";
  const detail = {...row,outcome:pending?"unknown":"not_sent",code};
  const current = {...interrupted,cleanupDispatched:pending?1:0,cleanupResults:[detail]};
  assert(Browser.matchesRun(current,expected) && Browser.runFinished(current) &&
    Browser.matchesRun({...current,code:"started"},expected),"current interrupted or active deletion rejected");
  assert(!Browser.runFinished({...current,finishedAt:"2026-02-30T00:00:00Z"}),"bad date bypassed the interruption check");
  for (const fields of [{pending:pending?0:1},{cleanupDispatched:pending?0:1},
      {cleanupResults:[{...detail,operationId:"wrong-id"}]},
      {cleanupResults:[{...detail,outcome:pending?"not_sent":"unknown",code:pending?"delete_unsent":"delete_unknown"}]}]) {
    assert(!Browser.matchesRun({...current,...fields},expected),"conflicting interrupted deletion settled");
  }
  if (!pending) {
    assert(Browser.matchesRun({...current,cleanupResults:[{...detail,code:"not_attempted"}]},expected),"before-send interruption rejected");
    assert(Browser.matchesRun({...current,code:"cleanup_verification_pending",
      cleanupResults:[{...detail,operationId:"earlier-delete",code:"cleanup_verification_pending"}]},expected),"original operation reference rejected");
  }
  assert(!Browser.matchesRun(interrupted,expected)&&!Browser.runFinished(interrupted),"counter-only interruption accepted as a row");
  if (!pending) {
    const beforeIntent={...interrupted,cleanupDispatched:0};
    assert(Browser.matchesRun(beforeIntent,expected)&&Browser.runFinished(beforeIntent),"current pre-intent interruption lost");
  }
  assert(Browser.reasonText(code).includes(pending ? "待核实" : "尚未发送"),"interrupted deletion lost its qualified outcome");
}
for (const action of ["execute","preview","observe","cleanup","cleanup-preview","manual-upload"]) {
  const result = {action,code:"complete",finishedAt:receipt.finishedAt};
  assert(Browser.runFinished(result),"valid completion rejected");
  for (const finishedAt of ["2026-02-30T01:00:00Z","2026-11-24","0001-01-01T00:00:00Z",null,3]) {
    assert(!Browser.runFinished({...result,finishedAt}),"invalid completion accepted");
  }
  for (const code of ["started","running","interrupted_check_receipts","", "  ","running "," started"," complete"]) {
    assert(!Browser.runFinished({...result,code}),"non-final outcome considered complete");
  }
}
assert(!Browser.consistentSelectedDeletion(old) && Browser.consistentSelectedDeletion(receipt),"history trusted a counter-only deletion or rejected the complete evidence");
assert(matches({httpStatus:200,cleanupResults:[{...row,httpStatus:200,upstreamStatus:401,verificationCode:"delete_confirmed"}]}),
  "prior account health status confused with the deletion response");
for (const patch of [{cleaned:0},{pending:1},{cleanupDispatched:0},{code:"delete_unknown"},{httpStatus:500},
    {cleanupResults:[{...row,httpStatus:500}]},{cleanupResults:[{...row,verificationCode:"delete_unknown"}]},
    {cleanupResults:[{...row,outcome:"unknown"}]},{cleanupResults:[{...row,operationId:"wrong-op"}]},
    {remoteId:"9223372036854775808"},{target:"cpa"},{cleanupResults:[null]},{cleanupResults:[]},
    {cleanupResults:[{...row,observedAt:"2026-12-19T23:59:59.123456701Z"}]}]) {
  assert(!Browser.consistentSelectedDeletion({...receipt,...patch}) && !matches(patch),"inconsistent deletion in history or pending check");
}
const manual = {...expected,action:"manual-upload"};
assert(Browser.matchesRun({...receipt,action:"manual-upload",policyRevision:5},manual),"manual uploads started depending on policy revision");
`)
}
