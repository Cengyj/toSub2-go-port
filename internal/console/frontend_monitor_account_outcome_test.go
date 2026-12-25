package console

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/grafana/sobek"

	"tosub2-go-port/internal/replenish"
)

// Exercise the Go projection, especially the absent upload time and the
// explicit zero counters after the preparation has finished successfully.
func frontendProbeReceipt(id string, backup bool) replenish.Run {
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	c := replenish.AccountCandidate{SourceID: "account:original-job", JobID: "original-job", AccountID: "original-job", Email: "original@example.invalid"}
	a := replenish.AccountAttempt{
		AccountPreparation: replenish.AccountPreparation{Candidate: c, ChildID: "original-child", JobID: c.JobID,
			Status: "succeeded", AuthorizationSaved: true, Settled: true, ExecutionDone: true, PersistenceConfirmed: true},
		Delivery: replenish.AccountDelivery{ParentOperationID: id, OperationID: "original-child", Target: "sub2api",
			PolicyRevision: 1, ConfigRevision: "synthetic-connection", Instance: "https://synthetic.invalid",
			SourceID: c.SourceID, AccountID: c.AccountID, JobID: c.JobID, Marker: "tosub2-upload-v1-" + strings.Repeat("a", 64),
			Outcome: "not_sent", Code: "quality_gate_blocked"},
	}
	r := replenish.Run{Schema: 1, OperationID: id, Target: a.Delivery.Target, Action: "auto-maintain", PolicyRevision: a.Delivery.PolicyRevision,
		ConfigRevision: a.Delivery.ConfigRevision, At: start, FinishedAt: start.Add(time.Minute), AccountAttempts: []replenish.AccountAttempt{a},
		Code: "automatic_attention", Planned: 1, Remaining: 1, StockShortfall: &replenish.StockShortfall{},
		PolicySnapshot: &replenish.RunPolicy{IntervalMinutes: 5},
		CleanupStage:   &replenish.RunStage{Code: "automatic_disabled"}, ReplenishStage: &replenish.RunStage{Code: "inventory_empty", Planned: 1, Remaining: 1}}
	if backup {
		c := replenish.ClaimRef{ID: strings.Repeat("a", 64), OperationID: "other-credential", Generation: 1}
		r.Claims = []replenish.ClaimRef{c}
		r.Results = []replenish.UploadResult{{ID: c.ID, OperationID: c.OperationID, State: "accepted", Outcome: "saved", Code: "remote_accepted", RemoteID: "21"}}
		r.Code, r.Accepted, r.Dispatched, r.Remaining, r.StockShortfall = "automatic_complete", 1, 1, 0, nil
		r.ReplenishStage = &replenish.RunStage{Code: "satisfied", Planned: 1, Accepted: 1, Dispatched: 1}
	}
	return r
}

func frontendProbeComponentVM(t *testing.T) *sobek.Runtime {
	t.Helper()
	vm := frontendAutoRepairComponentVM(t, "inventory/runExpanded")
	rows := []replenish.Run{frontendProbeReceipt("maintenance-original", false), frontendProbeReceipt("maintenance-original", true)}
	for _, r := range rows {
		if !r.Settled() {
			t.Fatalf("synthetic fixture does not represent a settled %s receipt", r.Code)
		}
	}
	data, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := vm.Set("probeReceipts", string(data)); err != nil {
		t.Fatal(err)
	}
	frontendPollingRun(t, vm, frontendProbeAccountHistory)
	return vm
}

