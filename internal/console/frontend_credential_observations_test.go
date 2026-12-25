package console

import (
	"path/filepath"
	"testing"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"
)

func frontendCredentialSubjectsIntoVM(t *testing.T, vm *sobek.Runtime) {
	t.Helper()
	entry, err := filepath.Abs("../../web/src/lib/accountSubject.js")
	if err != nil {
		t.Fatal(err)
	}
	built := api.Build(api.BuildOptions{EntryPoints: []string{entry}, Bundle: true, Write: false, Format: api.FormatIIFE, GlobalName: "ObservationSubject", Platform: api.PlatformNeutral})
	if len(built.Errors) != 0 || len(built.OutputFiles) != 1 {
		t.Fatalf("credential observation subject bundle: %v", built.Errors)
	}
	frontendPollingRun(t, vm, string(built.OutputFiles[0].Contents))
}

func frontendCredentialObservationVM(t *testing.T, entry string) *sobek.Runtime {
	t.Helper()
	vm := frontendInsightsVM(t, entry)
	frontendCredentialSubjectsIntoVM(t, vm)
	return vm
}

// Equal raw IDs and emails deliberately belong to different observation
// subjects. Credential IDs carry their type; account IDs remain unchanged.
const credentialObservationFixture = `
var observationAccount="a".repeat(64),observationCredential="credential:"+observationAccount,observationOther="credential:"+"b".repeat(64);
var observationIDs=[observationAccount,observationCredential,observationOther];
var observationItem={id:observationAccount,email:"shared@example.invalid",userId:"shared-user",workspace:"workspace-one",revision:7,generation:1,authorizationMethod:"chatgpt",authorizationRevision:"1".repeat(64),plan:"plus",expiresAt:"2026-12-24T00:00:00Z",canQuery:true,canCheck:true,canRefreshSubscription:true,canEditExpiration:true,actions:{download:true}};
var observationOtherItem={...observationItem,id:"b".repeat(64),workspace:"workspace-two",authorizationRevision:"2".repeat(64)};
var observationSubjects=[{id:observationAccount,accountVersion:"observed-"+observationAccount,email:observationItem.email,authorizationMethod:"chatgpt",authorizationRevision:"account-grant"},ObservationSubject.inventorySubject(observationItem),ObservationSubject.inventorySubject(observationOtherItem)];
function observationSubjectsFor(ids){return observationSubjects.filter(subject=>ids.includes(subject.id));}
function observationSnapshot(id,index=0){const subject=observationSubjects.find(value=>value.id===id);return {id,accountVersion:subject?.accountVersion,email:"shared@example.invalid",workspace:subject?.workspace||"workspace-one",authorizationMethod:"chatgpt",authorizationRevision:subject?.authorizationRevision,
 canQuery:true,refreshState:"eligible",persisted:true,stale:false,revision:1,lastAttempt:{status:"success"},usage:{source:"wham",observedAt:"2026-12-23T01:00:00Z",windows:[{windowSeconds:18000,usedPercent:index===0?31:index===1?0:null}]}};}
function observationSnapshots(ids=observationIDs){return Object.fromEntries(ids.map((id,index)=>[id,observationSnapshot(id,index)]));}
function observationQualityList(ids=observationIDs){return {...qualityList(ids),snapshots:Object.fromEntries(ids.map(id=>[id,{...qualitySnapshot(id),authorizationRevision:observationSubjects.find(subject=>subject.id===id)?.authorizationRevision}]))};}
function observationRefreshStatus(ids=observationIDs){const aggregate={total:ids.length,eligible:ids.length,queued:0,active:0,coolingDown:0,unavailable:0,retryAfterSeconds:0};return {enabled:true,automatic:true,running:true,queued:0,active:0,counts:{},revision:1,refreshAvailable:true,refresh:aggregate,selection:aggregate,selectionAccounts:ids.includes(observationAccount)?{[observationAccount]:{accountVersion:"observed-"+observationAccount,authorizationRevision:"account-grant"}}:undefined};}
function observationRequestedIDs(request){return decodeURIComponent(request.url.split("ids=")[1]||"").split(",").filter(Boolean);}
function sameObservationIDs(actual,expected=observationIDs){return actual.length===expected.length&&[...actual].sort().join() === [...expected].sort().join();}
function observationWrites(){return requests.filter(request=>request.options.method==="POST");}
`

func TestFrontendCredentialObservationsInsightsKeepTypedSubjectsAndSingleFlight(t *testing.T) {
	vm := frontendCredentialObservationVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, credentialObservationFixture+`
options={...options,ids:observationIDs,selectedIds:observationIDs,subjects:observationSubjects};var insight=renderHook(options);
`)
	frontendPollingRun(t, vm, `
var summaryRead=requests.find(request=>request.url.startsWith("/api/account-insights?ids=")),statusRead=requests.find(request=>request.url.startsWith("/api/account-insights/status"));
assert(requests.length===3&&sameObservationIDs(observationRequestedIDs(summaryRead))&&sameObservationIDs(observationRequestedIDs(statusRead)),"initial insight reads merged typed credentials with a same-ID account or omitted another workspace");
assert(observationWrites().length===0,"mounting typed observation subjects invoked an upstream query");
ok(requests.find(request=>request.url.endsWith("/settings")),config);ok(summaryRead,{snapshots:observationSnapshots()});ok(statusRead,observationRefreshStatus());
`)
	frontendPollingRun(t, vm, `
insight=renderHook(options);
assert(!insight.selectedRefreshControl.disabled&&Object.keys(insight.snapshots).length===3,"verified credential subjects lost independent query admission");
assert(insight.snapshots[observationAccount].usage.windows[0].usedPercent===31&&insight.snapshots[observationCredential].usage.windows[0].usedPercent===0&&insight.snapshots[observationOther].usage.windows[0].usedPercent===null,"same-ID or same-email observations overwrote another subject's usage");
assert(insight.snapshots[observationCredential].workspace!==insight.snapshots[observationOther].workspace,"separate workspaces were collapsed by email");
var insightResults=[];insight.submit([...observationIDs,observationCredential]).then(value=>insightResults.push(value));insight.submit(observationIDs).then(value=>insightResults.push(value));
assert(observationWrites().length===1&&observationWrites()[0].url==="/api/account-insights/refresh"&&sameObservationIDs(JSON.parse(observationWrites()[0].options.body).ids),"mixed insight refresh duplicated a write or changed typed subject identity");
var sentInsight=JSON.parse(observationWrites()[0].options.body);assert(Object.keys(sentInsight.accountVersions).join()===observationAccount&&sentInsight.accountVersions[observationAccount]==="observed-"+observationAccount,"mixed selection lost its account version or assigned one to a credential");assert(sentInsight.authorizationRevisions[observationAccount]==="account-grant"&&sentInsight.authorizationRevisions[observationCredential]===observationItem.authorizationRevision&&sentInsight.authorizationRevisions[observationOther]===observationOtherItem.authorizationRevision,"credential insight admission omitted its current authorization compare-and-set evidence");
ok(observationWrites()[0],{queryId:"typed-insight",accepted:observationIDs,merged:[],skipped:[]});
`)
	frontendPollingRun(t, vm, `
assert(insightResults.length===2&&insightResults.some(value=>value===null)&&insightResults.some(value=>value?.queryId==="typed-insight"),"single-flight insight admission lost or duplicated its receipt");
assert(observationWrites().length===1&&!requests.some(request=>request.url.startsWith("/api/jobs/")),"typed insight receipt triggered an account workflow or replayed work");unmount();assert(timers.size===0,"typed insight subjects leaked timers");
`)
}

func TestFrontendCredentialObservationsQualityKeepsTypedSubjectsAndSingleFlight(t *testing.T) {
	vm := frontendCredentialObservationVM(t, "hooks/accountQuality.js")
	frontendPollingRun(t, vm, qualityHookSetup+credentialObservationFixture+`
qualityOptions={...qualityOptions,ids:observationIDs,selectedIds:observationIDs,subjects:observationSubjects};var quality=renderQuality(qualityOptions);
`)
	frontendPollingRun(t, vm, `
assert(requests.length===2&&sameObservationIDs(observationRequestedIDs(requests[1]))&&observationWrites().length===0,"quality cache read collapsed typed identities or started a probe");
ok(requests[0],qualityConfig);ok(requests[1],observationQualityList(observationIDs));
`)
	frontendPollingRun(t, vm, `
quality=renderQuality(qualityOptions);assert(quality.canSubmit(observationIDs)&&Object.keys(quality.snapshots).length===3,"credential quality subjects were omitted from eligibility or replaced by same-ID account evidence");
var qualityResults=[];quality.submit([...observationIDs,observationCredential]).then(value=>qualityResults.push(value));quality.submit(observationIDs).then(value=>qualityResults.push(value));
assert(observationWrites().length===1&&observationWrites()[0].url==="/api/account-quality/refresh"&&sameObservationIDs(JSON.parse(observationWrites()[0].options.body).ids),"mixed probe refresh duplicated work or stripped credential subject prefixes");
var sentProbe=JSON.parse(observationWrites()[0].options.body);assert(Object.keys(sentProbe.accountVersions).join()===observationAccount&&sentProbe.accountVersions[observationAccount]==="observed-"+observationAccount,"mixed selection lost its account version or assigned one to a credential");assert(sentProbe.authorizationRevisions[observationAccount]==="account-grant"&&sentProbe.authorizationRevisions[observationCredential]===observationItem.authorizationRevision&&sentProbe.authorizationRevisions[observationOther]===observationOtherItem.authorizationRevision,"credential probe admission omitted its current authorization compare-and-set evidence");
ok(observationWrites()[0],{checkId:"typed-probe",accepted:observationIDs,merged:[],skipped:[]});
`)
	frontendPollingRun(t, vm, `
assert(qualityResults.length===2&&qualityResults.some(value=>value===null)&&qualityResults.some(value=>value?.checkId==="typed-probe"),"single-flight typed probe lost or duplicated its receipt");
assert(observationWrites().length===1&&!requests.some(request=>request.url.startsWith("/api/jobs/")),"typed probe admission entered an authentication workflow or retried itself");unmount();assert(timers.size===0,"typed probe subjects leaked timers");
`)
}

