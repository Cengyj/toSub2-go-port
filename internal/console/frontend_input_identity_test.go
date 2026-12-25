package console

import (
	"strconv"
	"testing"
)

const frontendWaitingInputFixture = `
var authorizations=[], waitingErrors=[], waitingJob={id:"same",createdAt:"2026-05-01T10:11:12Z",email:"first@example.invalid",lastOperationAt:"2026-05-01T10:11:13.000000001Z",
 accountRecordVersion:"record-a",accountVersion:"operation-a",promptVersion:"16",authorizationMethod:"chatgpt",status:"phone",operationStatus:"waiting",lastOperationType:"relogin"};
function waitingRow(job=waitingJob){
 hookCursor=0;
 return RepairUI.JobRow({job,token:"synthetic",onAuthorize:kind=>authorizations.push(kind),passwordAddAvailable:true,smsProviderAvailable:true,
  smsProvider:{id:"synthetic",name:"合成平台",ready:true,config:{}},onError:value=>waitingErrors.push(value)});
}
function waitingField(row){return findMatching(row,n=>n.type==="input"&&n.props.autoComplete==="one-time-code").props;}
function editWaiting(value){waitingField(waitingRow()).onChange({target:{value}});return waitingRow();}
function itemTitle(row,title){return findMatching(row,n=>n.type==="button"&&n.props.title===title);}
function inputResponse(request,receipt){request.resolve({ok:true,status:200,json:async()=>receipt});}
function acceptInput(request){inputResponse(request,{ok:true,outcome:"accepted",job:null});}
function progressedRow(){return {...waitingJob,accountVersion:"progress",status:"working",operationStatus:"running"};}
`

func TestFrontendInputIgnoresReplacedRecordAndPreservesProgress(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, frontendWaitingInputFixture)
	frontendPollingRun(t, vm, `
var first=editWaiting("draft-a");
waitingJob={...waitingJob,accountVersion:"progress",updatedAt:"2026-05-01T10:12:00Z"};
assert(waitingField(waitingRow()).value==="draft-a","progress cleared a draft for the same record and operation");
waitingJob={...waitingJob,accountRecordVersion:"record-b"};
assert(waitingField(waitingRow()).value==="","draft crossed a record version at the same clock");
var second=editWaiting("draft-b");
waitingField(first).onChange({target:{value:"late-a"}});
waitingField(first).onKeyDown({key:"Enter"});
itemTitle(first,"取消任务").props.onClick();findButton(first,"合成平台取号").props.onClick();
assert(requests.length===0&&waitingField(waitingRow()).value==="draft-b","old row retained control over the new record");
waitingField(second).onKeyDown({key:"Enter"});waitingField(second).onKeyDown({key:"Enter"});
assert(requests.length===1&&JSON.parse(requests[0].options.body).value==="draft-b","current input did not submit exactly once");
waitingJob={...waitingJob,email:"third@example.invalid",accountRecordVersion:"record-c"};
editWaiting("draft-c");acceptInput(requests[0]);
`)
	frontendPollingRun(t, vm, `
assert(waitingErrors.length===0&&waitingField(waitingRow()).value==="draft-c","late accepted input affected another owner");
waitingField(waitingRow()).onKeyDown({key:"Enter"});acceptInput(requests[1]);
`)
	frontendPollingRun(t, vm, `
assert(requests.length===2&&waitingErrors.at(-1)?.includes("已受理")&&waitingErrors.at(-1)?.includes("不要重复提交"),"accepted changed view was retried or reported as an ordinary success");
delete waitingJob.accountVersion;delete waitingJob.accountRecordVersion;editWaiting("old-draft");
waitingJob={...waitingJob,email:"fourth@example.invalid"};
assert(waitingField(waitingRow()).value==="","legacy draft crossed an email replacement");
editWaiting("old-draft");waitingJob={...waitingJob,createdAt:"2026-05-01T10:11:12.000000001Z"};
assert(waitingField(waitingRow()).value==="","legacy draft crossed a creation time replacement");
`)
}

