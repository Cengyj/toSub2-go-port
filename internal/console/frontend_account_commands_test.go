package console

import "testing"

func TestFrontendAccountCommandsUnsupportedGrantRequiresFreshLogin(t *testing.T) {
	vm := frontendAppCommandVM(t)
	frontendPollingRun(t, vm, `
prepareBatch();
const job={id:"legacy",email:"legacy@example.invalid",accountVersion:"seen-legacy",status:"completed",authorizationMethod:"unsupported",canRegenerate:true,canRetry:true,canForceRelogin:true};
appState.setJobs([job]);appState.setJobSelectionIndex([job]);appState.setSelectedJobIds(new Set());
for(const kind of ["regenerate","retry"]){
 find(render(),"JobRow").props.onAuthorize(kind);
 assert(!find(render(),"ReloginActionDialog")&&!requests.length,"old authorization opened a retry or refresh");
}
find(render(),"JobRow").props.onRelogin();
const dialog=find(render(),"ReloginActionDialog");
assert(dialog&&dialog.props.action.kind==="relogin"&&!dialog.props.action.localCompletion&&!requests.length,"full login was unavailable or ran without confirmation");
dialog.props.onSubmit({uploadAfterRelogin:false});
assert(requests.length===1&&requests[0].url==="/api/jobs/legacy/relogin","explicit recovery did not submit one fresh login");
const body=JSON.parse(requests[0].options.body);
assert(!("authorizationMethod" in body)&&body.uploadAfterRelogin===false,"new login inherited the old authorization or changed the upload preference");
`)
}

func TestFrontendAccountCommandRowUnsupportedGrantKeepsHistoryAndRecovery(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, `
// A stale, permissive capability bit must not make an unsupported grant usable.
const job={id:"legacy",email:"legacy@example.invalid",accountVersion:"seen-legacy",authorizationMethod:"unsupported",status:"completed",canDownload:true,canForceRelogin:true,canRetry:true};
for(const patch of [{},{canRegenerate:true},{status:"imported"}]){
 hookCursor=0;
 const row=RepairUI.JobRow({job:{...job,...patch},token:"synthetic",sub2apiUploadAvailable:true,forceReloginAvailable:true,insightEnabled:true,qualityAvailable:true,qualityCanCheck:true,onViewInsights(){},onRefreshInsights(){}});
 for(const name of ["上传","发起推理探针","更新用量与状态",patch.status==="imported"?"开始授权":"重新授权"]){
  const control=findButton(row,name);
  assert(!control||control.props.disabled,"old authorization enabled "+name);
 }
 for(const name of ["重登授权","删除","用量与状态","推理探针详情"]){
  const control=findButton(row,name);
  assert(control&&!control.props.disabled,"unrelated action was blocked: "+name);
 }
}
assert(!requests.length,"rendering an old authorization triggered network work");
`)
}

func TestFrontendAccountCommandsRejectUnreadAccountProjection(t *testing.T) {
	// Directly installing rows is not evidence of an accepted polling response.
	// Keep the default App VM on the actual hook so the opt-in receipt fixture
	// cannot silently turn this production admission boundary into a no-op.
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
var unreadTree=prepareBatch(),unreadRow=find(unreadTree,"JobRow");
assert(unreadRow.props.stateVerified===false&&!unreadRow.props.isStateVerified(),"unread account projection acquired verified polling evidence");
for(const label of ["重登授权","重置 2FA","批量添加密码","批量下载"])findButton(unreadTree,label).props.onClick();
unreadRow.props.onRelogin();unreadRow.props.onSetupTotp(true);unreadRow.props.onDownload();
`)
	frontendPollingRun(t, vm, `
unreadTree=render();
assert(requests.length===0&&!find(unreadTree,"ReloginActionDialog")&&!find(unreadTree,"TotpActionDialog")&&!find(unreadTree,"DownloadFormatDialog"),"unread account projection opened or dispatched a command");
`)
}

func TestFrontendAccountCommandsRecheckFreshnessAfterConfirmation(t *testing.T) {
	for _, operation := range []string{"add-password", "delete", "cancel-all"} {
		t.Run(operation, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountCommands.js")
			if err := vm.Set("confirmedOperation", operation); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
var fresh=true,invalidations=0,confirmations=[],commandErrors=[],trashMutations=[];
var commandJob={id:"confirmation-account",accountVersion:"confirmed",email:"confirmation@example.invalid",createdAt:"2026-11-22T18:21:05.123456789Z",status:"completed",canAddPassword:true};
var commandRefresh=()=>{};Object.defineProperty(commandRefresh,"verified",{get:()=>fresh});commandRefresh.invalidate=()=>{invalidations++;fresh=false;};
var commandAccounts={jobs:[commandJob],jobSelectionIndex:[commandJob],selectedJobIds:new Set([commandJob.id]),canAddPasswordSelected:true,stats:{active:1,queued:1,cancellation:{count:2,version:"confirmed-queue"}},refresh:commandRefresh,
 setSelectedJobIds(value){commandAccounts.selectedJobIds=typeof value==="function"?value(commandAccounts.selectedJobIds):value;}};
var commandOptions={token:"confirmation-token",features:{passwordAdd:true,accountTrash:true,cancelAll:true},accounts:commandAccounts,settings:{proxy:{commandOptions:{}}},
 feedback:{setError:value=>commandErrors.push(value),showNotice(){}},navigation:{},headingRef:{current:null},isBlocked:()=>false,
 confirm:()=>new Promise(resolve=>confirmations.push(resolve)),trash:{actionBusy:"",verificationRequired:false,mutate(action,ids){trashMutations.push({action,ids});return Promise.resolve({count:1,outcome:"completed"});}}};
function renderCommands(){hookCursor=0;const value=Insights.useAccountCommands(commandOptions);for(const effect of effectQueue.splice(0))effect();return value;}
function startConfirmedCommand(){if(confirmedOperation==="add-password")return commands.addPasswordSelected();if(confirmedOperation==="delete")return commands.deleteSelected();return commands.cancelAllRunningJobs();}
var commands=renderCommands();startConfirmedCommand();
assert(confirmations.length===1&&commands.isBusy()&&requests.length===0&&trashMutations.length===0,"command did not own its pending confirmation before dispatch");
// Fail the already-admitted view while the confirmation promise is pending.
// No render is needed for this live getter to withdraw dispatch permission.
fresh=false;confirmations[0](true);
`)
			frontendPollingRun(t, vm, `
commands=renderCommands();
assert(requests.length===0&&trashMutations.length===0&&invalidations===0,"confirmation dispatched after the directory lost its verified evidence");
assert(!commands.isBusy()&&commandAccounts.selectedJobIds.has(commandJob.id)&&commandErrors.at(-1).includes("本次操作未提交"),"rejected confirmation kept busy, erased selection, or implied a submitted result");
fresh=true;commands=renderCommands();startConfirmedCommand();
assert(confirmations.length===2&&commands.isBusy(),"fresh read did not restore a new intentional confirmation");confirmations[1](true);
`)
			frontendPollingRun(t, vm, `
assert(invalidations===1,"confirmed retry did not invalidate exactly its own dispatch");
if(confirmedOperation==="delete"){
 assert(trashMutations.length===1&&trashMutations[0].action==="move"&&trashMutations[0].ids.join()===commandJob.id&&requests.length===0,"fresh deletion retry did not target only the original account");
}else{
 const path=confirmedOperation==="add-password"?"/api/jobs/add-password-batch":"/api/jobs/cancel-all";
 assert(requests.length===1&&requests[0].url===path&&requests[0].options.method==="POST"&&trashMutations.length===0,"fresh retry dispatched a duplicate or different command");
 if(confirmedOperation==="add-password")assert(JSON.parse(requests[0].options.body).ids.join()===commandJob.id,"fresh password retry changed account scope");
 ok(requests[0],confirmedOperation==="add-password"?{ok:true,outcome:"queued",selected:1,queued:1,skipped:0,failed:0,unknown:0,uncertain:false,jobs:[{id:commandJob.id}],failures:[]}:{canceled:2,cancellationVersion:"confirmed-queue"});
}
`)
			frontendPollingRun(t, vm, `commands=renderCommands();assert(!commands.isBusy()&&invalidations===1,"settled retry failed to release command ownership");unmount();assert(!timers.size,"confirmation guard leaked a timer");`)
		})
	}
}

