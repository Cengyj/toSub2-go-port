package console

import "testing"

// Drive the same manual receipt checks used by the POST, exact-ID readback,
// and local history. Only the initiating view knows the original selection.
func TestFrontendInventoryManualReceiptBindsSelectionAndClaims(t *testing.T) {
	vm := frontendBrowserVM(t, "manualUploadReceipt")
	frontendPollingRun(t, vm, `
const item = {id:"a".repeat(64), revision:8, generation:3, state:"available", scoped:true};
const other = {...item,id:"b".repeat(64)};
const selection = {id:item.id, revision:8, expectedState:item.state, useTargetSettings:true};
const claim = {id:item.id, operationId:"child-one", generation:item.generation};
const row = {id:item.id, operationId:claim.operationId, remoteId:"saved.json", state:"verified",code:"remote_verified",outcome:"saved"};
const run = {operationId:"original-batch",action:"manual-upload",target:"cpa",policyRevision:9,configRevision:"abc123",
  finishedAt:"2026-12-19T12:34:56.123456789Z",code:"manual_upload_complete",planned:1,accepted:1,dispatched:1,pending:0,remaining:0,
  selections:[selection],claims:[claim],results:[row]};
const matches = (changes={}, picks=[item]) => Browser.consistentManualReceipt({...run,...changes},picks);
const legacy = {selections:[{id:item.id,revision:8,useTargetSettings:true}], results:[{id:item.id, operationId:claim.operationId,state:"verified",code:"remote_verified"}]};
assert(matches() && !matches(legacy) && !matches({},[{id:item.id}]),"incomplete selection or older journal authorized a delivery");
assert(Browser.validUploadSelection(item) && !Browser.validUploadSelection({id:item.id}),"ID alone restored an upload selection");
const summary = {...run,selections:undefined,claims:undefined,results:undefined};
assert(!matches(summary) && !Browser.consistentManualReceipt(summary),"history aggregate settled a selected operation");
assert(matches({policyRevision:10}),"independent policy revision invalidated a manual delivery");
for (const code of ["management_forbidden","upload_rejected","upload_result_unknown","upload_unsent"]) {
  assert(!matches({code}) && !Browser.consistentManualReceipt({...summary,code}),"failed parent reported all rows saved");
}
for (const code of ["started","running","interrupted_check_receipts"]) {
  for (const finishedAt of ["2026-02-30T00:00:00Z","",null,17]) {
    assert(!matches({code,finishedAt}),"malformed manual checkpoint time accepted");
  }
  assert(matches({code,finishedAt:undefined}),"valid undated checkpoint suppressed");
}
assert(matches({code:"interrupted_check_receipts"}),"dated interrupted receipt suppressed");
for (const changes of [{code:"local_commit_pending"},{code:"local_write_failed"},{inspectionCode:"management_forbidden"}]) {
  assert(matches(changes),"post-save warning revoked a valid delivery");
}
for (const field of [{revision:9},{state:"accepted"},{scoped:false},{generation:4},{id:other.id}]) {
  assert(!matches({},[{...item,...field}]),"selection changed " + Object.keys(field));
}
for(const key of ["planned","pending","remaining","selections","claims","results","operationId"])
  assert(!matches({[key]:undefined}),"missing manual receipt field accepted "+key);
for (const bad of [{selections:[{...selection,useTargetSettings:undefined}]},{accepted:0},{dispatched:0},{accepted:"1"},{planned:0},{planned:2},{pending:1},{pending:2},{remaining:1},
  {finishedAt:"2026-02-30T12:34:56Z"},{finishedAt:undefined},{selections:null},{selections:[]},{results:[null]},
  {results:[row,row]},{claims:[claim,claim]},{claims:[{...claim,operationId:"different-child"}]},{claims:[]},
  {selections:[{...selection,expectedState:42}]},{selections:[{...selection,revision:0}]},
  {selections:[{...selection,useTargetSettings:"true"}]},{claims:[{...claim,id:other.id}]},
  {code:"manual_upload_partial"},{code:"running"},{code:"delete_confirmed"},{code:"synthetic-private-diagnostic"},
  {code:"satisfied"},{code:"plan_ready"},{code:"saved_available"},{code:"remote_verified"},
  {code:"MANUAL_UPLOAD_COMPLETE"},{inspectionCode:"synthetic-private-diagnostic"},
  {target:"missing"},{action:"execute"},{results:null},{results:[{...row,id:other.id}]}
]) assert(!matches(bad),"contradictory selection, child or counter accepted " + JSON.stringify(bad));
for (const change of [{code:"management_forbidden"},{state:"upload_unknown"},{state:"available"},{httpStatus:403},
  {operationId:run.operationId},{operationId:undefined},{outcome:"not_sent"},{outcome:"unknown"},{outcome:"rejected"},
  {outcome:undefined},{outcome:"future"},{remoteId:undefined},{remoteId:17},{remoteId:""}]) {
  assert(!matches({results:[{...row,...change}]}),"contradictory success " + JSON.stringify(change));
}
const sub2 = remoteId => matches({target:"sub2api",pending:1,results:[{...row,remoteId,state:"accepted",code:"remote_accepted"}]});
assert(sub2("9007199254740993") && sub2("9223372036854775807"),"valid 64-bit account ID lost precision");
for (const id of [0,1,"0","02","other","9223372036854775808"]) assert(!sub2(id),"invalid account ID accepted");
const unknown = {id:item.id,operationId:claim.operationId,state:"upload_unknown",code:"upload_result_unknown",outcome:"unknown"};
const unsent = {id:item.id,state:"not_attempted",code:"not_attempted",outcome:"not_sent"};
assert(!matches({accepted:0,pending:1,results:[unknown]}) && !matches({accepted:0,dispatched:0,remaining:1,claims:undefined,results:[unsent]}),
  "unverified or unattempted delivery was labelled complete");
assert(matches({code:"upload_result_unknown",accepted:0,pending:1,results:[unknown]}),"lost transport result unavailable");
assert(!matches({code:"upload_result_unknown",accepted:0,pending:0,results:[unknown]}) &&
  !matches({code:"upload_result_unknown",accepted:0,pending:0,dispatched:0,remaining:1,results:[{...unknown,outcome:"not_sent"}]}) &&
  !matches({code:"upload_result_unknown",accepted:0,pending:0,results:[{...unknown,outcome:"rejected"}]}),
  "delivery uncertainty erased or downgraded to an unattempted or rejected item");
assert(matches({code:"management_forbidden",accepted:0,results:[{...unknown,state:"upload_failed",code:"management_forbidden",outcome:"rejected"}]}),
  "definitive upload rejection lost");
for (const [code,status] of [["management_forbidden",403],["management_unauthorized",401],["management_locked",423]]) {
  const result={...unknown,state:"upload_failed",code,outcome:"rejected",httpStatus:status};
  const refused={code,accepted:0,results:[result]};
  assert(matches(refused) && !matches({...refused,claims:undefined}) &&
    !matches({...refused,results:[{...result,httpStatus:502}]}),"rejection did not bind status and child claim "+code);
}
const retired={...unknown,state:"upload_failed",code:"management_denied",outcome:"rejected"};
assert(!matches({code:"management_denied",accepted:0,results:[retired]}) &&
  !matches({code:"management_forbidden",accepted:0,results:[retired]}),"retired refusal settled a delivery");
const rateLimited={...unknown,state:"available",code:"upload_rate_limited",outcome:"rejected",httpStatus:429};
assert(matches({target:"sub2api",code:rateLimited.code,accepted:0,results:[rateLimited]}) &&
  !matches({target:"cpa",code:rateLimited.code,accepted:0,results:[rateLimited]}),"CPA gateway response was treated as a definite rejection");
assert(matches({code:"interrupted_check_receipts",finishedAt:undefined,accepted:0,dispatched:0,pending:1,
  results:[{...unknown,state:"unconfirmed",code:"local_commit_pending"}]}),"interrupted unconfirmed intent hidden");
assert(matches({code:"local_commit_pending",pending:1,results:[{...row,state:"unconfirmed",code:"remote_accepted"}]}),
  "delayed item projection erased the independent manager receipt");
assert(matches({pending:1,inspectionCode:"management_forbidden",results:[{...row,state:"accepted",code:"remote_accepted"}]}),
  "unavailable health erased a saved CPA receipt");
assert(matches({pending:1,results:[{...row,state:"quota_pending",code:"remote_quota_pending"}]}),
  "quota delay erased an accepted receipt");
const mixed = {code:"manual_upload_partial",planned:2,remaining:1,selections:[selection,{...selection,id:other.id}],
  results:[row,{...unsent,id:other.id,code:"revision_conflict",operationId:"child-two"}]};
assert(matches(mixed,[item,other]) && Browser.consistentManualReceipt({...run,...mixed}),"valid partial receipt hidden");
assert(!matches(mixed,[other,item]) && !matches({...mixed,results:[row,{...mixed.results[1],operationId:claim.operationId}]},[item,other]),
  "selection order changed or two rows shared a child");
const both = {...mixed,code:"manual_upload_complete",accepted:2,dispatched:2,remaining:0,
  claims:[claim,{...claim,id:other.id,operationId:"child-two"}],results:[row,{...row,id:other.id,operationId:"child-two"}]};
assert(matches(both,[item,other]) && !matches({...both,claims:[...both.claims].reverse()},[item,other]),"claim order not bound");
// A restored selection still binds its original version and generation.
// The first journal adds evidence of the child operation.
const prior = {...run,finishedAt:undefined,code:"interrupted_check_receipts",pending:1,accepted:0,results:[unknown]};
const replay = changes => Browser.consistentManualReceipt({...run,...changes},[item],prior);
assert(replay({}) && replay({policyRevision:10}),"compatible recovery lost the original delivery");
for (const altered of [{selections:[{...selection,revision:9}]},{selections:[{...selection,expectedState:"accepted"}]},
  {selections:[{...selection,useTargetSettings:false}]},{claims:[{...claim,generation:4}]},{claims:undefined},{selections:undefined}]) {
  assert(!matches(altered,[item]) && !replay(altered),"restored tab accepted contradictory or missing evidence");
}
const active = {...run,...mixed,code:"started",finishedAt:undefined,
  results:[row,{...mixed.results[1],state:"checking",code:"selection_check"}]};
assert(Browser.consistentManualReceipt(active,[item,other]) &&
  Browser.consistentManualReceipt({...run,...both},[item,other],active),
  "appending a valid claim was treated as a replacement");
for (const [state,code,outcome] of [["checking","selection_check","not_sent"],["claimed","quality_probe_started","not_sent"],["dispatching","upload_intent",undefined]]) {
  assert(matches({code:"started",accepted:0,dispatched:0,remaining:1,finishedAt:undefined,
    results:[{id:item.id,operationId:claim.operationId,state,code,outcome}]}),"running checkpoint lost at " + state);
}
`)
}