func TestFrontendAccountRowActionsCarryTheirOwnSelectionHeaders(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, frontendWaitingInputFixture)
	frontendPollingRun(t, vm, `
confirmAccepted=true;
function newWaitingRow(job) {hookSlots=[];return waitingRow(job);}
for (const versioned of [true,false]) {
 const job={...waitingJob};
 if(versioned){job.promptVersion="31";job.restartVersion="17";}
 else{delete job.accountVersion;delete job.accountRecordVersion;}
 itemTitle(newWaitingRow(job),"取消任务").props.onClick();
 findButton(newWaitingRow(job),"合成平台取号").props.onClick();
 findButton(newWaitingRow({...job,status:"email_otp"}),"重发").props.onClick();
 const done={...job,status:"completed",operationStatus:"succeeded"};
 itemTitle(newWaitingRow({...done,status:"imported",canRetry:true}),"开始登录并生成授权文件").props.onClick();
 findButton(newWaitingRow({...done,canRegenerate:true}),"重新授权").props.onClick();
 itemTitle(newWaitingRow({...done,canAddPassword:true}),"添加密码").props.onClick();
}
`)
	frontendPollingRun(t, vm, `
assert(requests.length===4,"unversioned rows dispatched commands");
assert(authorizations.join()==="retry,regenerate","a retry bypassed confirmation or used an unversioned row");
for (const action of ["cancel","sms-number","input","add-password"]) {
 const matched=requests.filter(r=>r.url==="/api/jobs/same/"+action&&r.options.method==="POST");
 assert(matched.length===1,"missing or unversioned request reached "+action);
 const current=matched[0].options.headers;
 assert(current["X-Account-Prompt-Version"]===(["input","sms-number"].includes(action)?"31":undefined)&&
  current["X-Account-Restart-Version"]===(action==="cancel"?"17":undefined),"row request mixed prompt and restart versions: "+action);
 if(["cancel","sms-number","input"].includes(action)) {
  assert(current["X-Account-Record-Version"]==="record-a"&&current["X-Account-Operation-At"]===waitingJob.lastOperationAt&&!current["X-Account-Version"],"waiting operation lost its record or clock: "+action);
 } else {
  assert(current["X-Account-Version"]==="operation-a"&&!current["X-Account-Record-Version"]&&!current["X-Account-Operation-At"],"new command lost its version: "+action);
 }
}
`)
}

func TestFrontendAccountRowRejectsChangedConfirmationsAndKeepsLaterEdits(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, frontendWaitingInputFixture)
	frontendPollingRun(t, vm, `
var original=editWaiting("draft-a");
waitingField(original).onKeyDown({key:"Enter"});
editWaiting("draft-b");editWaiting("draft-a");
inputResponse(requests[0],{ok:true,job:progressedRow()});
`)
	frontendPollingRun(t, vm, `
assert(waitingField(waitingRow()).value==="draft-a","accepted input erased a later draft with the same value");
var confirmRow;confirmAccepted=new Promise(resolve=>{confirmRow=resolve});
var done={...waitingJob,status:"completed",operationStatus:"succeeded",canAddPassword:true,canRegenerate:true};
var oldRow=waitingRow(done);
itemTitle(oldRow,"添加密码").props.onClick();
waitingRow({...done,accountVersion:"operation-b"});waitingRow(done);
confirmRow(true);
`)
	frontendPollingRun(t, vm, `
findButton(oldRow,"重新授权").props.onClick();
assert(requests.length===1&&!authorizations.length&&waitingErrors.at(-1)?.includes("未提交"),"old confirmation or button survived a command version change");
findButton(waitingRow(done),"重新授权").props.onClick();
assert(requests.length===1&&authorizations.join()==="regenerate","new confirmation remained blocked or bypassed the workflow");
itemTitle(waitingRow({...waitingJob,accountRecordVersion:null}),"取消任务").props.onClick();
assert(requests.length===1,"malformed record version allowed an unbound cancel");
`)
}