func TestFrontendAccountCommandRowPasswordRechecksFreshnessAfterConfirmation(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, `
var rowFresh=true,rowConfirm,rowErrors=[];
confirmAccepted=new Promise(resolve=>{rowConfirm=resolve;});
var passwordProps={job:{id:"row-confirmation",accountVersion:"row-version",accountRecordVersion:"row-record",lastOperationAt:"2026-11-01T10:00:00Z",authorizationMethod:"chatgpt",email:"row-confirmation@example.invalid",status:"completed",canAddPassword:true},token:"row-token",passwordAddAvailable:true,stateVerified:true,
 isStateVerified:()=>rowFresh,onError:message=>rowErrors.push(message)};
function renderPasswordRow(){hookCursor=0;return RepairUI.JobRow(passwordProps);}
var passwordRow=renderPasswordRow(),passwordButton=findMatching(passwordRow,node=>node.type==="button"&&node.props.title==="添加密码");
assert(passwordButton&&!passwordButton.props.disabled,"eligible row password control was unavailable before confirmation");passwordButton.props.onClick();
assert(findMatching(renderPasswordRow(),node=>node.type==="button"&&node.props.title==="添加密码").props.disabled&&requests.length===0,"row password did not retain busy ownership during confirmation");
rowFresh=false;rowConfirm(true);
`)
	frontendPollingRun(t, vm, `
passwordRow=renderPasswordRow();passwordButton=findMatching(passwordRow,node=>node.type==="button"&&node.props.title==="添加密码");
assert(requests.length===0&&rowErrors.at(-1).includes("本次操作未提交"),"row password dispatched after its live list evidence expired");
rowFresh=true;passwordRow=renderPasswordRow();passwordButton=findMatching(passwordRow,node=>node.type==="button"&&node.props.title==="添加密码");
assert(!passwordButton.props.disabled,"blocked row confirmation failed to release busy ownership");
confirmAccepted=new Promise(resolve=>{rowConfirm=resolve;});passwordButton.props.onClick();rowConfirm(true);
`)
	frontendPollingRun(t, vm, `
assert(requests.length===1&&requests[0].url==="/api/jobs/row-confirmation/add-password"&&requests[0].options.method==="POST","fresh row confirmation did not submit exactly one intentional retry");
requests[0].resolve({ok:true,status:200,json:async()=>({ok:true,job:{...passwordProps.job,accountVersion:"row-queued",lastOperationAt:"2026-11-02T10:00:00Z",status:"queued"}})});
`)
	frontendPollingRun(t, vm, `assert(!findMatching(renderPasswordRow(),node=>node.type==="button"&&node.props.title==="添加密码").props.disabled&&rowErrors.at(-1)===""&&requests.length===1,"settled row retry kept busy or replayed the write");`)
}