func TestFrontendCredentialObservationsInsightReadFailureRetainsEvidenceAndBlocksMutation(t *testing.T) {
	vm := frontendCredentialObservationVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, credentialObservationFixture+`options={...options,ids:observationIDs,selectedIds:observationIDs,subjects:observationSubjects};var insight=renderHook(options);`)
	frontendPollingRun(t, vm, `ok(requests[0],config);ok(requests[1],{snapshots:observationSnapshots()});ok(requests[2],observationRefreshStatus());`)
	frontendPollingRun(t, vm, `insight=renderHook(options);var retainedInsight=insight;insight.reloadStatus();`)
	frontendPollingRun(t, vm, `requests.filter(request=>request.url.startsWith("/api/account-insights/status")).at(-1).resolve({ok:false,status:503,json:async()=>({error:"synthetic credential status unavailable"})});`)
	frontendPollingRun(t, vm, `
insight=renderHook(options);assert(insight.statusError&&insight.selectedRefreshControl.disabled&&insight.snapshots[observationCredential].usage.windows[0].usedPercent===0,"failed credential status read erased readable usage or retained write admission");
var blockedInsight=[];retainedInsight.submit(observationIDs).catch(error=>blockedInsight.push(error));
`)
	frontendPollingRun(t, vm, `assert(blockedInsight.length===1&&observationWrites().length===0,"retained credential insight handler bypassed a failed status read");unmount();assert(timers.size===0,"failed credential insight read leaked timers");`)
}

func TestFrontendCredentialObservationsQualityReadFailureRetainsEvidenceAndBlocksMutation(t *testing.T) {
	vm := frontendCredentialObservationVM(t, "hooks/accountQuality.js")
	frontendPollingRun(t, vm, qualityHookSetup+credentialObservationFixture+`qualityOptions={...qualityOptions,ids:observationIDs,selectedIds:observationIDs,subjects:observationSubjects};var quality=renderQuality(qualityOptions);`)
	frontendPollingRun(t, vm, `ok(requests[0],qualityConfig);ok(requests[1],observationQualityList(observationIDs));`)
	frontendPollingRun(t, vm, `quality=renderQuality(qualityOptions);var retainedQuality=quality;quality.reload();`)
	frontendPollingRun(t, vm, `requests.filter(request=>request.url.startsWith("/api/account-quality?ids=")).at(-1).resolve({ok:false,status:503,json:async()=>({error:"synthetic credential probe status unavailable"})});`)
	frontendPollingRun(t, vm, `
quality=renderQuality(qualityOptions);assert(quality.error&&!quality.canSubmit(observationIDs)&&quality.snapshots[observationCredential].id===observationCredential&&quality.snapshots[observationOther].id===observationOther,"failed credential probe read erased readable history or retained write admission");
retainedQuality.submit(observationIDs);assert(observationWrites().length===0,"retained credential probe handler bypassed a failed current read");unmount();assert(timers.size===0,"failed credential probe read leaked timers");
`)
}

func TestFrontendCredentialObservationsUsageKeepsZeroDistinctFromUnknown(t *testing.T) {
	vm := frontendBrowserVM(t, "accountInsights")
	frontendCredentialSubjectsIntoVM(t, vm)
	frontendPollingRun(t, vm, credentialObservationFixture+`
var zero=observationSnapshot(observationCredential,1),unknown=observationSnapshot(observationOther,2);
assert(Browser.describeInsightSummary(zero).label.includes("已用 0%"),"usable credential's real zero usage was hidden as unknown");
assert(Browser.describeInsightSummary(unknown).label==="额度数值未知","missing credential usage was fabricated as zero");
assert(zero.id!==unknown.id&&zero.email===unknown.email&&zero.workspace!==unknown.workspace,"credential fixture did not preserve same-email workspace separation");
`)
}

func TestFrontendCredentialObservationsInsightOldReadCannotCrossRenderScope(t *testing.T) {
	for _, change := range []string{"selection", "authorization"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendCredentialObservationVM(t, "hooks/accountInsights.js")
			if err := vm.Set("insightSubjectChange", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, credentialObservationFixture+`
options={...options,ids:[observationCredential],selectedIds:[observationCredential],subjects:observationSubjectsFor([observationCredential])};var insight=renderHook(options);
function renderObservationInsight(commit=true){hookCursor=0;const value=Insights.useAccountInsights(options);if(commit)for(const effect of effectQueue.splice(0))effect();return value;}
`)
			frontendPollingRun(t, vm, `ok(requests[0],config);ok(requests[1],{snapshots:observationSnapshots([observationCredential])});ok(requests[2],observationRefreshStatus([observationCredential]));`)
			frontendPollingRun(t, vm, `insight=renderHook(options);var oldInsight=insight,oldInsightSnapshot=insight.snapshots[observationCredential];fire(5000);`)
			frontendPollingRun(t, vm, `
var oldSummary=requests.filter(request=>request.url.startsWith("/api/account-insights?ids=")).at(-1),newSubject=insightSubjectChange==="selection"?observationOther:observationCredential;
if(insightSubjectChange==="authorization")observationSubjects=observationSubjects.map(subject=>subject.id===observationCredential?{...subject,generation:2,authorizationRevision:"3".repeat(64)}:subject);
options={...options,ids:[newSubject],selectedIds:[newSubject],subjects:observationSubjectsFor([newSubject])};insight=renderObservationInsight(false);
assert(insight.selectedRefreshControl.disabled&&!insight.snapshots[observationCredential],"changed credential scope borrowed previous authorization eligibility or cached observations before cleanup");
var oldInsightResults=[];oldInsight.submit([observationCredential]).then(value=>oldInsightResults.push({value}),error=>oldInsightResults.push({error}));
ok(oldSummary,{snapshots:{[observationCredential]:{...oldInsightSnapshot,revision:99,usage:{windows:[{usedPercent:99}]}}}});
`)
			frontendPollingRun(t, vm, `
insight=renderObservationInsight(false);
assert(observationWrites().length===0&&oldInsightResults.length===1&&(oldInsightResults[0].value===null||oldInsightResults[0].error),"old credential scope retained query admission before effect cleanup");
assert(insight.snapshots[observationCredential]?.revision!==99,"old credential read filled a different rendered scope before effect cleanup");
for(const effect of effectQueue.splice(0))effect();
`)
			frontendPollingRun(t, vm, `
var currentSummary=requests.filter(request=>request.url.startsWith("/api/account-insights?ids=")).at(-1),currentStatus=requests.filter(request=>request.url.startsWith("/api/account-insights/status")).at(-1);
assert(currentSummary!==oldSummary&&sameObservationIDs(observationRequestedIDs(currentSummary),[newSubject]),"new credential scope did not own its own read");
ok(currentSummary,{snapshots:{[newSubject]:{...observationSnapshot(newSubject),revision:2}}});ok(currentStatus,observationRefreshStatus([newSubject]));
`)
			frontendPollingRun(t, vm, `
insight=renderObservationInsight();assert(Object.keys(insight.snapshots).length===1&&insight.snapshots[newSubject]?.revision===2&&insight.snapshots[newSubject].authorizationRevision===observationSubjects.find(subject=>subject.id===newSubject).authorizationRevision&&!insight.selectedRefreshControl.disabled,"new credential read failed to replace the prior scope with its own authorization evidence");
oldInsight.submit([observationCredential]).catch(()=>{});assert(observationWrites().length===0,"old credential query callback revived after new authorization readback");unmount();assert(timers.size===0,"credential scope transition leaked timers");
`)
		})
	}
}

