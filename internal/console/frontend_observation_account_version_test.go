package console

import "testing"

const accountVersionFixture = `
const account = id => ({id, email:id+"@example.invalid",authorizationMethod:"chatgpt",accountVersion:"record-"+id});
const first=account("first"),second=account("second");
const proof=(id,revision="grant-"+id)=>({accountVersion:"record-"+id,authorizationRevision:revision});
const row=(id,revision)=>({id,...proof(id,revision),authorizationMethod:"chatgpt",canQuery:true,refreshState:"eligible",lastAttempt:{status:"never"}});
const statusFor=selectionAccounts=>({...availableRefreshStatus(1),selectionAccounts});
const writes=()=>requests.filter(r=>r.options.method==="POST");
const summaries=()=>requests.filter(r=>r.url.startsWith("/api/account-insights?"));
const statuses=()=>requests.filter(r=>r.url.startsWith("/api/account-insights/status"));
const submit=(hook,ids=["first"])=>hook.submit(ids).catch(()=>null);
options={...options,subjects:[first,second],ids:["first"],selectedIds:["first"]};`

func TestFrontendObservationAccountVersionRejectsUnboundSelections(t *testing.T) {
	vm := frontendBrowserVM(t, "accountSubject")
	frontendPollingRun(t, vm, `
const account={id:"a",accountVersion:"account-a",authorizationMethod:"chatgpt"};
const snapshot={...account,authorizationRevision:"grant-a"};
const credential={id:"credential:"+"a".repeat(64),type:"credential",authorizationMethod:"chatgpt",authorizationRevision:"1".repeat(64)};
function rejects(subjects,ids,snapshots,selection) {
  let rejected=false;
  try { Browser.subjectRefreshConditions(subjects,ids,snapshots,selection); } catch { rejected=true; }
  assert(rejected,"incomplete account selection was accepted");
}
assert(!Browser.subjectSnapshots([], {a:snapshot}).a,"a response without a directory subject was published");
assert(Browser.unsupportedGrant({id:"a"}),"a missing authorization method enabled account work");
for(const invalid of [undefined,null,false,0,""," a","a ","a\nb","x".repeat(257)]) {
  const stale={...account,accountVersion:invalid},unbound={...snapshot,accountVersion:invalid};
  assert(!Browser.subjectSnapshot(stale,unbound),"a missing account version matched itself");
  rejects([stale,credential],[account.id,credential.id],{a:unbound});
  rejects([account],[account.id],{a:snapshot},{a:unbound});
  rejects([account],[account.id],{a:{...snapshot,authorizationRevision:invalid}});
  rejects([{...credential,authorizationRevision:invalid}],[credential.id],{[credential.id]:credential});
}
rejects([credential],[account.id,credential.id],{a:snapshot});
for(const invalid of ["A".repeat(64),"x".repeat(64),"1".repeat(63),"2".repeat(65)]) {
  rejects([{...credential,authorizationRevision:invalid}],[credential.id],{});
}
const only=Browser.subjectRefreshConditions([credential],[credential.id]);
assert(!("accountVersions" in only)&&only.authorizationRevisions[credential.id]===credential.authorizationRevision,
  "credential-only selection lost its own grant or acquired an account condition");
const mixed=Browser.subjectRefreshConditions([account,credential],[account.id,credential.id],{a:snapshot});
assert(Object.keys(mixed.accountVersions).join()==="a"&&mixed.accountVersions.a===account.accountVersion&&
  mixed.authorizationRevisions.a===snapshot.authorizationRevision&&mixed.authorizationRevisions[credential.id]===credential.authorizationRevision,
  "mixed selection changed the ownership of an account or credential");
`)
}