func TestFrontendAccountCommandReceiptBoundary(t *testing.T) {
	vm := frontendBrowserVM(t, "accountCommandOutcome")
	frontendPollingRun(t, vm, `
function unverified(run,label){let caught;try{run()}catch(error){caught=error}assert(caught?.code==="ACCOUNT_RECEIPT_UNVERIFIED"&&caught.outcome==="unknown","invalid receipt accepted: "+label);}
const ids=["one","two"],good={ok:true,outcome:"queued",selected:2,queued:1,skipped:1,failed:0,unknown:0,uncertain:false,jobs:[{id:"one"}],failures:[]};
assert(Browser.decodeBatchSubmission(good,ids).confirmedIds.join()==="one","queued receipt did not confirm exactly the accepted ID");
unverified(()=>Browser.decodeBatchSubmission({started:1,skipped:1,jobs:[{id:"one"}]},ids),"started-only reply accepted");
for(const patch of [{queued:2},{queued:undefined},{skipped:"1"},{selected:3},{outcome:"completed"},{jobs:[{id:"outside"}]},{jobs:[{id:"one"},{id:"one"}],queued:2,skipped:0},{failures:[{id:"one",error:"contradiction"}],failed:1,skipped:0,ok:false,outcome:"partial"},{unknown:1,skipped:0,uncertain:false,ok:false,outcome:"partial"}])unverified(()=>Browser.decodeBatchSubmission({...good,...patch},ids),JSON.stringify(patch));
unverified(()=>Browser.decodeSingleSubmission({ok:true,job:{id:"other"}},{id:"one"}),"single identity");
unverified(()=>Browser.decodeSingleSubmission({ok:true},{id:"one"}),"empty single receipt");
for(const outcome of ["unknown","failed","partial","future_status",null,0]){
 unverified(()=>Browser.decodeSingleSubmission({job:{id:"one"},outcome},{id:"one"}),"single explicit outcome");
 unverified(()=>Browser.decodeCancellationReceipt({canceled:1,outcome,cancellationVersion:"one"},{count:1,version:"one"}),"cancellation explicit outcome");
}
unverified(()=>Browser.decodeCancellationReceipt({canceled:1,outcome:"queued",cancellationVersion:"one"},{count:1,version:"one"}),"cancellation only accepted");
unverified(()=>Browser.decodeCancellationReceipt({canceled:0}),"missing queue revision");
assert(Browser.decodeCancellationReceipt({canceled:0,cancellationVersion:"empty"},{count:0,version:"empty"}).canceled===0,"current zero-cancellation success changed");
assert(Browser.decodeSingleSubmission({job:{id:"one"}},{id:"one"}).id==="one","current single success contract changed");
unverified(()=>Browser.decodeImportReceipt({created:1,updated:0,jobs:[{id:"one",email:"one@example.invalid"}]},2),"import lost row");
unverified(()=>Browser.decodeImportReceipt({created:1,updated:0,jobs:[{id:"one",email:"one@example.invalid"}]},1),"incomplete import receipt");
const repeated=Browser.decodeImportReceipt({ok:true,outcome:"completed",selected:2,completed:2,created:1,updated:1,failed:0,unknown:0,unprocessed:0,uncertain:false,jobs:[{id:"one",email:"one@example.invalid"},{id:"one",email:"one@example.invalid"}]},2);
assert(repeated.completed===2,"repeated email updates were incorrectly rejected");
const cpa={ok:false,outcome:"partial",uncertain:true,selected:2,uploaded:1,attempted:2,skipped:0,result:{success:1},results:[{id:"one",outcome:"succeeded"},{id:"two",outcome:"unknown"}]};
assert(Browser.decodeUploadReceipt(cpa,ids,"cpa").confirmedIds.join()==="one","CPA partial confirmation lost exact success");
for(const patch of [{ok:true},{outcome:"completed"},{uncertain:false},{uploaded:2},{skipped:1},{results:[{id:"one",outcome:"succeeded"},{id:"one",outcome:"unknown"}]},{result:{success:1,unknown:0}},{result:{success:1,failed:1}},{result:{success:1,not_attempted:1}}])unverified(()=>Browser.decodeUploadReceipt({...cpa,...patch},ids,"cpa"),JSON.stringify(patch));
unverified(()=>Browser.decodeUploadReceipt({ok:true,result:{success:2},uploaded:2},ids,"cpa"),"CPA success without per-ID evidence");
assert(!Browser.decodeUploadReceipt({ok:false,outcome:"blocked",result:{success:0},uploaded:0},ids,"cpa").confirmedIds.length,"blocked CPA preflight invented successful uploads");
for(const outcome of ["partial","unknown"]){const result=Browser.decodeUploadReceipt({ok:false,outcome,uncertain:outcome==="unknown",selected:2,uploaded:2,skipped:0,result:{created:1,updated:0,success:1,failed:outcome==="partial"?1:0,unknown:outcome==="unknown"?1:0}},ids,"sub2api");assert(result.confirmedIds.length===0,"Sub2 aggregate receipt invented local success IDs");}
assert(Browser.decodeUploadReceipt({ok:true,selected:2,uploaded:2,skipped:0,result:{created:1,updated:1,success:2}},ids,"sub2api").confirmedIds.join()==="one,two","complete Sub2 receipt did not confirm the batch");
const counts={created:0,updated:2,success:1,restored:1,recovery_unconfirmed:1,unknown:0};
const partialRepair={ok:false,outcome:"partial",uncertain:false,selected:2,result:counts};
assert(Browser.decodeUploadReceipt(partialRepair,ids,"sub2api").receipt.result.restored===1,"partial recovery receipt was discarded");
const pausedUpdate={ok:true,selected:2,uploaded:2,result:{created:1,updated:1,success:2,restored:1,scheduling_on:0,scheduling_off:1}};
assert(Browser.decodeUploadReceipt(pausedUpdate,ids,"sub2api").confirmedIds.join()==="one,two","paused account lost confirmed upload");
for (const patch of [{scheduling_on:1},{scheduling_on:-1},{scheduling_off:"1"},{scheduling_off:2},{scheduling_off:null}]) unverified(()=>Browser.decodeUploadReceipt({...pausedUpdate,result:{...pausedUpdate.result,...patch}},ids,"sub2api"),"invalid scheduling totals");
for (const patch of [{scheduling_on:0},{scheduling_off:0},{scheduling_on:1,scheduling_off:1}]) unverified(()=>Browser.decodeUploadReceipt({...partialRepair,result:{...counts,...patch}},ids,"sub2api"),"incomplete or unverified scheduling evidence");
for (const patch of [{restored:"1"},{restored:2},{recovery_unconfirmed:2},{updated:1},{success:2},{failed:1}]) unverified(()=>Browser.decodeUploadReceipt({...partialRepair,result:{...counts,...patch}},ids,"sub2api"),"contradictory recovery totals");
for(const receipt of [
 {ok:true,outcome:"partial",result:{created:2,success:2}},
 {ok:true,result:{created:1,success:1}},
 {ok:true,result:{ok:false,created:2,success:2}},
 {ok:true,result:{ok:"false",created:2,success:2}},
 {ok:true,result:{created:1,success:1,unknown:1}}
])unverified(()=>Browser.decodeUploadReceipt(receipt,ids,"sub2api"),"Sub2 contradictory success");
`)
}