func TestFrontendCredentialObservationsQualityOldCallbacksCannotCrossScope(t *testing.T) {
	for _, change := range []string{"selection", "authorization"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendCredentialObservationVM(t, "hooks/accountQuality.js")
			if err := vm.Set("qualitySubjectChange", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, qualityHookSetup+credentialObservationFixture+`
qualityOptions={...qualityOptions,ids:[observationCredential],selectedIds:[observationCredential],subjects:observationSubjectsFor([observationCredential]),context:"credential-observations"};var quality=renderQuality(qualityOptions);
function renderObservationQuality(commit=true){hookCursor=0;const value=Insights.useAccountQuality(qualityOptions);if(commit)for(const effect of effectQueue.splice(0))effect();return value;}
`)
			frontendPollingRun(t, vm, `ok(requests[0],qualityConfig);ok(requests[1],observationQualityList([observationCredential]));`)
			frontendPollingRun(t, vm, `quality=renderQuality(qualityOptions);var oldQuality=quality;quality.reload();`)
			frontendPollingRun(t, vm, `
var oldRead=requests.filter(request=>request.url.startsWith("/api/account-quality?ids=")).at(-1);
var oldSnapshot=observationQualityList([observationCredential]).snapshots[observationCredential];
if(qualitySubjectChange==="selection")qualityOptions={...qualityOptions,ids:[observationOther],selectedIds:[observationOther],subjects:observationSubjectsFor([observationOther])};
else{
 observationSubjects=observationSubjects.map(subject=>subject.id===observationCredential?{...subject,generation:2,authorizationRevision:"3".repeat(64)}:subject);
 qualityOptions={...qualityOptions,subjects:observationSubjectsFor([observationCredential])};
}

quality=renderObservationQuality(false);oldQuality.submit([observationCredential]);oldQuality.cancel([observationCredential]);
ok(oldRead,{...observationQualityList([observationCredential]),snapshots:{[observationCredential]:{...oldSnapshot,revision:99}}});
`)
			frontendPollingRun(t, vm, `
quality=renderObservationQuality(false);assert(observationWrites().length===0&&!oldQuality.canSubmit([observationCredential])&&quality.snapshots[observationCredential]?.revision!==99,"old credential probe scope submitted or adopted a late response before effect cleanup");
for(const effect of effectQueue.splice(0))effect();
`)
			frontendPollingRun(t, vm, `
var newSubject=qualitySubjectChange==="selection"?observationOther:observationCredential,newRead=requests.filter(request=>request.url.startsWith("/api/account-quality?ids=")).at(-1);
assert(newRead!==oldRead&&sameObservationIDs(observationRequestedIDs(newRead),[newSubject]),"new credential probe scope did not get a separate read");
ok(newRead,{...observationQualityList([newSubject]),snapshots:{[newSubject]:{...observationQualityList([newSubject]).snapshots[newSubject],revision:2}}});
`)
			frontendPollingRun(t, vm, `
quality=renderObservationQuality();assert(quality.snapshots[newSubject].revision===2&&quality.canSubmit([newSubject])&&!oldQuality.canSubmit([observationCredential]),"old authorization evidence regained current probe admission");
oldQuality.submit([observationCredential]);oldQuality.cancel([observationCredential]);assert(observationWrites().length===0,"retained probe callback came back to life after new-scope readback");unmount();assert(timers.size===0,"credential probe scope transition leaked timers");
`)
		})
	}
}

func TestFrontendCredentialObservationsMetadataAndCapabilityChangesKeepHistory(t *testing.T) {
	for _, kind := range []string{"insights", "quality"} {
		t.Run(kind, func(t *testing.T) {
			entry := "hooks/accountInsights.js"
			if kind == "quality" {
				entry = "hooks/accountQuality.js"
			}
			vm := frontendCredentialObservationVM(t, entry)
			if err := vm.Set("observationHookKind", kind); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, qualityHookSetup+credentialObservationFixture+`
var subjectOptions={token:"history-token",enabled:true,active:true,ids:[observationCredential],selectedIds:[observationCredential],subjects:observationSubjectsFor([observationCredential])};
subjectOptions.isCurrent=ids=>(ids||subjectOptions.subjects.map(subject=>subject.id)).every(id=>subjectOptions.subjects.some(subject=>subject.id===id&&subject[observationHookKind==="insights"?"canQuery":"canCheck"]===true));
function renderHistoryObservation(){hookCursor=0;const value=observationHookKind==="insights"?Insights.useAccountInsights(subjectOptions):Insights.useAccountQuality(subjectOptions);for(const effect of effectQueue.splice(0))effect();return value;}
var observation=renderHistoryObservation(),observationPrefix="/api/account-"+observationHookKind;
`)
			frontendPollingRun(t, vm, `
ok(requests.find(request=>request.url===observationPrefix+"/settings"),observationHookKind==="insights"?config:qualityConfig);
var historySnapshot=observationHookKind==="insights"?observationSnapshot(observationCredential,1):{...observationQualityList([observationCredential]).snapshots[observationCredential],lastAttempt:{status:"success",checkId:"history-probe"},lastResult:{model:"history-model",score:1,total:1,verdict:"normal",checkedAt:"2026-12-23T01:00:00Z"}};
ok(requests.find(request=>request.url.startsWith(observationPrefix+"?ids=")),{snapshots:{[observationCredential]:historySnapshot},...(observationHookKind==="quality"?{status:qualityStatus}:{})});
if(observationHookKind==="insights")ok(requests.find(request=>request.url.startsWith(observationPrefix+"/status")),observationRefreshStatus([observationCredential]));
`)
			frontendPollingRun(t, vm, `
observation=renderHistoryObservation();var beforeHistory=observation.snapshots[observationCredential],readCount=requests.length,retainedSubmit=observation.submit;
assert(beforeHistory&&subjectOptions.isCurrent([observationCredential]),"history fixture did not begin with current usable authorization");
subjectOptions={...subjectOptions,subjects:subjectOptions.subjects.map(subject=>({...subject,revision:subject.revision+1}))};
observation=renderHistoryObservation();
assert(observation.snapshots[observationCredential]===beforeHistory&&requests.length===readCount,"metadata-only revision discarded authorization history or added an observation read");
subjectOptions={...subjectOptions,subjects:subjectOptions.subjects.map(subject=>({...subject,revision:subject.revision+1,canQuery:false,canCheck:false,canRefreshSubscription:false}))};
observation=renderHistoryObservation();
assert(observation.snapshots[observationCredential]===beforeHistory&&!subjectOptions.isCurrent([observationCredential]),"unqueryable credential cleared historical observations or retained its capability");
if(observationHookKind==="insights")assert(beforeHistory.usage.windows[0].usedPercent===0,"expired credential replaced measured zero with unknown or another value");
else assert(beforeHistory.lastResult.score===1&&!observation.canSubmit([observationCredential]),"unavailable credential lost its recorded probe or admitted a new one");
var blockedHistoryResults=[];retainedSubmit([observationCredential]).then(value=>blockedHistoryResults.push(value));
`)
			frontendPollingRun(t, vm, `assert(blockedHistoryResults.length===1&&blockedHistoryResults[0]===null&&observationWrites().length===0&&requests.length===readCount,"metadata/capability change replayed work or retained a stale mutation handler");unmount();assert(timers.size===0,"read-only credential history leaked timers");`)
		})
	}
}

func TestFrontendCredentialObservationsProjectionSeparatesTokenAndSubscriptionExpiry(t *testing.T) {
	vm := frontendBrowserVM(t, "accountInsights")
	frontendCredentialSubjectsIntoVM(t, vm)
	frontendPollingRun(t, vm, credentialObservationFixture+`
var subject=ObservationSubject.inventorySubject({...observationItem,canForceRelogin:true,canResetTotp:true,canAddPassword:true,subscriptionExpiresAt:"2027-04-01T00:00:00Z",manualExpiresAt:"2027-05-01T00:00:00Z"});
assert(subject.type==="credential"&&subject.id===observationCredential&&subject.recordId===observationItem.id,"inventory observation subject lost typed identity");
assert(subject.canQuery&&subject.canCheck&&subject.canRefreshSubscription&&subject.canEditExpiration&&!subject.canForceRelogin&&!subject.canResetTotp&&!subject.canAddPassword&&!Object.hasOwn(subject,"status"),"observation capabilities were lost or credential projection invented login workflow state");
assert(!Object.hasOwn(subject,"expiresAt")&&subject.subscriptionExpiresAt!==observationItem.expiresAt&&subject.manualExpiresAt!==observationItem.expiresAt,"access-token expiry became the account or subscription expiry");
var noSubscription=ObservationSubject.inventorySubject({...observationItem,subscriptionExpiresAt:undefined,manualExpiresAt:undefined});
assert(!noSubscription.subscriptionExpiresAt&&!noSubscription.manualExpiresAt&&!noSubscription.expiresAt,"unqueried subscription fabricated an expiry from the credential token");
var observed={...observationSnapshot(observationCredential),subscription:{identityVerified:true,reported:true,expiresAt:"2027-06-01T00:00:00Z"}};
var effective=Browser.getInsightExpirationJob(subject,observed);
assert(effective.subscriptionExpiresAt===observed.subscription.expiresAt&&effective.manualExpiresAt===subject.manualExpiresAt,"credential subscription query lost its separately stored manual expiry");
var differentGrant={...observed,authorizationRevision:"5".repeat(64)};assert(!Browser.insightSnapshotForJob(subject,differentGrant)&&Browser.getInsightExpirationJob(subject,differentGrant)===subject,"another credential grant supplied the current subscription expiry");
assert(ObservationSubject.subjectAuthorizationKey(subject)===ObservationSubject.subjectAuthorizationKey({...subject,revision:subject.revision+1}),"metadata revision changed authorization identity");
assert(ObservationSubject.subjectAuthorizationKey(subject)!==ObservationSubject.subjectAuthorizationKey({...subject,authorizationRevision:"6".repeat(64)}),"changed authorization kept the previous observation identity");
`)
}

