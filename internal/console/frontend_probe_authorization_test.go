package console

import "testing"

func TestFrontendProbeAuthorizationCatalogChecksTheRequestedGrant(t *testing.T) {
	vm := frontendInsightsVM(t, "components/probe-model-select.jsx")
	frontendPollingRun(t, vm, `
var calls=[],subject={...observedAccount("one"),authorizationRevision:"grant-A"};
var quality={manualSession:{},subjectContext:()=>subject,modelsAPI(id,options){return new Promise(resolve=>calls.push({id,options,resolve}));}};
function models(){hookCursor=0;const value=Insights.useProbeModels(quality,subject.id);for(const effect of effectQueue.splice(0))effect();return value;}
var catalog=models(),good={models:[{id:"checked",reasoningEfforts:["high"]}],authorizationRevision:"grant-A"};
var invalid=[{authorizationRevision:"grant-B"},{authorizationRevision:undefined},{uncertain:true},{ok:false},{outcome:"unknown"}],bad=[];
`)
	for i := 0; i < 5; i++ {
		frontendPollingRun(t, vm, `calls.at(-1).resolve({...good,...invalid[calls.length-1]});`)
		frontendPollingRun(t, vm, `
catalog=models();if(catalog.loaded||catalog.models.length||!catalog.error)bad.push(calls.length);
catalog.reload();models();`)
	}
	frontendPollingRun(t, vm, `calls.at(-1).resolve(good);`)
	frontendPollingRun(t, vm, `
catalog=models();assert(!bad.length,"wrong-grant or uncertain catalog was adopted: "+bad);
assert(catalog.loaded&&catalog.models[0].id==="checked"&&calls.length===6,"explicit catalog retry did not recover");
var oldReload=catalog.reload;subject={...subject,authorizationRevision:"grant-B"};catalog=models();
assert(!catalog.models.length&&!catalog.loaded,"new account authorization kept old models");
`)
	frontendPollingRun(t, vm, `
subject={...subject,authorizationRevision:"grant-A"};models();oldReload();models();
calls[6].resolve({...good,authorizationRevision:"grant-B"});`)
	frontendPollingRun(t, vm, `
assert(!models().loaded&&calls.length===8&&calls.every(c=>!c.options.method),"old reload or late catalog crossed authorization scope");
calls[7].resolve(good);`)
	frontendPollingRun(t, vm, `
assert(models().loaded,"current grant did not recover");
unmount();assert(!timers.size,"catalog leaked timers");`)
}

func TestFrontendProbeAuthorizationPickerIgnoresRetainedSelection(t *testing.T) {
	vm := frontendInsightsVM(t, "components/probe-model-select.jsx")
	frontendPollingRun(t, vm, `
var chosen=[],catalog={accountId:"one",scope:{},loaded:true,models:[{id:"alpha",reasoningEfforts:[]}]};
function picker(){return renderComponent("ProbeModelSelect",{catalog,id:"model",value:"",onChange:value=>chosen.push(value)});}
function open(){findMatching(picker(),node=>node.props?.id==="model").props.onClick();return picker();}
var old=open(),oldSelect=findMatching(old,node=>node.props?.role==="option").props.onClick,oldSearch=findMatching(old,node=>node.props?.role==="combobox");
catalog={...catalog,scope:{},models:[{id:"beta",reasoningEfforts:[]}]};picker();picker();
oldSelect();oldSearch.props.onKeyDown({key:"Enter",preventDefault(){}});
assert(!chosen.length,"retained click/keyboard selection crossed grants");
findMatching(open(),node=>node.props?.role==="option").props.onClick();
assert(chosen.join()==="beta","new grant was not selectable");unmount();`)
}

const manualProbeGrantFixture = `
var calls=[],crypto={randomUUID:()=>"new-request"},job=observedAccount("one");
var subject={...job,authorizationRevision:"grant-A"},quality={manualSession:{},settings:{enabled:true},settingsLoaded:true,status:{active:0,queued:0},
 subjectContext:id=>subject,canAct:()=>true,reload(){},manualAPI(suffix,options){return new Promise((resolve,reject)=>calls.push({suffix,options,resolve,reject}));}};
var idle={id:job.id,accountVersion:job.accountVersion,task:"pelican-svg",state:"idle",authorizationRevision:"grant-A"};
var running={...idle,requestId:"new-request",state:"running"};
var done={...running,state:"success",html:'<svg xmlns="http://www.w3.org/2000/svg"/>',finishedAt:"2026-12-01T00:00:00Z"};
function draw(){return renderComponent("ManualProbePanel",{subject:job,quality,options:{model:"selected-model",reasoningEffort:"high"}});}
function start(){return findButton(draw(),"开始手动检测");}
function writes(){return calls.filter(c=>c.options.method==="POST");}
function artwork(){return findMatching(draw(),node=>typeof node.type==="function"&&node.type.name==="PelicanPreview");}
draw();`

