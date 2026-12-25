package console

import "testing"

func TestFrontendProbeHistoryKeepsFiveNewestCompletedObservationsInTimeOrder(t *testing.T) {
	vm := frontendBrowserVM(t, "accountQuality")
	frontendPollingRun(t, vm, `
const entries=Array.from({length:8},(_,index)=>({id:"probe-"+index,kind:index%2?"pelican":"candy",status:"success",verdict:"normal",score:1,total:1,model:"synthetic-"+index,finishedAt:"2026-11-06T01:00:00.00000000"+index+"Z"}));
const snapshot={probeHistory:[...entries].reverse()},before=JSON.stringify(snapshot);
const history=Browser.qualityProbeHistory(snapshot);
assert(history.length===5&&history.map(item=>item.id).join()==="probe-3,probe-4,probe-5,probe-6,probe-7","history truncation used input order, HTTP order, or lost nanosecond precision");
assert(history.every(item=>item.title.includes("synthetic-")&&item.title.includes("2026-")),"historical identity or time disappeared from tooltips");
assert(JSON.stringify(snapshot)===before,"history sorting mutated server snapshot");
const duplicate={...entries[7],status:"failed",errorCode:"http_error",httpStatus:503,finishedAt:"2026-11-06T01:00:01Z"};
const combined=Browser.qualityProbeHistory({probeHistory:[duplicate,...entries,{...entries[7],kind:"candy"}]});
assert(combined.length===5&&combined.filter(item=>item.id===duplicate.id&&item.kind===duplicate.kind).length===1,"duplicate attempt consumed multiple history cells");
assert(combined.at(-1).status==="failed"&&combined.at(-1).tone==="danger","older duplicate replaced newer outcome");
assert(combined.some(item=>item.id===duplicate.id&&item.kind==="candy"),"same id in distinct probe kinds was collapsed");
`)
}

func TestFrontendProbeHistoryFiltersKindBeforeChoosingNewestFive(t *testing.T) {
	vm := frontendBrowserVM(t, "accountQuality")
	frontendPollingRun(t, vm, `
const candy=Array.from({length:7},(_,index)=>({id:"candy-"+index,kind:"candy",status:"success",verdict:"normal",score:1,total:1,model:"candy-model-"+index,finishedAt:"2026-11-06T01:00:00.00000000"+index+"Z"}));
const drawing=Array.from({length:7},(_,index)=>({id:"drawing-"+index,kind:"pelican",status:"success",model:"drawing-model-"+index,finishedAt:"2026-11-06T01:00:01.00000000"+index+"Z"}));
const snapshot={probeHistory:[...drawing,...candy].reverse()},before=JSON.stringify(snapshot);
const filtered=Browser.qualityProbeHistory(snapshot,"candy");
assert(filtered.length===5&&filtered.map(item=>item.id).join()==="candy-2,candy-3,candy-4,candy-5,candy-6","newer drawing records evicted candy history or kind filtering happened after truncation");
assert(filtered.every(item=>item.kind==="candy"&&item.measured&&item.label==="通过"),"candy filtering fabricated results from completed drawings");
const combined=Browser.qualityProbeHistory(snapshot);
assert(combined.length===5&&combined.map(item=>item.id).join()==="drawing-2,drawing-3,drawing-4,drawing-5,drawing-6","optional kind filter changed the default combined history");
const duplicate={...candy[6],status:"failed",errorCode:"http_error",httpStatus:503,finishedAt:"2026-11-06T01:00:02Z"};
const deduplicated=Browser.qualityProbeHistory({probeHistory:[duplicate,...snapshot.probeHistory,{...duplicate,kind:"pelican"}]},"candy");
assert(deduplicated.length===5&&deduplicated.map(item=>item.id).join()==="candy-2,candy-3,candy-4,candy-5,candy-6"&&deduplicated.at(-1).status==="failed"&&deduplicated.at(-1).tone==="danger","kind filtering lost newest duplicate outcome or mixed probe identity");
assert(Browser.qualityProbeHistory({probeHistory:drawing},"candy").length===0&&Browser.qualityProbeHistory({probeHistory:[]},"candy").length===0,"drawing-only or empty history invented a candy attempt");
const oldMeasurement={id:"old-six-question-measurement",kind:"candy",status:"success",verdict:"normal",score:6,total:6,model:"old-suite",finishedAt:"2026-11-06T03:00:00Z"};
for (const kind of ["", "candy", "pelican"]) {
 assert(Browser.qualityProbeHistory({probeHistory:[oldMeasurement]},kind).length===0,"obsolete six-question score entered current probe history");
}
assert(JSON.stringify(snapshot)===before,"kind filtering mutated server evidence");
`)
}

