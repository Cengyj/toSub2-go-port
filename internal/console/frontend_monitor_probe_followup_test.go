package console

import (
	"encoding/json"
	"testing"
)

func TestFrontendMonitorProbeFollowupStageStops(t *testing.T) {
	vm := frontendProbeComponentVM(t)
	frontendPollingRun(t, vm, `
for (const [code,stop] of [["count_satisfied_quota_unsupported","数量目标已达标"],["advance_batch_limit","本批已达到"],["advance_next_cycle","新批次将在下轮"]]) {
 const run=fallback(probeRun("sub2api"),"credential");
 run.replenishStage.code=code;
 const info=inspectProbe(run);
 assert(info.label.includes("未上传")&&info.tone!=="good"&&info.reason.includes("检查未通过")&&info.reason.includes("1 条")&&info.reason.includes(stop),
   "stop after another upload obscured the account refusal: "+code+" "+info.label+" "+info.reason);
 const single=body({...run,action:"execute",code,cleanupStage:undefined,replenishStage:undefined});
 const reason=content(findMatching(single,n=>n.props?.className==="rf-reason"));
 assert(reason.includes("登录授权已保存")&&reason.includes("未上传")&&reason.includes("1 条")&&reason.includes(stop),
   "manual history disagrees with the maintenance stage: "+reason);
}
`)
}

// The bounded read of a lost reply ends this round. The previous claim's
// own accepted receipt remains evidence, independent of that last check.
func TestFrontendMonitorProbeFollowupPendingLastUpload(t *testing.T) {
	vm := frontendProbeComponentVM(t)
	frontendPollingRun(t, vm, frontendProbePendingUpload+`
for (const source of ["credential","account"]) {
 const run=fallback(probeRun("sub2api"),"credential");
 pendingLastUpload(run, source);
 const info=inspectProbe(run);
 assert(info.label.includes("待核实")&&info.tone!=="good"&&info.facts.includes("确认保存1")&&info.reason.includes("1 条")&&info.reason.includes("未上传"),
   "later unknown suppressed earlier confirmed upload: "+source+" "+info.reason+" "+info.facts);
 const wrong=JSON.parse(JSON.stringify(run));
 if(source==="credential")wrong.uploadReadback.generation++;
 else wrong.accountAttempts.at(-1).delivery.configRevision="wrong";
 assert(!inspectProbe(wrong).facts.includes("确认保存1"),"unrelated readback validated aggregate");
 const failed=JSON.parse(JSON.stringify(run));
 if(source==="credential")failed.uploadReadback.code=failed.replenishStage.inspectionCode="revision_changed";
 else failed.accountAttempts.at(-1).readbackCode="revision_changed";
 const failedInfo=inspectProbe(failed);
 assert(failedInfo.label.includes("待核实")&&failedInfo.facts.includes("确认保存1"),"failed read invalidated earlier save: "+source);
 run.accepted=run.replenishStage.accepted=2;
 assert(!inspectProbe(run).facts.includes("确认保存2"),"pending operation counted as another confirmation");
}
`)
}

const frontendProbePendingUpload = `
function pendingLastUpload(run, source) {
 const code=source==="account"?"account_upload_unknown":"upload_result_unknown";
 const totals={code,pending:1,dispatched:2,planned:2};
 Object.assign(run,totals);
 if(run.replenishStage){
  Object.assign(run.replenishStage,totals);
  if(source==="credential")run.code="automatic_attention";
 }
 if(source==="credential"){
  const claim={id:"b".repeat(64),operationId:"last-credential",generation:1};
  run.claims.push(claim);
  run.results.push({id:claim.id,operationId:claim.operationId,state:"upload_unknown",outcome:"unknown",code,httpStatus:502});
  run.uploadReadback={...claim,code,checkedAt:run.finishedAt};
 } else {
  const attempt=waitingEvidence(run,"last").accountAttempts[0];
  Object.assign(attempt,{status:"succeeded",settled:true,executionDone:true,persistenceConfirmed:true,authorizationSaved:true,
    readbackCode:code,readbackAt:run.finishedAt});
  Object.assign(attempt.delivery,{outcome:"unknown",code,httpStatus:502,digest:"b".repeat(64),email:attempt.candidate.email,userId:"last-user",workspaceId:"last-space"});
  run.accountAttempts.push(attempt);
 }
 return run;
}
`

