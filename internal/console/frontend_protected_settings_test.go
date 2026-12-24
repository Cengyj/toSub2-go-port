package console

import "testing"

const protectedSettingsHarness = `
var protectedOptions={token:"A",enabled:true,scope:"mail",legacyKeys:["legacy-mail"]};
function renderProtected(){hookCursor=0;const value=Insights.useProtectedIntegrationSettings(protectedOptions);for(const run of effectQueue.splice(0))run();return value;}
function protectedSnapshot(config,revision=0,verified=false){return {version:1,scope:protectedOptions.scope,revision,config,credentialPersistence:"plaintext",verified,applied:false};}
`

func TestFrontendProtectedSettingsRequireVerifiedReadbackBeforeRemovingBrowserSecrets(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
	frontendPollingRun(t, vm, protectedSettingsHarness+`
storage.set("legacy-mail","private-browser-copy");var protection=renderProtected();
assert(requests.length===1&&!requests[0].options.method,"initial protection read dispatched a write");
ok(requests[0],protectedSnapshot({method:"GET",serverOnly:true},4));
`)
	frontendPollingRun(t, vm, `
protection=renderProtected();assert(protection.migrationRequired&&protection.adopted.config.serverOnly&&protection.ready&&storage.has("legacy-mail"),"saved settings must take effect without deleting the browser copy");
var candidate={method:"POST",unknown:{enabled:false,count:0,models:[]}};var oldSave=protection.save;
oldSave(candidate);oldSave(candidate);
assert(requests.length===2&&requests[1].options.method==="PUT","duplicate secure save escaped before render");
assert(JSON.parse(requests[1].options.body).revision===4,"save omitted loaded revision");
assert(JSON.stringify(JSON.parse(requests[1].options.body).config)===JSON.stringify(candidate),"unknown/false/zero/empty config changed");
ok(requests[1],protectedSnapshot(candidate,5,false));
`)
	frontendPollingRun(t, vm, `
oldSave(candidate);assert(requests.length===2&&storage.has("legacy-mail"),"unverified write cleared browser copy or replayed");
protection=renderProtected();assert(protection.uncertain&&!protection.canSave,"unverified response was accepted");
protection.confirm();protection.confirm();assert(requests.length===3&&!requests[2].options.method,"confirmation did not read first or duplicated");
ok(requests[2],protectedSnapshot({unknown:{models:[],count:0,enabled:false},method:"POST"},5));
`)
	frontendPollingRun(t, vm, `
assert(requests.length===4&&requests[3].url.endsWith("/confirm")&&requests[3].options.method==="POST","confirmation repeated config write");
assert(storage.has("legacy-mail"),"read alone cleared old secret before confirmation");
ok(requests[3],protectedSnapshot(candidate,5,true));
`)
	frontendPollingRun(t, vm, `
protection=renderProtected();assert(!storage.has("legacy-mail")&&!protection.uncertain&&protection.ready,"confirmed migration did not settle");
assert(requests.length===4,"migration contacted provider or retried");unmount();assert(timers.size===0,"protection leaked request deadline");
`)
}

