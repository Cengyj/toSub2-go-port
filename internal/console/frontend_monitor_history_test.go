package console

import "testing"

const frontendPipelineHistoryData = frontendPoolReady + `
const historyStarted="2026-12-20T00:00:00Z",historyFinished="2026-12-20T00:01:00Z";
const pipelineHistory={action:"pool-inspection",operationId:"cycle-original",target:"cpa",at:historyStarted,policyRevision:4,configRevision:"synthetic-connection",code:"outcome_unconfirmed",
 pipeline:{cycleId:"cycle-original",target:"cpa",startedAt:historyStarted,phase:"repair_wait",state:"attention",needsReview:true,code:"outcome_unconfirmed",repairCapability:"supported",
  children:[{childId:"child-original",jobId:"job-original",purpose:"repair401",state:"attention",settled:false,persistenceConfirmed:false,needsReview:true,code:"child_unconfirmed"}],
  repairSummary:{checked:1,started:1,missing:0,excludedPlan:0,busy:0,cooldown:0,ineligible:0,failed:0},
  maintenanceOperationId:"maintenance-original",maintenanceCode:"operation_unconfirmed",
  configuration:{autoReloginEnabled:true,reloginFirst:true,excludedPlanTypes:["plus"],cooldownMinutes:0,policy:{...poolReady.inventoryPolicies.cpa}}},
 maintenanceRun:{action:"auto-maintain",operationId:"maintenance-original",target:"cpa",at:historyStarted,policyRevision:1,configRevision:"synthetic-connection",code:"running"}};
function copyHistory(value=pipelineHistory){return JSON.parse(JSON.stringify(value));}
`