func TestFrontendSingleTOTPReceiptRejectsUnconfirmedOutcome(t *testing.T) {
	for _, outcome := range []string{"unknown", "failed", "partial", "future_status"} {
		for _, flags := range []bool{false, true} {
			vm := frontendAppCommandVM(t)
			vm.Set("receiptOutcome", outcome)
			vm.Set("contradictoryFlags", flags)
			frontendPollingRun(t, vm, `
prepareBatch();var errors=[];
findMatching(render(),node=>node.type==="JobRow"&&node.props.job.id==="queued").props.onSetupTotp(true);
const dialog=find(render(),"TotpActionDialog"),intent=dialog.props.action.totpIntentId;
dialog.props.onSubmit({}).catch(error=>errors.push(error));
requests[0].resolve({ok:true,status:200,json:async()=>({job:{id:"queued"},outcome:receiptOutcome,...(contradictoryFlags?{ok:true,uncertain:false}:{})})});
`)
			frontendPollingRun(t, vm, `
assert(errors.length===1&&errors[0].code==="ACCOUNT_RECEIPT_UNVERIFIED"&&find(render(),"TotpActionDialog"),"unconfirmed single TOTP response was acknowledged or dismissed");
assert(appState.selectedJobIds.size===3&&storage.get("tosub2.totp-intent.queued")===intent,"unconfirmed single TOTP response cleared intent or selection");
find(render(),"TotpActionDialog").props.onClose();findMatching(render(),node=>node.type==="JobRow"&&node.props.job.id==="queued").props.onSetupTotp(true);
assert(find(render(),"TotpActionDialog").props.action.totpIntentId===intent&&requests.length===1,"reopened TOTP dialog lost original intent or replayed mutation");
`)
		}
	}
}

func TestFrontendCancellationBindsActualScopeAndCount(t *testing.T) {
	for _, mode := range []string{"other-history", "changed", "count", "receipt", "malformed", "absent", "same"} {
		t.Run(mode, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			vm.Set("mode", mode)
			frontendPollingRun(t, vm, `
prepareBatch();appState.setFeatures({...appState.features,cancelAll:true});
var stopStats={active:0,queued:mode==="other-history"?0:1,completed:1,cancellation:mode==="malformed"?null:{count:1,version:"one"}};
if(mode==="absent")delete stopStats.cancellation;
appState.setStats(stopStats);
var stop=findButton(render(),"停止全部");
assert(stop.props.disabled===(mode==="malformed"||mode==="absent"),"stop action followed visible row stats or ignored a malformed scope");
stop.props.onClick();
if(mode==="changed"||mode==="same"){
 appState.setStats({...stopStats,cancellation:{count:1,version:mode==="same"?"one":"two"}});render();
}
`)
			frontendPollingRun(t, vm, `
if(mode==="changed"||mode==="malformed"||mode==="absent"){
 assert(!requests.length,"confirmation switched to a different queue with the same size");
}else{
 assert(requests.length===1&&requests[0].options.headers["X-Account-Cancellation-Version"]==="one","original cancellation scope was lost");
 requests[0].resolve({ok:true,status:200,json:async()=>({canceled:mode==="count"?0:1,cancellationVersion:mode==="receipt"?"different":"one"})});
}
`)
			frontendPollingRun(t, vm, `
if(mode==="count"||mode==="receipt")assert(content(render()).includes("操作回执不完整")&&appState.selectedJobIds.size===3&&requests.length===1,"contradictory stop receipt cleared the selection or retried");
if(mode==="same"||mode==="other-history")assert(!content(render()).includes("操作回执不完整")&&requests.length===1,"matching cancellation was rejected");
if(mode==="same"||mode==="other-history")assert([...appState.selectedJobIds].join()==="queued,failed,skipped","global cancellation cleared unrelated selections without a receipt for their IDs");
if(mode==="same"||mode==="other-history")assert(content(render()).includes("已提交 1 条停止请求。执行中的任务还需等待收尾。"),"stop request receipt was presented as completed work or not shown");
`)
		})
	}
}