func TestFrontendProtectedSettingsCleanOnlyReviewedCopies(t *testing.T) {
	for _, scope := range []string{"mail", "proxy", "sub2api", "sms"} {
		t.Run(scope, func(t *testing.T) {
			for _, change := range []string{"same", "changed", "new", "read-failure", "lost-reply"} {
				t.Run(change, func(t *testing.T) {
					vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
					if err := vm.Set("integration", scope); err != nil {
						t.Fatal(err)
					}
					if err := vm.Set("concurrentEdit", change); err != nil {
						t.Fatal(err)
					}
					frontendPollingRun(t, vm, protectedSettingsHarness+`
protectedOptions.scope=integration;
protectedOptions.legacyKeys=integration==="sms"?["legacy-sms","legacy-key","legacy-service"]:["legacy-"+integration];
const keys=protectedOptions.legacyKeys,lastKey=keys[keys.length-1],configured={method:"GET"};
if(concurrentEdit!=="new")keys.forEach((key,i)=>storage.set(key,"before-"+i));
const read=window.localStorage.getItem.bind(window.localStorage);
const remove=window.localStorage.removeItem.bind(window.localStorage);
let removed=0;
window.localStorage.removeItem=key=>{removed++;remove(key)};
renderProtected();ok(requests[0],protectedSnapshot(null));
`)
					frontendPollingRun(t, vm, `
renderProtected().save(configured);
if(concurrentEdit==="lost-reply") requests[1].reject(new Error("synthetic"));
else {
 if(concurrentEdit==="changed"||concurrentEdit==="new")storage.set(lastKey,"later-private");
 if(concurrentEdit==="read-failure")window.localStorage.getItem=key=>{if(key===lastKey)throw new Error("denied");return read(key)};
 ok(requests[1],protectedSnapshot(configured,1,true));
}`)
					if change == "lost-reply" {
						frontendPollingRun(t, vm, `renderProtected().confirm();ok(requests[2],protectedSnapshot(configured,1));`)
						frontendPollingRun(t, vm, `storage.set(lastKey,"later-private");ok(requests[3],protectedSnapshot(configured,1,true));`)
					}
					frontendPollingRun(t, vm, `
const protectedState=renderProtected();
assert(protectedState.ready&&protectedState.snapshot.verified&&!protectedState.error,"browser cleanup changed the confirmed service receipt");
assert(requests.filter(r=>r.options.method==="PUT").length===1,"confirmation replayed the settings write");
if(concurrentEdit==="same"){
 assert(removed===keys.length&&!keys.some(key=>storage.has(key))&&!protectedState.migrationRequired,"unchanged browser copy was not cleaned");
}else{
 assert(!removed&&storage.has(lastKey),"another tab's copy was erased after "+concurrentEdit);
 assert(protectedState.migrationRequired&&protectedState.notice.includes("浏览器")&&!protectedState.notice.includes("later-private"),"preserved copy needs a private, actionable warning");
 assert(!JSON.stringify(protectedState).includes("before-")&&!JSON.stringify(protectedState).includes("later-private"),"legacy content entered the public hook state");
}
unmount();`)
				})
			}
		})
	}
}

func TestFrontendProtectedSettingsConflictRequiresExplicitChoice(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
	frontendPollingRun(t, vm, protectedSettingsHarness+`
storage.set("legacy-mail","keep-until-confirmed");renderProtected();ok(requests[0],protectedSnapshot({method:"GET"},1));
`)
	frontendPollingRun(t, vm, `var protection=renderProtected();protection.save({method:"POST"});requests[1].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_CONFLICT",error:"conflict"})});`)
	frontendPollingRun(t, vm, `protection=renderProtected();protection.confirm();ok(requests[2],protectedSnapshot({method:"GET",otherBrowser:true},2));`)
	frontendPollingRun(t, vm, `
protection=renderProtected();assert(requests.length===3&&storage.has("legacy-mail")&&!protection.adopted.config.otherBrowser&&protection.canSave,"conflict auto-adopted or cleared source");
protection.adoptServer();ok(requests[3],protectedSnapshot({method:"GET",otherBrowser:true},2));
`)
	frontendPollingRun(t, vm, `ok(requests[4],protectedSnapshot({method:"GET",otherBrowser:true},2,true));`)
	frontendPollingRun(t, vm, `protection=renderProtected();assert(protection.adopted.explicit&&protection.adopted.config.otherBrowser&&!storage.has("legacy-mail"),"explicit adopt failed");assert(requests.filter(r=>r.options.method==="PUT").length===1,"conflict overwrote another browser");unmount();`)
}

func TestFrontendProtectedSettingsStaleTokenCannotCleanOrCommit(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
	frontendPollingRun(t, vm, protectedSettingsHarness+`
storage.set("legacy-mail","keep-on-stale-write");renderProtected();ok(requests[0],protectedSnapshot(null));
`)
	frontendPollingRun(t, vm, `
var first=renderProtected();first.save({method:"POST"});
protectedOptions={...protectedOptions,token:"B"};renderProtected();protectedOptions={...protectedOptions,token:"A"};renderProtected();
var count=requests.length;first.save({method:"GET"});assert(requests.length===count,"old A-B-A save handler dispatched");
ok(requests[1],protectedSnapshot({method:"POST"},1,true));
`)
	frontendPollingRun(t, vm, `assert(storage.has("legacy-mail")&&!renderProtected().loaded,"stale token response cleared source or published state");unmount();`)
}

