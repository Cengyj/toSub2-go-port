package console

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/replenish"
)

// Compare the Go JSON projection, including omitted false flags, against the
// browser without shipping real credentials or hand-copying API defaults.
func TestFrontendMonitorAccountWaitUsesSerializedEvidence(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := replenish.AccountCandidate{SourceID: "local-synthetic", AccountID: "synthetic-account", JobID: "job." + strings.Repeat("x", 124), Email: "local@example.invalid"}
	preparation := replenish.AccountPreparation{ChildID: "synthetic-child", JobID: c.JobID, Candidate: c, Status: "completed", Settled: true, ExecutionDone: true, PersistenceConfirmed: true, AuthorizationSaved: true}
	d := replenish.AccountDelivery{ParentOperationID: "synthetic-parent", PolicyRevision: 4, ConfigRevision: "synthetic-connection", SourceID: c.SourceID, AccountID: c.AccountID, JobID: c.JobID, OperationID: preparation.ChildID, Target: "cpa", Instance: "https://synthetic.invalid", Marker: "tosub2-upload-v1-" + strings.Repeat("e", 64), Digest: strings.Repeat("a", 64), Email: c.Email, UserID: "synthetic-user", WorkspaceID: "synthetic-workspace", Outcome: "unknown", Code: "account_upload_unknown"}
	for _, name := range []string{"unknown", "legacy-status", "saved", "missing-exit", "missing-commit", "wrong-job", "wrong-target", "missing-digest", "bad-status", "saved-no-time", "sent-wait", "waiting-input", "handoff-without-review", "ended-review", "dispatching"} {
		a := replenish.AccountAttempt{AccountPreparation: preparation, Delivery: d, TransferPending: true}
		r := replenish.Run{Schema: 1, OperationID: d.ParentOperationID, At: start, PolicyRevision: d.PolicyRevision, ConfigRevision: d.ConfigRevision, Target: d.Target, Action: "execute", Code: "interrupted_check_receipts"}
		switch name {
		case "legacy-status":
			a.Status = ""
		case "saved", "saved-no-time":
			a.Delivery.Outcome, a.Delivery.RemoteID, a.Delivery.Code = "saved", "3", "remote_accepted"
			if name == "saved" {
				a.Delivery.UploadedAt = start
			}
		case "missing-exit":
			a.ExecutionDone = false
		case "missing-commit":
			a.PersistenceConfirmed = false
		case "wrong-job":
			a.Delivery.JobID = "other-job"
		case "wrong-target":
			a.Delivery.Target = "sub2api"
		case "missing-digest":
			a.Delivery.Digest = ""
		case "bad-status":
			a.Status = "unknown"
		case "sent-wait":
			r.Code = "waiting_account"
			a.TransferPending = false
		case "waiting-input":
			r.Code = "waiting_account"
			a.TransferPending, a.Settled, a.ExecutionDone, a.PersistenceConfirmed, a.AuthorizationSaved = false, false, false, false, false
			a.Status = "waiting_input"
			a.Delivery.Outcome, a.Delivery.Code, a.Delivery.Digest = "", "", ""
		case "handoff-without-review":
			r.Code = "account_wait_ended"
			r.FinishedAt = start.Add(time.Minute)
		case "ended-review":
			r.Code = "account_wait_ended_review"
			r.FinishedAt = start.Add(time.Minute)
		case "dispatching":
			a.Delivery.Outcome = "dispatching"
		}
		r.AccountAttempts = []replenish.AccountAttempt{a}
		want := name == "legacy-status" || name == "saved" || name == "unknown" || name == "waiting-input"
		if (r.CanEndTransferWait() || r.WaitingChildID() != "") != want {
			t.Fatalf("%s: unexpected backend eligibility", name)
		}
		b, err := json.Marshal(map[string]any{"run": r, "review": want, "finished": name == "ended-review"})
		if err != nil {
			t.Fatal(err)
		}
		if err := vm.Set("projectedWait", string(b)); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, `{
    const {run,review,finished}=JSON.parse(projectedWait);
    assert(Browser.canReviewAccountWait(run)===review,"mismatched review permission: `+name+`");
    assert(Browser.runFinished(run)===finished,"mismatched release: `+name+`");
  }`)
	}
}

