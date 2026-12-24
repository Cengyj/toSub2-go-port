package console

import (
	"strings"
	"testing"
)

var manualProbeSelectionFixture = strings.TrimSuffix(manualProbeGrantFixture, "draw();") + `
job.accountVersion=subject.accountVersion=idle.accountVersion=running.accountVersion=done.accountVersion="account-A";`

func TestFrontendManualProbeBindsAccountVersionButKeepsOriginalReceipt(t *testing.T) {
	vm := frontendInsightsVM(t, "components/manual-probe.jsx")
	frontendPollingRun(t, vm, manualProbeSelectionFixture+`draw();`)
	frontendPollingRun(t, vm, `
assert(calls.length===1&&calls[0].suffix.includes("accountVersion=account-A")&&calls[0].suffix.includes("authorizationRevision=grant-A"),"current read dropped selection");
calls[0].resolve({...idle, accountVersion:"account-B"});`)
	frontendPollingRun(t, vm, `
assert(start().props.disabled&&!artwork(),"mismatched account read was adopted");
findButton(draw(),"重新核对").props.onClick();`)
	frontendPollingRun(t, vm, `calls.at(-1).resolve(idle);`)
	frontendPollingRun(t, vm, `
var retained=start();assert(!retained.props.disabled,"correct selection could not start");
retained.props.onClick();retained.props.onClick();
var post=writes()[0],sent=JSON.parse(post.options.body);
assert(writes().length===1&&sent.accountVersion==="account-A"&&sent.authorizationRevision==="grant-A","start lost the confirmed tuple or duplicated");
post.resolve({...done,accountVersion:"account-B"});`)
	frontendPollingRun(t, vm, `
var read=calls.at(-1);
assert(!artwork()&&start().props.disabled&&!read.options.method&&read.suffix.includes("requestId=new-request")&&!read.suffix.includes("accountVersion")&&read.suffix.includes("authorizationRevision=grant-A"),"mismatched reply settled admission or changed receipt");
read.resolve(running);`)
	frontendPollingRun(t, vm, `
job={...job,accountVersion:"account-B"};subject={...subject,accountVersion:"account-B"};draw();
retained.props.onClick();assert(writes().length===1,"retained start replayed against replacement");
findButton(draw(),"取消").props.onClick();
var cancel=writes()[1],body=JSON.parse(cancel.options.body);
assert(cancel.suffix==="/cancel"&&body.requestId==="new-request"&&body.authorizationRevision==="grant-A"&&!("accountVersion" in body),"cancel did not use original receipt");
cancel.resolve({...running,state:"cancelled",stale:true});`)
	frontendPollingRun(t, vm, `
var fresh=calls.at(-1);
assert(!fresh.options.method&&fresh.suffix.includes("accountVersion=account-B")&&!fresh.suffix.includes("requestId"),"receipt prevented a current read");
fresh.resolve(done);`)
	frontendPollingRun(t, vm, `
assert(start().props.disabled&&!artwork()&&writes().length===2,"old artwork became a new user's success");
unmount();assert(!timers.size,"manual timers survived unmount");`)
}

func TestFrontendManualProbeRequiresMatchingDirectoryAndFirstReadBeforeStart(t *testing.T) {
	vm := frontendInsightsVM(t, "components/manual-probe.jsx")
	frontendPollingRun(t, vm, manualProbeSelectionFixture+`
delete subject.authorizationRevision;draw();`)
	frontendPollingRun(t, vm, `
var first=calls[0];
assert(calls.length===1&&first.suffix.includes("accountVersion=account-A")&&!first.suffix.includes("authorizationRevision"),"unknown grant replaced the displayed account selection");
first.resolve({...idle,authorizationRevision:undefined});`)
	frontendPollingRun(t, vm, `
assert(start().props.disabled&&!writes().length,"missing authorization enabled a new request");
findButton(draw(),"重新核对").props.onClick();`)
	frontendPollingRun(t, vm, `calls.at(-1).resolve(idle);`)
	frontendPollingRun(t, vm, `
var old=start();assert(!old.props.disabled,"first verified grant stayed blocked");
subject={...subject,accountVersion:"account-B"};old.props.onClick();
assert(start().props.disabled&&!writes().length,"a retained click crossed into the replacement row");
fire(1500);`)
	frontendPollingRun(t, vm, `
assert(calls.length===2&&start().props.disabled,"displayed account silently followed a changed directory");
// A failed current read doubles the delay of the next status check.
job={...job,accountVersion:"account-B"};draw();fire(3000);`)
	frontendPollingRun(t, vm, `
assert(calls.at(-1).suffix.includes("accountVersion=account-B"),"corrected directory never resumed");
calls.at(-1).resolve({...idle,accountVersion:"account-B"});`)
	frontendPollingRun(t, vm, `
old.props.onClick();assert(!writes().length,"old action revived after correction");
start().props.onClick();
var body=JSON.parse(writes()[0].options.body);
assert(writes().length===1&&body.accountVersion==="account-B"&&body.authorizationRevision==="grant-A","start did not use the confirmed grant and directory row together");
writes()[0].resolve({...running,accountVersion:"account-B"});`)
	frontendPollingRun(t, vm, `
unmount();assert(!timers.size,"manual selection left timers running");`)
}