func TestFrontendProtectedSettingsCleanupFailureKeepsConfirmedServerResult(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
	frontendPollingRun(t, vm, protectedSettingsHarness+`
storage.set("legacy-mail","copy");renderProtected();ok(requests[0],protectedSnapshot(null));
`)
	frontendPollingRun(t, vm, `var protection=renderProtected();window.localStorage.removeItem=()=>{throw new Error("denied")};protection.save({method:"GET"});ok(requests[1],protectedSnapshot({method:"GET"},1,true));`)
	frontendPollingRun(t, vm, `protection=renderProtected();assert(protection.loaded&&protection.snapshot.verified&&protection.migrationRequired&&protection.ready&&!protection.error&&protection.notice.includes("旧副本"),"browser failure concealed protected commit or claimed cleanup");assert(storage.has("legacy-mail")&&requests.length===2,"cleanup failure replayed server write");unmount();`)
}

const protectedMailHarness = `
function renderMail(){hookCursor=0;const value=Insights.useMailSettings({token:"A",protectedStorage:true,onError:()=>{}});for(const run of effectQueue.splice(0))run();return value;}
function mailSnapshot(config,revision=0,verified=false){return {version:1,scope:"mail",revision,config,credentialPersistence:"plaintext",verified,applied:true};}
`

func TestFrontendProtectedMailSavesOnceAndPreservesDraft(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/mailSettings.js")
	frontendPollingRun(t, vm, protectedMailHarness+`
var mail=renderMail();assert(requests.length===1&&requests[0].url==="/api/integration-settings/mail"&&!requests[0].options.method,"mail bootstrap issued a mutation");
mail.editor.setMailRequestSettingsDraft({method:"GET",url:"",headersText:'{"Draft":"keep"}'});
ok(requests[0],mailSnapshot({method:"GET",url:"",headersText:'{"Server":"saved"}'},1));
`)
	frontendPollingRun(t, vm, `renderMail();mail=renderMail();
assert(mail.editor.mailRequestSettingsDraft.headersText.includes("Draft")&&mail.settings.headersText.includes("Server")&&requests.length===1,"reading saved settings overwrote a draft or submitted a write");
mail.editor.saveMailRequestSettings({preventDefault(){}});mail.editor.saveMailRequestSettings({preventDefault(){}});
assert(requests.length===2&&requests[1].options.method==="PUT","save did not submit one protected write");
var saved=JSON.parse(requests[1].options.body).config;mail.editor.setMailRequestSettingsDraft({...saved,headersText:'{"Newer":"edit"}'});ok(requests[1],mailSnapshot(saved,2,true));`)
	frontendPollingRun(t, vm, `mail=renderMail();assert(mail.settings.headersText.includes("Draft")&&mail.editor.mailRequestSettingsDraft.headersText.includes("Newer")&&mail.dirty,"stored result erased a newer edit");assert(requests.length===2,"mail save required a second application request");unmount();`)
}

func TestFrontendProtectedProxyPreservesEditsMadeDuringSave(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/proxySettings.js")
	frontendPollingRun(t, vm, `
function renderProxy(){hookCursor=0;const value=Insights.useProxySettings({token:"A",protectedStorage:true});for(const run of effectQueue.splice(0))run();return value;}
var proxy=renderProxy();ok(requests[0],{version:1,scope:"proxy",revision:0,config:null,credentialPersistence:"plaintext",verified:false,applied:false});
`)
	frontendPollingRun(t, vm, `proxy=renderProxy();proxy.setDraft("http://first.invalid:8080");proxy=renderProxy();proxy.save(proxy.draft);proxy.setDraft("http://later.invalid:8080");ok(requests[1],{version:1,scope:"proxy",revision:1,config:{url:"http://first.invalid:8080"},credentialPersistence:"plaintext",verified:true,applied:false});`)
	frontendPollingRun(t, vm, `proxy=renderProxy();assert(proxy.value==="http://first.invalid:8080"&&proxy.draft==="http://later.invalid:8080","proxy save overwrote newer draft");unmount();`)
}