const credentialSubscriptionFixture = credentialObservationFixture + `
var credentialSubscriptionUpdates=[],credentialSubscriptionVerifications=0;
var credentialSubscriptionOptions={token:"credential-subscription-token",enabled:true,subjects:observationSubjects,onUpdated:(item,submitted)=>credentialSubscriptionUpdates.push({item,submitted}),onVerify:()=>credentialSubscriptionVerifications++};
function renderCredentialSubscription(commit=true){hookCursor=0;const value=Insights.useAccountSubscription(credentialSubscriptionOptions);if(commit)for(const effect of effectQueue.splice(0))effect();return value;}
function credentialSubscriptionReply(item=observationItem,plan="team"){
 const observedAt="2026-12-23T02:00:00Z",source="chatgpt_subscriptions",expiresAt="2027-06-01T00:00:00Z";
 return {item:{...item,revision:item.revision+1,plan,subscriptionPlanCheckedAt:observedAt,subscriptionPlanSource:source,subscriptionPlanStale:false,subscriptionExpiresAt:expiresAt},
 subscription:{planType:plan,source,observedAt,expiresAt,identityVerified:true,reported:true,scope:"account",accountId:item.workspace},warnings:[]};
}
`

func TestFrontendCredentialObservationsSubscriptionUsesInventoryCASAndSingleFlight(t *testing.T) {
	vm := frontendCredentialObservationVM(t, "hooks/accountSubscription.js")
	frontendPollingRun(t, vm, credentialSubscriptionFixture+`
var subscription=renderCredentialSubscription(),requested=observationSubjects.find(subject=>subject.id===observationCredential),subscriptionResults=[];
subscription.refresh(requested).then(value=>subscriptionResults.push(value));subscription.refresh(requested).then(value=>subscriptionResults.push(value));
assert(requests.length===1&&requests[0].url==="/api/inventory/items/"+observationItem.id+"/refresh-subscription"&&requests[0].options.method==="POST","credential subscription used an account route or duplicated the query");
var sent=JSON.parse(requests[0].options.body);assert(sent.revision===observationItem.revision&&sent.generation===observationItem.generation&&Object.keys(sent).sort().join()==="generation,revision","credential subscription omitted its stored version or sent account workflow options");
assert(renderCredentialSubscription().states[observationCredential].busy&&!renderCredentialSubscription().states[observationAccount],"same-ID account acquired credential subscription activity");
ok(requests[0],credentialSubscriptionReply());
`)
	frontendPollingRun(t, vm, `
subscription=renderCredentialSubscription();
assert(credentialSubscriptionUpdates.length===1&&credentialSubscriptionUpdates[0].item.id===observationItem.id&&credentialSubscriptionUpdates[0].submitted.id===observationCredential&&credentialSubscriptionUpdates[0].item.plan==="team","credential subscription receipt updated an account or another workspace");
assert(subscriptionResults.length===2&&subscriptionResults.some(value=>value===null)&&subscriptionResults.some(value=>value?.subject?.id===observationCredential),"credential subscription single-flight lost or duplicated its validated receipt");
assert(!subscription.states[observationCredential].busy&&subscription.states[observationCredential].subscription.expiresAt==="2027-06-01T00:00:00Z"&&observationItem.plan==="plus"&&requests.length===1,"subscription completion changed caller data, used token expiry, or replayed itself");unmount();assert(timers.size===0,"credential subscription query leaked timers");
`)
}

func TestFrontendCredentialObservationsSubscriptionRejectsChangedIdentityAndGeneration(t *testing.T) {
	for _, change := range []string{"generation", "workspace", "metadata", "subscription_workspace", "missing_authorization", "response_authorization", "latest_authorization", "nanoseconds", "unknown"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendCredentialObservationVM(t, "hooks/accountSubscription.js")
			if err := vm.Set("subscriptionSubjectChange", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, credentialSubscriptionFixture+`
var subscription=renderCredentialSubscription(),oldRequested=observationSubjects.find(subject=>subject.id===observationCredential),oldRefresh=subscription.refresh;
subscription.refresh(oldRequested);var lateReply=credentialSubscriptionReply();
if(subscriptionSubjectChange==="generation")credentialSubscriptionOptions={...credentialSubscriptionOptions,subjects:observationSubjects.map(subject=>subject.id===observationCredential?{...subject,generation:2,revision:10,authorizationRevision:"6".repeat(64)}:subject)};
else if(subscriptionSubjectChange==="workspace")lateReply.item={...lateReply.item,workspace:observationOtherItem.workspace};
else if(subscriptionSubjectChange==="subscription_workspace")lateReply.subscription={...lateReply.subscription,accountId:observationOtherItem.workspace};
else if(subscriptionSubjectChange==="missing_authorization")delete lateReply.item.authorizationRevision;
else if(subscriptionSubjectChange==="nanoseconds"){lateReply.item.subscriptionPlanCheckedAt="2026-11-06T01:02:03.000000001Z";lateReply.subscription.observedAt="2026-11-06T01:02:03.000000002Z";}
else if(subscriptionSubjectChange==="unknown")lateReply.outcome="unknown";
else if(subscriptionSubjectChange==="response_authorization")lateReply.item={...lateReply.item,authorizationRevision:"7".repeat(64)};
else if(subscriptionSubjectChange==="latest_authorization")credentialSubscriptionOptions={...credentialSubscriptionOptions,subjects:observationSubjects.map(subject=>subject.id===observationCredential?{...subject,authorizationRevision:"7".repeat(64)}:subject)};
else credentialSubscriptionOptions={...credentialSubscriptionOptions,subjects:observationSubjects.map(subject=>subject.id===observationCredential?{...subject,revision:10}:subject)};
subscription=renderCredentialSubscription(false);ok(requests[0],lateReply);
`)
			frontendPollingRun(t, vm, `
subscription=renderCredentialSubscription();assert(credentialSubscriptionUpdates.length===0&&credentialSubscriptionVerifications===1&&!subscription.states[observationCredential].busy,"late subscription response replaced another workspace, grant generation, or newer metadata");
if(["generation","metadata","latest_authorization"].includes(subscriptionSubjectChange)){oldRefresh(oldRequested);assert(requests.length===1,"old credential subscription callback submitted against a changed stored version");}
assert(observationItem.plan==="plus"&&requests.length===1,"rejected credential subscription response overwrote the previous plan or automatically retried");unmount();assert(timers.size===0,"rejected credential subscription response leaked timers");
`)
		})
	}
}

// Keep the actual inventory read hook, ItemDialog save callback and expiration
// editor together. Separate component slot arrays model their React ownership;
// only the network, timer and DOM rendering boundaries are synthetic.
func frontendCredentialItemEditorVM(t *testing.T) *sobek.Runtime {
	t.Helper()
	vm := frontendCredentialObservationVM(t, "hooks/serverState.js")
	entry, err := filepath.Abs("../../web/src/components/inventory/item.jsx")
	if err != nil {
		t.Fatal(err)
	}
	frontendPollingRun(t, vm, `
var itemSlots=[],editorSlots=[],layoutQueue=[],itemTree,editorTree,editorElement,editorKey;
React.useState=initial=>{const slots=hookSlots,id=hookCursor++;if(!slots[id])slots[id]={value:typeof initial==="function"?initial():initial};return [slots[id].value,value=>{slots[id].value=typeof value==="function"?value(slots[id].value):value;}];};
function itemEffect(queue,run,deps){const slots=hookSlots,id=hookCursor++,previous=slots[id];if(!previous||deps.some((value,index)=>!Object.is(value,previous.deps[index]))){slots[id]={deps,cleanup:previous?.cleanup};queue.push(()=>{slots[id].cleanup?.();slots[id].cleanup=run();});}}
React.useEffect=(run,deps)=>itemEffect(effectQueue,run,deps);React.useLayoutEffect=(run,deps)=>itemEffect(layoutQueue,run,deps);
Intl.DateTimeFormat=function(){return {resolvedOptions:()=>({timeZone:"UTC"}),format:value=>new Date(value).toISOString()};};
var setTimeout=window.setTimeout,clearTimeout=window.clearTimeout,setInterval=window.setTimeout,clearInterval=window.clearTimeout;
function cleanupItemSlots(slots){for(const slot of slots)slot?.cleanup?.();}
function drawCredentialItem(){
 for(let pass=0;pass<4;pass++){
  hookSlots=itemSlots;hookCursor=0;itemTree=CredentialItem.ItemDialog(credentialItemProps);
  for(const effect of layoutQueue.splice(0))effect();
  for(const effect of effectQueue.splice(0))effect();
  const next=findMatching(itemTree,node=>typeof node.type==="function"&&node.type.name==="AccountExpirationEditor");
  if(next){
   if(editorElement&&editorKey!==next.props.key){cleanupItemSlots(editorSlots);editorSlots=[];}
   editorElement=next;editorKey=next.props.key;hookSlots=editorSlots;hookCursor=0;editorTree=next.type(next.props);
   for(const effect of layoutQueue.splice(0))effect();
   for(const effect of effectQueue.splice(0))effect();
  }
 }
 return itemTree;
}
function credentialItemInput(){return findMatching(editorTree,node=>node.props?.id==="account-manual-expiration");}
function changeCredentialExpiration(value){drawCredentialItem();credentialItemInput().props.onChange({target:{value}});drawCredentialItem();return editorTree;}
function submitCredentialExpiration(tree=editorTree){tree.props.onSubmit({preventDefault(){}});}
function credentialItemReads(){return requests.filter(request=>request.url==="/api/inventory/items/"+observationItem.id&&(!request.options.method||request.options.method==="GET"));}
function replyCredentialItem(request,item){request.resolve({ok:true,status:200,text:async()=>JSON.stringify(item),json:async()=>item});}
function unmountCredentialItem(){cleanupItemSlots(editorSlots);cleanupItemSlots(itemSlots);}
`)
	built := api.Build(api.BuildOptions{EntryPoints: []string{entry}, Bundle: true, Write: false, Format: api.FormatIIFE, GlobalName: "CredentialItem", Platform: api.PlatformNeutral,
		Plugins: []api.Plugin{{Name: "credential-item-editor-dom-boundaries", Setup: func(build api.PluginBuild) {
			build.OnResolve(api.OnResolveOptions{Filter: `(^react$|^lucide-react$|/ui.jsx$|\.css$)`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				return api.OnResolveResult{Path: args.Path, External: true}, nil
			})
		}}},
	})
	if len(built.Errors) != 0 || len(built.OutputFiles) != 1 {
		t.Fatalf("credential item/editor bundle: %v", built.Errors)
	}
	frontendPollingRun(t, vm, string(built.OutputFiles[0].Contents))
	frontendPollingRun(t, vm, credentialObservationFixture+`
var originalItemExpiry=new Date(2027,1,3,10,20).toISOString(),desiredItemExpiry="2027-04-08T12:34",desiredItemExpiryISO=new Date(2027,3,8,12,34).toISOString();
var credentialDetailItem={...observationItem,state:"available",compatible:["sub2api","cpa"],history:[],importedAt:"2026-12-23T00:00:00Z",manualExpiresAt:originalItemExpiry,subscriptionExpiresAt:"2027-08-01T00:00:00Z"};
var credentialItemRecovered=0,credentialItemActivities=[],credentialItemClosed=0;
var credentialItemProps={token:"credential-item-token",id:observationItem.id,onClose:()=>credentialItemClosed++,onActivity:value=>credentialItemActivities.push(value),onRecovered:()=>credentialItemRecovered++,onVerification(){}};
drawCredentialItem();
`)
	frontendPollingRun(t, vm, `assert(credentialItemReads().length===1&&observationWrites().length===0,"opening credential details did not issue one local read");replyCredentialItem(credentialItemReads()[0],credentialDetailItem);`)
	frontendPollingRun(t, vm, `drawCredentialItem();assert(editorElement&&credentialItemInput()&&!credentialItemInput().props.disabled,"verified editable credential did not mount the actual expiration editor");`)
	return vm
}