func TestFrontendProbeHistoryFiltersInvalidRecordsWithoutInventingAttempts(t *testing.T) {
	vm := frontendBrowserVM(t, "accountQuality")
	frontendPollingRun(t, vm, `
const valid={id:"safe",kind:"candy",status:"success",verdict:"normal",score:1,total:1,finishedAt:"2026-11-06T00:00:00Z"};
for(const entry of [null,[],{}, {...valid,id:""},{...valid,kind:"unrecognized"},{...valid,status:"running"},{...valid,status:"queued"},{...valid,status:"unknown"},{...valid,finishedAt:undefined},{...valid,finishedAt:"not-a-date"},{...valid,score:null},{...valid,score:-1},{...valid,score:2},{...valid,total:0},{...valid,total:1.5},{...valid,verdict:"unknown"},{...valid,score:0},{...valid,verdict:"degraded"},{...valid,httpStatus:403},{...valid,httpStatus:503},{...valid,kind:"pelican",httpStatus:302}]){
 assert(Browser.qualityProbeHistory({probeHistory:[entry]}).length===0,"unconfirmed input became historical probe: "+JSON.stringify(entry));
}
const secret="SYNTHETIC_PRIVATE_RESPONSE_NOT_FOR_PRESENTATION";
const safe=Browser.qualityProbeHistory({probeHistory:[{...valid,model:" synthetic-model ",message:secret,rawResponse:secret,html:secret,credentials:secret}]});
assert(safe.length===1&&safe[0].title.includes("模型：synthetic-model")&&!JSON.stringify(safe).includes(secret),"history copied private fields into public presentation");
assert(Browser.qualityProbeHistory({probeHistory:[]}).length===0&&Browser.qualityProbeHistory().length===0,"missing history was padded with empty cells");
`)
}

func TestFrontendProbeHistoryRejectsContradictoryScoresAndObsoleteRules(t *testing.T) {
	vm := frontendBrowserVM(t, "accountQuality")
	frontendPollingRun(t, vm, `
const base={id:"single-candy",kind:"candy",status:"success",total:1,finishedAt:"2026-11-06T00:00:00Z"};
for(const [verdict,score,valid] of [["normal",1,true],["degraded",0,true],["normal",0,false],["degraded",1,false]]){
 const entry={...base,verdict,score},result={ruleVersion:"candy-v1",verdict,score,total:1,checkedAt:base.finishedAt};
 assert(Boolean(Browser.qualityResult({lastResult:result}))===valid,"current result used contradictory score and verdict");
 for(const kind of ["","candy"]){
  const history=Browser.qualityProbeHistory({probeHistory:[entry]},kind);
  assert(history.length===Number(valid),"contradictory score/verdict became a history cell: "+JSON.stringify({verdict,score,kind}));
  if(valid)assert(history[0].label===(score===1?"通过":"答案不符")&&history[0].tone===(score===1?"success":"warning"),"consistent candy result lost its outcome");
 }
}
const mixed={probeHistory:[{...base,verdict:"normal",score:1},{...base,id:"contradictory",verdict:"normal",score:0,finishedAt:"2026-11-06T00:01:00Z"}]};
assert(Browser.qualityProbeHistory(mixed,"candy").map(item=>item.id).join()===base.id,"contradictory newer record consumed a cell or erased confirmed evidence");
for (const fields of [{ruleVersion:"reasoning-six-v1",score:5,total:6},{ruleVersion:"reasoning-six-v1",score:1,total:1},{ruleVersion:"candy-v1",score:6,total:6},{score:1,total:1}]){
 const snapshot={lastResult:{...fields,checkedAt:base.finishedAt,verdict:"normal"},lastAttempt:{status:"success"}};
 assert(Browser.qualityResult(snapshot)===null&&Browser.describeQuality(snapshot).label==="结果未知","unsupported result became a current measurement");
}
`)
}