const frontendWaitingAccount = `
function waitingEvidence(run, prefix="original"){
 const childId=prefix+"-child",jobId=prefix+"-job";
 const candidate={jobId,sourceId:"account:"+jobId,accountId:jobId,email:prefix+"@example.invalid"};
 const attempt={childId,jobId,candidate,status:"waiting_input",settled:false,authorizationSaved:false,
   delivery:{jobId,sourceId:candidate.sourceId,accountId:candidate.accountId,parentOperationId:run.operationId,
     operationId:childId,target:run.target,policyRevision:run.policyRevision,configRevision:run.configRevision,
     marker:"tosub2-upload-v1-"+"a".repeat(64),instance:"https://synthetic.invalid",outcome:"",code:""}};
 const stages=run.action==="auto-maintain"?{cleanupStage:{code:"automatic_disabled"},replenishStage:{code:run.code}}:{};
 return {...stages,...run,accountAttempts:[attempt]};
}
function endedEvidence(run,code,finishedAt){
 const a=run.accountAttempts.at(-1),review=code==="account_wait_ended_review";
 const ended={...a,status:"failed",settled:!review,executionDone:true,persistenceConfirmed:!review,needsReview:review,
  delivery:{...a.delivery,outcome:"not_sent",code}};
 return {...run,code,finishedAt,accountAttempts:[...run.accountAttempts.slice(0,-1),ended]};
}
`

const frontendInterruptedAccountTransfer = frontendWaitingAccount + `
function interruptedEvidence(target,action) {
 const base=waitingEvidence({operationId:"transfer-original",target,action,code:"interrupted_check_receipts",
   policyRevision:4,configRevision:"original-connection",at:"2026-12-20T00:00:00Z"});
 const earlier=waitingEvidence(base,"prior").accountAttempts[0],last=base.accountAttempts[0];
 const done={status:"completed",settled:true,executionDone:true,persistenceConfirmed:true};
 const prior={...earlier,...done,delivery:{...earlier.delivery,outcome:"not_sent",code:"account_login_failed"}};
 const transfer={...last,...done,transferPending:true,authorizationSaved:true,
  delivery:{...last.delivery,outcome:"unknown",code:"account_upload_unknown",digest:"a".repeat(64),
   email:last.candidate.email,userId:"synthetic-user",workspaceId:"synthetic-workspace"}};
 return {...base, accountAttempts:[prior,transfer]};
}
const interrupted=interruptedEvidence("cpa","execute");
`