func TestFrontendCredentialObservationsExpirationDirtyPollingKeepsDraftAndRejectsOldSave(t *testing.T) {
	for _, change := range []string{"revision", "generation"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendCredentialItemEditorVM(t)
			if err := vm.Set("expirationVersionChange", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `var oldExpirationForm=changeCredentialExpiration(desiredItemExpiry);fire(10000);`)
			frontendPollingRun(t, vm, `
assert(credentialItemReads().length===2,"credential metadata poll did not issue its local read");
var nextItem={...credentialDetailItem,revision:credentialDetailItem.revision+1,...(expirationVersionChange==="generation"?{generation:2,authorizationRevision:"4".repeat(64)}:{})};
replyCredentialItem(credentialItemReads()[1],nextItem);
`)
			frontendPollingRun(t, vm, `
drawCredentialItem();assert(credentialItemInput().props.value===desiredItemExpiry&&findButton(editorTree,"保存到期时间").props.disabled,"credential poll discarded dirty expiry or enabled a stale CAS save");
submitCredentialExpiration(oldExpirationForm);
`)
			frontendPollingRun(t, vm, `
drawCredentialItem();assert(observationWrites().length===0&&credentialItemInput().props.value===desiredItemExpiry&&content(editorTree).includes("凭证版本或编辑条件已变化"),"old actual editor handler bypassed updated credential version or lost the draft");
assert(credentialItemRecovered===0&&credentialItemActivities.at(-1)===false&&requests.every(request=>!request.url.startsWith("/api/jobs/")),"locally rejected credential expiration entered account workflow or stayed busy");
unmountCredentialItem();assert(timers.size===0,"credential expiration version conflict leaked timers");
`)
		})
	}
}

func TestFrontendCredentialObservationsExpirationClearUsesInventoryCASAndSingleFlight(t *testing.T) {
	vm := frontendCredentialItemEditorVM(t)
	frontendPollingRun(t, vm, `
var clearCredentialExpiration=findButton(editorTree,"清除手动时间");clearCredentialExpiration.props.onClick();clearCredentialExpiration.props.onClick();
var expirationWrites=observationWrites();assert(expirationWrites.length===1&&expirationWrites[0].url==="/api/inventory/items/"+observationItem.id+"/expiration","credential clear duplicated work or used an account expiration route");
var clearBody=JSON.parse(expirationWrites[0].options.body);assert(clearBody.expiresAt===""&&clearBody.revision===credentialDetailItem.revision&&clearBody.generation===credentialDetailItem.generation&&clearBody.timeZone==="UTC","credential clear omitted explicit empty override, timezone, or stored version");
drawCredentialItem();assert(credentialItemInput().props.disabled&&credentialItemActivities.at(-1)===true,"pending credential clear allowed competing editor work");
var clearedItem={...credentialDetailItem,revision:credentialDetailItem.revision+1,manualExpiresAt:""};ok(expirationWrites[0],{item:clearedItem});
`)
	frontendPollingRun(t, vm, `
drawCredentialItem();assert(credentialItemRecovered===1&&credentialItemActivities.at(-1)===false&&credentialItemInput().props.value===""&&editorElement.props.subject.subscriptionExpiresAt===credentialDetailItem.subscriptionExpiresAt,"confirmed credential clear lost subscription fallback or failed to settle activity");
assert(findButton(editorTree,"清除手动时间").props.disabled&&observationWrites().length===1&&!requests.some(request=>request.url.startsWith("/api/jobs/")),"clear fabricated a manual date or replayed work through an account endpoint");
unmountCredentialItem();assert(timers.size===0,"credential clear leaked timers");
`)
}

func TestFrontendCredentialObservationsExpirationUnknownReadbackRetainsDraftForExplicitSave(t *testing.T) {
	vm := frontendCredentialItemEditorVM(t)
	frontendPollingRun(t, vm, `
var submittedExpirationForm=changeCredentialExpiration(desiredItemExpiry);submitCredentialExpiration(submittedExpirationForm);assert(observationWrites().length===1,"credential expiration did not submit once");
observationWrites()[0].reject(new Error("synthetic response lost before persistence evidence"));
`)
	frontendPollingRun(t, vm, `
drawCredentialItem();submitCredentialExpiration(submittedExpirationForm);
assert(credentialItemInput().props.value===desiredItemExpiry&&findButton(editorTree,"保存到期时间").props.disabled&&credentialItemRecovered===0&&observationWrites().length===1,"unknown credential save lost draft, applied data, or retried before readback");
assert(findMatching(itemTree,node=>node.props?.className==="expiration-verification-notice"),"unknown credential save lost persistence uncertainty");
`)
	frontendPollingRun(t, vm, `
assert(credentialItemReads().length===2,"unknown credential save did not request local verification");replyCredentialItem(credentialItemReads()[1],credentialDetailItem);
`)
	frontendPollingRun(t, vm, `
drawCredentialItem();assert(credentialItemInput().props.value===desiredItemExpiry&&findButton(editorTree,"保存到期时间").props.disabled&&observationWrites().length===1,"automatic local read discarded unknown draft or unlocked automatic retry");
findMatching(itemTree,node=>node.props?.["aria-label"]==="读取本地状态").props.onClick();
`)
	frontendPollingRun(t, vm, `drawCredentialItem();`)
	frontendPollingRun(t, vm, `
assert(credentialItemReads().length===3&&observationWrites().length===1,"explicit unknown verification submitted work instead of one local reread");
var readbackItem={...credentialDetailItem,revision:credentialDetailItem.revision+1};replyCredentialItem(credentialItemReads()[2],readbackItem);
`)
	frontendPollingRun(t, vm, `
drawCredentialItem();assert(credentialItemInput().props.value===desiredItemExpiry&&!findButton(editorTree,"保存到期时间").props.disabled&&editorElement.props.subject.revision===readbackItem.revision&&editorElement.props.subject.manualExpiresAt===originalItemExpiry,"explicit readback lost pending draft, retained stale CAS, or forged persisted expiry");
assert(findMatching(itemTree,node=>node.props?.className==="expiration-verification-notice")&&credentialItemRecovered===0&&observationWrites().length===1,"local read falsely confirmed durability or replayed the unknown mutation");
var firstReadbackForm=editorTree;desiredItemExpiry="2027-04-09T13:45";desiredItemExpiryISO=new Date(2027,3,9,13,45).toISOString();
changeCredentialExpiration(desiredItemExpiry);findMatching(itemTree,node=>node.props?.["aria-label"]==="读取本地状态").props.onClick();
`)
	frontendPollingRun(t, vm, `drawCredentialItem();`)
	frontendPollingRun(t, vm, `assert(credentialItemReads().length===4&&observationWrites().length===1,"second unknown readback repeated a save");readbackItem={...readbackItem,revision:readbackItem.revision+1};replyCredentialItem(credentialItemReads()[3],readbackItem);`)
	frontendPollingRun(t, vm, `
drawCredentialItem();assert(credentialItemInput().props.value===desiredItemExpiry&&!findButton(editorTree,"保存到期时间").props.disabled&&editorElement.props.subject.revision===readbackItem.revision,"repeated unknown readback lost the latest edited intent or local CAS version");
submitCredentialExpiration(firstReadbackForm);
`)
	frontendPollingRun(t, vm, `
drawCredentialItem();assert(observationWrites().length===1&&credentialItemActivities.at(-1)===false&&!findButton(editorTree,"保存到期时间").props.disabled,"unmounted credential editor callback revived write admission or left the current editor busy");
submitCredentialExpiration();submitCredentialExpiration();
assert(observationWrites().length===2,"explicit credential retry did not remain single-flight");
var retryBody=JSON.parse(observationWrites()[1].options.body);assert(retryBody.expiresAt===desiredItemExpiry&&retryBody.revision===readbackItem.revision&&retryBody.generation===readbackItem.generation,"explicit credential retry changed the retained draft or used a stale local version");
ok(observationWrites()[1],{item:{...readbackItem,revision:readbackItem.revision+1,manualExpiresAt:desiredItemExpiryISO}});
`)
	frontendPollingRun(t, vm, `
drawCredentialItem();assert(credentialItemRecovered===1&&!findMatching(itemTree,node=>node.props?.className==="expiration-verification-notice")&&findButton(editorTree,"保存到期时间").props.disabled&&credentialItemInput().props.value===desiredItemExpiry,"confirmed explicit credential save did not settle its draft and uncertainty");
assert(observationWrites().length===2&&!requests.some(request=>request.url.startsWith("/api/jobs/")),"unknown credential recovery repeated a write or entered account workflow");
unmountCredentialItem();assert(timers.size===0,"unknown credential recovery leaked timers");
`)
}