func TestFrontendAccountRowAcceptedNumberAfterReplacement(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, frontendWaitingInputFixture)
	frontendPollingRun(t, vm, `
function submitMock(){findButton(waitingRow(),"合成平台取号").props.onClick();}
function changedView(request){request.resolve({ok:true,status:200,json:async()=>({ok:true,outcome:"accepted",job:null,message:"原任务已受理，账号记录或操作已变化，请刷新核对，不要重复提交。"})});}
submitMock();changedView(requests[0]);
`)
	frontendPollingRun(t, vm, `
assert(waitingErrors.length===1&&waitingErrors[0].includes("已受理")&&waitingErrors[0].includes("不要重复提交")&&requests.length===1,"accepted number on a changed view lost its do-not-replay notice");
waitingJob={...waitingJob,accountRecordVersion:"record-b"};submitMock();
waitingJob={...waitingJob,accountRecordVersion:"record-c"};waitingRow();
changedView(requests[1]);
`)
	frontendPollingRun(t, vm, `
assert(waitingErrors.length===1&&requests.length===2,"late receipt affected another owner or retried");
submitMock();inputResponse(requests[2],{job:progressedRow(),number:"synthetic"});
`)
	frontendPollingRun(t, vm, `assert(waitingErrors.length===2&&waitingErrors[1]===""&&requests.length===3,"normal receipt retained a stale notice");`)
}

func TestFrontendAccountRowVerifiesMutationReceipts(t *testing.T) {
	for _, action := range []string{"input", "sms-number", "cancel", "add-password"} {
		t.Run(action, func(t *testing.T) {
			vm := frontendAutoRepairComponentVM(t, "accounts")
			frontendPollingRun(t, vm, frontendWaitingInputFixture+`
var action=`+strconv.Quote(action)+`,before,errorsBefore;
confirmAccepted=true;
if(action==="add-password")waitingJob={...waitingJob,status:"completed",operationStatus:"succeeded",canAddPassword:true};
function submit(){
 before=requests.length;errorsBefore=waitingErrors.length;
 const row=action==="input"?editWaiting("retained-draft"):waitingRow();
 if(action==="input")waitingField(row).onKeyDown({key:"Enter"});
 else if(action==="sms-number")findButton(row,"合成平台取号").props.onClick();
 else itemTitle(row,action==="cancel"?"取消任务":"添加密码").props.onClick();
}
function reply(receipt){
 assert(requests.length===before+1&&requests[before].url==="/api/jobs/same/"+action,"row did not submit exactly once");
 inputResponse(requests[before],receipt);
}
function valid(){
 const job=progressedRow();
 if(action==="add-password")job.lastOperationAt="2026-05-01T10:12:31Z";
 if(action==="cancel")job.status="canceled";
 return action==="sms-number"?{job,number:"synthetic"}:{ok:true,job};
}
`)
			invalid := []string{
				`{ok:true}`, `{ok:true,job:{id:"same"}}`, `{...valid(),uncertain:true}`,
				`{...valid(),job:{...progressedRow(),accountRecordVersion:"other"}}`,
				`{...valid(),job:{...progressedRow(),accountVersion:""}}`,
				`{...valid(),job:{...progressedRow(),id:"other"}}`,
			}
			if action != "add-password" {
				invalid = append(invalid, `{...valid(),job:{...progressedRow(),lastOperationAt:"2026-05-01T10:11:13.000000002Z"}}`)
			}
			if action == "cancel" || action == "add-password" {
				invalid = append(invalid, `{ok:true,outcome:"accepted",job:null}`)
			} else {
				invalid = append(invalid, `{outcome:"accepted",job:null}`, `{ok:true,outcome:"accepted",job:null,uncertain:true}`)
			}
			for _, receipt := range invalid {
				frontendPollingRun(t, vm, `submit();`)
				frontendPollingRun(t, vm, `reply(`+receipt+`);`)
				frontendPollingRun(t, vm, `
assert(waitingErrors.length===errorsBefore+1&&waitingErrors.at(-1).includes("结果待核实"),"old or mismatched receipt was treated as current");
if(action==="input")assert(waitingField(waitingRow()).value==="retained-draft","unverified input erased the draft");
assert(requests.length===before+1,"unverified request was replayed");
`)
			}
			frontendPollingRun(t, vm, `submit();`)
			frontendPollingRun(t, vm, `reply(valid());`)
			frontendPollingRun(t, vm, `
assert(!waitingErrors.slice(errorsBefore).some(Boolean),"a current command receipt was rejected");
if(action==="input")assert(waitingField(waitingRow()).value==="","verified input retained its submitted draft");
assert(requests.length===before+1,"verified request was replayed");
`)
		})
	}
}