func TestFrontendProbeAuthorizationUnknownAdmissionRequiresMatchingAttemptAndGrant(t *testing.T) {
	for _, failure := range []string{"wrong-grant", "missing-grant", "uncertain", "uncertain-refusal"} {
		t.Run(failure, func(t *testing.T) {
			vm := frontendInsightsVM(t, "components/manual-probe.jsx")
			if err := vm.Set("failure", failure); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, manualProbeGrantFixture)
			frontendPollingRun(t, vm, `calls[0].resolve(idle);`)
			frontendPollingRun(t, vm, `
var retained=start();assert(!retained.props.disabled,"confirmed idle state did not allow an explicit start");
retained.props.onClick();retained.props.onClick();
var post=writes()[0];assert(writes().length===1,"double submission");
if(failure==="uncertain-refusal")post.reject(Object.assign(new Error("synthetic"),{status:409,data:{error:"synthetic",uncertain:true}}));
else post.resolve({...done,...(failure==="uncertain"?{uncertain:true}:{authorizationRevision:failure==="wrong-grant"?"grant-B":undefined})});`)
			frontendPollingRun(t, vm, `
assert(start()?.props.disabled&&!artwork()&&content(draw()).includes("待核实"),"unverified POST was adopted or treated as a definite refusal");
var read=calls.at(-1);
assert(calls[0].suffix.includes("authorizationRevision=grant-A")&&JSON.parse(post.options.body).authorizationRevision==="grant-A","account read/start was not bound to its known grant");
assert(!read.options.method&&read.suffix.includes("requestId=new-request")&&read.suffix.includes("authorizationRevision=grant-A"),"unknown admission did not read by original tuple");
read.resolve({...done,authorizationRevision:"grant-B"});`)
			frontendPollingRun(t, vm, `
assert(start().props.disabled&&!artwork(),"mismatched grant settled admission");retained.props.onClick();
findButton(draw(),"重新核对").props.onClick();`)
			frontendPollingRun(t, vm, `calls.at(-1).resolve(done);`)
			frontendPollingRun(t, vm, `
assert(artwork()&&!start().props.disabled&&writes().length===1,"matching read did not settle admission exactly once");
subject={...subject,authorizationRevision:"grant-B"};
assert(!artwork()&&!content(draw()).includes("绘制完成")&&start().props.disabled,"old authorization artwork or start survived rotation");
retained.props.onClick();assert(writes().length===1,"old authorization submitted a second task");
unmount();assert(!timers.size,"manual timers survived close");`)
		})
	}
}

func TestFrontendProbeAuthorizationReadAndCancelFollowTheOriginalTuple(t *testing.T) {
	vm := frontendInsightsVM(t, "components/manual-probe.jsx")
	frontendPollingRun(t, vm, manualProbeGrantFixture)
	frontendPollingRun(t, vm, `calls[0].resolve(running);`)
	frontendPollingRun(t, vm, `
var oldCancel=findButton(draw(),"取消");subject={...subject,authorizationRevision:"grant-B"};draw();fire(1500);`)
	frontendPollingRun(t, vm, `
var check=calls.at(-1);assert(check.suffix.includes("requestId=new-request")&&check.suffix.includes("authorizationRevision=grant-A"),"running task was read under a new authorization");
check.resolve({...running,requestId:"other-request"});`)
	frontendPollingRun(t, vm, `
assert(content(draw()).includes("核实")&&!findButton(draw(),"取消").props.disabled,"wrong request displaced the cancellable running task");
findButton(draw(),"取消").props.onClick();oldCancel.props.onClick();
assert(writes().length===1&&writes()[0].suffix==="/cancel","cancel blocked or repeated");
var body=JSON.parse(writes()[0].options.body);
assert(body.id===job.id&&body.requestId===running.requestId&&body.authorizationRevision==="grant-A","cancel used the wrong request or grant");
writes()[0].resolve({...running,state:"cancelled",stale:true});`)
	frontendPollingRun(t, vm, `
var current=calls.at(-1);assert(!current.options.method&&!current.suffix.includes("requestId")&&current.suffix.includes("authorizationRevision=grant-B"),"terminal receipt blocked the new grant");
current.resolve({...running,requestId:"later-request",authorizationRevision:"grant-B"});`)
	frontendPollingRun(t, vm, `
assert(!findButton(draw(),"取消").props.disabled,"next task has no cancel action");
oldCancel.props.onClick();assert(writes().length===1,"retained cancel targeted a newer task");unmount();assert(!timers.size,"cancel leaked timers");`)
}