func TestFrontendMonitorHistoryRejectsIncompleteOrCrossBoundPipelineRecords(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, frontendPipelineHistoryData+`
function accepted(run,target="cpa"){return Browser.validInventoryPage({items:[run],total:1},"pool-runs",1,15,target);}
assert(accepted(pipelineHistory),"complete backend-shaped pipeline receipt rejected");
for(const jobId of ["legacy.job","a".repeat(128)]){
 const run=copyHistory();run.pipeline.children[0].jobId=jobId;
 assert(accepted(run),"valid account job ID made the whole history unreadable");
}
const sub2=copyHistory();sub2.target=sub2.pipeline.target=sub2.maintenanceRun.target="sub2api";sub2.pipeline.configuration.policy={...credentialPolicy};
assert(accepted(sub2,"sub2api"),"Sub2API history required CPA-only fields");
Object.assign(sub2.pipeline.configuration,{repairBeforeCleanup:true,reloginFirst:false});
assert(accepted(sub2,"sub2api"),"effective repair order overwrote the saved preference");
for(const change of [cfg=>cfg.repairBeforeCleanup="true",cfg=>cfg.autoReloginEnabled=false,cfg=>cfg.policy.cleanupEnabled=false]){
 const invalid=copyHistory(sub2);change(invalid.pipeline.configuration);
 assert(!accepted(invalid,"sub2api"),"contradictory 401 cleanup priority was accepted");
}
const retained=Browser.reasonText("cleanup_relogin_not_failed","sub2api");
assert(retained.includes("明确拒绝")&&retained.includes("同一 401")&&retained.includes("已保留"),"retained 401 lost the reason for skipping automatic deletion");
for(const [code,phrase] of [
 ["cleanup_account_retained","回收站"], ["cleanup_account_output_match","导出"], ["cleanup_account_occupied","占用"],
 ["cleanup_account_index_unavailable","账号索引"], ["cleanup_account_output_unavailable","导出"],
 ["cleanup_account_unavailable","账号资料"], ["cleanup_credential_present","纯凭证"], ["cleanup_credential_pending","未结案"],
 ["cleanup_credential_conflict","库存归属"], ["cleanup_credential_unavailable","凭证库存"],
 ["cleanup_delivery_conflict","交付"], ["cleanup_delivery_unavailable","交付记录"], ["cleanup_identity_conflict","标记"],
 ["cleanup_identity_invalid","身份"]
]){
 const reason=Browser.reasonText(code,"sub2api");
 assert(reason.includes(phrase)&&reason.includes("已保留")&&!reason.includes("已删除"),"missing specific stop reason "+code);
}
const absent=Browser.reasonText("cleanup_local_unconfirmed","sub2api");
const changed=Browser.reasonText("cleanup_local_changed","sub2api");
assert(absent.includes("纯凭证")&&absent.includes("已保留")&&changed.includes("发送前")&&changed.includes("已保留"),"missing or changed ownership was not explained");
const invalid=[
 ["Sub2API priority on CPA",r=>{r.pipeline.configuration.policy.cleanupEnabled=true;r.pipeline.configuration.repairBeforeCleanup=true;}],
 ["missing review flag",r=>delete r.pipeline.needsReview],
 ["missing children",r=>delete r.pipeline.children],
 ["object children",r=>r.pipeline.children={}],
 ["wrong cycle",r=>r.pipeline.cycleId="other-cycle"],
 ["wrong target",r=>r.pipeline.target="sub2api"],
 ["wrong starting time",r=>r.pipeline.startedAt=historyFinished],
 ["invalid starting time",r=>r.at=r.pipeline.startedAt="2026-02-30T00:00:00Z"],
 ["one finish only",r=>r.finishedAt=historyFinished],
 ["different finishes",r=>{r.finishedAt=historyFinished;r.pipeline.finishedAt="2026-12-20T00:02:00Z";}],
 ["finish before start",r=>r.finishedAt=r.pipeline.finishedAt="2026-12-19T00:00:00Z"],
 ["resolved before start",r=>r.pipeline.resolvedAt="2026-12-19T00:00:00Z"],
 ["resolved after finish",r=>{r.finishedAt=r.pipeline.finishedAt=historyFinished;r.pipeline.resolvedAt="2026-12-20T00:01:00.000000001Z";}],
 ["missing source",r=>delete r.pipeline.configuration.policy.sourcePreference],
 ["unknown source",r=>r.pipeline.configuration.policy.sourcePreference="unknown"],
 ["missing automation switch",r=>delete r.pipeline.configuration.autoReloginEnabled],
 ["missing inventory switch",r=>delete r.pipeline.configuration.policy.cleanupEnabled],
 ["unsafe inventory revision",r=>r.pipeline.configuration.policy.revision=Number.MAX_SAFE_INTEGER+1],
 ["missing CPA cleanup",r=>delete r.pipeline.configuration.policy.cpaCleanupMode],
 ["missing review policy",r=>delete r.pipeline.configuration.policy.preUploadReview],
 ["invalid interval",r=>r.pipeline.configuration.policy.intervalMinutes=0],
 ["missing summary counter",r=>delete r.pipeline.repairSummary.missing],
 ["negative summary counter",r=>r.pipeline.repairSummary.started=-1],
 ["missing child persistence",r=>delete r.pipeline.children[0].persistenceConfirmed],
 ["missing child settlement",r=>delete r.pipeline.children[0].settled],
 ["missing child review",r=>delete r.pipeline.children[0].needsReview],
 ["duplicate child",r=>r.pipeline.children.push({...r.pipeline.children[0]})],
 ["invalid child identity",r=>r.pipeline.children[0].jobId="invalid/identity"],
 ["invalid dot job ID",r=>r.pipeline.children[0].jobId="."],
 ["invalid parent job ID",r=>r.pipeline.children[0].jobId=".."],
 ["long job ID",r=>r.pipeline.children[0].jobId="a".repeat(129)],
 ["dot in child operation ID",r=>r.pipeline.children[0].childId="invalid.operation"],
 ["wrong maintenance identity",r=>r.maintenanceRun.operationId="unrelated-maintenance"],
 ["wrong maintenance target",r=>r.maintenanceRun.target="sub2api"],
 ["nested cycle",r=>r.maintenanceRun.action="pool-inspection"],
 ["unsafe cycle revision",r=>r.policyRevision=Number.MAX_SAFE_INTEGER+1],
 ["empty connection",r=>r.configRevision=""]
];
for(const [name,change] of invalid){const run=copyHistory();change(run);assert(!accepted(run),"invalid pipeline history adopted: "+name);}
assert(!Browser.validInventoryPage({items:[pipelineHistory],total:1},"runs",1,15,"cpa"),"new pipeline DTO entered the independent manual-receipt reader");
assert(!accepted(pipelineHistory,"sub2api")&&!Browser.validInventoryPage({items:[pipelineHistory,copyHistory()],total:2},"pool-runs",1,15,"cpa"),"wrong target or duplicate parent history adopted");
const legacy={operationId:"legacy-original",target:"cpa",action:"execute",at:historyStarted,code:"stock_empty",finishedAt:historyFinished};
assert(Browser.validInventoryPage({items:[pipelineHistory,legacy],total:2},"pool-runs",1,15,"cpa"),"unified page lost independent legacy receipts");
`)
}