const frontendProbeAccountHistory = frontendPipelineHistoryData + frontendWaitingAccount + `
function probeRun(target="cpa",code="quality_gate_blocked"){
 const run=JSON.parse(probeReceipts)[0];
 const a=run.accountAttempts[0];
 run.target=a.delivery.target=target;
 a.delivery.code=code;
 return run;
}
function fallback(run, source){
 const {code,accepted,dispatched,remaining,replenishStage,claims,results}=JSON.parse(probeReceipts)[1];
 Object.assign(run,{code,accepted,dispatched,remaining,replenishStage,stockShortfall:undefined});
 const remoteId=run.target==="cpa"?"synthetic.json":"21";
 if(source==="account"){
  const other=waitingEvidence(run,"backup").accountAttempts[0];
  Object.assign(other,{status:"succeeded",executionDone:true,persistenceConfirmed:true,settled:true,authorizationSaved:true});
  Object.assign(other.delivery,{outcome:"saved",code:"remote_accepted",uploadedAt:historyFinished,remoteId});
  run.accountAttempts.push(other);
 }else{
  results[0].remoteId=remoteId;
  Object.assign(run,{claims,results});
 }
 return run;
}
const body=run=>RepairUI.RunExpandedBody({run,id:"history-detail",headingId:"heading",clockText:()=>"00:00"});
function part(tree,name){
 const node=findMatching(tree,n=>n.type?.name===name);
 return node?.type(node.props);
}
function inspectProbe(run){
 const original=JSON.stringify(run);
 const parent=copyHistory();
 parent.target=parent.pipeline.target=run.target;
 parent.code="";
 parent.finishedAt=parent.pipeline.finishedAt=historyFinished;
 Object.assign(parent.pipeline,{phase:"settled",state:"settled",needsReview:false,children:[],code:"",maintenanceCode:run.code});
 parent.maintenanceRun=run;
 const cycle=part(body(parent),"PipelineExpandedBody");
 const maintenance=part(cycle,"PipelineMaintenance");
 const detail=body(run);
 const stages=part(detail,"MaintenanceStages");
 const replenishment=findMatching(stages,n=>n.props?.["aria-label"]==="补号阶段");
 const status=findMatching(replenishment,n=>n.props?.className==="rf-stage-status");
 const result={
  parent:content(findMatching(cycle,n=>n.props?.className==="rf-detail-intro")),
  combined:content(findMatching(maintenance,n=>n.props?.className==="rf-section-heading")),
  detail:content(findMatching(detail,n=>n.props?.className==="rf-reason")),
  label:content(status), tone:status?.props["data-tone"],
  reason:content(findMatching(replenishment,n=>n.props?.className==="rf-stage-reason")),
  facts:content(part(replenishment,"ExecutionFacts")), account:content(part(detail,"AccountSourceAttempts")),
  uploads:content(part(replenishment,"UploadResults")),
 };
 assert(original===JSON.stringify(run)&&requests.length===0,"display mutated evidence or started work");
 return result;
}
`

func TestFrontendMonitorProbeAccountUnsent(t *testing.T) {
	vm := frontendProbeComponentVM(t)
	frontendPollingRun(t, vm, `
for (const target of ["cpa","sub2api"]) for (const code of ["quality_gate_blocked","quality_probe_http_402","quality_settings_unavailable"]){
 const run=probeRun(target,code);
 const info=inspectProbe(run);
 assert(info.label.includes("未上传")&&info.tone!=="good","unsent login reduced to inventory shortage: "+info.label);
 assert(info.parent.includes("未上传")&&info.combined.includes("未上传"),"unified parent concealed unsent account: "+info.parent);
 for(const text of [info.detail,info.reason,info.account]){
  assert(text.includes("登录授权已保存")&&text.includes("未上传"),"authorization and delivery not separated: "+text);
  assert(text.includes(code==="quality_probe_http_402"?"402":code==="quality_gate_blocked"?"检查":"策略"),"specific probe failure omitted: "+text);
 }
 const standalone=body({...run,action:"execute",code:"inventory_empty",cleanupStage:undefined,replenishStage:undefined});
 assert(content(standalone).includes("登录授权已保存")&&content(standalone).includes("未上传"),"independent history lost gate refusal");
}
const plain=probeRun();delete plain.accountAttempts;
assert(inspectProbe(plain).reason.includes("本轮本地库存为 0 条"),"true empty inventory lost its original explanation");
`)
}

func TestFrontendMonitorProbeAccountIndependentFallback(t *testing.T) {
	vm := frontendProbeComponentVM(t)
	frontendPollingRun(t, vm, `
for (const target of ["cpa","sub2api"]) for (const source of ["account","credential"]){
 const run=fallback(probeRun(target),source);
 const info=inspectProbe(run);
 assert(info.facts.includes("确认保存1")&&info.combined.includes("1 条")&&info.reason.includes("1 条"),"confirmed independent fallback lost or counted twice: "+JSON.stringify(info));
 assert(info.account.includes("未上传")&&info.reason.includes("未上传")&&!info.reason.includes("库存为 0"),"fallback hid the skipped account");
 const pending=inspectProbe({...run,pending:1,replenishStage:{...run.replenishStage,pending:1}});
 assert(pending.parent.includes("待核实")&&pending.combined.includes("待核实")&&pending.label.includes("待核实")&&pending.tone!=="good","pending evidence lost precedence");
}
`)
}