func TestFrontendProbeAuthorizationOldStartDoesNotReviveAfterRotation(t *testing.T) {
	vm := frontendInsightsVM(t, "components/manual-probe.jsx")
	frontendPollingRun(t, vm, manualProbeGrantFixture)
	frontendPollingRun(t, vm, `calls[0].resolve(idle);`)
	frontendPollingRun(t, vm, `
var oldStart=start();subject={...subject,authorizationRevision:"grant-B"};oldStart.props.onClick();
assert(!writes().length,"a retained button submitted under a different grant before rendering");
draw();subject={...subject,authorizationRevision:"grant-A"};draw();fire(1500);`)
	frontendPollingRun(t, vm, `calls.at(-1).resolve(idle);`)
	frontendPollingRun(t, vm, `
oldStart.props.onClick();assert(!writes().length,"a retained action revived after A-B-A");
start().props.onClick();assert(writes().length===1,"fresh action remained blocked");
writes()[0].resolve(running);`)
	frontendPollingRun(t, vm, `unmount();assert(!timers.size,"manual timers survived close");`)
}

func TestFrontendProbeAuthorizationManualLearnsTheGrantOnRead(t *testing.T) {
	vm := frontendInsightsVM(t, "components/manual-probe.jsx")
	frontendPollingRun(t, vm, manualProbeGrantFixture+`
subject=job;draw();`)
	frontendPollingRun(t, vm, `
assert(calls[0].suffix.includes("accountVersion="+job.accountVersion)&&!calls[0].suffix.includes("authorizationRevision"),"first account read lost the operation or invented a grant");calls[0].resolve(idle);`)
	frontendPollingRun(t, vm, `
assert(!start().props.disabled,"first real grant could not be used");start().props.onClick();
assert(JSON.parse(writes()[0].options.body).authorizationRevision==="grant-A"&&JSON.parse(writes()[0].options.body).accountVersion===job.accountVersion,"manual start dropped the operation or grant returned by its first read");
writes()[0].resolve(running);`)
	frontendPollingRun(t, vm, `
assert(calls.at(-1).suffix.includes("authorizationRevision=grant-A")&&calls.at(-1).suffix.includes("requestId=new-request"),"first-read grant lost the running receipt");unmount();assert(!timers.size,"manual timers survived close");`)
}

func TestFrontendProbeAuthorizationCancelWaitsForConfirmedCleanup(t *testing.T) {
	vm := frontendInsightsVM(t, "components/manual-probe.jsx")
	frontendPollingRun(t, vm, manualProbeGrantFixture)
	frontendPollingRun(t, vm, `calls[0].resolve(running);`)
	frontendPollingRun(t, vm, `
var cancel=findButton(draw(),"取消");cancel.props.onClick();writes()[0].resolve(running);`)
	frontendPollingRun(t, vm, `calls.at(-1).resolve(running);`)
	frontendPollingRun(t, vm, `
cancel.props.onClick();
assert(writes().length===1&&findButton(draw(),"取消")?.props.disabled&&content(draw()).includes("收尾"),"a confirmed cancellation was repeated during cleanup");fire(1500);`)
	frontendPollingRun(t, vm, `calls.at(-1).resolve({...running,state:"cancelled"});`)
	frontendPollingRun(t, vm, `
assert(!findButton(draw(),"取消")&&!start().props.disabled&&writes().length===1,"confirmed cleanup did not release the manual task");unmount();assert(!timers.size,"cancel leaked timers");`)
}

func TestFrontendProbeAuthorizationCatalogAvoidsDuplicateOnMatchingSnapshot(t *testing.T) {
	vm := frontendInsightsVM(t, "components/probe-model-select.jsx")
	frontendPollingRun(t, vm, `
var calls=[],subject=observedAccount("one");
var quality={manualSession:{},subjectContext:()=>subject,modelsAPI(id,options){return new Promise(resolve=>calls.push({id,options,resolve}));}};
function models(){hookCursor=0;const value=Insights.useProbeModels(quality,subject.id);for(const effect of effectQueue.splice(0))effect();return value;}
models();`)
	frontendPollingRun(t, vm, `calls[0].resolve({models:[],authorizationRevision:"grant-A"});`)
	frontendPollingRun(t, vm, `
assert(models().loaded,"first catalog failed");subject={...subject,authorizationRevision:"grant-A"};
assert(models().loaded,"corroborating snapshot invalidated the same catalog");`)
	frontendPollingRun(t, vm, `
assert(calls.length===1,"corroborating snapshot duplicated the catalog read");
subject={...subject,authorizationRevision:"grant-B"};assert(!models().loaded,"a different grant inherited the catalog");`)
	frontendPollingRun(t, vm, `
assert(calls.length===2,"changed grant did not issue one fresh read");unmount();assert(!timers.size,"catalog leaked timers");`)
}