func TestFrontendMonitorHistoryActivityRequiresMatchingReadback(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, `
const empty={items:[],total:0};
for (const resource of ["pool-runs","runs"]) {
  const valid=(data,activity)=>Browser.validInventoryPage(data,resource,1,15,"sub2api",activity);
  assert(valid(empty)&&valid(empty,""),"default history lost compatibility");
  assert(!valid({...empty,activity:"any"})&&!valid({...empty,activity:null}),"default list accepted an incompatible filter");
  for(const activity of ["any","cleanup","replenish","relogin","other"]) {
    assert(valid({...empty,activity},activity),"rejected filtered empty page "+activity);
    for(const echo of [undefined,null,"",false,0,activity==="any"?"other":"any"]) {
      assert(!valid({...empty,activity:echo},activity),"accepted missing or mismatched activity "+activity);
    }
  }
  for(const activity of ["toString","unknown",null,false,0]) {
    assert(!valid({...empty,activity},activity),"accepted unsupported filter "+activity);
  }
}
`)
}

func TestFrontendMonitorHistoryNeverPromotesUnknownOrResolvedWorkToSuccess(t *testing.T) {
	vm := frontendBrowserVM(t, "poolPipeline")
	frontendPollingRun(t, vm, frontendPipelineHistoryData+`
const before=JSON.stringify(pipelineHistory);
assert(Browser.pipelineOutcome(pipelineHistory).tone==="low"&&!Browser.pipelineInProgress(pipelineHistory),"unconfirmed cycle became running or successful");
const resolved=copyHistory();Object.assign(resolved.pipeline,{phase:"resolved",resolvedAt:historyFinished,resolution:"finish-waiting"});
assert(Browser.pipelineOutcome(resolved).label==="等待已结束，原结果待核实"&&Browser.pipelineOutcome(resolved).tone==="low"&&!Browser.pipelineInProgress(resolved),"explicit end-waiting invented successful execution");
for(const field of ["phase","state"]){const run=copyHistory();run.pipeline[field]="future_value";assert(Browser.pipelineOutcome(run).tone==="unknown"&&!Browser.pipelineInProgress(run),"unknown "+field+" was successful or scheduled progress");}
const settled=copyHistory();settled.finishedAt=settled.pipeline.finishedAt=historyFinished;Object.assign(settled.pipeline,{phase:"settled",state:"settled",needsReview:false,code:""});
Object.assign(settled.pipeline.children[0],{state:"settled",settled:true,persistenceConfirmed:true,needsReview:false,code:""});
assert(Browser.pipelineOutcome(settled).tone==="neutral"&&Browser.pipelineChildOutcome(settled.pipeline.children[0]).tone==="neutral","durable settlement was treated as login/upload success");
for(const field of ["settled","persistenceConfirmed"]){const run=copyHistory(settled);run.pipeline.children[0][field]=false;assert(Browser.pipelineOutcome(run).tone==="unknown"&&Browser.pipelineChildOutcome(run.pipeline.children[0]).tone==="low","incomplete child evidence counted as settlement: "+field);}
for(const state of ["queued","running","waiting_input","finalizing"]){const run=copyHistory();Object.assign(run.pipeline,{phase:"repair_wait",state,needsReview:false,children:[]});assert(Browser.pipelineInProgress(run)&&Browser.pipelineOutcome(run).tone==="running","known working state lost progress: "+state);}
const unknownChild={...settled.pipeline.children[0],state:"future_value"};assert(Browser.pipelineChildOutcome(unknownChild).tone==="unknown","unknown child state inherited successful flags");
assert(JSON.stringify(pipelineHistory)===before,"read-only history presentation mutated original evidence");
`)
}