func TestFrontendMonitorInterruptedAccountTransferRequiresOneFinalMarker(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, frontendInterruptedAccountTransfer+`
for(const target of ["cpa","sub2api"])for(const action of ["execute","automatic","auto-maintain"]){
 const legacy=action!=="execute",run={...interruptedEvidence(target,action),legacyWait:legacy};
 const [prior,transfer]=run.accountAttempts;
 const advance={source:"account",operationId:transfer.childId,id:transfer.candidate.sourceId,jobId:transfer.jobId,
   accountId:transfer.candidate.accountId,email:transfer.candidate.email,outcome:"unknown"};
 assert(Browser.canReviewAccountWait({...run,advanceUploads:[advance]},legacy),"the original advance reservation was rejected");
 assert(Browser.canReviewAccountWait(run,legacy)&&!Browser.runInProgress(run)&&!Browser.runFinished(run),"independent interrupted transfer was not reviewable: "+action);
 if(legacy)assert(!Browser.canReviewAccountWait(run,false)&&!Browser.canReviewAccountWait({...run,legacyWait:undefined},true),"legacy transfer authorized outside its original owner");
 for(const patch of [{action:"pool-inspection"},{action:"manual-upload"},{code:"running"},{code:"started"},{code:"local_commit_pending"},
   {finishedAt:run.at},{finishedAt:null},{accountAttempts:undefined},{accountAttempts:[]},{accountAttempts:[{}]},
   {accountAttempts:[transfer,{}]},{accountAttempts:[transfer,transfer]},{accountAttempts:[null,transfer]},
   {accountAttempts:[{transferPending:"true"}]},{accountAttempts:[{...transfer,status:"running"}]},
   {accountAttempts:[{transferPending:true}]},{accountAttempts:[{...prior,executionDone:undefined},transfer]},
   {accountAttempts:[{...prior,delivery:{...prior.delivery,code:"not_attempted"}},transfer]},
   {claims:[{operationId:transfer.childId}]},{advanceUploads:[advance,advance]},
   {advanceUploads:[{...advance,outcome:"saved"}]},{advanceUploads:[{...advance,jobId:"other-job"}]},
   ...[{settled:false},{executionDone:false},{persistenceConfirmed:false},{needsReview:true},{authorizationSaved:false},
      {authorizationSaved:undefined},{executionDone:undefined},{persistenceConfirmed:undefined},{delivery:undefined},
      {status:"unknown"},{delivery:{...transfer.delivery,outcome:"dispatching"}}]
     .map(update=>({accountAttempts:[{...transfer,...update}]}))])
   assert(!Browser.canReviewAccountWait({...run,...patch},true),"invalid transfer granted authority: "+JSON.stringify(patch));
 for(const update of [{childId:"other-child"},{jobId:"other-job"},{transferPending:false},{delivery:{...transfer.delivery,outcome:"saved"}}])
   assert(!Browser.sameAccountWait(run,{...run,accountAttempts:[prior,{...transfer,...update}]}),"different child or delivery matched a transfer");
 const finishedAt="2026-12-20T00:02:00Z",end={...run,finishedAt,code:"account_wait_ended_review"};
 assert(Browser.runFinished(end)&&Browser.sameAccountWait(run,end),"review receipt rejected");
 for(const update of [{digest:"b".repeat(64)},{instance:"https://different.invalid"},{marker:"tosub2-upload-v1-"+"c".repeat(64)},
      {workspaceId:"changed"},{userId:"changed"},{code:"different"},{httpStatus:503}]){
   const changed={...end,accountAttempts:[prior,{...transfer,delivery:{...transfer.delivery,...update}}]};
   assert(Browser.runFinished(changed)&&!Browser.sameAccountWait(run,changed),"different original delivery was accepted");
 }
 const later={...transfer,readbackAt:finishedAt,readbackRemoteId:"new-proof",readbackCode:"remote_binding_confirmed",
   delivery:{...transfer.delivery,confirmedAt:finishedAt,confirmedRemoteId:"new-proof"}};
 assert(Browser.sameAccountWait(run,{...end,accountAttempts:[prior,later]}),"later readback invalidated an unchanged original upload");
 const uncertainPrior={...prior,delivery:{...transfer.delivery,operationId:prior.childId,accountId:prior.candidate.accountId,
  sourceId:prior.candidate.sourceId,jobId:prior.jobId,email:prior.candidate.email,confirmedAt:finishedAt,confirmedRemoteId:"new-proof"}};
 for(const outcome of ["unknown","dispatching"]){
   const evidence={...uncertainPrior,delivery:{...uncertainPrior.delivery,outcome}};
   assert(!Browser.canReviewAccountWait({...run,accountAttempts:[evidence,transfer]},legacy),
     "an uncertain prior response with a later readback allowed another transfer");
   const waiting=waitingEvidence({...run,code:"waiting_account"});
   assert(!Browser.canReviewAccountWait({...waiting,accountAttempts:[evidence,...waiting.accountAttempts]},legacy),
     "an uncertain prior response allowed another login");
 }
 assert(!Browser.canReviewAccountWait({...run,accountAttempts:[prior,{...transfer,delivery:{...transfer.delivery,outcome:"not_sent",code:"not_attempted"}}]},legacy),
    "a reservation alone authorized transfer release");
 assert(!Browser.sameAccountWait(run,{...end,accountAttempts:[{...prior,delivery:{...prior.delivery,code:"changed"}},transfer]}),
   "earlier delivery changed while ending the last transfer");
 assert(!Browser.runFinished({...end,code:"account_wait_ended"})&&!Browser.runFinished({...end,code:"satisfied"})&&
   !Browser.runFinished({...end,finishedAt:"2026-12-19T23:59:59Z"}),
   "unreviewed or time-inverted handoff was treated as released");
 if(action==="auto-maintain") assert(!Browser.canReviewAccountWait({...run,replenishStage:undefined},true),"absent maintenance stage allowed review");
}
`)
}

func TestFrontendMonitorInterruptedAccountTransferHistoryRetainsOriginalEvidence(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "inventory/runExpanded")
	frontendPollingRun(t, vm, frontendInterruptedAccountTransfer+`
let original;
const renderHistory=run=>RepairUI.RunExpandedBody({run,id:"transfer",headingId:"heading",clockText:()=>"00:00",allowLegacyWait:true,onReviewWaiting:value=>original=value});
const tree=renderHistory(interrupted);
assert(content(tree).includes("本地交接")&&!content(tree).includes("等待账号准备"),"transfer was described as a pending login or a success");
findButton(tree,"核对本轮补号等待").props.onClick();
assert(original===interrupted&&!findButton(renderHistory({...interrupted,accountAttempts:undefined}),"核对本轮补号等待")&&requests.length===0,"history lost the original operation or wrote");
const end={...interrupted,code:"account_wait_ended",finishedAt:"2026-12-20T00:02:00Z"};
assert(content(renderHistory(end)).includes("无法核实")&&!content(renderHistory(end)).includes("本轮补号等待已结束"),"a contradictory transfer claimed release");
assert(content(renderHistory({...end,code:"account_wait_ended_review"})).includes("已结束，原结果仍待核实"),"local release hid the original unknown result");
`)
}

