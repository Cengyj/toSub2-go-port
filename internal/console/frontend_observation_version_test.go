package console

import "testing"

// Directory rows do not contain file revisions. The cached observation has
// already resolved the authorization under which the action was offered.
const plainObservationAccount = `
var directoryRows=observationSubjects.map(({authorizationRevision,...row},i)=>i ? observationSubjects[i] : row);
`

func TestFrontendObservationVersionBindsAccountSummary(t *testing.T) {
	vm := frontendCredentialObservationVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, credentialObservationFixture+plainObservationAccount+`
options={...options,ids:observationIDs,selectedIds:observationIDs,subjects:directoryRows};var insight=renderHook(options);`)
	frontendPollingRun(t, vm, `ok(requests[0],config);ok(requests[1],{snapshots:observationSnapshots()});ok(requests[2],observationRefreshStatus());`)
	frontendPollingRun(t, vm, `
var oldInsight=renderHook(options);fire(5000);`)
	frontendPollingRun(t, vm, `
var summary=requests.filter(r=>r.url.startsWith("/api/account-insights?ids="));
var nextSummary=observationSnapshots();
nextSummary[observationAccount].authorizationRevision="current-account";
assert(summary.length===2,"missing account observation poll");ok(summary.at(-1),{snapshots:nextSummary});
`)
	frontendPollingRun(t, vm, `
insight=renderHook(options);
assert(insight.snapshots[observationAccount].authorizationRevision==="current-account","new account revision not visible");
oldInsight.submit([observationAccount]).catch(()=>{});
assert(!observationWrites().length,"old account usage button borrowed a replacement grant");
insight.submit([observationAccount]).catch(()=>{});
assert(!observationWrites().length,"a contradictory selection status authorized a new summary grant");
insight.reloadStatus();`)
	frontendPollingRun(t, vm, `var currentStatus=observationRefreshStatus();
currentStatus.selectionAccounts[observationAccount].authorizationRevision="current-account";
ok(requests.filter(r=>r.url.startsWith("/api/account-insights/status")).at(-1),currentStatus);`)
	frontendPollingRun(t, vm, `
insight=renderHook(options);
insight.submit([observationAccount]);
assert(observationWrites().length===1&&JSON.parse(observationWrites()[0].options.body).authorizationRevisions?.[observationAccount]==="current-account","account usage request omitted its current grant");
unmount();
`)
}

func TestFrontendObservationVersionBindsAccountProbeAndModels(t *testing.T) {
	vm := frontendCredentialObservationVM(t, "hooks/accountQuality.js")
	frontendPollingRun(t, vm, qualityHookSetup+credentialObservationFixture+plainObservationAccount+`
qualityOptions={...qualityOptions,ids:observationIDs,selectedIds:observationIDs,subjects:directoryRows};var quality=renderQuality(qualityOptions);`)
	frontendPollingRun(t, vm, `ok(requests[0],qualityConfig);ok(requests[1],observationQualityList());`)
	frontendPollingRun(t, vm, `var oldQuality=renderQuality(qualityOptions);oldQuality.reload();`)
	frontendPollingRun(t, vm, `
var nextList=observationQualityList();nextList.snapshots[observationAccount].authorizationRevision="current-account";
ok(requests.at(-1),nextList);
`)
	frontendPollingRun(t, vm, `
quality=renderQuality(qualityOptions);
assert(quality.snapshots[observationAccount].authorizationRevision==="current-account","new probe revision not visible");
oldQuality.submit([observationAccount]);oldQuality.modelsAPI(observationAccount).catch(()=>{});
assert(!observationWrites().length&&!requests.some(r=>r.url.includes("/models?")),"old probe or models button borrowed a replacement grant");
assert(quality.subjectContext(observationAccount).authorizationRevision==="current-account","manual probe not bound to the current list");
quality.modelsAPI(observationAccount).catch(()=>{});quality.submit([observationAccount]);
assert(requests.filter(r=>r.url.includes("/models?")&&r.url.includes("authorizationRevision=current-account")).length===1,"model list omitted its current account version");
assert(observationWrites().length===1&&JSON.parse(observationWrites()[0].options.body).authorizationRevisions?.[observationAccount]==="current-account","probe omitted its current account version");
unmount();
`)
}