// The execute request may first return a waiting receipt. In either order,
// keep the original operation until its individual deliveries agree.
func TestFrontendMonitorProbeFollowupPolicy(t *testing.T) {
	for _, mode := range []string{"immediate", "wait", "conflict", "pending", "commit", "totalsOnly"} {
		t.Run(mode, func(t *testing.T) {
			vm := frontendMonitorEditorVM(t)
			run := frontendProbeReceipt("probe-followup", true)
			run.Target, run.AccountAttempts[0].Delivery.Target = "cpa", "cpa"
			run.Results[0].RemoteID = "other.json"
			run.Action, run.Code, run.CleanupStage, run.ReplenishStage = "execute", run.ReplenishStage.Code, nil, nil
			data, err := json.Marshal(run)
			if err != nil {
				t.Fatal(err)
			}
			if err = vm.Set("probeFinal", string(data)); err != nil {
				t.Fatal(err)
			}
			if err = vm.Set("mode", mode); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendWaitingAccount+frontendProbePendingUpload+`
const final=JSON.parse(probeFinal);
globalThis.crypto={randomUUID:()=>final.operationId};
const detail={running:false,policy:poolReady.inventoryPolicies.cpa,connection:{configured:true,revision:"synthetic-connection"}};
const posts=()=>requests.filter(r=>r.options.method==="POST");
function check(receipt){
 const tree=editor(), button=findButton(tree,"核对本地回执");
 assert(button&&recovery.runs.cpa?.id===final.operationId&&findButton(tree,"执行补充").props.disabled,
   "unresolved receipt lost original id or allowed a second execute");
 submit.props.onClick();
 assert(posts().length===1,"old execute callback bypassed the pending operation");
if(mode==="conflict"||mode==="totalsOnly")assert(content(tree).includes("补号回执不完整")&&!content(tree).includes("已核对本次操作回执"),"conflict claimed settlement");
 if(mode==="pending")assert(content(tree).includes("待核实")&&content(tree).includes("1 条")&&!content(tree).includes("已核对本次操作回执"),"pending delivery lost earlier confirmation");
 if(mode==="commit")assert(content(tree).includes("本地记录待恢复")&&!content(tree).includes("已核对本次操作回执"),"local commit claimed settlement");
 button.props.onClick();
 const read=requests.at(-1);
 assert(read.options.method==="GET"&&read.url.startsWith("/api/inventory/runs?")&&read.url.includes("operationId="+final.operationId),"wrong original receipt read");
 ok(read,{items:[receipt],total:1});
}
hook.reload();replyPool(0,poolReady);
`)
			frontendPollingRun(t, vm, `editor();`)
			frontendPollingRun(t, vm, `ok(requests[1],detail);`)
			frontendPollingRun(t, vm, `
const submit=findButton(editor(),"执行补充");
assert(submit&&!submit.props.disabled,"fixture cannot execute");
submit.props.onClick();submit.props.onClick();
assert(posts().length===1&&posts()[0].url==="/api/inventory/targets/cpa/execute","execute route or duplicate submission");
const req=JSON.parse(posts()[0].options.body);
assert(req.operationId===final.operationId&&req.policyRevision===final.policyRevision&&req.configRevision===final.configRevision,"fixture version");
const waiting=waitingEvidence({...req,target:"cpa",action:"execute",code:"waiting_account"});
const conflict={...final,accepted:2};
const totalsOnly={...final,accountAttempts:undefined,claims:undefined,results:undefined};
const pending=pendingLastUpload(JSON.parse(probeFinal),"credential");
const commit={...final,code:"local_commit_pending"};
ok(posts()[0],{immediate:final,conflict,wait:waiting,pending,commit,totalsOnly}[mode]);
`)
			switch mode {
			case "conflict":
				frontendPollingRun(t, vm, `check({...final,uncertain:true});`)
				frontendPollingRun(t, vm, `check({...final,results:[{...final.results[0],httpStatus:502}]});`)
			case "commit":
				frontendPollingRun(t, vm, `check({...final,inspectionCode:"local_commit_pending"});`)
			case "pending":
				frontendPollingRun(t, vm, `check(pending);`)
				frontendPollingRun(t, vm, `
check({...pending,code:"remote_binding_confirmed",accepted:2,pending:0,
 uploadReadback:{...pending.uploadReadback,code:"remote_binding_confirmed",remoteId:"last.json"}});
`)
			}
			if mode == "wait" || mode == "conflict" || mode == "commit" || mode == "totalsOnly" {
				frontendPollingRun(t, vm, `check(final);`)
			}
			frontendPollingRun(t, vm, `
const tree=editor();
assert(posts().length===1&&!recovery.runs.cpa&&!findButton(tree,"核对本地回执"),"final evidence did not settle exactly once");
const note=findMatching(tree,n=>n.type?.name==="Notice"&&content(n).includes("未上传"));
assert(note?.props.warning&&content(note).includes("登录授权已保存")&&content(note).includes("检查未通过")&&content(note).includes(mode==="pending"?"2 条":"1 条"),
  "policy lost the account warning or another confirmed upload: "+content(note));
`)
			frontendPollingRun(t, vm, `
assert(requests.at(-1).url==="/api/inventory/targets/cpa","no status refresh after final evidence");
ok(requests.at(-1),detail);
`)
			frontendPollingRun(t, vm, `
const fresh=findButton(editor(),"执行补充");
assert(!fresh.props.disabled,"verified status kept new executions locked");
submit.props.onClick();
assert(posts().length===1,"settlement revived the old execute callback");
`)
		})
	}
}
