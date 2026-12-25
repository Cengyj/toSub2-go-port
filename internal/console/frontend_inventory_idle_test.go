package console

import "testing"

// The inventory view shares these read-only polls with the rest of App.
// A changing check time alone must not rebuild the saved connection settings.
func TestFrontendInventoryPassiveMonitorUpdates(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, `
var status, settings={baseUrl:"https://synthetic.invalid",monitorEnabled:true,
  openaiRequestTimezone:"UTC",excludedPlanTypes:["team","free"]};
var version={current:0}, props={token:"synthetic",enabled:true,version,
  setStatus:value=>{status=value;},setSettings:update=>{settings=update(settings);}};
function renderMonitor(){
  hookCursor=0;
  const error=Insights.useMonitorPolling(props);
  for(const run of effectQueue.splice(0))run();
  return error;
}
var monitor={enabled:true,openaiRequestTimezone:"UTC",excludedPlanTypes:["FREE","business","free"]};
renderMonitor();
`)
	frontendPollingRun(t, vm, `ok(requests[0],monitor);`)
	frontendPollingRun(t, vm, `var first=settings;fire(5000);`)
	frontendPollingRun(t, vm, `ok(requests[1],{...monitor,excludedPlanTypes:["team","free"],lastCheckAt:"2026-01-01T00:00:00Z"});`)
	frontendPollingRun(t, vm, `
assert(status.lastCheckAt && settings===first && settings.excludedPlanTypes.length===2,"an unrelated status rebuilt settings");
fire(5000);`)
	frontendPollingRun(t, vm, `ok(requests[2],{...monitor,excludedPlanTypes:["plus","free"]});`)
	frontendPollingRun(t, vm, `
assert(settings!==first && settings.excludedPlanTypes.includes("plus") && settings.baseUrl===first.baseUrl, "missed same-size plan change");
first=settings;fire(5000);`)
	frontendPollingRun(t, vm, `ok(requests[3],{enabled:false});`)
	frontendPollingRun(t, vm, `assert(settings!==first && !settings.monitorEnabled && settings.excludedPlanTypes.includes("plus"),"lost monitor update or reset absent fields");first=settings;fire(5000);`)
	frontendPollingRun(t, vm, `ok(requests[4],{openaiRequestTimezone:"Asia/Tokyo"});`)
	frontendPollingRun(t, vm, `assert(settings!==first && settings.openaiRequestTimezone==="Asia/Tokyo","time zone update lost");first=settings;fire(5000);`)
	frontendPollingRun(t, vm, `requests[5].reject(new Error("read failed"));`)
	frontendPollingRun(t, vm, `assert(renderMonitor() && settings===first,"missing monitor error");fire(10000);`)
	frontendPollingRun(t, vm, `ok(requests[6],{openaiRequestTimezone:"Asia/Tokyo"});`)
	frontendPollingRun(t, vm, `assert(!renderMonitor() && settings===first && requests.length===7,"unchanged recovery did not clear error");unmount();assert(!timers.size,"timer leaked");`)
}

func TestFrontendInventoryPassiveInsightUpdates(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, `options={...options,active:false};var hook=renderHook(options);
var configured={...config,excludedAccountIds:["two","one"]};`)
	frontendPollingRun(t, vm, `ok(requests[0],configured);`)
	frontendPollingRun(t, vm, `hook=renderHook(options);var first=hook.settings, draft=hook.draft;fire(30000);`)
	frontendPollingRun(t, vm, `ok(requests[1],{...configured,excludedAccountIds:["two","one","two"]});`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);
assert(hook.settings===first && hook.draft===draft && !hook.dirty,"normalized settings changed identity");
hook.setDraft({...hook.draft,intervalMinutes:25});hook=renderHook(options);fire(30000);`)
	// A subsequent save canonicalizes the exclusion order and advances the revision.
	frontendPollingRun(t, vm, `ok(requests[2],{...configured,revision:configured.revision+1,excludedAccountIds:["one","two"]});`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);
assert(hook.settings!==first && hook.settings.excludedAccountIds.join()==="one,two" && hook.draft.intervalMinutes===25 && hook.dirty&&!hook.settingsReadFailed,"changed exclusion order lost or draft overwritten");
first=hook.settings;fire(30000);`)
	frontendPollingRun(t, vm, `ok(requests[3],{settings:first,persistenceWarning:"unconfirmed"});`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);assert(hook.settings===first && hook.persistenceWarning && hook.uncertain && hook.dirty,"warning was hidden");
hook.reloadSettings();`)
	frontendPollingRun(t, vm, `ok(requests[4],first);`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);assert(hook.settings===first && !hook.persistenceWarning && !hook.dirty && hook.draft===first,"explicit read did not reset the draft");
assert(requests.length===5,"unexpected request");unmount();assert(!timers.size,"timer leaked");`)
}