func TestFrontendCancellationReceiptRejectsUnconfirmedOutcome(t *testing.T) {
	for _, outcome := range []string{"unknown", "failed", "partial", "future_status", "queued"} {
		for _, reselection := range []bool{false, true} {
			vm := frontendAppCommandVM(t)
			vm.Set("receiptOutcome", outcome)
			vm.Set("reselection", reselection)
			frontendPollingRun(t, vm, `
prepareBatch();appState.setFeatures({...appState.features,cancelAll:true});appState.setStats({active:1,queued:1,completed:1,cancellation:{count:2,version:"selected-queue"}});
findButton(render(),"停止全部").props.onClick();
`)
			frontendPollingRun(t, vm, `
assert(requests.length===1&&requests[0].url==="/api/jobs/cancel-all","cancel command was not submitted once");
if(reselection){appState.setSelectedJobIds(new Set(["queued"]));render();}
requests[0].resolve({ok:true,status:200,json:async()=>({canceled:2,cancellationVersion:"selected-queue",outcome:receiptOutcome,...(reselection?{ok:true,uncertain:false}:{})})});
`)
			frontendPollingRun(t, vm, `
assert(content(render()).includes("操作回执不完整")&&appState.selectedJobIds.size===(reselection?1:3)&&appState.selectedJobIds.has("queued"),"unconfirmed cancellation cleared selection or suppressed uncertainty");
assert(!findButton(render(),"停止全部").props.disabled&&requests.length===1,"rejected cancellation receipt retained busy lock or replayed mutation");
`)
		}
	}
}

func TestFrontendAccountCommandsRejectMalformedBatchWithoutLosingIntent(t *testing.T) {
	for _, mode := range []string{"foreign", "duplicate", "count", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			vm.Set("mode", mode)
			frontendPollingRun(t, vm, `
prepareBatch();var errors=[];
findButton(render(),"重置 2FA").props.onClick();
var action=find(render(),"TotpActionDialog"),intent=action.props.action.totpIntentId;
action.props.onSubmit({}).catch(error=>errors.push(error));
const receipt={ok:true,outcome:"queued",selected:3,queued:3,skipped:0,failed:0,unknown:0,uncertain:false,jobs:[{id:"queued"},{id:"failed"},{id:"skipped"}],failures:[]};
if(mode==="foreign")receipt.jobs[0]={id:"foreign"};
if(mode==="duplicate")receipt.jobs[1]={id:"queued"};
if(mode==="count")receipt.queued=0;
if(mode==="unknown"){Object.assign(receipt,{ok:false,outcome:"partial",queued:1,unknown:2,uncertain:true,jobs:[{id:"queued"}]});}
requests[0].resolve({ok:true,status:200,json:async()=>receipt});
`)
			frontendPollingRun(t, vm, `
if(mode==="unknown"){
 assert(!find(render(),"TotpActionDialog")&&errors.length===0,"structured unknown receipt was not presented");
 assert(appState.selectedJobIds.size===2&&appState.selectedJobIds.has("failed"),"unknown item lost selection");
 appState.setSelectedJobIds(new Set(["queued","failed","skipped"]));render();
}else{
 assert(errors.length===1&&errors[0].outcome==="unknown"&&appState.selectedJobIds.size===3,"unverified response cleared selection or lost uncertainty");
 find(render(),"TotpActionDialog").props.onClose();
}
findButton(render(),"重置 2FA").props.onClick();
assert(find(render(),"TotpActionDialog").props.action.totpIntentId===intent,"unconfirmed reset discarded its deduplication intent");
assert(requests.length===1,"invalid/unknown receipt retried a mutation");
`)
		})
	}
}

func TestFrontendAccountCommandsIgnoreEarlierTokenGeneration(t *testing.T) {
	for _, failure := range []bool{false, true} {
		vm := frontendAppCommandVM(t)
		vm.Set("failure", failure)
		frontendPollingRun(t, vm, `
prepareBatch();var errors=[];
appState.setToken("A");render();findButton(render(),"重登授权").props.onClick();
var old=find(render(),"ReloginActionDialog");old.props.onSubmit({}).catch(error=>errors.push(error));
appState.setToken("B");assert(!find(render(),"ReloginActionDialog"),"token change kept an old command dialog");
appState.setToken("A");render();findButton(render(),"重登授权").props.onClick();
var fresh=find(render(),"ReloginActionDialog").props.action;
old.props.onClose();old.props.onSubmit({});
assert(find(render(),"ReloginActionDialog").props.action===fresh&&requests.length===1,"stale callback closed or submitted a new dialog");
if(failure)requests[0].reject(new Error("synthetic lost old response"));
else requests[0].resolve({ok:true,status:200,json:async()=>({ok:true,outcome:"queued",selected:3,queued:3,skipped:0,failed:0,unknown:0,uncertain:false,jobs:[{id:"queued"},{id:"failed"},{id:"skipped"}]})});
`)
		frontendPollingRun(t, vm, `
assert(find(render(),"ReloginActionDialog").props.action===fresh&&appState.selectedJobIds.size===3&&errors.length===0,"A-B-A response changed the current dialog, selection, or error");
assert(!content(render()).includes("已排队 3 个")&&requests.length===1,"old command was reported or replayed");
`)
	}
}

func TestFrontendAccountCommandsEchoOnlyConfirmedVersions(t *testing.T) {
	for _, mode := range []string{"single", "batch", "reset", "password", "partial", "missing", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			vm.Set("mode", mode)
			frontendPollingRun(t, vm, `
prepareBatch();var errors=[];
const rows=appState.jobs.map((job,i)=>({...job,accountVersion:mode==="missing"||mode==="partial"&&i===1?undefined:mode==="invalid"?" invalid ":"seen-"+job.id}));
appState.setJobs(rows);appState.setJobSelectionIndex(rows);
if(mode==="password")findButton(render(),"批量添加密码").props.onClick();
else{
 if(mode==="single")find(render(),"JobRow").props.onRelogin();
 else findButton(render(),mode==="reset"?"重置 2FA":"重登授权").props.onClick();
 find(render(),mode==="reset"?"TotpActionDialog":"ReloginActionDialog").props.onSubmit({}).catch(error=>errors.push(error));
}
`)
			frontendPollingRun(t, vm, `
if(["partial","missing","invalid"].includes(mode)){
 assert(requests.length===0&&errors.length===1,"invalid account versions downgraded a batch");
}else{
 assert(requests.length===1,"expected exactly one versioned command");
 const {headers,body}=requests[0].options, data=JSON.parse(body);
 if(mode==="single")assert(headers["X-Account-Version"]==="seen-queued"&&data.accountVersions===undefined,"single action lost the original operation");
 else assert(data.ids.length===3&&Object.keys(data.accountVersions||{}).length===3&&data.ids.every(id=>data.accountVersions[id]==="seen-"+id),"batch lost the confirmed scope");
 assert(!body.includes("@synthetic.invalid"),"command sent private account details");
}
`)
		})
	}
}

