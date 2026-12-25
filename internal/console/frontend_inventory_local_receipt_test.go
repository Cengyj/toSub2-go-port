package console

import "testing"

func TestFrontendInventoryLocalReceiptRequiresEveryImportPosition(t *testing.T) {
	vm := frontendBrowserVM(t, "inventoryLocalReceipt")
	frontendPollingRun(t, vm, `
const id = "a".repeat(64);
const row = {id,fileIndex:1,itemIndex:1,status:"saved",code:"SAVED_AVAILABLE"};
const match = (results,status="complete",count=1) => Browser.matchesBatch({id:"batch",results,status},"batch",count);
const fileError = {fileIndex:1,itemIndex:0,status:"rejected",code:"INVALID_FILE"};
const duplicate = {...row,status:"duplicate",code:"DUPLICATE_GRANT"};
const pending = {...row,status:"save_pending",code:"SAVE_UNCONFIRMED"};
assert(match([row]) && match([duplicate]) && !match([{...duplicate,code:"duplicate"}]) && !match([{...row,code:undefined}]),
  "current item missing or incomplete import evidence accepted");
assert(match([fileError],"rejected") && match([fileError,{...row,fileIndex:2}],"partial",2),"whole-file refusal lost");
const withCounts = (results,status,entries) => Browser.matchesBatch({id:"batch",results,status},"batch",entries.length,entries);
const rejectedEntry = {...fileError,itemIndex:2,code:"UNSUPPORTED_PROVIDER_OR_FORMAT"};
assert(!withCounts([row],"complete",[2]) && !withCounts([row,{...duplicate,fileIndex:2}],"complete",[2,1]) &&
  !withCounts([row,{...duplicate,fileIndex:2}],"complete",[1,2]),"missing file tail accepted");
assert(withCounts([row,rejectedEntry],"partial",[2]) && withCounts([row],"complete",[null]) &&
  withCounts([fileError],"rejected",[0]) && withCounts([{...fileError,code:"AMBIGUOUS_WRAPPER"}],"rejected",[2]) &&
  withCounts([fileError,{...row,fileIndex:2}],"partial",[800,1]),"preview overruled a whole-file refusal or excluded an item");
assert(match([pending],"pending") && !match([{...pending,id:undefined,itemIndex:0}],"pending") &&
  !match([{...pending,id:undefined}],"pending") && !match([{...pending,itemIndex:0}],"pending") &&
  match([row,{...pending,itemIndex:2}],"partial"),"an unsettled result cannot be recovered");
assert(!match([{...fileError,code:"SAVED_AVAILABLE"}],"rejected") &&
  !match([{...pending,code:"DUPLICATE_GRANT"}],"pending"),"saved result shown alongside a refusal or pending save");
for (const bad of [[],[null],[row,row],[{...row,itemIndex:0}],[{...row,itemIndex:2}],[{...row,fileIndex:2}],
  [row,{...row,itemIndex:3}],[row,{...row,fileIndex:3}],[{...row,code:"SAVE_UNCONFIRMED"}],
  [{...row,code:"DUPLICATE_GRANT"}],[{...duplicate,code:"SAVED_AVAILABLE"}],[{...duplicate,id:undefined}],
  [{...row,code:42}],[{...row,id:"broken"}],[{...row,id:undefined}],[{...row,status:"future"}]]) {
  assert(!match(bad),"invalid position or saved outcome accepted " + JSON.stringify(bad));
}
assert(!match([fileError,row],"partial") && !match([row],"complete",2) && !match([row,pending],"complete") &&
  !match([row],"rejected") && !Browser.matchesBatch({id:"other",results:[row],status:"complete"},"batch",1),
  "file count, status, or original batch mismatch accepted");
const full = Array.from({length:2000},(_,n) => ({...duplicate,itemIndex:n+1}));
assert(match(full) && !match([...full,{...row,itemIndex:2001}]),"import record limit changed");
const files = Array.from({length:64},(_,n) => ({...fileError,fileIndex:n+1}));
assert(match(files,"rejected",0) && !match([...files,{...fileError,fileIndex:65}],"rejected",0),"file limit changed");
const historical = ["LOCAL_GRANT_REPLACED","LOCAL_MATERIAL_RESTORED","refresh_rejected",
  "LEGACY_UPLOAD_INTENT","LEGACY_UPLOAD_SAVED"].map((code,n) => ({...row,code,itemIndex:n+1}));
const retained = {...duplicate,code:"REMOVED_GRANT_RETAINED",itemIndex:historical.length+1};
assert(match(historical) && !match([...historical,retained]) && !match([{...row,code:"SAVED_PENDING_ACTIVATION"}]),
  "current replacement evidence missing or retired import code accepted");
const old = Browser.importSummary(historical);
assert(old.warning && !old.message.includes("新增") && !old.message.includes("已在库存中") &&
  ["新凭证","已恢复","需更新授权","待核实","已有远端保存记录"].every(text => old.message.includes(text)),
  "historical material or uncertain upload counted as new or enabled");
const fresh = Browser.importSummary([row,duplicate]);
assert(!fresh.warning && fresh.message.includes("新增 1 条，1 条已在库存中"),"ordinary new and duplicate counts changed");
`)
}