func TestFrontendMonitorHistoryReadRouteCannotMutateOrReplaceManualReceiptRoute(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, `
var calls=[],errors=[],responses=[];
var fetch=async(url,options)=>{calls.push({url,options});return {ok:true,status:200,json:async()=>({items:[],total:0})};};
Browser.inventoryRequest("synthetic","pool-runs?target=cpa&operationId=original-child&page=1&pageSize=15").then(value=>responses.push(value));
Browser.inventoryRequest("synthetic","runs?target=cpa&operationId=original-manual&page=1&pageSize=1").then(value=>responses.push(value));
for(const options of [{method:"POST",body:{}},{download:true},{body:{}}])Browser.inventoryRequest("synthetic","pool-runs",options).catch(error=>errors.push(error.message));
`)
	frontendPollingRun(t, vm, `
assert(calls.length===2&&responses.length===2&&errors.length===3,"history writes/downloads reached transport or read failed");
assert(calls[0].url==="/api/pool-monitor/runs?target=cpa&operationId=original-child&page=1&pageSize=15"&&calls[1].url==="/api/inventory/runs?target=cpa&operationId=original-manual&page=1&pageSize=1","unified history changed the exact manual receipt authority");
assert(calls.every(call=>call.options.method==="GET"&&call.options.headers["X-Console-Token"]==="synthetic"&&call.options.cache==="no-store"),"history changed local authentication or admitted a mutation");
`)
}

func TestFrontendMonitorHistoryCleanupRequiresBoundConfirmation(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "inventory/common")
	frontendPollingRun(t, vm, `
const selected={operationId:"cleanup-receipt",remoteId:"51",upstreamStatus:401,repairDecision:"local_absence",
 observedAt:"2026-12-20T00:00:00Z",outcome:"deleted",code:"delete_confirmed"};
const other={...selected,remoteId:"52"};
const cleanupRows=(change={},extra={})=>{
 const run={target:"sub2api",action:"auto-maintain",operationId:selected.operationId,cleaned:2,cleanupDispatched:2,code:"automatic_complete",
   cleanupResults:[{...selected,...change},other],...extra};
 const before=JSON.stringify(run);
 const tree=RepairUI.CleanupResults({run});
 assert(JSON.stringify(run)===before,"presentation modified a saved receipt");
 return [51,52].map(id=>content(findMatching(tree,n=>n?.props?.["data-remote-id"]===String(id))));
};
assert(cleanupRows().every(row=>row.includes("已删除")),"lost matching confirmations");
for(const field of ["initialObservation","observation"]){
 const info=cleanupRows({}, {[field]:{records:[{remoteId:"51",email:"unbound@example.invalid",account:{name:"unbound name"}}]}})[0];
 assert(info.includes("远端账号 #51")&&!info.includes("unbound"),"observation supplied an unrecorded cleanup identity");
}
for (const flag of [{uncertain:true},{outcome:"unknown"},{outcome:"not_accepted"},{success:false},{ok:false}]) {
 assert(cleanupRows({},flag).every(row=>row.includes("待核实")&&!row.includes("已删除")),"top-level conflict certified a deletion "+JSON.stringify(flag));
}
for(const change of [{code:"delete_unknown"},{code:""},{outcome:"not_sent"},{outcome:"retained"},{outcome:"unknown"},
  {operationId:"other-operation"},{operationId:undefined},{verificationCode:"delete_rejected"},{httpStatus:502},
  {httpStatus:null},{observedAt:null},{upstreamStatus:429}]){
 const [invalid,confirmed]=cleanupRows(change);
 assert(!invalid.includes("已删除")&&invalid.includes("待核实"),"conflict confirmed a deletion "+JSON.stringify(change));
 assert(confirmed.includes("已删除"),"an unrelated valid deletion lost its own receipt");
}
const historical={remoteId:"51",upstreamStatus:429,outcome:"deleted",code:"delete_confirmed"};
assert(cleanupRows({}, {cleanupResults:[historical,other]})[0].includes("待核实"),"unbound cleanup row claimed a deletion");
const later={...historical,operationId:selected.operationId,outcome:"unknown",code:"delete_unknown",verificationCode:"absence_confirmed"};
assert(cleanupRows({}, {target:"cpa",cleanupResults:[later]})[0].includes("后续已核实"),"CPA follow-up was discarded");
assert(!cleanupRows({}, {cleanupResults:[later]})[0].includes("后续已核实"),"Sub2API treated later absence as a deletion receipt");
const cpaHttp=code=>cleanupRows({}, {target:"cpa",cleanupResults:[{...historical,operationId:selected.operationId,code,httpStatus:500}]})[0];
assert(!cpaHttp("delete_confirmed").includes("已删除")&&cpaHttp("delete_confirmed").includes("待核实"),"failed HTTP confirmed CPA delivery");
assert(cpaHttp("absence_confirmed").includes("不存在")&&!cpaHttp("absence_confirmed").includes("已删除"),"independent CPA proof was lost or promoted to a deletion receipt");
assert(requests.length===0,"reading a deletion receipt sent work");
`)
}