func TestFrontendObservationAccountVersionCrossPageUsesDisplayedStatus(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, accountVersionFixture+`renderHook(options);`)
	frontendPollingRun(t, vm, `
ok(requests[0],config);ok(summaries()[0],{snapshots:{first:row("first")}});ok(statuses()[0],statusFor({first:proof("first")}));`)
	frontendPollingRun(t, vm, `
var original=renderHook(options);options={...options,ids:["second"]};renderHook(options);`)
	frontendPollingRun(t, vm, `
assert(summaries().length===2&&summaries()[1].url.endsWith("?ids=second")&&statuses().length===1,"pagination expanded summary or status scope");
ok(summaries()[1],{snapshots:{second:row("second")}});`)
	frontendPollingRun(t, vm, `
var retained=renderHook(options);assert(!retained.selectedRefreshControl.disabled&&!retained.snapshots.first,"off-page selection inactive or retained stale usage");
retained.reloadStatus();`)
	frontendPollingRun(t, vm, `ok(statuses().at(-1),statusFor({first:proof("first","new-grant")}));`)
	frontendPollingRun(t, vm, `
submit(retained);assert(!writes().length,"pre-render callback adopted a new status revision");
var ready=renderHook(options);submit(retained);submit(original);assert(!writes().length,"old callback submitted after a grant change");
submit(ready);submit(ready);assert(writes().length===1,"fresh explicit selection did not submit once");
var body=JSON.parse(writes()[0].options.body);
assert(body.ids.join()==="first"&&body.authorizationRevisions?.first==="new-grant"&&Object.keys(body.authorizationRevisions).length===1,"off-page authorization was omitted or substituted");
assert(body.accountVersions?.first===first.accountVersion&&Object.keys(body.accountVersions).length===1,"off-page directory version was omitted or substituted");
ok(writes()[0],{queryId:"q-one",accepted:["first"],merged:[],skipped:[]});`)
	frontendPollingRun(t, vm, `unmount();assert(!timers.size,"usage polling remained active");`)
}

func TestFrontendObservationAccountVersionCrossPageKeepsTypedCredentialIndependent(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, accountVersionFixture+`
const raw="a".repeat(64),typed="credential:"+raw,selected=[raw,typed];
const credential={id:typed,type:"credential",authorizationMethod:"chatgpt",authorizationRevision:"2".repeat(64)};
options={...options,ids:["second"],selectedIds:selected,subjects:[account(raw),credential,second]};
renderHook(options);`)
	frontendPollingRun(t, vm, `
assert(summaries()[0].url.endsWith("?ids=second")&&requests.length===3,"off-page selection requested additional private summaries");
ok(requests[0],config);ok(summaries()[0],{snapshots:{second:row("second")}});
ok(statuses()[0],{...availableRefreshStatus(2),selectionAccounts:{[raw]:proof(raw)}});`)
	frontendPollingRun(t, vm, `
var ready=renderHook(options);submit(ready,selected);assert(writes().length===1,"typed mixed selection was blocked");
const body=JSON.parse(writes()[0].options.body);
assert(body.ids.join()===selected.join()&&body.authorizationRevisions[raw]==="grant-"+raw&&body.authorizationRevisions[typed]===credential.authorizationRevision,"raw ID collision changed a selected grant");
assert(body.accountVersions?.[raw]==="record-"+raw&&Object.keys(body.accountVersions).length===1,"typed credential gained an account version or displaced the same-ID account");
ok(writes()[0],{queryId:"q-mixed",accepted:selected,merged:[],skipped:[]});`)
	frontendPollingRun(t, vm, `unmount();assert(!timers.size,"usage timers survived close");`)
}

