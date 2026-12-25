package console

import "testing"

// The private seed read is safe to retry, but a refused read must not become a
// hidden busy loop. The fixture never performs any 2FA mutation.
func TestFrontendTotpReadPausesAndRejectsLateSecrets(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/totpSetup.js")
	frontendPollingRun(t, vm, `
function renderTotp(props) {hookCursor=0;const value=Insights.useTotpSetupSecret(props);for(const run of effectQueue.splice(0))run();return value;}
var props={token:"synthetic",jobId:"synthetic/one",status:"totp_setup_otp",accountRecordVersion:"record-one",lastOperationAt:"2026-12-22T10:11:12.123456789Z",terminal:false};
var seed=renderTotp(props);
`)
	frontendPollingRun(t, vm, `
assert(requests.length===1&&requests[0].url.endsWith("synthetic%2Fone/totp-setup"),"seed read was not scoped to the current job");
document.hidden=true;fireEvent("document:visibilitychange");
assert(requests[0].options.signal.aborted&&timers.size===0,"hidden seed read continued");
ok(requests[0],{secret:"SYNTHETIC-OLD-SEED"});
`)
	frontendPollingRun(t, vm, `
seed=renderTotp(props);assert(!seed.secret,"canceled seed leaked into the row");
document.hidden=false;fireEvent("document:visibilitychange");
`)
	frontendPollingRun(t, vm, `
assert(requests.length===2,"returning to the row did not resume reading");
ok(requests[1],{secret:"SYNTHETIC-CURRENT-SEED",accountRecordVersion:props.accountRecordVersion,lastOperationAt:props.lastOperationAt});
`)
	frontendPollingRun(t, vm, `
seed=renderTotp(props);assert(seed.secret==="SYNTHETIC-CURRENT-SEED"&&!seed.error,"valid seed was not adopted");
assert(timers.size===0&&[...events.values()].every(s=>s.size===0),"successful seed read kept polling or listeners");
props={...props,status:"completed",terminal:true};renderTotp(props);seed=renderTotp(props);
assert(!seed.secret&&!seed.error&&requests.length===2,"leaving seed step retained private material or started a request");unmount();
`)
}

func TestFrontendTotpReadReportsRefusalAndAllowsExplicitRetry(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/totpSetup.js")
	frontendPollingRun(t, vm, `
function renderTotp(props) {hookCursor=0;const value=Insights.useTotpSetupSecret(props);for(const run of effectQueue.splice(0))run();return value;}
var props={token:"synthetic",jobId:"one",status:"totp_setup_otp",accountRecordVersion:"record-one",lastOperationAt:"2026-12-22T10:11:12.123456789Z",terminal:false};var seed=renderTotp(props);
`)
	frontendPollingRun(t, vm, `requests[0].resolve({ok:false,status:403,json:async()=>({error:"读取被拒绝"})});`)
	frontendPollingRun(t, vm, `
seed=renderTotp(props);assert(seed.error==="读取被拒绝"&&!seed.secret,"private endpoint refusal was swallowed");
assert(requests.length===1&&timers.size===0,"business refusal entered automatic retries");
seed.retry();
`)
	frontendPollingRun(t, vm, `
assert(requests.length===2,"explicit read retry did not dispatch");ok(requests[1],{accountRecordVersion:props.accountRecordVersion,lastOperationAt:props.lastOperationAt});
`)
	frontendPollingRun(t, vm, `
seed=renderTotp(props);assert(seed.error.includes("密钥读取响应不完整")&&!seed.secret,"HTTP 200 missing a seed was accepted");
assert(requests.every(r=>!r.options.method||r.options.method==="GET"),"seed retry dispatched a mutation");
unmount();assert(timers.size===0,"unmount leaked read timers");
`)
}

func TestFrontendTotpSeedIsHiddenOnFirstRenderOfNewIdentity(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/totpSetup.js")
	frontendPollingRun(t, vm, `
function renderTotp(props) {hookCursor=0;const value=Insights.useTotpSetupSecret(props);for(const run of effectQueue.splice(0))run();return value;}
var props={token:"synthetic",jobId:"one",status:"totp_setup_otp",accountRecordVersion:"record-one",lastOperationAt:"2026-12-22T10:11:12.123456789Z",terminal:false};var seed=renderTotp(props);
`)
	frontendPollingRun(t, vm, `ok(requests[0],{secret:"SYNTHETIC-PRIVATE-SEED",accountRecordVersion:props.accountRecordVersion,lastOperationAt:props.lastOperationAt});`)
	frontendPollingRun(t, vm, `seed=renderTotp(props);assert(seed.secret,"fixture did not publish a seed");props={...props,jobId:"two"};seed=renderTotp(props);assert(!seed.secret,"new account first render displayed the previous account seed");unmount();`)
}