func TestFrontendMonitorHistoryCleanupSummaryRejectsConflictingTotals(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "inventory/runExpanded")
	frontendPollingRun(t, vm, `
const row={remoteId:"51",operationId:"cleanup-receipt",upstreamStatus:401,observedAt:"2026-12-20T00:00:00Z",outcome:"deleted",code:"delete_confirmed"};
const run={target:"sub2api",action:"auto-maintain",operationId:row.operationId,cleaned:1,cleanupDispatched:1,code:"automatic_complete",
  cleanupStage:{code:"cleanup_complete",cleaned:1,dispatched:1,pending:0},replenishStage:{code:"automatic_disabled",pending:0},cleanupResults:[row]};
function cleanupFacts(receipt){
 const tree=RepairUI.RunExpandedBody({run:receipt,id:"history-detail",headingId:"history-heading",clockText:()=>"00:00"});
 const stage=findMatching(tree,n=>n.type?.name==="MaintenanceStages");
 const cleanup=findMatching(stage.type(stage.props),n=>n.props?.["aria-label"]==="清理阶段");
 return {status:content(findMatching(cleanup,n=>n.props?.className==="rf-stage-status")),facts:findMatching(cleanup,n=>n.type?.name==="ExecutionFacts").props.run};
}
assert(cleanupFacts(run).facts.cleaned===1,"lost a confirmed cleanup");
for (const pending of [0,1]) {
 const result=cleanupFacts({...run,cleaned:0,cleanupStage:{...run.cleanupStage,pending,cleaned:0},
   cleanupResults:[{...row,outcome:"unknown",code:"delete_unknown"}]});
 assert(result.status.includes("待核实")&&result.facts.cleaned===undefined,"cleanup_complete masked an unconfirmed deletion");
}
for(const change of [{uncertain:true},{success:false},{cleanupStage:{...run.cleanupStage,ok:false}},
 {cleaned:2},{cleanupStage:{...run.cleanupStage,cleaned:2}},{cleanupDispatched:0},{cleanupResults:[{...row,code:"delete_unknown"}]},
 {cleanupResults:[{...row,operationId:"other"}]},{cleanupResults:[row,row]}, {cleanupResults:[null]}]){
 const current={...run,...change};
 const result=cleanupFacts(current);
 assert(result.status.includes("待核实"),"unreliable cleanup counted as completed "+JSON.stringify(change));
 assert(result.facts.cleaned===undefined,"unverified cleanup count reached stage facts");
}
`)
}