func TestFrontendMonitorInterruptedAccountTransferNeedsExactReadAndConsistentSummary(t *testing.T) {
	for _, action := range []string{"execute", "automatic", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			vm := frontendMonitorEditorVM(t)
			if err := vm.Set("transferAction", action); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendInterruptedAccountTransfer+`
const legacy=transferAction!=="execute";
const row=interruptedEvidence("cpa",transferAction),receipt={...row,legacyWait:legacy};
const [prior,transfer]=row.accountAttempts;
const selected={action:transferAction,target:"cpa",operationId:row.operationId,policyRevision:row.policyRevision,
 configRevision:row.configRevision,reviewRequest:1,legacyWait:legacy};
const detail={running:false,policy:poolReady.inventoryPolicies.cpa,connection:{configured:true,revision:"current-connection"},lastRun:row};
function renderTransfer(){return editor(selected);}
function endButton(){return findButton(renderTransfer(),"结束本轮补号等待");}
function targetRead(value){
 const request=requests.at(-1);assert(request.url==="/api/inventory/targets/cpa","missing current target summary: "+request.url);
 ok(request,value);
}
hook.reload();replyPool(0,{...poolReady,version:legacy?2:3});
`)
			frontendPollingRun(t, vm, `renderTransfer();`)
			frontendPollingRun(t, vm, `
assert(!endButton()&&requests[1].url.startsWith(legacy?"/api/pool-monitor/runs?":"/api/inventory/runs?"),"history authorized a POST without original-ID GET");
targetRead(detail);ok(requests[1],{items:[receipt],total:1});
`)
			frontendPollingRun(t, vm, `renderTransfer();`)
			frontendPollingRun(t, vm, `targetRead({...detail,lastRun:{...row,accountAttempts:[prior, {...transfer,childId:"other-child"}]}});`)
			frontendPollingRun(t, vm, `
assert(endButton()?.props.disabled,"conflicting child authorized original resolution");
function reloadTarget(){findMatching(renderTransfer(),n=>n.props?.["aria-label"]==="读取本地状态").props.onClick();renderTransfer();}
reloadTarget();
`)
			frontendPollingRun(t, vm, `targetRead({...detail,running:true});`)
			frontendPollingRun(t, vm, `assert(endButton()?.props.disabled,"running target authorized resolution");reloadTarget();`)
			frontendPollingRun(t, vm, `targetRead(detail);`)
			frontendPollingRun(t, vm, `
const button=endButton();
assert(button&&!button.props.disabled&&content(renderTransfer()).includes("本地交接"),"exact interrupted receipt could not end its wait");
confirmAccepted=true;button.props.onClick({currentTarget:{isConnected:true,disabled:false}});
`)
			frontendPollingRun(t, vm, `
const writes=requests.filter(r=>r.options.method==="POST");
assert(writes.length===1&&writes[0].url==="/api/inventory/targets/cpa/finish-waiting","wrong resolution route or repeated POST");
const body=JSON.parse(writes[0].options.body);
assert(body.operationId===row.operationId&&body.policyRevision===4&&body.configRevision==="original-connection"&&
 body.expectedAction===(legacy?transferAction:undefined)&&Object.keys(body).length===(legacy?4:3),"transfer resolution rebound the receipt or changed the API");
const final={...row,code:"account_wait_ended_review",finishedAt:"2026-12-20T00:02:00Z"};
const wrong={...final,accountAttempts:[prior,{...transfer,delivery:{...transfer.delivery,digest:"b".repeat(64)}}]};
ok(writes[0],legacy?final:wrong);
`)
			if action == "execute" {
				frontendPollingRun(t, vm, `
function recheck(value){
 const tree=renderTransfer();
 assert(!endButton()&&recovery.runs.cpa?.id===row.operationId,"unverified transfer was cleared or became actionable");
 findButton(tree,"核对本地回执").props.onClick();
 const read=requests.at(-1);
 assert(read.options.method==="GET"&&read.url.includes("operationId="+row.operationId),"recheck repeated POST or lost original ID");
 ok(read,{items:[value],total:1});
}
assert(content(renderTransfer()).includes("结果尚未核实"),"changed POST response confirmed release");
recheck(wrong);
`)
				frontendPollingRun(t, vm, `
assert(content(renderTransfer()).includes("上传证据不符"),"repeated mismatching GET erased original evidence");
recheck({...row,accountAttempts:[prior,{...transfer,delivery:{...transfer.delivery,outcome:"dispatching",code:"upload_intent"}}]});
`)
				frontendPollingRun(t, vm, `
assert(!findButton(renderTransfer(),"结束核对")&&!endButton(),"dispatching intent was released before recovery");
recheck(final);
`)
			}
			frontendPollingRun(t, vm, `
const settled=renderTransfer();
assert(!endButton()&&content(settled).includes("原结果仍待核实")&&!recovery.runs.cpa&&!recovery.waitEvidence?.size&&
 requests.filter(r=>r.options.method==="POST").length===1,"resolved transfer rewrote delivery, replayed or retained submit permission");unmount();
`)
		})
	}
}