// Both the original state-backed monitor and the ref-backed monitor must
// preserve the editor contract. Only the separate identity test requires
// equal passive responses to reuse the active settings object.
func TestFrontendInventoryPassiveSub2Editor(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, `
function renderSub2(){
  hookCursor=0;
  const hook=Insights.useSub2ApiSettings({token:"synthetic",enabled:true,activePage:"settings",settingsTab:"sub2api"});
  for(const run of effectQueue.splice(0))run();
  return hook;
}
var key="chatgpt-onboarding.sub2api-upload-settings-v1", original=storage.get(key);
var live={configured:true,enabled:true,excludedPlanTypes:["team"],openaiRequestTimezone:"UTC"};
var updated={...live,enabled:false,excludedPlanTypes:["plus"]};
renderSub2();
var initial={version:1,scope:"sub2api",revision:1,credentialPersistence:"plaintext",verified:false,applied:true,
 config:{baseUrl:"https://synthetic.invalid",adminApiKey:"`+fixtureScopedKey+`",openaiRequestTimezone:"UTC"}};
ok(requests[0],initial);
`)
	frontendPollingRun(t, vm, `renderSub2();ok(requests[1],live);`)
	frontendPollingRun(t, vm, `renderSub2();fire(5000);`)
	frontendPollingRun(t, vm, `ok(requests[2],{...live,lastCheckAt:"2026-01-01T00:00:00Z"});`)
	frontendPollingRun(t, vm, `
renderSub2().open();
var hook=renderSub2(),draft=hook.editor.sub2apiSettingsDraft;
assert(hook.isOpen&&!hook.dirty&&draft.monitorEnabled&&draft.openaiRequestTimezone==="UTC"&&draft.excludedPlanTypes.join()==="team","editor opened with an obsolete monitor policy");
hook.editor.setSub2apiSettingsDraft(current=>({...current,baseUrl:"https://edited.synthetic.invalid"}));
hook.editor.setSub2ApiGroupChecked("7",true);
hook=renderSub2();
assert(hook.dirty&&hook.settings.baseUrl==="https://synthetic.invalid"&&!hook.settings.groupIds.length,"draft mutated active settings");
fire(5000);
`)
	frontendPollingRun(t, vm, `ok(requests[3],updated);`)
	frontendPollingRun(t, vm, `
renderSub2();hook=renderSub2();draft=hook.editor.sub2apiSettingsDraft;
assert(!hook.settings.monitorEnabled&&hook.settings.excludedPlanTypes.join()==="plus","changed policy was ignored");
assert(hook.dirty&&draft.baseUrl==="https://edited.synthetic.invalid"&&draft.groupIds.join()==="7","passive monitor update erased unsaved edits");
hook.editor.loadSub2ApiOptions();hook.editor.saveSub2ApiSettings({preventDefault(){}});
assert(!draft.adminApiKey&&hook.editor.sub2apiKeyNotice&&requests.length===4,"passive policy update authorized another destination");
hook.editor.setSub2apiSettingsDraft(d=>({...d,adminApiKey:"`+rotatedScopedKey+`"}));hook=renderSub2();
failStorage=true;
hook.editor.saveSub2ApiSettings({preventDefault(){}});
assert(requests.length===5&&requests[4].url==="/api/integration-settings/sub2api"&&requests[4].options.method==="PUT","expected one explicit connection save");
var sent=JSON.parse(requests[4].options.body).config;
assert(sent.baseUrl===draft.baseUrl&&sent.groupIds.join()==="7"&&!("monitorEnabled" in sent)&&!("excludedPlanTypes" in sent),"save lost edits or overwrote monitor policy");
assert(sent.adminApiKey==="`+rotatedScopedKey+`","save used the previous destination's key");
ok(requests[4],{...initial,config:sent,revision:2,verified:true});
`)
	frontendPollingRun(t, vm, `renderSub2();fire(5000);`)
	frontendPollingRun(t, vm, `ok(requests[5],updated);`)
	frontendPollingRun(t, vm, `
renderSub2();hook=renderSub2();
assert(hook.isOpen&&!hook.saving&&!hook.editor.sub2apiSettingsError&&storage.get(key)===original,"browser storage failure hid a verified save or changed stored values");
assert(hook.settings.baseUrl===sent.baseUrl&&hook.settings.groupIds.join()==="7"&&!hook.verificationRequired,"confirmed service update was lost or treated as an unknown write");
assert(requests.length===6&&requests.filter(r=>r.options.method==="PUT").length===1,"storage failure replayed a write");
unmount();assert(!timers.size,"monitor timer leaked");
`)
}