func TestFrontendTotpReadRejectsMismatchedOrMissingRecord(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/totpSetup.js")
	frontendPollingRun(t, vm, `
var row={token:"synthetic",jobId:"same",status:"totp_setup_otp",lastOperationAt:"2026-05-01T10:11:13.000000001Z",accountVersion:"operation",accountRecordVersion:"record-a",terminal:false};
function readRow(){hookCursor=0;const value=Insights.useTotpSetupSecret(row);for(const run of effectQueue.splice(0))run();return value;}
readRow();
`)
	frontendPollingRun(t, vm, `
assert(requests.length===1,"unexpected first read count");
var original=requests[0].options.headers;
assert(original["X-Account-Record-Version"]==="record-a"&&original["X-Account-Operation-At"]===row.lastOperationAt&&!original["X-Account-Version"],"private read was not bound to its record and operation");
row={...row,accountVersion:"progress"};readRow();
assert(!requests[0].options.signal.aborted,"ordinary log progress canceled the existing private read");
var reply={secret:"fixture",accountRecordVersion:"record-a",lastOperationAt:row.lastOperationAt};
ok(requests[0],{...reply,accountRecordVersion:"record-b"});
`)
	for _, mismatch := range []string{
		"{...reply,accountRecordVersion:null}", "{...reply,lastOperationAt:undefined}",
		"{...reply,lastOperationAt:'2026-05-01T10:11:13.000000002Z'}", "{secret:'fixture'}",
	} {
		frontendPollingRun(t, vm, `
{
 const result=readRow();
 assert(!result.secret&&result.error&&!timers.size,"incomplete or stale response was exposed or polled repeatedly");
 result.retry();
}
`)
		frontendPollingRun(t, vm, "ok(requests.at(-1),"+mismatch+");")
	}
	frontendPollingRun(t, vm, `
var failed=readRow(),seen=requests.length;
assert(!failed.secret&&failed.error&&!timers.size&&seen===5,"versioned read fell back to a legacy reply");
row={...row,accountRecordVersion:undefined};readRow();failed.retry();
`)
	frontendPollingRun(t, vm, `
assert(!readRow().secret&&requests.length===seen&&!timers.size,"incomplete selection or old retry dispatched another request");
row={...row,accountRecordVersion:"record-b"};readRow();
`)
	frontendPollingRun(t, vm, `
assert(requests.length===seen+1,"fresh owner could not request a new view");
row={...row,accountRecordVersion:"record-c"};readRow();
assert(requests[seen].options.signal.aborted,"previous read was not retired");
ok(requests[seen],{...reply,accountRecordVersion:"record-b"});
`)
	frontendPollingRun(t, vm, `
assert(!readRow().secret&&requests.length===seen+2,"late owner result was displayed or duplicated");
assert(requests.every(r=>(!r.options.method||r.options.method==="GET")&&r.options.cache==="no-store"),"private read widened its request type");
unmount();assert(timers.size===0,"private timer outlived the row");
`)
}

func TestFrontendTotpRowHidesOldDataAndRejectsDetachedCopy(t *testing.T) {
	vm := frontendInsightsVM(t, "components/accounts.jsx")
	frontendPollingRun(t, vm, `
Intl.DateTimeFormat=function(){return {format(){return "时间";}}};
var copies=0,alerts=0;
navigator.clipboard={writeText(){copies++;}};
var row={id:"same",email:"row@example.invalid",status:"totp_setup_otp",lastOperationAt:"2026-05-01T10:11:13.000000001Z",
 operationStatus:"waiting",lastOperationType:"setup_2fa",accountVersion:"operation",accountRecordVersion:"record-a"};
function renderRow(){return renderComponent("JobRow",{job:row,token:"synthetic",onError(){alerts++}});}
function copyButton(tree){return findMatching(tree,node=>node.type==="button"&&node.props.title==="复制 2FA 密钥");}
renderRow();
`)
	frontendPollingRun(t, vm, `
assert(requests.length===1,"fixture did not reach a single waiting view");
ok(requests[0],{secret:"fixture",accountRecordVersion:"record-a",lastOperationAt:row.lastOperationAt});
`)
	frontendPollingRun(t, vm, `
var old=copyButton(renderRow());
assert(old,"fixture did not produce a disposable copy handler");
row={...row,accountVersion:"progress"};
assert(copyButton(renderRow())&&requests.length===1,"normal progress changed a verified view");
row={...row,accountRecordVersion:"record-b"};
assert(!copyButton(renderRow()),"first render of a replacement showed old data");
old.props.onClick();
assert(!copies&&!alerts,"detached handler copied a previous owner's data");
`)
	frontendPollingRun(t, vm, `
assert(requests.length===2,"replacement reads were skipped or duplicated");
ok(requests[1],{secret:"fixture",accountRecordVersion:"record-b",lastOperationAt:row.lastOperationAt});
`)
	frontendPollingRun(t, vm, `
var replacement=copyButton(renderRow());
assert(replacement,"replacement fixture missing");
row={...row,operationStatus:"succeeded"};
assert(!copyButton(renderRow()),"terminal row retained a waiting view");
replacement.props.onClick();
assert(!copies&&!alerts&&requests.length===2,"stale handler survived the terminal transition");
unmount();
`)
}