func TestFrontendMonitorManualWaitingRequiresOriginalCompleteTuple(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, frontendWaitingAccount+`
const waiting=waitingEvidence({operationId:"manual-original",target:"cpa",action:"execute",code:"waiting_account",policyRevision:4,configRevision:"original-connection",at:"2026-12-20T00:00:00Z"});
assert(Browser.validManualAccountWait(waiting)&&Browser.runInProgress(waiting)&&!Browser.runFinished(waiting),"original account wait was not recoverable");
assert(Browser.validManualAccountWait(waitingEvidence({...waiting,target:"sub2api"})),"Sub2API lost manual waiting recovery");
for(const patch of [{target:"other"},{action:"automatic"},{action:"pool-inspection"},{operationId:"bad/id"},{operationId:"short"},{policyRevision:-1},{policyRevision:Number.MAX_SAFE_INTEGER+1},{configRevision:""},{configRevision:" "},{code:"running"},{finishedAt:"2026-12-20T00:01:00Z"}]){
 assert(!Browser.validManualAccountWait({...waiting,...patch}),"incomplete or terminal tuple gained end-waiting permission: "+JSON.stringify(patch));
}
assert(!Browser.runFinished({...waiting,finishedAt:"2026-12-20T00:01:00Z"}),"contradictory finish timestamp completed waiting_account");
const other=waitingEvidence(waiting,"different"),child=waiting.accountAttempts[0];
assert(Browser.validAccountWaitReference({...waiting,accountAttempts:undefined}),"history reference prematurely required child evidence");
for(const accountAttempts of [undefined,[],[{}],[child,child],[child,other.accountAttempts[0]],
    [{...child,transferPending:true}],[{...child,delivery:{...child.delivery,outcome:"not_sent"}}]]){
 assert(!Browser.validManualAccountWait({...waiting,accountAttempts}),"unbound or sent wait was actionable");
}
assert(!Browser.sameAccountWait(waiting,other),"new live child inherited old read");
for(const code of ["account_wait_ended","account_wait_ended_review"]){
 const end=endedEvidence(waiting,code,"2026-12-20T00:01:00Z");
 assert(!Browser.runFinished({...end,finishedAt:undefined})&&Browser.runFinished(end)&&Browser.sameAccountWait(waiting,end),"end-waiting result ignored durable finish evidence");
 assert(!Browser.sameAccountWait(other,end),"different child finalized the original wait");
}
const expected={id:waiting.operationId,target:waiting.target,action:waiting.action,policyRevision:waiting.policyRevision,configRevision:waiting.configRevision};
assert(Browser.matchesRun(waiting,expected),"original exact tuple failed matching");
for(const patch of [{operationId:"different-parent"},{target:"sub2api"},{policyRevision:5},{configRevision:"new-connection"}])assert(!Browser.matchesRun({...waiting,...patch},expected),"current configuration replaced an original operation tuple");
`)
}

func TestFrontendMonitorLegacyWaitRequiresStandaloneHistoryEvidence(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "inventory/runExpanded")
	frontendPollingRun(t, vm, frontendWaitingAccount+`
const wait={action:"automatic",operationId:"legacy-original",target:"cpa",policyRevision:2,configRevision:"original",code:"waiting_account",at:"2026-12-20T00:00:00Z",legacyWait:true};
let inspected;
function review(run,legacy=true,standalone=true){
  const tree=RepairUI.RunExpandedBody({run,id:"legacy-detail",headingId:"legacy-heading",clockText:()=>"00:00",
    allowLegacyWait:legacy,onReviewWaiting:standalone ? value=>inspected=value : undefined});
  return findButton(tree,"核对本轮补号等待");
}
for(const action of ["automatic","auto-maintain"])for(const scheduled of [true,false,undefined]){
 const run=waitingEvidence({...wait,action,scheduled});
 const entry=review(run);assert(entry,"missing indexed standalone wait: "+action);
 entry.props.onClick();assert(inspected===run,"original action or receipt lost");
 assert(!review(run,false)&&!review(run,true,false),"v3 or nested maintenance acquired independent resolution");
 for(const patch of [{legacyWait:false},{legacyWait:undefined},{legacyWait:"true"},{action:"observe"},{action:"pool-inspection"},
   {finishedAt:wait.at},{operationId:"bad/id"},{target:""},{configRevision:""},{policyRevision:-1}])
   assert(!review({...run,...patch}),"invalid wait permitted review: "+JSON.stringify(patch));
}
assert(requests.length===0,"opening a history row submitted or refreshed work");
`)
}