func TestFrontendAuthorizationChoicesRequireConfirmedVersions(t *testing.T) {
	for _, kind := range []string{"retry", "regenerate"} {
		t.Run(kind, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			if err := vm.Set("kind", kind); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
prepareBatch();
const job={...appState.jobs[0],canRetry:true,canRegenerate:true};
appState.setJobs([job]);appState.setJobSelectionIndex([job]);
find(render(),"JobRow").props.onAuthorize(kind);
const confirmation=find(render(),"ReloginActionDialog");
assert(confirmation&&!requests.length,"authorization started without a confirmation");
confirmation.props.onSubmit({});
assert(requests.length===1&&requests[0].url==="/api/jobs/queued/"+kind&&requests[0].options.headers["X-Account-Version"]===job.accountVersion,"confirmed authorization lost its version");
`)
		})
	}
}

func TestFrontendAccountCommandsRequireIndexEvidence(t *testing.T) {
	vm := frontendAppCommandVM(t)
	frontendPollingRun(t, vm, `location.hash="#accounts";`)
	loadAppSettings(t, vm, "sub2api")
	frontendPollingRun(t, vm, `
prepareBatch();
appState.setFeatures({...appState.features,sub2apiUpload:true});
const visible=appState.jobs;
appState.setJobSelectionIndex(visible.slice(1));
const missing=find(render(),"JobRow").props;
missing.onUpload();missing.onDownload();missing.onRelogin();
assert(!requests.length&&!find(render(),"DownloadFormatDialog")&&!find(render(),"ReloginActionDialog"),"page-only account started an operation without command evidence");
appState.setJobSelectionIndex(visible);
find(render(),"JobRow").props.onUpload();
assert(requests.length===1&&JSON.parse(requests[0].options.body).accounts[0].accountVersion===visible[0].accountVersion,"current version did not restore the command");
`)
}

func TestFrontendPrivateCommandsRejectMissingVersions(t *testing.T) {
	for _, operation := range []string{"download", "source", "upload"} {
		t.Run(operation, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			if err := vm.Set("operation", operation); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `location.hash="#accounts";`)
			loadAppSettings(t, vm, "sub2api")
			frontendPollingRun(t, vm, `
prepareBatch();
const visible=appState.jobs;
const missing=visible.map(job=>({...job,accountVersion:undefined}));
appState.setJobSelectionIndex(missing);
appState.setFeatures({bulkActions:true,sub2apiUpload:true,sourceExport:true});
if(operation==="download"){
 findButton(render(),"批量下载").props.onClick();
 find(render(),"DownloadFormatDialog").props.onSubmit("sub2api");
}else if(operation==="source")findButton(render(),"导出原始信息").props.onClick();
else findMatching(render(),node=>node.type==="button"&&node.props["aria-label"]==="上传 Sub2API").props.onClick();
`)
			frontendPollingRun(t, vm, `assert(!requests.length&&appState.selectedJobIds.size===3,"an unversioned selection dispatched a private command or lost its selection");`)
		})
	}
}

func TestFrontendAccountCommandsRecheckConfirmationScope(t *testing.T) {
	for _, change := range []string{"eligibility", "operation", "email", "missing"} {
		vm := frontendAppCommandVM(t)
		vm.Set("change", change)
		frontendPollingRun(t, vm, `
prepareBatch();var errors=[];
findButton(render(),"重登授权").props.onClick();var old=find(render(),"ReloginActionDialog");
const changed=appState.jobSelectionIndex.flatMap(job=>job.id!=="queued"?[job]:change==="missing"?[]:[{...job,...(change==="eligibility"?{canForceRelogin:false}:change==="operation"?{lastOperationAt:"later-operation"}:{email:"other@example.invalid"})}]);
appState.setJobSelectionIndex(changed);appState.setJobs(changed);render();
old.props.onSubmit({}).catch(error=>errors.push(error));
`)
		frontendPollingRun(t, vm, `assert(requests.length===0&&errors.length===1&&errors[0].message.includes("重新选择"),"stale confirmation dispatched despite changed account authority");`)
	}
}

func TestFrontendAccountCommandsRejectLateConfirmationAndPreserveReselection(t *testing.T) {
	vm := frontendAppCommandVM(t)
	frontendPollingRun(t, vm, `
prepareBatch();var resolveConfirm;confirmAccepted=new Promise(resolve=>resolveConfirm=resolve);
findButton(render(),"批量添加密码").props.onClick();
appState.setToken("new-session");render();resolveConfirm(true);
`)
	frontendPollingRun(t, vm, `
assert(requests.length===0,"confirmation from an earlier session sent a password mutation");
confirmAccepted=true;findButton(render(),"重登授权").props.onClick();find(render(),"ReloginActionDialog").props.onSubmit({});
appState.setSelectedJobIds(new Set());render();appState.setSelectedJobIds(new Set(["queued","failed"]));render();
requests[0].resolve({ok:true,status:200,json:async()=>({ok:true,outcome:"queued",selected:3,queued:3,skipped:0,failed:0,unknown:0,uncertain:false,jobs:[{id:"queued"},{id:"failed"},{id:"skipped"}]})});
`)
	frontendPollingRun(t, vm, `render();assert(appState.selectedJobIds.size===2&&appState.selectedJobIds.has("queued")&&appState.selectedJobIds.has("failed"),"old receipt cleared new selection of the same account IDs");`)
}

func TestFrontendSub2PartialHTTP200PreservesSelection(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		vm := frontendAppCommandVM(t)
		frontendPollingRun(t, vm, `location.hash="#accounts";`)
		loadAppSettings(t, vm, "sub2api")
		vm.Set("unknown", unknown)
		frontendPollingRun(t, vm, `
prepareBatch();appState.setFeatures({sub2apiUpload:true,bulkActions:true});render();
findMatching(render(),node=>node.type==="button"&&node.props["aria-label"]==="上传 Sub2API").props.onClick();
requests[0].resolve({ok:true,status:200,json:async()=>({ok:false,outcome:"partial",uncertain:unknown,selected:3,uploaded:3,skipped:0,result:{created:1,updated:0,success:1,failed:unknown?0:1,unknown:unknown?1:0,not_attempted:1}})});
`)
		frontendPollingRun(t, vm, `render();assert(appState.selectedJobIds.size===3&&requests.length===1&&!content(render()).includes("同步已完成"),"HTTP200 partial aggregate upload was treated as whole-batch success");assert(content(render()).includes(unknown?"结果待核实":"部分同步未完成"),"partial upload lost its outcome");`)
	}
}

func TestFrontendAccountImportLateResponseKeepsNewPrivateDraft(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
prepareBatch();findButton(render(),"批量导入").props.onClick();
findMatching(render(),node=>node.props?.id==="batch-input").props.onChange({target:{value:"old@example.invalid---- old password "}});
findMatching(render(),node=>node.type==="form"&&node.props["aria-label"]==="账号资料导入").props.onSubmit({preventDefault(){}});
appState.setToken("B");render();appState.setToken("synthetic-console-token");render();findButton(render(),"批量导入").props.onClick();
const draft="new@example.invalid----  new password  ";findMatching(render(),node=>node.props?.id==="batch-input").props.onChange({target:{value:draft}});
requests[0].resolve({ok:true,status:201,json:async()=>({ok:true,outcome:"completed",selected:1,completed:1,created:1,updated:0,failed:0,unknown:0,unprocessed:0,uncertain:false,jobs:[{id:"old",email:"old@example.invalid",status:"imported"}]})});
`)
	frontendPollingRun(t, vm, `assert(findMatching(render(),node=>node.props?.id==="batch-input").props.value===draft&&!appState.jobs.some(job=>job.id==="old")&&requests.length===1,"old import response cleared a new secret draft or inserted stale account data");`)
}

func TestFrontendAccountImportCancelledFormCannotSubmitReplacementDraft(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
prepareBatch();findButton(render(),"批量导入").props.onClick();
findMatching(render(),node=>node.props?.id==="batch-input").props.onChange({target:{value:"old@example.invalid"}});
var stale=findMatching(render(),node=>node.type==="form"&&node.props["aria-label"]==="账号资料导入"),oldInput=findMatching(render(),node=>node.props?.id==="batch-input");
findButton(stale,"取消").props.onClick();findButton(render(),"批量导入").props.onClick();
const draft="new@example.invalid----  new password  ";findMatching(render(),node=>node.props?.id==="batch-input").props.onChange({target:{value:draft}});
stale.props.onSubmit({preventDefault(){}});oldInput.props.onChange({target:{value:"stale secret"}});
assert(requests.length===0&&findMatching(render(),node=>node.props?.id==="batch-input").props.value===draft,"cancelled import form submitted or changed its replacement draft");
`)
}

func TestFrontendAccountImportReceiptDoesNotReplaceNewerAccountRead(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
prepareBatch();findButton(render(),"批量导入").props.onClick();
findMatching(render(),node=>node.props?.id==="batch-input").props.onChange({target:{value:"queued@synthetic.invalid"}});
findMatching(render(),node=>node.type==="form"&&node.props["aria-label"]==="账号资料导入").props.onSubmit({preventDefault(){}});
const newer=appState.jobs.map(job=>({...job,lastOperationAt:"newer-operation",status:"running"}));appState.setJobs(newer);render();
requests[0].resolve({ok:true,status:201,json:async()=>({ok:true,outcome:"completed",selected:1,completed:1,created:0,updated:1,failed:0,unknown:0,unprocessed:0,uncertain:false,jobs:[{id:"queued",email:"queued@synthetic.invalid",status:"imported"}]})});
`)
	frontendPollingRun(t, vm, `render();assert(appState.jobs.find(job=>job.id==="queued").lastOperationAt==="newer-operation"&&appState.jobs.find(job=>job.id==="queued").status==="running","old import receipt overwrote a newer authoritative account read");`)
}