func TestFrontendProtectedSub2UnknownApplyNeverRepeatsStorageOrRemoteWork(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, `
function renderSub2(){hookCursor=0;const value=Insights.useSub2ApiSettings({token:"A",enabled:false,activePage:"settings",settingsTab:"sub2api",protectedStorage:true});for(const run of effectQueue.splice(0))run();return value;}
var sub2=renderSub2();ok(requests[0],{version:1,scope:"sub2api",revision:0,config:null,credentialPersistence:"plaintext",verified:false,applied:false});
`)
	frontendPollingRun(t, vm, `sub2=renderSub2();sub2.editor.saveSub2ApiSettings({preventDefault(){}});var saved=JSON.parse(requests[1].options.body).config;ok(requests[1],{version:1,scope:"sub2api",revision:1,config:saved,credentialPersistence:"plaintext",verified:true,applied:false});`)
	frontendPollingRun(t, vm, `assert(requests.length===3&&requests[2].url==="/api/sub2api/monitor"&&JSON.parse(requests[2].options.body).protectedRevision===1,"protected save did not apply separately with its committed revision");requests[2].reject(new Error("lost monitor apply"));`)
	frontendPollingRun(t, vm, `sub2=renderSub2();assert(sub2.verificationRequired&&!sub2.applied&&sub2.protection.snapshot.verified,"unknown apply discarded storage or claimed applied");sub2.editor.applySaved();sub2.editor.saveSub2ApiSettings({preventDefault(){}});assert(requests.length===3,"unknown monitor apply replayed");sub2.editor.verifySub2ApiSettings();`)
	frontendPollingRun(t, vm, `ok(requests[3],{configured:true,enabled:false,baseUrl:"https://synthetic.invalid",groupIds:[],excludedPlanTypes:[],openaiRequestTimezone:"UTC"});`)
	frontendPollingRun(t, vm, `sub2=renderSub2();assert(!sub2.verificationRequired&&!sub2.applied&&sub2.editor.sub2apiSettingsError.includes("持久化"),"readback falsely proved apply durability");assert(requests.filter(r=>r.options.method==="PUT").length===1&&requests.filter(r=>r.url==="/api/sub2api/monitor"&&r.options.method==="POST").length===1,"verification repeated a mutation");unmount();`)
}

func TestFrontendProtectedMailUsesLegacyOnlyWhenServiceHasNoSettings(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/mailSettings.js")
	frontendPollingRun(t, vm, protectedMailHarness+`
var key="chatgpt-onboarding.mail-request-settings-v1";
storage.set(key,JSON.stringify({method:"POST",url:"https://old.synthetic.invalid/mail",headersText:"{}"}));
var mail=renderMail();assert(mail.legacyConfig.method==="POST","legacy configuration unavailable while settings read pending");ok(requests[0],mailSnapshot(null));
`)
	frontendPollingRun(t, vm, `mail=renderMail();assert(mail.legacyConfig.url.includes("old.synthetic")&&requests.length===1,"empty service required migration");
mail.protection.reload();ok(requests[1],mailSnapshot({method:"GET",headersText:'{"Saved":"current"}'},1));`)
	frontendPollingRun(t, vm, `renderMail();mail=renderMail();assert(!mail.legacyConfig&&mail.settings.headersText.includes("Saved")&&storage.has(key),"saved service did not supersede browser fallback");assert(requests.length===2,"reading a later revision issued a write");unmount();`)
}

func TestFrontendProtectedMailConflictKeepsDraftAndAllowsServerChoice(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/mailSettings.js")
	frontendPollingRun(t, vm, protectedMailHarness+`
var firstConfig={method:"GET",headersText:'{"First":"saved"}'},otherConfig={method:"GET",headersText:'{"Other":"saved"}'};
renderMail();ok(requests[0],mailSnapshot(firstConfig,3));`)
	frontendPollingRun(t, vm, `renderMail();var mail=renderMail();mail.editor.setMailRequestSettingsDraft({...firstConfig,headersText:'{"Mine":"changed"}'});mail=renderMail();mail.editor.saveMailRequestSettings({preventDefault(){}});assert(JSON.parse(requests[1].options.body).revision===3,"save omitted revision");requests[1].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_CONFLICT",error:"new revision"})});`)
	frontendPollingRun(t, vm, `mail=renderMail();assert(!mail.protection.uncertain&&mail.protection.verificationRequired&&mail.protection.conflict&&mail.editor.mailRequestSettingsDraft.headersText.includes("Mine"),"conflict erased draft");mail.protection.confirm();ok(requests[2],mailSnapshot(otherConfig,4));`)
	frontendPollingRun(t, vm, `mail=renderMail();assert(requests.length===3&&mail.editor.mailRequestSettingsDraft.headersText.includes("Mine"),"conflict recovery overwrote draft or resubmitted save");mail.protection.adoptServer();ok(requests[3],mailSnapshot(otherConfig,4));`)
	frontendPollingRun(t, vm, `ok(requests[4],mailSnapshot(otherConfig,4,true));`)
	frontendPollingRun(t, vm, `renderMail();mail=renderMail();assert(mail.settings.headersText.includes("Other")&&!mail.dirty&&!mail.protection.conflict,"server version not adopted");assert(requests.filter(r=>r.options.method==="PUT").length===1&&!requests.some(r=>r.url==="/api/mail-request-config"),"conflict recovery resubmitted a save or issued an application request");unmount();`)
}