func TestFrontendInventoryLocalReceiptSeparatesActivationFromObservation(t *testing.T) {
	vm := frontendBrowserVM(t, "inventoryLocalReceipt")
	frontendPollingRun(t, vm, `
const id = "a".repeat(64), next = "b".repeat(64);
const wanted = {ids:[id],state:"available"};
const selection = [{id,revision:3}];
const row = {id,state:"available",code:"ENABLED_BY_USER",revision:4};
const actual = (patch={},expected=wanted) => Browser.activationResults(expected,[{...row,...patch}],selection);
const describe = (patch={},expected=wanted) => Browser.activationSummary(expected,actual(patch,expected));
assert(!describe().warning && describe().message.includes("1 条已改为"),"confirmed activation lost");
assert(!describe({state:"paused",code:"PAUSED_BY_USER"},{...wanted,state:"paused"}).warning,"pause missing");
assert(describe({revision:3,code:"ALREADY_IN_STATE"}).message.includes("已处于"),"unchanged item counted as changed");
for (const code of ["REVISION_CONFLICT","STATE_CONFLICT","SOURCE_MAPPING_REQUIRED","INVENTORY_NOT_FOUND","LEGACY_UPLOAD_SAVED"]) {
  const refusal = describe({code});
  assert(refusal.warning && !refusal.remaining && refusal.message.includes("未按本次请求变更") &&
    !refusal.message.includes("已改为"),"matching prior state hid refusal " + code);
}
for (const bad of [{id:next},{revision:3},{revision:5},{state:"paused"},{code:"PAUSED_BY_USER"},{code:"ALREADY_IN_STATE"},
  {code:"INVENTORY_COMMIT_UNCERTAIN"},{code:"MANUAL_UPLOAD_COMPLETE"},{code:"LOCAL_REMOVED"},{code:123},{state:"injected"}]) {
  assert(describe(bad).remaining === 1,"wrong operation, revision, or unresolved commit accepted " + JSON.stringify(bad));
}
assert(!Browser.activationResults(wanted,[row,row],selection).length,"duplicate activation result accepted");
for (const revision of [0,2,2.5,1e20,"4",null]) {
  assert(describe({code:undefined,revision}).remaining===1,"older or invalid revision verified the item");
}
for (const revision of [undefined,3,4]) {
  assert(describe({code:undefined,revision}).remaining===1,"a state-only response confirmed an activation");
}
assert(describe({revision:undefined}).remaining===1,"a missing revision confirmed a mutation");
const observed = Browser.activationSummary(wanted,Browser.activationResults(wanted,[{id,state:"available",observed:true}]),true);
assert(!observed.warning && observed.message.includes("当前状态符合目标") && !observed.message.includes("已改为"),
  "reading the current state claimed a confirmed mutation");
const two = {...wanted,ids:[id,next]};
const partial = Browser.activationResults(two,[row,{...row,id:next,code:"INVENTORY_COMMIT_UNCERTAIN"}],[...selection,{id:next,revision:3}]);
assert(partial.length === 1 && Browser.activationSummary(two,partial).remaining === 1,"partial response forgot outstanding item");
const recovered = Browser.activationResults(two,[...partial,{id:next,observed:true,state:"",code:"local_removed"}]);
const result = Browser.activationSummary(two,recovered,true);
assert(result.warning && !result.remaining && result.message.includes("1 条当前状态与目标不同") &&
  result.message.includes("1 条已改为"),"reload erased known result or invented a successful operation");
`)
}