func TestFrontendMonitorProbeAccountConflictingEvidence(t *testing.T) {
	vm := frontendProbeComponentVM(t)
	frontendPollingRun(t, vm, `
for(const change of [
 r=>r.accepted=2, r=>r.replenishStage.accepted=2,r=>r.accepted=null,r=>r.replenishStage.dispatched=0,
 r=>r.accepted=undefined,r=>r.replenishStage.pending=null,r=>r.claims[0].generation=0,
 r=>r.accountAttempts=null,r=>r.claims=null,r=>r.claims[0]=null,
 r=>r.accountAttempts[0].delivery.parentOperationId="another-owner",r=>r.accountAttempts[0].delivery.target="sub2api",
 r=>r.accountAttempts[0].delivery.outcome="unknown",r=>r.accountAttempts[0].authorizationSaved=false,
 r=>r.accountAttempts[0].persistenceConfirmed=false, r=>r.accountAttempts[0].status="running",
 r=>r.accountAttempts[0].delivery.confirmedAt=historyFinished,r=>r.accountAttempts.push(r.accountAttempts[0]),
 r=>r.results[0].operationId="different-operation",r=>r.results[0].httpStatus=502,r=>r.results[0].outcome="unknown",
 r=>r.results[0].remoteId="",r=>r.results[0]=null,r=>r.claims[0].operationId=r.results[0].operationId=r.accountAttempts[0].childId,
 r=>r.results=[], r=>r.results.push(r.results[0])
]){
 const run=fallback(probeRun(),"credential");
 change(run);
 const result=inspectProbe(run);
 assert(result.tone!=="good"&&result.label.includes("待核实")&&result.combined.includes("待核实")&&result.parent.includes("待核实"),"conflict promoted to success: "+change+" "+JSON.stringify(result));
 assert(!/确认保存[12]/.test(result.facts),"unconfirmed total reached facts: "+change);
}
const wrong=probeRun();Object.assign(wrong.accountAttempts[0].delivery,{outcome:"saved",remoteId:"unrelated",uploadedAt:historyFinished});
const suspicious=inspectProbe(wrong);
assert(!suspicious.account.includes("原上传已确认保存")&&suspicious.account.includes("待核实"),"probe rejection plus saved outcome claimed receipt");
`)
}

func TestFrontendMonitorProbeAccountStopReasonsAndReadback(t *testing.T) {
	vm := frontendProbeComponentVM(t)
	frontendPollingRun(t, vm, `
for(const source of ["","credential"]){
 const original=probeRun("sub2api","account_authorization_unconfirmed");
 const info=inspectProbe(source?fallback(original,source):original);
 for(const text of [info.account,info.detail,info.reason]){
  assert(text.includes("无法确认是本次登录的新授权，该账号未上传。请核对登录结果。")&&
   !text.includes("授权已保存")&&!text.includes("检查未通过")&&!text.includes("account_authorization_unconfirmed"),
   "rolled-back authorization mislabeled as fresh save or probe: "+text);
 }
 assert(info.label.includes("未上传")&&info.facts.includes("确认保存"+(source?1:0)),"unverified grant counted as a delivery");
}
for(const [code,text] of [["remote_exists","远端已有"],["identity_conflict","身份冲突"],["material_invalid","材料无效"],["account_guard_blocked","账号操作受阻"]]){
 const info=inspectProbe(probeRun("sub2api",code));
 assert(info.reason.includes(text)&&info.reason.includes("未上传")&&!info.reason.includes("检查未通过"),"identity or old authorization refusal mislabeled as a probe: "+code);
}
for(const source of ["account","credential"]) {
 const run=fallback(probeRun("sub2api"),source);
 const id="21";
 run.replenishStage.code="remote_binding_confirmed";
 if(source==="account"){
   const a=run.accountAttempts[1];
   Object.assign(a.delivery,{outcome:"unknown",code:"account_upload_unknown",httpStatus:502,uploadedAt:undefined,remoteId:undefined,
      confirmedAt:historyFinished,confirmedRemoteId:id});
   Object.assign(a,{readbackAt:historyFinished,readbackCode:"remote_binding_confirmed",readbackRemoteId:id});
 }else{
   Object.assign(run.results[0],{state:"upload_unknown",outcome:"unknown",code:"upload_result_unknown",httpStatus:502,remoteId:undefined});
   run.uploadReadback={...run.claims[0],code:"remote_binding_confirmed",remoteId:id,checkedAt:historyFinished};
 }
 const info=inspectProbe(run);
 assert(info.facts.includes("确认保存1")&&info.label.includes("1 条")&&info.reason.includes("未上传"),"valid later binding lost: "+source);
 assert(source==="account" ? info.account.includes("原上传结果待核实")&&info.account.includes("之后的只读核对") : info.uploads.includes("创建时未收到确认"),
   "readback overwrote original response: "+source);
 if(source==="account")run.accountAttempts[1].readbackRemoteId="22";
 else run.uploadReadback.generation++;
 const conflict=inspectProbe(run);
 assert(conflict.label.includes("待核实")&&!conflict.facts.includes("确认保存1"),"unrelated readback counted as save: "+source);
}
`)
}