func TestFrontendProtectedSub2ApplySavedBindsRevisionAndRejectsConflict(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, `
function renderSub2(){hookCursor=0;const value=Insights.useSub2ApiSettings({token:"A",enabled:false,activePage:"settings",settingsTab:"sub2api",protectedStorage:true});for(const run of effectQueue.splice(0))run();return value;}
var config={baseUrl:"https://synthetic.invalid",adminApiKey:"`+fixtureScopedKey+`",groupIds:[]};
storage.delete("chatgpt-onboarding.sub2api-upload-settings-v1");
renderSub2();ok(requests[0],{version:1,scope:"sub2api",revision:7,config,credentialPersistence:"plaintext",verified:false,applied:false});
`)
	frontendPollingRun(t, vm, `renderSub2();var sub2=renderSub2(),staleApply=sub2.editor.applySaved;staleApply();assert(JSON.parse(requests[1].options.body).protectedRevision===7,"Sub2 saved application omitted revision");requests[1].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_CONFLICT",error:"new revision"})});`)
	frontendPollingRun(t, vm, `staleApply();sub2=renderSub2();assert(requests.length===2&&!sub2.ready&&!sub2.applied&&sub2.protection.conflict&&!sub2.verificationRequired,"Sub2 conflict replayed, claimed application, or mixed in monitor durability recovery");unmount();`)
}

func TestFrontendProtectedSub2PassiveReadDoesNotInventDirtyDraft(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, `
function renderSub2(){hookCursor=0;const value=Insights.useSub2ApiSettings({token:"A",enabled:true,activePage:"settings",settingsTab:"sub2api",protectedStorage:true});for(const run of effectQueue.splice(0))run();return value;}
var sub2=renderSub2();sub2.open();sub2=renderSub2();assert(!sub2.dirty,"opening pristine Sub2 settings invented a draft");
`)
	frontendPollingRun(t, vm, `
ok(requests.find(request=>request.url==="/api/integration-settings/sub2api"),{version:1,scope:"sub2api",revision:0,config:null,credentialPersistence:"plaintext",verified:false,applied:false});
ok(requests.find(request=>request.url==="/api/sub2api/monitor"),{configured:true,enabled:false,groupIds:[],excludedPlanTypes:[],openaiRequestTimezone:"UTC"});
`)
	frontendPollingRun(t, vm, `
sub2=renderSub2();assert(!sub2.dirty,"passive monitor read briefly marked an unchanged editor dirty before its synchronization effect");
sub2=renderSub2();sub2.editor.setSub2apiSettingsDraft({...sub2.editor.sub2apiSettingsDraft,baseUrl:"https://edited.invalid"});
sub2=renderSub2();assert(sub2.dirty,"real unsaved edit lost its navigation guard");unmount();
`)
}

func TestFrontendInsightsSuccessfulHTTPDoesNotEraseDurabilityWarning(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, `options={...options,active:false};renderHook(options);`)
	frontendPollingRun(t, vm, `ok(requests[0],config);`)
	frontendPollingRun(t, vm, `var hook=renderHook(options),outcome;hook.saveSettings().then(value=>outcome=value);ok(requests[1],{...config,revision:2,persistenceWarning:"synthetic directory sync uncertain"});`)
	frontendPollingRun(t, vm, `hook=renderHook(options);assert(outcome===false&&hook.uncertain&&hook.verificationRequired&&hook.persistenceWarning,"HTTP success erased durability uncertainty");hook.saveSettings();assert(requests.length===2,"warning automatically retried save");unmount();`)
}