func TestFrontendCredentialObservationsUnknownGlobalStatusKeepsVerifiedLocalScopes(t *testing.T) {
	for _, scope := range []string{"selection", "row"} {
		t.Run(scope, func(t *testing.T) {
			vm := frontendCredentialObservationVM(t, "hooks/accountInsights.js")
			if err := vm.Set("unknownGlobalScope", scope); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, credentialObservationFixture+`
var selectedObservations=unknownGlobalScope==="selection"?[observationCredential]:[];
options={...options,ids:observationIDs,selectedIds:selectedObservations,subjects:observationSubjects};var insight=renderHook(options);
`)
			frontendPollingRun(t, vm, `
var unavailableGlobal={...observationRefreshStatus(selectedObservations),refreshAvailable:false,lastError:"synthetic unrelated account discovery unavailable",refresh:null,counts:{}};
ok(requests[0],config);ok(requests[1],{snapshots:observationSnapshots()});ok(requests[2],unavailableGlobal);
`)
			frontendPollingRun(t, vm, `
insight=renderHook(options);assert(insight.refreshSummary.disabled&&insight.refreshSummary.phase==="unknown"&&!insight.refreshSummary.description.includes("可查询 0"),"failed global discovery became healthy zero or admitted all-scope work");
assert(!insight.statusError&&insight.snapshots[observationCredential].usage.windows[0].usedPercent===0,"unknown global status erased independently readable credential history");
if(unknownGlobalScope==="selection")assert(!insight.selectedRefreshControl.disabled,"valid credential selection borrowed unrelated global discovery failure");
var localRefresh=[];insight.submit([observationCredential]).then(value=>localRefresh.push(value),error=>localRefresh.push({error}));
assert(observationWrites().length===1&&JSON.parse(observationWrites()[0].options.body).ids.join()===observationCredential,"independently verified credential scope was blocked by unknown global discovery");
ok(observationWrites()[0],{queryId:"isolated-local-refresh",accepted:[observationCredential],merged:[],skipped:[]});
`)
			frontendPollingRun(t, vm, `assert(localRefresh.length===1&&localRefresh[0].queryId==="isolated-local-refresh","verified local refresh did not retain its receipt");unmount();assert(timers.size===0,"isolated credential refresh leaked timers");`)
		})
	}
}

func TestFrontendCredentialObservationsUnknownGlobalAndFailedSnapshotRejectOldRowCallback(t *testing.T) {
	vm := frontendCredentialObservationVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, credentialObservationFixture+`options={...options,ids:observationIDs,selectedIds:[],subjects:observationSubjects};var insight=renderHook(options);`)
	frontendPollingRun(t, vm, `ok(requests[0],config);ok(requests[1],{snapshots:observationSnapshots()});ok(requests[2],{...observationRefreshStatus([]),refreshAvailable:false,refresh:null,lastError:"synthetic global discovery failure"});`)
	frontendPollingRun(t, vm, `insight=renderHook(options);var oldRowInsight=insight;fire(5000);`)
	frontendPollingRun(t, vm, `requests.filter(request=>request.url.startsWith("/api/account-insights?ids=")).at(-1).resolve({ok:false,status:503,json:async()=>({error:"synthetic local snapshot failure"})});`)
	frontendPollingRun(t, vm, `
insight=renderHook(options);assert(insight.summaryError&&insight.snapshots[observationCredential].usage.windows[0].usedPercent===0&&insight.refreshSummary.disabled,"local read failure erased history or guessed global eligibility");
var failedRowAdmission=[];oldRowInsight.submit([observationCredential]).then(value=>failedRowAdmission.push({value}),error=>failedRowAdmission.push({error}));
`)
	frontendPollingRun(t, vm, `assert(observationWrites().length===0&&failedRowAdmission.length===1&&failedRowAdmission[0].error,"stale row callback borrowed readable but unverified credential history after snapshot failure");unmount();assert(timers.size===0,"failed local credential scope leaked timers");`)
}

func frontendCredentialObservationAppVM(t *testing.T) *sobek.Runtime {
	t.Helper()
	vm := frontendAppCommandVM(t, api.Plugin{Name: "credential-observation-app-hook-boundaries", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: `/hooks/(accountQuality|accountInsights)\.js$`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			return api.OnResolveResult{Path: args.Path, Namespace: "credential-observation-app"}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "credential-observation-app"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			source := `export function useAccountQuality(props){globalThis.observationQualityAppProps=props;return globalThis.observationQualityApp;} export function useAccountInsights(props){globalThis.observationInsightAppProps=props;return globalThis.observationInsightApp;}`
			return api.OnLoadResult{Contents: &source, Loader: api.LoaderJS}, nil
		})
	}})
	frontendPollingRun(t, vm, accountDirectoryFixture+qualityHookSetup+`
var observationAppCalls=[];
var observationQualityApp={settings:qualityConfig,draft:qualityConfig,settingsLoaded:true,snapshots:{},status:qualityStatus,canSubmit:ids=>ids===null||ids.length>0,
 submit:async ids=>{observationAppCalls.push({kind:"probe",ids});return {checkId:"app-typed-probe",accepted:ids,merged:[],skipped:[]};},
 submitAll:async()=>{observationAppCalls.push({kind:"probe",all:true});return {checkId:"app-all-probe",accepted:[],merged:[],skipped:[]};},resetDraft(){}};
var observationInsightApp={settings:{enabled:true},settingsLoaded:true,snapshots:{},refreshSummary:{disabled:false,label:"用量查询状态"},selectedRefreshControl:{disabled:false,label:"刷新所选用量"},
 submit:async ids=>{observationAppCalls.push({kind:"usage",ids});return {queryId:"app-typed-usage",accepted:ids,merged:[],skipped:[]};},resetDraft(){}};
location.hash="#accounts";render();appState.setFeatures({accountDirectory:true,accountInsights:true,accountQuality:true,bulkActions:true,forceRelogin:true,totpReset:true,passwordAdd:true});render();
var observationAppAccount=directoryAccount("a".repeat(64),{canForceRelogin:true,canResetTotp:true,canAddPassword:true});
var observationAppCredential=directoryCredential(observationAppAccount.account.id),observationAppOther=directoryCredential("b".repeat(64),{workspace:"workspace-two"});
var observationAppEntries=[observationAppAccount,observationAppCredential,observationAppOther],observationAppDirectory=directorySnapshot(observationAppEntries);
function publishObservationAppEntries(entries){
 const accounts=entries.filter(entry=>entry.type==="account").map(entry=>entry.account),credentials=entries.filter(entry=>entry.type==="credential").map(entry=>entry.credential),snapshot=directorySnapshot(entries);
 accountPollingProps.setDirectory({...snapshot,jobs:accounts,accountSelection:accounts,credentials,credentialSelection:credentials});
 accountPollingProps.setJobs(accounts);accountPollingProps.setJobSelectionIndex(accounts);accountPollingProps.setPagination(snapshot.pagination);accountPollingProps.setTotal(entries.length);accountPollingProps.setStats(snapshot.stats);
}
publishObservationAppEntries(observationAppEntries);
appState.setSelectedJobIds(new Set([observationAppAccount.account.id]));inventoryWorkspace.setSelected(new Map([observationAppCredential,observationAppOther].map(entry=>[entry.credential.id,entry.credential])));
var observationAppTree=render(),observationAppIDs=[observationAppAccount.account.id,observationAppCredential.id,observationAppOther.id];
function observationAppScope(){return findMatching(render(),node=>node.props?.["aria-labelledby"]==="batch-scope-title");}
function observationAppSameIDs(ids,expected=observationAppIDs){return ids.length===expected.length&&[...ids].sort().join()===[...expected].sort().join();}
`)
	return vm
}