func TestFrontendMonitorLegacyWaitReadsOriginalPoolReceipt(t *testing.T) {
	vm := frontendInsightsVM(t, "lib/inventory.js")
	frontendPollingRun(t, vm, frontendWaitingAccount+`
const original={kind:"run",id:"legacy-original",target:"cpa",policyRevision:2,configRevision:"original"};
const actions=["automatic","auto-maintain","execute","manual-upload"];
const receipts=[];
for(const [n,action] of actions.entries()){
  const expected={...original,action};
  Insights.readInventoryReceipt("synthetic",expected).then(value=>receipts[n]=value);
  const request=requests[n],resource=n<2?"/api/pool-monitor/runs":"/api/inventory/runs";
  assert(request.url===resource+"?target=cpa&operationId=legacy-original&page=1&pageSize=1"&&request.options.method==="GET",
    "wrong original receipt authority for "+action);
  ok(request,{items:[waitingEvidence({...expected,operationId:original.id,code:"waiting_account",legacyWait:n<2})],total:1});
}
`)
	frontendPollingRun(t, vm, `
for(const [n,action] of actions.slice(0,2).entries()){
 const expected={...original,action},receipt=receipts[n];
 assert(Insights.matchesRun(receipt,expected)&&Insights.canReviewAccountWait(receipt,true),"matching legacy receipt was lost");
 assert(!Insights.canReviewAccountWait({...receipt,legacyWait:undefined},true)&&!Insights.canReviewAccountWait(receipt,false),
   "stale or missing authority granted a legacy finish");
 for(const patch of [{operationId:"other-receipt"},{target:"sub2api"},{policyRevision:3},{configRevision:"replacement"},
   {action:action==="automatic"?"auto-maintain":"automatic"},{action:"execute"}])
   assert(!Insights.matchesRun({...receipt,...patch},expected),"different operation matched old wait");
}
`)
}

func TestFrontendMonitorAdoptedLegacyWaitReadsNestedEvidenceWithoutResolution(t *testing.T) {
	vm := frontendInsightsVM(t, "lib/inventory.js")
	frontendPollingRun(t, vm, frontendPipelineHistoryData+frontendWaitingAccount+`
const expected={id:"maintenance-original",action:"auto-maintain",target:"cpa",policyRevision:1,configRevision:"synthetic-connection"};
const results=[];
function readNested(change){
 const parent=copyHistory();
 parent.maintenanceRun=endedEvidence(waitingEvidence({...parent.maintenanceRun,legacyWait:true}),"account_wait_ended_review",historyFinished);
 change?.(parent);
 const n=requests.length;
 Insights.readInventoryReceipt("synthetic",expected).then(value=>results[n]=value,()=>results[n]=null);
 ok(requests[n],{items:[parent],total:1});
}
readNested();
readNested(parent=>{parent.maintenanceRun=waitingEvidence({...parent.maintenanceRun,code:"waiting_account",finishedAt:undefined});});
for(const patch of [{operationId:"other-operation"},{target:"sub2api"},{policyRevision:2},
  {action:"automatic"},{configRevision:"other-connection"}])
 readNested(parent=>Object.assign(parent.maintenanceRun,patch));
readNested(parent=>parent.pipeline.maintenanceOperationId="other-operation");
readNested(parent=>delete parent.pipeline.configuration);
`)
	frontendPollingRun(t, vm, `
assert(Insights.matchesRun(results[0],expected)&&Insights.runFinished(results[0])&&results[0].code==="account_wait_ended_review",
  "new parent hid the exact local finish receipt");
assert(Insights.matchesRun(results[1],expected)&&!Insights.runFinished(results[1])&&!Insights.canReviewAccountWait(results[1],true),
  "a nested wait inherited independent permission");
assert(results.length===9&&results.slice(2).every(result=>!Insights.matchesRun(result,expected))&&
  requests.every(r=>r.options.method==="GET"&&r.url.startsWith("/api/pool-monitor/runs?")),
  "a malformed or unrelated parent confirmed the old operation or triggered a mutation");
`)
}