func TestFrontendPrivateDownloadChecksScopeAfterReadingBlob(t *testing.T) {
	vm := frontendBrowserVM(t, "console")
	frontendPollingRun(t, vm, `
var current=true,resolveBlob,created=0,clicked=0;
var URL={createObjectURL(){created++;return "blob:synthetic"},revokeObjectURL(){}},window={setTimeout(){}},document={createElement(){return {click(){clicked++},remove(){}}},body:{append(){}}};
Browser.saveDownloadResponse({blob:()=>new Promise(resolve=>resolveBlob=resolve),headers:{get(){return ""}}},"synthetic.json",()=>current);
current=false;resolveBlob({});
`)
	frontendPollingRun(t, vm, `assert(created===0&&clicked===0,"private download from an earlier session reached a new context");`)
}

func TestFrontendPrivateCommandsSendOnlyConfirmedRows(t *testing.T) {
	for _, operation := range []string{"row", "batch", "source", "upload"} {
		t.Run(operation, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			if operation == "upload" {
				frontendPollingRun(t, vm, `location.hash="#accounts";`)
				loadAppSettings(t, vm, "sub2api")
			}
			vm.Set("operation", operation)
			frontendPollingRun(t, vm, `
prepareBatch();
var at="2026-12-22T18:21:05.123456789Z",opAt="2026-12-22T18:22:01.123455555Z";
const rows=appState.jobs.map((job,i)=>({...job,createdAt:at,lastOperationAt:opAt,canDownload:i!==1}));
appState.setJobs(rows);appState.setJobSelectionIndex(rows);
appState.setSelectedJobIds(new Set(rows.map(row=>row.id)));
appState.setFeatures({bulkActions:true,sub2apiUpload:true,sourceExport:true});
if(operation==="row") find(render(),"JobRow").props.onDownload();
if(operation==="batch") findButton(render(),"批量下载").props.onClick();
if(operation==="source") findButton(render(),"导出原始信息").props.onClick();
if(operation==="upload") find(render(),"JobRow").props.onUpload();
if(operation==="row"||operation==="batch") find(render(),"DownloadFormatDialog").props.onSubmit("sub2api");
assert(requests.length===1&&requests[0].options.method==="POST","missing private selection request");
const body=JSON.parse(requests[0].options.body);
const expected=operation==="batch"?[rows[0],rows[2]]:operation==="source"?rows:[rows[0]];
assert(body.ids.join()===expected.map(job=>job.id).join()&&body.accounts?.length===expected.length,"selection lost confirmed identities or included a newly eligible row");
assert(body.accounts.every((entry,i)=>entry.createdAt===at&&entry.lastOperationAt===opAt&&entry.email===expected[i].email&&entry.id===expected[i].id&&entry.accountVersion===expected[i].accountVersion&&entry.canDownload===expected[i].canDownload),"selection lost identity or generation");`)
		})
	}
}