func TestFrontendRepeatedWaitingStageOwnsDraftAndReceipt(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, frontendWaitingInputFixture)
	frontendPollingRun(t, vm, `
waitingJob={...waitingJob,promptVersion:"9007199254740992",restartVersion:"1"};
var initial=editWaiting("draft-one");
waitingJob={...waitingJob,accountVersion:"progress",updatedAt:"2026-05-01T10:12:00Z",restartVersion:"2"};
assert(waitingField(waitingRow()).value==="draft-one","same prompt progress or a stop-only change cleared this draft");
waitingJob={...waitingJob,promptVersion:"9007199254740993"};
assert(waitingField(waitingRow()).value==="","same-clock second prompt reused the preceding draft");
var second=editWaiting("draft-two");
waitingField(initial).onChange({target:{value:"old-edit"}});
waitingField(initial).onKeyDown({key:"Enter"});
findButton(initial,"合成平台取号").props.onClick();
assert(!requests.length&&waitingField(waitingRow()).value==="draft-two","stale input or number handler survived a new prompt");
waitingField(second).onKeyDown({key:"Enter"});
assert(requests.length===1&&requests[0].options.headers["X-Account-Prompt-Version"]==="9007199254740993"&&!requests[0].options.headers["X-Account-Restart-Version"],"input omitted, rounded or mixed its prompt version");
waitingJob={...waitingJob,promptVersion:"9007199254740994"};
var third=editWaiting("draft-three");
findButton(third,"合成平台取号").props.onClick();
assert(requests.length===2&&requests[1].options.headers["X-Account-Prompt-Version"]===waitingJob.promptVersion&&!requests[1].options.headers["X-Account-Restart-Version"],"new prompt was blocked by prior submission or used another version for its number request");
acceptInput(requests[0]);
`)
	frontendPollingRun(t, vm, `
waitingField(waitingRow()).onKeyDown({key:"Enter"});
assert(!waitingErrors.length&&requests.length===2&&waitingField(waitingRow()).value==="draft-three","late acceptance cleared the next draft, feedback or pending request");
waitingJob={...waitingJob,promptVersion:"9007199254740992"};
editWaiting("fresh-first");acceptInput(requests[1]);
`)
	frontendPollingRun(t, vm, `
findButton(initial,"合成平台取号").props.onClick();
assert(!waitingErrors.length&&requests.length===2&&waitingField(waitingRow()).value==="fresh-first","reappearing prompt version revived an old handler or showed a late number receipt");
`)
}