func TestFrontendObservationAccountVersionMismatchedRowCannotReplaceTheDisplayedAccount(t *testing.T) {
	for _, module := range []string{"accountInsights", "accountQuality"} {
		t.Run(module, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/"+module+".js")
			frontendPollingRun(t, vm, qualityHookSetup+accountVersionFixture+`
const probe=!!Insights.useAccountQuality;
const selected=["first","second"];
const input={...(probe?qualityOptions:options),subjects:[first,second],ids:selected,selectedIds:selected};
const view=()=>probe?renderQuality(input):renderHook(input);
const snapshot=id=>probe?{...qualitySnapshot(id),...proof(id)}:row(id);
view();`)
			frontendPollingRun(t, vm, `
ok(requests[0],probe?qualityConfig:config);
ok(requests[1],{snapshots:{first:{...snapshot("first"),accountVersion:"replacement",authorizationRevision:"other"},second:snapshot("second")},status:qualityStatus});
if(!probe)ok(statuses()[0],{...availableRefreshStatus(2),selectionAccounts:{first:proof("first"),second:proof("second")}});`)
			frontendPollingRun(t, vm, `
var hook=view();assert(!hook.snapshots.first&&hook.snapshots.second,"mismatched account summary was shown, or an unrelated record was lost");
assert(probe?!hook.canSubmit(selected):hook.selectedRefreshControl.disabled,"one contradictory row did not fence the requested batch");
submit(hook,selected);assert(!writes().length,"a mixed operation borrowed another account's grant");
submit(hook,["second"]);assert(writes().length===1&&JSON.parse(writes()[0].options.body).authorizationRevisions.second==="grant-second","unrelated row could not proceed independently");
assert(JSON.parse(writes()[0].options.body).accountVersions?.second===second.accountVersion,"single row omitted its account version");
ok(writes()[0],{[probe?"checkId":"queryId"]:"job-2",accepted:["second"],merged:[],skipped:[]});`)
			frontendPollingRun(t, vm, `unmount();assert(!timers.size,"observation polling remained active");`)
		})
	}
}

func TestFrontendObservationAccountVersionRefreshKeepsSkipsAndOtherScopes(t *testing.T) {
	for _, module := range []string{"accountInsights", "accountQuality"} {
		t.Run(module, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/"+module+".js")
			frontendPollingRun(t, vm, qualityHookSetup+accountVersionFixture+`
const probe=!!Insights.useAccountQuality,selected=["first","second"];
const input={...(probe?qualityOptions:options),subjects:[first,second],ids:selected,selectedIds:selected};
const view=()=>probe?renderQuality(input):renderHook(input);
const firstRow=probe?{...qualitySnapshot("first"),...proof("first")}:row("first");
const cooling=probe?{...qualitySnapshot("second"),...proof("second"),canCheck:false,state:"coolingDown"}:{...row("second"),canQuery:false,refreshState:"coolingDown"};
function readback(){
 const snapshots={first:firstRow,second:cooling};
 if(probe)ok(requests.at(-1),{snapshots,status:qualityStatus});
 else {ok(summaries().at(-1),{snapshots});const status=availableRefreshStatus(2);
   status.selection.eligible=1;status.selection.coolingDown=1;ok(statuses().at(-1),{...status,selectionAccounts:{first:proof("first"),second:proof("second")}});}
}
view();`)
			frontendPollingRun(t, vm, `ok(requests[0],probe?qualityConfig:config);readback();`)
			frontendPollingRun(t, vm, `
submit(view(),selected);assert(writes().length===1,"a cooling target blocked an eligible sibling");
const body=JSON.parse(writes()[0].options.body);
assert(body.ids.length===2&&body.accountVersions?.first===first.accountVersion&&body.accountVersions?.second===second.accountVersion&&
 Object.keys(body.accountVersions).length===2&&body.authorizationRevisions?.second==="grant-second","cooling row lost a precondition");
ok(writes()[0],{[probe?"checkId":"queryId"]:"mixed-job",accepted:["first"],merged:[],skipped:[{id:"second",reason:"冷却"}]});`)
			frontendPollingRun(t, vm, `readback();`)
			frontendPollingRun(t, vm, `
var current=view();submit(current,["first"]);assert(writes().length===2&&JSON.parse(writes()[1].options.body).accountVersions?.first===first.accountVersion,"single account lost its version");
ok(writes()[1],{[probe?"checkId":"queryId"]:"single-job",accepted:["first"],merged:[],skipped:[]});`)
			frontendPollingRun(t, vm, `readback();`)
			frontendPollingRun(t, vm, `
const task={...firstRow,lastAttempt:{queryId:"job-original",checkId:"job-original",status:"running"}};
if(probe)view().cancel(["first"],{first:task});else view().cancel("first",task);
assert(writes().length===3&&!Object.hasOwn(JSON.parse(writes()[2].options.body),"accountVersions"),"cancel did not keep its own task scope");
ok(writes()[2],probe?{cancelled:["first"],unchanged:[]}:{cancelled:true});`)
			frontendPollingRun(t, vm, `readback();`)
			frontendPollingRun(t, vm, `
if(probe){view().submitAll();assert(writes().length===4&&JSON.stringify(JSON.parse(writes()[3].options.body))==='{"all":true}',"all inherited selected conditions");
 ok(writes()[3],{checkId:"global-job",accepted:["first"],merged:[],skipped:[]});}`)
			frontendPollingRun(t, vm, `unmount();assert(!timers.size,"account version fixture leaked timers");`)
		})
	}
}