func TestFrontendCredentialDownloadChoosesFormatForOriginalSelection(t *testing.T) {
	for _, entry := range []string{"row", "batch"} {
		t.Run(entry, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			vm.Set("entry", entry)
			frontendPollingRun(t, vm, `
storage.clear();
prepareBatch();
function open() {
 if (entry === "row") find(render(),"JobRow").props.onDownload();
 else findButton(render(),"批量下载").props.onClick();
 return find(render(),"DownloadFormatDialog");
}
const cancelled=open();
assert(cancelled && cancelled.props.cpaAvailable !== false && requests.length === 0,"format chooser requires a configured service or exported before confirmation");
cancelled.props.onClose();cancelled.props.onSubmit("cpa");
assert(requests.length === 0 && !find(render(),"DownloadFormatDialog"),"cancelled dialog exported a credential");
const dialog=open(), format=entry === "row" ? "cpa" : "sub2api";
assert(dialog.props.count === (entry === "row" ? 1 : 3),"wrong download scope");
appState.setSelectedJobIds(new Set(["skipped"]));render();
dialog.props.onSubmit(format);dialog.props.onSubmit(format);
assert(requests.length === 1 && !find(render(),"DownloadFormatDialog"),"download was absent or duplicated");
const {url,options}=requests[0];
if(entry === "row") assert(url === "/api/jobs/download-batch?format=cpa" && options.method === "POST" && JSON.parse(options.body).ids.join()==="queued" && JSON.parse(options.body).accounts[0].id==="queued", "single request lost the selected format or account");
else assert(url === "/api/jobs/download-batch?format=sub2api" && options.method === "POST" && JSON.parse(options.body).ids.join() === "queued,failed,skipped","batch request used a later selection or wrong format");
var savedName="", URL={createObjectURL(){return "blob:test"},revokeObjectURL(){}};
var document={createElement(){return {click(){savedName=this.download},remove(){}}},body:{append(){}}};
const filename = entry === "row" ? "member%20alias@example.test.json" : "credentials.zip";
requests[0].resolve({ok:true,headers:{get(){return 'attachment; filename="'+filename+'"'}},blob:async()=>({})});
`)
			frontendPollingRun(t, vm, `assert(savedName === filename,"browser changed the filename supplied by the credential exporter");`)
		})
	}
}

func TestFrontendDownloadUsesSavedGrantAfterFailedRelogin(t *testing.T) {
	vm := frontendAppCommandVM(t)
	frontendPollingRun(t, vm, `
prepareBatch();
const rows=appState.jobs.map(job=>({...job,status:"failed",authorizationMethod:"chatgpt"}));
appState.setJobs(rows);appState.setJobSelectionIndex(rows);
find(render(),"JobRow").props.onDownload();
const dialog=find(render(),"DownloadFormatDialog");
assert(dialog.props.cpaAvailable !== false && dialog.props.count === 1,"failed login attempt hid a potentially compatible saved grant");
dialog.props.onSubmit("cpa");assert(requests.length === 1 && requests[0].url.endsWith("format=cpa"),"download did not check the actual saved grant");
const incompatible="此凭证不兼容 CPA 的 ChatGPT / Codex 格式，请选择 Sub2API";
requests[0].resolve({ok:false,status:409,json:async()=>({error:incompatible})});
`)
	frontendPollingRun(t, vm, `
assert(content(render()).includes(incompatible),"actual incompatibility was not reported");
find(render(),"JobRow").props.onDownload();
find(render(),"DownloadFormatDialog").props.onSubmit("sub2api");
assert(requests.length === 2 && requests[1].url.endsWith("format=sub2api"),"could not select another format after a confirmed refusal");
`)
}