func TestFrontendMonitorAccountRecoveryLabelsSeparateLocalAndRemoteResults(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "inventory/runExpanded")
	frontendPollingRun(t, vm, `
function stageStatus(code,pending=0,finishedAt="2026-12-20T00:01:00Z"){
 const run={action:"auto-maintain",target:"cpa",operationId:"original-cycle",finishedAt,replenishStage:{code,pending}};
 const tree=RepairUI.RunExpandedBody({run,id:"recovery",headingId:"heading",clockText:()=>"00:00"});
 const stages=findMatching(tree,node=>node.type?.name==="MaintenanceStages");
 const stage=findMatching(stages.type(stages.props),node=>node.props?.["aria-label"]==="补号阶段");
 return findMatching(stage,node=>node.props?.className==="rf-stage-status");
}
for(const [code,label] of Object.entries({account_prepare_unconfirmed:"账号准备待核实",account_preparation_mismatch:"准备回执不一致",
  account_upload_unknown:"账号上传待核实",account_preparation_review:"账号准备需核对"})){
 const result=stageStatus(code);
 assert(result.props["data-tone"]==="low"&&content(result)===label,"unconfirmed account result lost its warning: "+code);
}
const recovered=stageStatus("account_recovery_complete"),pending=stageStatus("account_recovery_complete",1);
assert(recovered.props["data-tone"]==="neutral"&&content(recovered)==="账号回执已恢复","local recovery implied upload success or failure");
assert(pending.props["data-tone"]==="low"&&content(pending).includes("待核实"),"local recovery hid pending deliveries");
`)
}

func TestFrontendMonitorAccountSourceReceiptsKeepPreparationAndDeliveryIndependent(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "inventory/accountAttempts")
	frontendPollingRun(t, vm, `
const at="2026-12-20T00:00:00Z";
const attempt={childId:"original-child",jobId:"original-job",status:"completed",settled:true,executionDone:true,persistenceConfirmed:true,authorizationSaved:true,needsReview:false,
 candidate:{sourceId:"original-source",accountId:"original-account",jobId:"original-job",email:"synthetic@example.invalid"},
 delivery:{parentOperationId:"original-parent",operationId:"original-child",target:"cpa",policyRevision:4,configRevision:"original-connection",sourceId:"original-source",accountId:"original-account",jobId:"original-job",outcome:"saved",uploadedAt:at,remoteId:"original-remote"}};
const run={operationId:"original-parent",target:"cpa",policyRevision:4,configRevision:"original-connection",accountAttempts:[attempt]};
const renderAttempt=value=>RepairUI.AccountSourceAttempts({run:{...run,accountAttempts:[value]}});
const original=JSON.stringify(run),ready=renderAttempt(attempt);
assert(content(ready).includes("账号准备已完整结案")&&content(ready).includes("原上传已确认保存")&&findMatching(ready,node=>node.props?.["data-child-id"]==="original-child"&&node.props["data-job-id"]==="original-job"),"complete original preparation/delivery facts missing");
for(const field of ["parentOperationId","operationId","target","policyRevision","configRevision","sourceId","accountId","jobId"]){
 const value={...attempt,delivery:{...attempt.delivery,[field]:field==="policyRevision"?5:"different"}};
 const text=content(renderAttempt(value));assert(text.includes("原上传绑定待核实")&&!text.includes("原上传已确认保存"),"metadata mismatch inherited original upload success: "+field);
}
for(const field of ["executionDone","persistenceConfirmed","settled"]){const text=content(renderAttempt({...attempt,[field]:false}));assert(!text.includes("账号准备已完整结案")&&text.includes("原上传已确认保存"),"preparation completeness and independent delivery were conflated: "+field);}
assert(!content(renderAttempt({...attempt,status:"running"})).includes("账号准备已完整结案"),"nonterminal execution inherited settlement flags");
for(const status of ["skipped","interrupted","superseded"]){
 const jobId="legacy."+"a".repeat(121);
 const value={...attempt,status,jobId,candidate:{...attempt.candidate,jobId},delivery:{...attempt.delivery,jobId,outcome:"not_sent",uploadedAt:undefined}};
 const text=content(renderAttempt(value));
 assert(text.includes("账号准备已完整结案")&&text.includes("未发送上传")&&!text.includes("原上传已确认保存"),"settled preparation or job ID was misread: "+status);
 for(const change of [{executionDone:false},{needsReview:true}])assert(!content(renderAttempt({...value,...change})).includes("账号准备已完整结案"),"incomplete preparation became settled: "+status);
}
const uncertain={...attempt,needsReview:true,delivery:{...attempt.delivery,outcome:"unknown",uploadedAt:undefined},readbackAt:at,readbackCode:"remote_binding_confirmed",readbackRemoteId:"readback-remote"};
const detail=content(renderAttempt(uncertain));assert(detail.includes("原上传结果待核实")&&detail.includes("之后的只读核对")&&detail.includes("原准备结果仍待核实")&&!detail.includes("原上传已确认保存"),"later readback rewrote the original unknown upload or preparation");
assert(content(renderAttempt({...attempt,delivery:{...attempt.delivery,uploadedAt:undefined}})).includes("原上传保存时间待核实"),"saved label omitted original durable time evidence");
assert(JSON.stringify(run)===original&&requests.length===0,"viewing original account receipts changed evidence or dispatched work");
`)
}