func TestFrontendMonitorProbeAccountRequiresIndividualSaveEvidence(t *testing.T) {
	vm := frontendProbeComponentVM(t)
	frontendPollingRun(t, vm, `
for(const [target,state,code] of [["sub2api","verified","remote_verified"],["cpa","quota_pending","remote_accepted"]]){
 const compact=fallback(probeRun(target),"credential");
 delete compact.accountAttempts;delete compact.claims;
 compact.results=[{id:"old-credential",state,outcome:"saved",code}];
 const old=inspectProbe(compact);
 assert(old.combined.includes("待核实")&&!old.facts.includes("确认保存1")&&!old.uploads.includes("上传成功"),"unbound aggregate confirmed a save: "+target);
}
for (const change of [
 r=>delete r.claims,
 r=>{delete r.claims;delete r.results},
 r=>delete r.results[0].outcome,
 r=>{r.results[0].state="quota_pending";r.results[0].code="remote_accepted"},
 r=>{r.results[0].state="verified";r.results[0].code="remote_verified";r.target="sub2api";r.results[0].remoteId="21"},
 r=>{r.uploadReadback={...r.claims[0],code:"remote_binding_confirmed",remoteId:"unrelated",checkedAt:historyFinished}},
 r=>{r.replenishStage.code="remote_binding_confirmed"},
 r=>{r.advanceUploads=[{...r.results[0],operationId:"different-owner"}]},
]){
 const run=fallback(probeRun(),"credential");
 delete run.accountAttempts;
 change(run);
 const info=inspectProbe(run);
 assert(info.label.includes("待核实")&&info.parent.includes("待核实")&&!info.facts.includes("确认保存1"),"incomplete or mismatched confirmation: "+change);
}
for(const source of ["account","credential"]){
 const run=fallback(probeRun(),source);
 const a=run.accountAttempts[1],d=a?.delivery;
 const row=source==="account" ? {source,accountId:d.accountId,jobId:a.jobId,id:d.sourceId,operationId:d.operationId,
   remoteId:d.remoteId,state:"accepted",outcome:"saved",code:d.code} : {...run.results[0]};
 run.advanceUploads=[row];
 assert(inspectProbe(run).facts.includes("确认保存1"),"advance did not share the original delivery: "+source);
 row.remoteId="unrelated";
 assert(inspectProbe(run).label.includes("待核实"),"advance used a different destination: "+source);
}
for(const source of ["account","credential"]){
 const run=fallback(probeRun(),source);
 run.accountAttempts.shift();
 const duplicateTotal=inspectProbe({...run,accepted:2});
 assert(duplicateTotal.label.includes("待核实")&&!duplicateTotal.facts.includes("确认保存1"),"unconfirmed total depended on prior account refusal: "+source);
 if(source==="credential")run.results[0].httpStatus=502;
 else run.accountAttempts[0].delivery.httpStatus=502;
 const bad=inspectProbe(run);
 assert(!bad.uploads.includes("上传成功")&&!bad.account.includes("原上传已确认保存")&&bad.label.includes("待核实")&&!bad.facts.includes("确认保存1"),
  "explicit failure depended on an unrelated blocked account: "+source);
}
const failed=probeRun();
failed.code=failed.replenishStage.code="management_unauthorized";
const info=inspectProbe(failed);
assert(info.label.includes("管理密钥")&&info.account.includes("未上传"),"earlier probe hid a later target-wide failure");
`)
}