func TestFrontendStopDoesNotFollowNewRestartIntent(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, frontendWaitingInputFixture)
	frontendPollingRun(t, vm, `
function stopRow(){return itemTitle(waitingRow(),"取消任务");}
waitingJob={...waitingJob,status:"working",operationStatus:"running"};
var beforeRestart=stopRow();
waitingJob={...waitingJob,restartVersion:"1"};
var firstRestart=stopRow();
beforeRestart.props.onClick();
assert(!requests.length,"stop from before a restart was applied to a newer intent");
waitingJob={...waitingJob,accountVersion:"progress"};stopRow();
firstRestart.props.onClick();
assert(requests.length===1&&requests[0].options.headers["X-Account-Restart-Version"]==="1"&&!requests[0].options.headers["X-Account-Prompt-Version"],"ordinary progress invalidated a valid stop or sent the wrong version");
waitingJob={...waitingJob,restartVersion:"2"};
var secondRestart=stopRow();
firstRestart.props.onClick();secondRestart.props.onClick();
assert(requests.length===2&&requests[1].options.headers["X-Account-Restart-Version"]==="2","old stop blocked or canceled a different restart intent");
requests[0].resolve({ok:false,status:409,json:async()=>({error:"stale"})});
`)
	frontendPollingRun(t, vm, `
stopRow().props.onClick();
assert(!waitingErrors.length&&requests.length===2,"late old stop failed the new row or released its pending stop");
delete waitingJob.restartVersion;var noRestart=stopRow();
beforeRestart.props.onClick();secondRestart.props.onClick();
assert(requests.length===2,"return to no restart revived an earlier stop handler");
noRestart.props.onClick();
assert(requests.length===3&&!requests[2].options.headers["X-Account-Restart-Version"]&&requests[2].options.headers["X-Account-Record-Version"]==="record-a","current stop without restart lost the existing operation contract");
`)
}

func TestFrontendPromptAndRestartVersionsCannotDowngrade(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, frontendWaitingInputFixture)
	frontendPollingRun(t, vm, `
function inputVersion(job) {hookSlots=[];findButton(waitingRow({...job,status:"email_otp"}),"重发").props.onClick();}
function numberVersion(job) {hookSlots=[];findButton(waitingRow(job),"合成平台取号").props.onClick();}
function stopVersion(job) {hookSlots=[];itemTitle(waitingRow(job),"取消任务").props.onClick();}
for (const bad of [null,false,0,1,{},["1"],"","0","01"," 1","1 ","-1","1.5","one","18446744073709551616"]) {
 const job={...waitingJob,promptVersion:bad,restartVersion:bad};
 inputVersion(job);numberVersion(job);stopVersion(job);
 assert(!requests.length,"invalid prompt or restart version was downgraded to a normal request");
}
const partial={...waitingJob,accountVersion:undefined,accountRecordVersion:undefined,promptVersion:"1",restartVersion:"1"};
inputVersion(partial);numberVersion(partial);stopVersion(partial);
assert(!requests.length,"new operation conditions were sent without an owning record");
for(const patch of [{lastOperationAt:undefined},{accountRecordVersion:undefined},{accountRecordVersion:" ".repeat(8)},{accountRecordVersion:"x".repeat(257)}]){
 const row={...waitingJob,...patch};
 inputVersion(row);numberVersion(row);stopVersion(row);
 assert(!requests.length,"incomplete running operation dispatched a request");
}
const maximum="18446744073709551615";
inputVersion({...waitingJob,promptVersion:maximum,restartVersion:null});
stopVersion({...waitingJob,promptVersion:null,restartVersion:maximum});
assert(requests.length===2&&requests[0].options.headers["X-Account-Prompt-Version"]===maximum&&requests[1].options.headers["X-Account-Restart-Version"]===maximum,"independent operation scopes blocked each other or rounded a valid version");
const missingPrompt={...waitingJob};delete missingPrompt.promptVersion;
inputVersion(missingPrompt);numberVersion(missingPrompt);
assert(requests.length===2,"missing prompt version allowed input or a number request");
stopVersion(missingPrompt);
assert(requests.length===3&&!requests[2].options.headers["X-Account-Prompt-Version"]&&!requests[2].options.headers["X-Account-Restart-Version"],"stopping a normal operation required an unrelated prompt or restart");
`)
}