func TestFrontendObservationAccountVersionMissingOrContradictorySelectionRecovers(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, accountVersionFixture+`
var failures=[undefined,null,{}, {first:null},{first:{authorizationRevision:"grant-first"}},
 {first:{accountVersion:first.accountVersion}}, {first:proof("first"," ")},
 {first:proof("first","other-grant")}, {first:{...proof("first"),accountVersion:"other-record"}}];
renderHook(options);`)
	frontendPollingRun(t, vm, `
ok(requests[0],config);ok(summaries()[0],{snapshots:{first:row("first")}});ok(statuses()[0],statusFor({first:proof("first")}));`)
	frontendPollingRun(t, vm, `var retained=renderHook(options);assert(!retained.selectedRefreshControl.disabled,"valid version blocked");retained.reloadStatus();`)
	for i := 0; i < 9; i++ {
		frontendPollingRun(t, vm, `ok(statuses().at(-1),statusFor(failures.shift()));`)
		frontendPollingRun(t, vm, `
var current=renderHook(options);
assert(current.selectedRefreshControl.disabled&&!current.refreshSummary.disabled,"invalid selection proof enabled the button or blocked the global view");
submit(retained);submit(current);assert(!writes().length,"a failed selection check still submitted");current.reloadStatus();`)
	}
	frontendPollingRun(t, vm, `ok(statuses().at(-1),statusFor({first:proof("first")}));`)
	frontendPollingRun(t, vm, `
var verified=renderHook(options);assert(!verified.selectedRefreshControl.disabled&&!writes().length,"recovery replayed the operation or remained blocked");
submit(verified);assert(writes().length===1&&JSON.parse(writes()[0].options.body).authorizationRevisions.first==="grant-first","recovery did not admit one explicit action");
ok(writes()[0],{queryId:"q-recovered",accepted:["first"],merged:[],skipped:[]});`)
	frontendPollingRun(t, vm, `unmount();assert(!timers.size,"usage timers survived close");`)
}