func TestFrontendCredentialObservationsAppMixedUsageAndProbeShareEverySelectedSubject(t *testing.T) {
	vm := frontendCredentialObservationAppVM(t)
	frontendPollingRun(t, vm, `
assert(observationAppSameIDs(observationInsightAppProps.ids)&&observationAppSameIDs(observationInsightAppProps.selectedIds)&&observationAppSameIDs(observationQualityAppProps.ids)&&observationAppSameIDs(observationQualityAppProps.selectedIds),"App omitted credential subjects or merged their same-ID account in observation hooks");
assert(observationInsightAppProps.subjects.length===3&&observationQualityAppProps.subjects.length===3&&observationInsightAppProps.subjects.find(subject=>subject.id===observationAppCredential.id).authorizationRevision===observationAppCredential.credential.authorizationRevision,"App lost typed observation authorization context");
findButton(observationAppTree,"刷新所选用量").props.onClick();findButton(observationAppTree,"所选账号探针").props.onClick();
assert(observationAppCalls.length===2&&observationAppCalls[0].kind==="usage"&&observationAppCalls[1].kind==="probe"&&observationAppCalls.every(call=>observationAppSameIDs(call.ids)),"mixed usage/probe did not submit every account and credential in one call per action");
assert(!observationAppScope()&&appState.selectedJobIds.size===1&&inventoryWorkspace.selected.size===2,"mixed observations opened account-only confirmation or cleared the opposite domain");
observationAppTree=render();var credentialRow=findMatching(observationAppTree,node=>node.type==="CredentialRow"&&node.props.item.id===observationAppCredential.credential.id);
credentialRow.props.onRefreshInsights();credentialRow.props.onCheckQuality();
assert(observationAppCalls.length===4&&observationAppCalls.slice(2).every(call=>observationAppSameIDs(call.ids,[observationAppCredential.id])),"credential row observations used raw inventory IDs or included the same-ID account");
credentialRow.props.onViewInsights();var details=find(render(),"AccountInsightsDialog");assert(details?.props.subject.id===observationAppCredential.id,"credential usage detail opened an account subject");details.props.onClose();
credentialRow.props.onViewQuality();details=find(render(),"AccountQualityDialog");assert(details?.props.subject.id===observationAppCredential.id,"credential probe detail opened an account subject");details.props.onClose();
assert(!observationAppScope()&&requests.length===0,"read-only credential observation details triggered account command or a domain scope prompt");
`)
}