func TestFrontendMonitorExpandedHistoryKeepsStagesSnapshotAndOriginalChild(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "inventory/runExpanded")
	frontendPollingRun(t, vm, frontendPipelineHistoryData+frontendWaitingAccount+`
function expandPipeline(tree){
 if(!tree||typeof tree!=="object")return tree;if(Array.isArray(tree))return tree.map(expandPipeline);
 if(typeof tree.type==="function"&&["PipelineExpandedBody","PipelineRepair","PipelineMaintenance"].includes(tree.type.name))return expandPipeline(tree.type(tree.props));
 return {...tree,props:{...tree.props,children:(tree.props?.children||[]).map(expandPipeline)}};
}
const renderHistory=run=>expandPipeline(RepairUI.RunExpandedBody({run,id:"history-detail",headingId:"history-heading",clockText:()=>"00:00"}));
const tree=renderHistory(pipelineHistory);
for(const label of ["本轮策略快照","整轮执行阶段","自动重登阶段","清理与补充阶段"])assert(findMatching(tree,node=>node.props?.["aria-label"]===label),"unified history omitted "+label);
const child=findMatching(tree,node=>node.props?.["data-child-id"]==="child-original");assert(child?.props["data-job-id"]==="job-original"&&content(child).includes("结果待核实")&&!findMatching(child,node=>node.props?.["data-tone"]==="good"),"original unknown child was lost or successful");
const nested=findMatching(tree,node=>node.type===RepairUI.RunExpandedBody);assert(nested?.props.run===pipelineHistory.maintenanceRun,"parent replaced its original maintenance receipt");
const sub2=copyHistory();sub2.target=sub2.pipeline.target="sub2api";delete sub2.maintenanceRun;
Object.assign(sub2.pipeline.configuration,{reloginFirst:false,policy:{...credentialPolicy}});
const original=content(renderHistory(sub2));
assert(original.includes("1. 清理与补充")&&original.includes("2. 账号重登与上传")&&original.includes("先清理与补充"),"legacy cycle was reordered from its switch combination");
sub2.pipeline.configuration.repairBeforeCleanup=true;
const forced=content(renderHistory(sub2));
assert(forced.includes("1. 账号重登与上传")&&forced.includes("2. 清理与补充")&&forced.includes("仍未完整结案")&&
 forced.includes("同一 401")&&!forced.includes("先清理与补充")&&!sub2.pipeline.configuration.reloginFirst,"effective historical priority or original preference lost");
const resolved=copyHistory();Object.assign(resolved.pipeline,{phase:"resolved",resolution:"finish-waiting",resolvedAt:historyFinished});const resolvedTree=renderHistory(resolved);
assert(content(resolvedTree).includes("等待已结束，原结果待核实")&&content(resolvedTree).includes("不会重新发送原请求")&&findMatching(resolvedTree,node=>node.props?.["data-child-id"]==="child-original"),"resolved history deleted original uncertainty");
let reviewed;const waiting=waitingEvidence({action:"execute",operationId:"manual-original",target:"cpa",policyRevision:4,configRevision:"original-connection",code:"waiting_account",at:historyStarted});
const waitingTree=RepairUI.RunExpandedBody({run:waiting,id:"manual-detail",headingId:"manual-heading",clockText:()=>"00:00",onReviewWaiting:value=>reviewed=value});
findButton(waitingTree,"核对本轮补号等待").props.onClick();assert(reviewed===waiting&&requests.length===0,"history recovery navigation changed original tuple or wrote");
const contradictory=RepairUI.RunExpandedBody({run:{...waiting,finishedAt:historyFinished},id:"bad-detail",headingId:"bad-heading",clockText:()=>"00:00",onReviewWaiting(){}});
assert(!findButton(contradictory,"核对本轮补号等待"),"inconsistent waiting history offered end-waiting navigation");
`)
}