func TestFrontendProbeHistoryColorsSeparateScoresDrawingFailuresAndUnknownResponses(t *testing.T) {
	vm := frontendBrowserVM(t, "accountQuality")
	frontendPollingRun(t, vm, `
const base={id:"synthetic",kind:"candy",status:"failed",finishedAt:"2026-11-06T00:00:00Z"};
for(const [patch,tone,label,measured] of [
 [{status:"success",verdict:"normal",score:1,total:1},"success","通过",true],
 [{status:"success",verdict:"degraded",score:0,total:1},"warning","答案不符",true],
 [{kind:"pelican",status:"success"},"success","绘图完成",false],
 [{httpStatus:403,errorCode:"forbidden"},"danger","检测失败",false],
 [{kind:"pelican",httpStatus:503,errorCode:"http_error"},"danger","检测失败",false],
 [{httpStatus:429,errorCode:"http_error"},"warning","请求限流",false],
 [{errorCode:"rate_limited"},"warning","请求限流",false],
 [{httpStatus:403,errorCode:"rate_limited"},"danger","检测失败",false],
 [{httpStatus:200,errorCode:"invalid_response"},"warning","结果未确认",false],
 [{httpStatus:200,errorCode:"unexpected_content_type"},"warning","结果未确认",false],
 [{httpStatus:200,errorCode:"invalid_stream"},"warning","结果未确认",false],
 [{httpStatus:200,errorCode:"invalid_answer_format"},"warning","结果未确认",false],
 [{errorCode:"persistence_failed"},"warning","结果未确认",false],
]){
 const [item]=Browser.qualityProbeHistory({probeHistory:[{...base,...patch}]});
 assert(item&&item.tone===tone&&item.label===label&&item.measured===measured,"probe outcome colors or evidence were conflated: "+JSON.stringify(patch));
 assert(!item.title.includes("0/0")&&(!measured||item.title.includes(patch.score+"/"+patch.total+" 题正确")),"real zero disappeared or unmeasured failure gained score");
 if(patch.kind==="pelican")assert(item.title.includes("鹈鹕绘图")&&!item.title.includes("题正确"),"drawing completion became candy score");
}
`)
}

func TestFrontendProbeHistoryKeepsAttemptStateSeparateFromCompletedEvidence(t *testing.T) {
	vm := frontendBrowserVM(t, "accountQuality")
	frontendPollingRun(t, vm, `
const result={ruleVersion:"candy-v1",verdict:"normal",score:1,total:1,checkedAt:"2026-11-04T00:00:00Z"};
const passed={...result,id:"passed",kind:"candy",status:"success",finishedAt:result.checkedAt};
const failed={id:"failed",kind:"pelican",status:"failed",finishedAt:"2026-11-05T00:00:00Z",httpStatus:503};
for(const [status,state,label] of [["queued","queued","排队中"],["running","active","检测中"],["cancelled","eligible","已取消"],["skipped","eligible","已跳过"]]){
 const lastAttempt={status,checkId:"new-attempt"};
 const attempts=["candy","pelican"].map(kind=>({kind,id:lastAttempt.checkId,status,finishedAt:"2026-11-06T00:00:00Z"}));
 const snapshot={state,lastResult:result,lastAttempt,probeHistory:[passed,failed,...attempts]};
 const history=Browser.qualityProbeHistory(snapshot),view=Browser.describeQuality(snapshot);
 assert(history.map(item=>item.id).join()==="passed,failed"&&history[0].measured&&!history[1].measured,"latest attempt displaced completed history: "+status);
 assert(view.label===label&&view.historical&&view.result===result,"retained evidence obscured latest attempt: "+status);
}
`)
}

func TestFrontendProbeHistoryNeverReconstructsAttemptsFromCurrentSummary(t *testing.T) {
	vm := frontendBrowserVM(t, "accountQuality")
	frontendPollingRun(t, vm, `
const result={ruleVersion:"candy-v1",verdict:"degraded",score:0,total:1,model:"current-model",checkedAt:"2026-11-05T00:00:00Z"};
const known={lastResult:result,lastAttempt:{checkId:"check",status:"success"}};
const failure={checkId:"failed-check",status:"failed",errorCode:"timeout",httpStatus:503,startedAt:"2026-11-05T23:59:00Z",finishedAt:"2026-11-06T00:00:00Z"};
for(const probeHistory of [undefined, null, {}, "invalid", []]){
 for(const lastAttempt of [known.lastAttempt,failure,{status:"success",finishedAt:result.checkedAt},{status:"running"}]){
  const snapshot={lastResult:result,lastAttempt,probeHistory};
  assert(Browser.qualityProbeHistory(snapshot).length===0,"current result or latest attempt fabricated a historical observation");
  assert(Browser.qualityResult(snapshot)===result,"missing history hid a valid current measurement");
 }
}
for(const patch of [{},{startedAt:undefined},{startedAt:"2026-11-07T00:00:00Z"},{httpStatus:undefined},{httpStatus:0},{httpStatus:99},{httpStatus:600}]){
 const attempt={...failure,...patch};
 assert(Browser.qualityProbeHistory({lastAttempt:attempt}).length===0,"latest attempt generated a history cell");
}
const explicit={...result,id:"published-record",kind:"candy",status:"success",finishedAt:result.checkedAt};
const page={...known,lastAttempt:failure,probeHistory:[explicit]};
const observed=Browser.qualityProbeHistory(page);
assert(observed.length===1&&observed[0].id===explicit.id&&observed[0].title.includes("0/1 题正确"),"failed attempt rewrote a recorded measurement");
assert(Browser.describeQuality(page).label==="检测失败","recorded history concealed the latest failure");
assert(Browser.qualityProbeHistory({...page,state:"active",lastAttempt:{status:"running"}}).length===1,"pending work erased confirmed history or generated another completed run");
`)
}