func TestFrontendSelectedObservationRechecksTheChoiceBeforeDispatch(t *testing.T) {
	for _, change := range []string{"account", "credential", "back-to-original"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendCredentialObservationAppVM(t)
			if err := vm.Set("selectionChange", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
function observeSelection(tree) {
 for(const title of ["刷新所选用量","所选账号探针"]){
   const button=findButton(tree,title);
   assert(button&&!button.props.disabled,"missing eligible selection operation "+title);
   button.props.onClick();
 }
}
const accountID=observationAppAccount.account.id;
if(selectionChange==="credential"){
 inventoryWorkspace.setSelected(new Map([[observationAppOther.credential.id,observationAppOther.credential]]));
}else{
 appState.setSelectedJobIds(new Set());
 if(selectionChange==="back-to-original"){render();appState.setSelectedJobIds(new Set([accountID]));}
}
const next=render();
observeSelection(observationAppTree);
assert(observationAppCalls.length===0,"old selection dispatched "+observationAppCalls.length+" observation(s)");
observeSelection(next);
const expected=selectionChange==="account"?[observationAppCredential.id,observationAppOther.id]:
 selectionChange==="credential"?[accountID,observationAppOther.id]:observationAppIDs;
assert(observationAppCalls.length===2&&observationAppCalls.every(call=>observationAppSameIDs(call.ids,expected)),"new selection lost or widened");
const row=findMatching(next,node=>node.type==="CredentialRow"&&node.props.item.id===observationAppCredential.credential.id);
row.props.onRefreshInsights();row.props.onCheckQuality();
assert(observationAppCalls.length===4&&observationAppCalls.slice(2).every(call=>observationAppSameIDs(call.ids,[observationAppCredential.id])),"independent row inherited selection");
`)
		})
	}
}

func TestFrontendCredentialObservationsAppPureCredentialsKeepQueriesAndRejectStaleAuthority(t *testing.T) {
	vm := frontendCredentialObservationAppVM(t)
	frontendPollingRun(t, vm, `
publishObservationAppEntries([observationAppCredential,observationAppOther]);appState.setSelectedJobIds(new Set());observationAppTree=render();
assert(!appState.canForceReloginSelected&&!appState.canResetTotpSelected&&!appState.canAddPasswordSelected,"pure credentials gained login/password/2FA capabilities");
var selectedUsage=findButton(observationAppTree,"刷新所选用量"),selectedProbe=findButton(observationAppTree,"所选账号探针");
assert(!selectedUsage.props.disabled&&!selectedProbe.props.disabled,"pure credential observations retained an account-only toolbar gate");selectedUsage.props.onClick();selectedProbe.props.onClick();
assert(observationAppCalls.length===2&&observationAppCalls.every(call=>observationAppSameIDs(call.ids,[observationAppCredential.id,observationAppOther.id]))&&!observationAppScope(),"pure credential observations lost their selected typed scope");
var oldRow=findMatching(render(),node=>node.type==="CredentialRow"&&node.props.item.id===observationAppCredential.credential.id),oldInsightScope=observationInsightAppProps;
observationAppCredential={...observationAppCredential,credential:{...observationAppCredential.credential,authorizationRevision:"4".repeat(64)}};
publishObservationAppEntries([observationAppCredential,observationAppOther]);render();
oldRow.props.onRefreshInsights();oldRow.props.onCheckQuality();selectedUsage.props.onClick();selectedProbe.props.onClick();
assert(observationAppCalls.length===2&&!oldInsightScope.isCurrent([observationAppCredential.id]),"old App row or selected callback borrowed a replacement credential authorization");
appCommandListVerified=false;observationAppTree=render();findButton(observationAppTree,"刷新所选用量").props.onClick();findButton(observationAppTree,"所选账号探针").props.onClick();
assert(observationAppCalls.length===2&&!observationAppScope()&&requests.length===0,"unverified pure credential directory dispatched an observation or account workflow");
`)
}

func TestFrontendCredentialObservationsFailedMixedStatusKeepsIndependentAccountRowUntilItsReadFails(t *testing.T) {
	vm := frontendCredentialObservationVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, credentialObservationFixture+`options={...options,ids:observationIDs,selectedIds:observationIDs,subjects:observationSubjects};var insight=renderHook(options);`)
	frontendPollingRun(t, vm, `
ok(requests[0],config);ok(requests[1],{snapshots:observationSnapshots()});requests[2].resolve({ok:false,status:503,json:async()=>({error:"synthetic unrelated selected credential failure"})});
`)
	frontendPollingRun(t, vm, `
insight=renderHook(options);assert(insight.statusError&&insight.selectedRefreshControl.disabled&&insight.refreshSummary.disabled,"unreadable mixed selection retained bulk admission");
var oldIndependentRow=insight,independentRowResults=[];insight.submit([observationAccount]).then(value=>independentRowResults.push(value),error=>independentRowResults.push({error}));
var independentBody=JSON.parse(observationWrites()[0].options.body);
assert(observationWrites().length===1&&independentBody.ids.join()===observationAccount&&Object.keys(independentBody.authorizationRevisions).join()===observationAccount&&independentBody.authorizationRevisions[observationAccount]==="account-grant","independent account refresh used unrelated credentials or lost its own current revision");
ok(observationWrites()[0],{queryId:"independent-account-query",accepted:[observationAccount],merged:[],skipped:[]});
`)
	frontendPollingRun(t, vm, `
var latestStatus=requests.filter(request=>request.url.startsWith("/api/account-insights/status")).at(-1),latestSummary=requests.filter(request=>request.url.startsWith("/api/account-insights?ids=")).at(-1);
ok(latestStatus,{...observationRefreshStatus(),refreshAvailable:false,refresh:null,lastError:"synthetic global discovery failure"});
latestSummary.resolve({ok:false,status:503,json:async()=>({error:"synthetic independent account summary unavailable"})});
`)
	frontendPollingRun(t, vm, `
insight=renderHook(options);assert(independentRowResults.length===1&&independentRowResults[0].queryId==="independent-account-query"&&insight.summaryError&&insight.snapshots[observationAccount].usage.windows[0].usedPercent===31,"account row failure erased history or lost its earlier scoped receipt");
var blockedIndependentRow=[];oldIndependentRow.submit([observationAccount]).then(value=>blockedIndependentRow.push({value}),error=>blockedIndependentRow.push({error}));
`)
	frontendPollingRun(t, vm, `assert(observationWrites().length===1&&blockedIndependentRow.length===1&&blockedIndependentRow[0].error,"old independently queried account row remained actionable after its own evidence failed");unmount();assert(timers.size===0,"mixed status isolation leaked timers");`)
}

func TestFrontendCredentialObservationsExpirationUnknownClearRetainsEmptyIntent(t *testing.T) {
	vm := frontendCredentialItemEditorVM(t)
	frontendPollingRun(t, vm, `findButton(editorTree,"清除手动时间").props.onClick();assert(JSON.parse(observationWrites()[0].options.body).expiresAt==="","clear fixture did not submit explicit empty expiry");observationWrites()[0].reject(new Error("synthetic clear receipt lost"));`)
	frontendPollingRun(t, vm, `drawCredentialItem();`)
	frontendPollingRun(t, vm, `replyCredentialItem(credentialItemReads()[1],credentialDetailItem);`)
	frontendPollingRun(t, vm, `drawCredentialItem();assert(findButton(editorTree,"保存到期时间").props.disabled&&observationWrites().length===1,"unknown clear automatically retried");findMatching(itemTree,node=>node.props?.["aria-label"]==="读取本地状态").props.onClick();`)
	frontendPollingRun(t, vm, `drawCredentialItem();`)
	frontendPollingRun(t, vm, `var clearReadbackItem={...credentialDetailItem,revision:credentialDetailItem.revision+1};replyCredentialItem(credentialItemReads()[2],clearReadbackItem);`)
	frontendPollingRun(t, vm, `
drawCredentialItem();assert(credentialItemInput().props.value===""&&editorElement.props.subject.manualExpiresAt===originalItemExpiry&&editorElement.props.subject.revision===clearReadbackItem.revision&&!findButton(editorTree,"保存到期时间").props.disabled,"unknown clear lost its empty intent or fabricated a cleared persistence baseline");
assert(findMatching(itemTree,node=>node.props?.className==="expiration-verification-notice")&&observationWrites().length===1,"clear readback falsely confirmed durability or repeated work");
submitCredentialExpiration();assert(observationWrites().length===2&&JSON.parse(observationWrites()[1].options.body).expiresAt===""&&JSON.parse(observationWrites()[1].options.body).revision===clearReadbackItem.revision,"explicit clear retry restored the old manual expiry or stale version");
ok(observationWrites()[1],{item:{...clearReadbackItem,revision:clearReadbackItem.revision+1,manualExpiresAt:""}});
`)
	frontendPollingRun(t, vm, `drawCredentialItem();assert(credentialItemRecovered===1&&!findMatching(itemTree,node=>node.props?.className==="expiration-verification-notice")&&credentialItemInput().props.value===""&&editorElement.props.subject.subscriptionExpiresAt===credentialDetailItem.subscriptionExpiresAt,"confirmed clear retry lost subscription fallback or kept unknown state");unmountCredentialItem();assert(timers.size===0,"unknown clear leaked timers");`)
}

func frontendCredentialManualProbeVM(t *testing.T) *sobek.Runtime {
	t.Helper()
	vm := frontendCredentialObservationVM(t, "components/manual-probe.jsx")
	frontendPollingRun(t, vm, credentialObservationFixture+`
var URLSearchParams=class {constructor(value){this.values=new Map(Object.entries(value));}set(key,value){this.values.set(key,value);}toString(){return [...this.values].map(([key,value])=>encodeURIComponent(key)+"="+encodeURIComponent(value)).join("&");}};
var crypto={randomUUID:()=>"new-credential-request"},manualToken="manual-session-one",manualDirectoryVerified=true,manualReloads=0;
var manualSubject=ObservationSubject.inventorySubject(observationItem),manualSession={token:manualToken};
var manualQuality={manualSession,settings:{enabled:true},settingsLoaded:true,status:{active:0,queued:0},
 canAct:()=>manualDirectoryVerified,subjectContext:id=>id===manualSubject.id?manualSubject:null,reload(){manualReloads++;},
 manualAPI(suffix,options){return fetch("/api/account-quality/manual"+suffix,{...options,headers:{"X-Console-Token":manualToken}}).then(async response=>{const data=await response.json();if(!response.ok)throw Object.assign(new Error(data.error||"synthetic manual read failure"),{status:response.status,data});return data;});}};
var manualProps={subject:manualSubject,quality:manualQuality,options:{model:"credential-model",reasoningEffort:"high"}};
var manualReceipt={id:observationCredential,task:"pelican-svg",requestId:"running-credential-request",state:"running",authorizationRevision:observationItem.authorizationRevision};
function renderCredentialManual(commit=true){hookCursor=0;const value=Insights.ManualProbePanel(manualProps);if(commit)for(const effect of effectQueue.splice(0))effect();return value;}
function credentialManualReads(){return requests.filter(request=>!request.options.method||request.options.method==="GET");}
var manualTree=renderCredentialManual();
`)
	frontendPollingRun(t, vm, `assert(requests.length===1&&requests[0].url.includes("id="+encodeURIComponent(observationCredential))&&requests[0].url.includes("authorizationRevision="+observationItem.authorizationRevision)&&observationWrites().length===0,"manual credential panel did not begin with its typed authorization-scoped local read");ok(requests[0],manualReceipt);`)
	frontendPollingRun(t, vm, `manualTree=renderCredentialManual();assert(findButton(manualTree,"正在绘制…")?.props.disabled&&!findButton(manualTree,"取消").props.disabled,"verified running credential receipt lost its cancel entry");`)
	return vm
}

func TestFrontendCredentialObservationsManualCancelRetainsVerifiedReceiptAfterDirectoryAndReadFailure(t *testing.T) {
	vm := frontendCredentialManualProbeVM(t)
	frontendPollingRun(t, vm, `
var oldManualStart=findButton(manualTree,"正在绘制…"),oldManualCancel=findButton(manualTree,"取消");
manualDirectoryVerified=false;manualSubject={...manualSubject,authorizationRevision:"4".repeat(64),generation:2};manualProps={...manualProps,subject:manualSubject};manualTree=renderCredentialManual();fire(1500);
`)
	frontendPollingRun(t, vm, `
var retainedRead=credentialManualReads().at(-1);assert(retainedRead.url.includes("requestId="+manualReceipt.requestId)&&retainedRead.url.includes("authorizationRevision="+manualReceipt.authorizationRevision)&&!retainedRead.url.includes("4".repeat(64)),"running receipt verification borrowed the replacement credential's authorization");
retainedRead.resolve({ok:false,status:503,json:async()=>({error:"synthetic saved manual receipt read failure"})});
`)
	frontendPollingRun(t, vm, `
manualTree=renderCredentialManual();assert(content(manualTree).includes("synthetic saved manual receipt read failure")&&findButton(manualTree,"正在绘制…").props.disabled&&!findButton(manualTree,"取消").props.disabled,"directory/read failure lost a verified running cancel or enabled a new start");
oldManualStart.props.onClick();findButton(manualTree,"正在绘制…").props.onClick();assert(observationWrites().length===0,"stale credential authority admitted a new manual task");
findButton(manualTree,"取消").props.onClick();oldManualCancel.props.onClick();
assert(observationWrites().length===1&&observationWrites()[0].url==="/api/account-quality/manual/cancel","known manual cancellation was blocked by unrelated directory freshness or duplicated");
var cancelBody=JSON.parse(observationWrites()[0].options.body);assert(JSON.stringify(cancelBody)===JSON.stringify({id:observationCredential,requestId:manualReceipt.requestId,authorizationRevision:manualReceipt.authorizationRevision}),"manual cancellation changed the verified receipt's subject, request, or original authorization");
ok(observationWrites()[0],{...manualReceipt,state:"cancelled"});
`)
	frontendPollingRun(t, vm, `
manualTree=renderCredentialManual();assert(!findButton(manualTree,"取消")&&findButton(manualTree,"开始手动检测").props.disabled&&manualReloads===1&&observationWrites().length===1,"confirmed cancellation restarted work or failed to settle its receipt");
unmount();assert(timers.size===0,"credential receipt cancellation leaked polling or request timers");
`)
}

func TestFrontendCredentialObservationsManualOldCancelCannotCrossSessionBeforeCleanup(t *testing.T) {
	vm := frontendCredentialManualProbeVM(t)
	frontendPollingRun(t, vm, `
var retainedManualCancel=findButton(manualTree,"取消"),initialManualSession=manualQuality.manualSession;
manualToken="manual-session-two";manualQuality={...manualQuality,manualSession:{token:manualToken}};manualProps={...manualProps,quality:manualQuality};manualTree=renderCredentialManual(false);
assert(!findButton(manualTree,"取消")&&effectQueue.length>0,"new manual session retained the previous session's running receipt before cleanup");
retainedManualCancel.props.onClick();assert(observationWrites().length===0,"old credential cancel crossed a token/session change before effect cleanup");
for(const effect of effectQueue.splice(0))effect();
`)
	frontendPollingRun(t, vm, `var secondSessionRead=credentialManualReads().at(-1);assert(secondSessionRead.options.headers["X-Console-Token"]===manualToken,"new manual session read used an old console token");ok(secondSessionRead,{...manualReceipt,requestId:"second-session-request"});`)
	frontendPollingRun(t, vm, `
manualTree=renderCredentialManual();assert(!findButton(manualTree,"取消").props.disabled,"new manual session could not own its separately verified running receipt");retainedManualCancel.props.onClick();assert(observationWrites().length===0,"old manual cancel revived after another session completed readback");
manualToken="manual-session-one";manualQuality={...manualQuality,manualSession:initialManualSession};manualProps={...manualProps,quality:manualQuality};renderCredentialManual(false);retainedManualCancel.props.onClick();assert(observationWrites().length===0,"A-B-A manual session round trip revived the first receipt's cancel callback");
for(const effect of effectQueue.splice(0))effect();unmount();assert(timers.size===0,"manual cancel session transition leaked timers");
`)
}