func TestFrontendObservationAccountVersionBindsModelDirectory(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountQuality.js")
	frontendPollingRun(t, vm, qualityHookSetup+accountVersionFixture+`
var credential={id:"credential:"+"a".repeat(64),type:"credential",authorizationMethod:"chatgpt",authorizationRevision:"2".repeat(64)};
var legacy={id:"legacy",authorizationMethod:"chatgpt"};
qualityOptions={...qualityOptions,active:false,context:"settings",ids:[],subjects:[first,legacy,credential]};
var modelReads=()=>requests.filter(r=>r.url.startsWith("/api/account-quality/models?"));
var settingsView=renderQuality(qualityOptions);
function readModel(hook,id){hook.modelsAPI(id).catch(()=>{});}
readModel(settingsView,"first");readModel(settingsView,legacy.id);readModel(settingsView,credential.id);`)
	frontendPollingRun(t, vm, `
assert(modelReads().length===2&&modelReads()[0].url==="/api/account-quality/models?id=first&accountVersion=record-first","settings model lookup omitted account version or admitted an unversioned account");
assert(modelReads()[1].url.endsWith("?id="+encodeURIComponent(credential.id)+"&authorizationRevision="+credential.authorizationRevision),"model lookup lost its typed grant");
for(const req of modelReads())ok(req,{models:[]});
ok(requests.find(r=>r.url.endsWith("/settings")),qualityConfig);
qualityOptions={...qualityOptions,active:true,context:"accounts",ids:["first"],subjects:[{...first,accountVersion:"different/record"}]};
renderQuality(qualityOptions);`)
	frontendPollingRun(t, vm, `
ok(requests.at(-1),{status:qualityStatus,snapshots:{first:{...qualitySnapshot("first"),...proof("first"),accountVersion:"different/record"}}});`)
	frontendPollingRun(t, vm, `
var view=renderQuality(qualityOptions);readModel(settingsView,"first");readModel(view,"first");
assert(modelReads().length===3,"stale model callback queried a replacement or blocked the new one");
var current=modelReads()[2];assert(current.url.includes("accountVersion=different%2Frecord")&&current.url.includes("authorizationRevision=grant-first"),"model directory did not bind both version checks");
ok(current,{models:[]});assert(!writes().length,"metadata reads submitted inference");unmount();assert(!timers.size,"model lookup leaked timers");`)
}

func TestFrontendObservationAccountVersionDetailStopsStaleActionsUntilReadback(t *testing.T) {
	vm := frontendInsightsVM(t, "components/account-insights.jsx")
	frontendPollingRun(t, vm, accountVersionFixture+`
var sent=[], cancelled=[],initial={...row("first"),persisted:true,canQuery:false,refreshState:"active",lastAttempt:{status:"running",queryId:"first-query"}};
var insights={settings:config,settingsLoaded:true,snapshots:{first:initial},revision:0,
 submit:async ids=>{sent.push(ids);return {accepted:ids,merged:[],skipped:[]};},cancel:async(id,snapshot)=>{cancelled.push(snapshot);return {cancelled:true};}};
function detail(){return renderComponent("AccountInsightsDialog",{subject:first,token:"fixture",initialSnapshot:initial,insights,onClose(){}});}
detail();`)
	frontendPollingRun(t, vm, `ok(requests[0],{...initial,accountVersion:"different",lastAttempt:{status:"never"}});`)
	frontendPollingRun(t, vm, `
var panel=detail();assert(content(panel).includes("身份不匹配")&&findButton(panel,"立即查询").props.disabled,"a mismatched detail admitted a fresh operation");
findButton(panel,"取消查询").props.onClick();assert(cancelled[0].lastAttempt.queryId==="first-query","lost the original cancellation");
fire(5000);`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),row("first"));`)
	frontendPollingRun(t, vm, `
var retained=findButton(detail(),"立即查询");assert(!retained.props.disabled,"matching detail could not recover");fire(5000);`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),{...row("first"),accountVersion:null});`)
	frontendPollingRun(t, vm, `
retained.props.onClick();var blocked=findButton(detail(),"立即查询");blocked.props.onClick();
assert(blocked.props.disabled&&!sent.length,"a failed detail check allowed a retained or disabled action");
fire(5000);`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),{...row("first"),canQuery:undefined});`)
	frontendPollingRun(t, vm, `
var missingPermission=findButton(detail(),"立即查询");missingPermission.props.onClick();
assert(missingPermission.props.disabled&&!sent.length,"missing query permission enabled the action");
fire(5000);`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),{...row("first"),refreshState:undefined});`)
	frontendPollingRun(t, vm, `
var missingProjection=findButton(detail(),"立即查询");missingProjection.props.onClick();
assert(missingProjection.props.disabled&&!sent.length,"missing refresh state enabled the action");
fire(5000);`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),row("first"));`)
	frontendPollingRun(t, vm, `
findButton(detail(),"立即查询").props.onClick();assert(sent.length===1&&sent[0].join()==="first","a fresh detail did not submit exactly once");
unmount();assert(!timers.size,"detail polling survived close");`)
}
