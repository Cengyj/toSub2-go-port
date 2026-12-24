package console

import (
	"strings"
	"testing"
)

func TestFrontendSettingsDiscardRetiresEditorCallbacks(t *testing.T) {
	for _, scope := range []string{"sub2api", "mail", "sms"} {
		for _, mode := range []string{"protected", "browser"} {
			t.Run(scope+"/"+mode, func(t *testing.T) {
				vm := frontendInsightsVM(t, "hooks/"+scope+"Settings.js")
				harness := protectedEditorHarness
				if mode == "browser" {
					harness = strings.NewReplacer("protectedStorage:true", "protectedStorage:false", "protectedIntegrationSettings:true", "protectedIntegrationSettings:false").Replace(harness)
				}
				frontendPollingRun(t, vm, `const scope="`+scope+`";`+harness+`
const secure=editorOptions.protectedStorage;
if(secure)ok(requests[0],snapshot(form.value("1"),1));`)
				frontendPollingRun(t, vm, `
renderEditor();renderEditor().open();edit("2");
const abandoned=renderEditor(),before=requests.length,legacy=storage.get(key);
abandoned.close();form.save(abandoned);
assert(requests.length===before&&storage.get(key)===legacy,"an old form submitted after closing");
renderEditor().open();form.save(abandoned);form.edit(abandoned,form.value("4"));abandoned.close();
if(scope==="sub2api"){abandoned.editor.applySaved();abandoned.editor.loadSub2ApiOptions();}
const fresh=renderEditor();
assert(fresh.isOpen&&form.read(form.draft(fresh))===(secure?"1":"9")&&!fresh.dirty,"old callbacks changed a reopened draft");
assert(requests.length===before&&storage.get(key)===legacy,"old editor sent a command after reopening");
edit("3");form.save(renderEditor());
if(secure)assert(requests.length===before+1&&form.read(JSON.parse(requests.at(-1).options.body).config)==="3","new protected draft could not be saved");
else if(scope==="sms")assert(form.read(JSON.parse(storage.get(key)))==="3","current browser draft could not be saved");
else assert(requests.length===before+1&&requests.at(-1).options.method==="POST","current local application did not resume");
unmount();`)
			})
		}
	}
}

func TestFrontendSub2SettingsBusyDuringIndependentPolicyPoll(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, `
renderSub2();renderSub2().open();renderSub2().editor.setSub2ApiGroupChecked("3",false);
const submit={preventDefault(){}};
settingsOptions.enabled=true;renderSub2().editor.saveSub2ApiSettings(submit);`)
	frontendPollingRun(t, vm, `
const put=requests.find(r=>r.options.method==="PUT"),read=requests.find(r=>r.url==="/api/sub2api/monitor"&&!r.options.method);
assert(put&&read&&requests.length===3,"expected a passive read while PUT was pending");
const sent=JSON.parse(put.options.body).config;
ok(read,{configured:true,enabled:true,baseUrl:stored.baseUrl,groupIds:[3,2],excludedPlanTypes:["team"],openaiRequestTimezone:"UTC"});`)
	frontendPollingRun(t, vm, `
renderSub2();const observed=renderSub2();
assert(observed.settings.monitorEnabled&&observed.settings.excludedPlanTypes.join()==="team"&&observed.settings.openaiRequestTimezone===sent.openaiRequestTimezone,"policy poll replaced connection timezone or lost independent flags");
ok(put,groupSnapshot(sent,6));`)
	frontendPollingRun(t, vm, `
requests[3].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_BUSY",outcome:"failed",uncertain:false,error:"占用"})});`)
	frontendPollingRun(t, vm, `
renderSub2().close();renderSub2().open();const fresh=renderSub2();
fresh.editor.saveSub2ApiSettings(submit);
assert(!fresh.dirty&&fresh.applyPending&&fresh.editor.applyOnly&&requests.length===4,"independent policy flags created a draft or repeated PUT after a busy application");
assert(fresh.settings.monitorEnabled&&fresh.settings.excludedPlanTypes.join()==="team"&&fresh.settings.openaiRequestTimezone===sent.openaiRequestTimezone,"saved connection displaced the independent policy");
fresh.editor.applySaved();fresh.editor.applySaved();
assert(requests.length===5&&requests[4].options.body==='{"protectedRevision":6}',"retry did not select just the saved generation");
ok(requests[4],{configured:true,applied:true,protectedRevision:6,enabled:true,baseUrl:stored.baseUrl,groupIds:[2],excludedPlanTypes:["team"],openaiRequestTimezone:sent.openaiRequestTimezone});`)
	frontendPollingRun(t, vm, `
assert(renderSub2().applied&&requests.filter(r=>r.options.method==="PUT").length===1,"application was lost or repeated storage");unmount();`)
}

// The production GET returns verified=false. A protected PUT or explicit
// confirmation supplies the stronger durability receipt for browser cleanup.
var sub2StoredRead = strings.Replace(sub2GroupSettingsHarness, "ok(requests[0],groupSnapshot(stored));", "ok(requests[0],{...groupSnapshot(stored),verified:false});", 1)

func TestFrontendSub2SettingsUnappliedGETDoesNotResaveConnection(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2StoredRead)
	frontendPollingRun(t, vm, `
renderSub2();renderSub2().open();
const submit={preventDefault(){}},fresh=renderSub2();
fresh.editor.saveSub2ApiSettings(submit);
assert(fresh.editor.applyOnly&&requests.length===1,"ordinary GET allowed a repeated PUT for the same saved connection");
const draft=fresh.editor.sub2apiSettingsDraft;
for(const patch of [{baseUrl:stored.baseUrl+"/"},{priority:0},{groupIds:[3,2]},{excludedPlanTypes:["team"],monitorEnabled:true}]){
  renderSub2().editor.setSub2apiSettingsDraft({...draft,...patch});
  const same=renderSub2();same.editor.saveSub2ApiSettings(submit);
  assert(same.editor.applyOnly&&requests.length===1,"equivalent value required a fresh PUT");
}
for(const patch of [{baseUrl:"https://other.synthetic.invalid"},{adminApiKey:""},{groupIds:["2","3"]},{proxyId:"1"},{concurrency:"0"},{loadFactor:"3"},{priority:""},{openaiRequestTimezone:"UTC"},{modelWhitelist:"test"},{codexFingerprintMode:"off"}]){
  // Start each independent edit at the original target with its key visible.
  renderSub2().editor.setSub2apiSettingsDraft({...draft});
  renderSub2().editor.setSub2apiSettingsDraft({...draft,...patch});
  const changed=renderSub2();assert(changed.dirty&&!changed.editor.applyOnly,"a connection edit was mistaken for an independent policy");
}
renderSub2().editor.saveSub2ApiSettings(submit);
assert(requests.length===2&&requests[1].options.method==="PUT"&&JSON.parse(requests[1].options.body).revision===5,"explicit connection change could not be saved");unmount();`)
}

func TestFrontendSub2SettingsUncertainStoredApplicationVerifiesOriginalGeneration(t *testing.T) {
	for _, phase := range []string{"same", "changed", "superseded", "after_put"} {
		t.Run(phase, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
			harness := strings.Replace(sub2StoredRead, `storage.delete("chatgpt-onboarding.sub2api-upload-settings-v1");`, `const legacy="chatgpt-onboarding.sub2api-upload-settings-v1";storage.set(legacy,"{}");`, 1)
			frontendPollingRun(t, vm, `const phase="`+phase+`";`+harness)
			frontendPollingRun(t, vm, `
renderSub2();renderSub2().open();
const submit={preventDefault(){}};
let expected=stored,revision=5;
if(phase==="after_put"){
 renderSub2().editor.setSub2ApiGroupChecked("3",false);renderSub2().editor.saveSub2ApiSettings(submit);
 expected=JSON.parse(requests[1].options.body).config;revision=6;ok(requests[1],groupSnapshot(expected,revision));
}else renderSub2().editor.applySaved();`)
			frontendPollingRun(t, vm, `
const application=requests.at(-1);
assert(application.url==="/api/sub2api/monitor"&&application.options.body===JSON.stringify({protectedRevision:revision}),"application selected the wrong version");
renderSub2().editor.setSub2apiSettingsDraft(current=>({...current,priority:"7"}));
if(phase==="superseded"){renderSub2().protection.reload();ok(requests.at(-1),groupSnapshot({...stored,priority:"9"},6));}`)
			frontendPollingRun(t, vm, `
renderSub2();
const count=requests.length;
application.resolve({ok:false,status:503,json:async()=>({code:"SETTINGS_UNCERTAIN",outcome:"unknown",uncertain:true,verified:false,applied:false,error:"待核实"})});`)
			if phase == "superseded" {
				frontendPollingRun(t, vm, `
const latest=renderSub2();
assert(!latest.verificationRequired&&!latest.protection.verificationRequired&&latest.protection.snapshot.revision===6&&latest.dirty&&requests.length===count,"late failure claimed a newer generation");unmount();`)
				return
			}
			frontendPollingRun(t, vm, `
const blocked=renderSub2();
blocked.editor.applySaved();blocked.editor.saveSub2ApiSettings(submit);blocked.editor.verifySub2ApiSettings();
assert(requests.length===count&&!blocked.verificationRequired&&blocked.protection.verificationRequired&&blocked.protection.uncertain&&!blocked.protection.canSave,"protected readback was conflated with runtime state or automatically retried");
blocked.protection.confirm();blocked.protection.confirm();
assert(requests.length===count+1&&requests.at(-1).url==="/api/integration-settings/sub2api"&&!requests.at(-1).options.method,"missing explicit check of protected storage");
ok(requests.at(-1),{...groupSnapshot(expected,phase==="changed"?revision+1:revision),verified:false});`)
			if phase == "changed" {
				frontendPollingRun(t, vm, `
const changed=renderSub2();
assert(changed.protection.conflict&&!changed.protection.verificationRequired&&changed.dirty&&storage.has(legacy)&&requests.length===count+1,"confirmed another generation or removed the browser copy");unmount();`)
				return
			}
			frontendPollingRun(t, vm, `
const check=requests.at(-1);
assert(requests.length===count+2&&check.url==="/api/integration-settings/sub2api/confirm"&&check.options.body===JSON.stringify({revision}),"readback did not confirm the reviewed version exactly once");
ok(check,groupSnapshot(expected,revision));`)
			frontendPollingRun(t, vm, `
renderSub2();const fresh=renderSub2();
assert(!fresh.protection.uncertain&&fresh.applyPending&&fresh.dirty&&fresh.editor.sub2apiSettingsDraft.priority==="7"&&requests.length===count+2,"confirmation lost an edit, auto-applied or failed to release the saved version");
assert(storage.has(legacy)===(phase!=="after_put"),"checking application durability removed a separate browser copy");
fresh.editor.applySaved();fresh.editor.applySaved();
assert(requests.length===count+3&&requests.at(-1).options.body===JSON.stringify({protectedRevision:revision}),"retry rewrote storage or applied the draft");
ok(requests.at(-1),{configured:true,applied:true,protectedRevision:revision,enabled:false,baseUrl:expected.baseUrl,groupIds:expected.groupIds,excludedPlanTypes:[],openaiRequestTimezone:"America/Los_Angeles"});`)
			frontendPollingRun(t, vm, `
const done=renderSub2();assert(done.applied&&done.dirty&&done.editor.sub2apiSettingsDraft.priority==="7","explicit retry lost an independent draft");unmount();`)
		})
	}
}

// An older protected document restored from backup can still be read.
// Confirm rejects it even if the file has not changed since this page opened.
func TestFrontendSub2SettingsRejectedConfirmationRequiresNewDecision(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2StoredRead)
	frontendPollingRun(t, vm, `
renderSub2();renderSub2().editor.applySaved();
requests[1].resolve({ok:false,status:503,json:async()=>({code:"SETTINGS_UNCERTAIN",uncertain:true,outcome:"unknown",applied:false,verified:false})});`)
	frontendPollingRun(t, vm, `
const saved={...groupSnapshot(stored),verified:false};
renderSub2().protection.confirm();ok(requests[2],saved);`)
	frontendPollingRun(t, vm, `
assert(requests[3].url.endsWith("/confirm"),"missing explicit durability check");
requests[3].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_CONFLICT",outcome:"failed",uncertain:false,applied:false,verified:false})});`)
	frontendPollingRun(t, vm, `
const rejected=renderSub2(),submit={preventDefault(){}};
rejected.editor.applySaved();rejected.editor.saveSub2ApiSettings(submit);
assert(rejected.protection.conflict&&rejected.protection.verificationRequired&&!rejected.protection.uncertain&&requests.length===4,"rejected generation became writable before rereading");
rejected.protection.confirm();ok(requests[4],{...saved});`)
	frontendPollingRun(t, vm, `
const reviewed=renderSub2();rejected.protection.confirm();rejected.editor.saveSub2ApiSettings(submit);
assert(requests.length===5&&reviewed.protection.conflict&&reviewed.protection.canSave&&!reviewed.protection.verificationRequired,"rereading automatically repeated the rejected confirmation");
reviewed.editor.saveSub2ApiSettings(submit);reviewed.editor.saveSub2ApiSettings(submit);
assert(requests.length===6&&requests[5].options.method==="PUT"&&JSON.parse(requests[5].options.body).revision===5,"explicit restoration did not bind the reviewed generation");unmount();`)
}

func TestFrontendSub2SettingsExplicitRepairAfterInvalidStoredOptions(t *testing.T) {
	for _, phase := range []string{"invalid", "uncertain", "busy"} {
		t.Run(phase, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
			frontendPollingRun(t, vm, strings.Replace(sub2StoredRead, `priority:"0"`, `priority:"0",codexFingerprintMode:"outdated"`, 1))
			frontendPollingRun(t, vm, `
renderSub2();const phase="`+phase+`",first=renderSub2(),submit={preventDefault(){}};
first.editor.saveSub2ApiSettings(submit);
assert(first.editor.applyOnly&&requests.length===1&&first.editor.sub2apiSettingsDraft.codexFingerprintMode==="session","normalization alone triggered a replacement");
first.editor.applySaved();requests[1].resolve({ok:false,status:phase==="busy"?409:400,json:async()=>({code:phase==="busy"?"SETTINGS_BUSY":"SETTINGS_INVALID",outcome:"failed",uncertain:phase==="uncertain",verified:false,applied:false})});`)
			frontendPollingRun(t, vm, `
const rejected=renderSub2();
if(phase==="invalid"){
 rejected.editor.applySaved();
 assert(!rejected.ready&&rejected.protection.repairRequired&&rejected.protection.error&&rejected.protection.canSave&&requests.length===2,"invalid saved options remained usable or repair unavailable");
 rejected.protection.reload();ok(requests[2],{...groupSnapshot(stored),verified:false});
}`)
			frontendPollingRun(t, vm, `
const current=renderSub2();current.editor.saveSub2ApiSettings(submit);current.editor.saveSub2ApiSettings(submit);
if(phase==="invalid"){
 assert(!current.ready&&current.protection.repairRequired&&requests.length===4&&requests[3].options.method==="PUT","invalid saved options could not be explicitly repaired");
 const body=JSON.parse(requests[3].options.body);
 assert(body.revision===5&&body.config.codexFingerprintMode==="session"&&body.config.priority==="0","repair changed the wrong attributes");
 ok(requests[3],{...groupSnapshot(body.config,6),applied:true});
}else assert(!current.protection.repairRequired&&requests.length===2,"unknown or busy application allowed another PUT");`)
			frontendPollingRun(t, vm, `
if(phase==="invalid"){
 const repaired=renderSub2();assert(repaired.ready&&repaired.applied&&!repaired.protection.repairRequired&&requests.length===4,"confirmed repair did not release the connection or repeated the application");
}
unmount();`)
		})
	}
}

func TestFrontendSub2SettingsLaterReadSupersedesApplication(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2StoredRead)
	frontendPollingRun(t, vm, sub2AppliedReceipt+`
renderSub2();renderSub2().editor.applySaved();ok(requests[1],appliedReceipt);`)
	frontendPollingRun(t, vm, `
const applied=renderSub2();
assert(applied.applied&&!applied.applyPending,"successful application was not published");
applied.protection.reload();ok(requests[2],{...groupSnapshot(stored),verified:false,applied:false});`)
	frontendPollingRun(t, vm, `
const latest=renderSub2();
assert(!latest.applied&&latest.applyPending&&latest.editor.applyOnly&&!latest.dirty&&requests.length===3,"an earlier receipt overrode a fresh runtime comparison of the same revision");unmount();`)
}

func TestFrontendLegacyProxySaveRequiresCurrentDraft(t *testing.T) {
	for _, phase := range []string{"clear", "discard", "roundtrip"} {
		t.Run(phase, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/proxySettings.js")
			frontendPollingRun(t, vm, `const scope="proxy",phase="`+phase+`";`+strings.Replace(protectedEditorHarness, "protectedStorage:true", "protectedStorage:false", 1)+`
edit("1");const abandoned=renderEditor();
if(phase==="clear"){storage.delete(key);abandoned.clear();}
else{abandoned.setDraft(abandoned.value);if(phase==="roundtrip")abandoned.setDraft(abandoned.draft);}
let writes=0;
const persist=window.localStorage.setItem.bind(window.localStorage);
window.localStorage.setItem=(key,value)=>{writes++;persist(key,value);};
const before=renderEditor();
abandoned.save(abandoned.draft);
if(phase==="clear")abandoned.setDraft(abandoned.draft);
const latest=renderEditor();
assert(writes===0&&before.value===latest.value&&before.draft===latest.draft&&storage.has(key)===(phase!=="clear"),"stale proxy button wrote browser storage or restored a discarded draft");
edit("2");const confirmed=renderEditor();
assert(confirmed.save(confirmed.draft)===true&&renderEditor().value===confirmed.draft&&storage.get(key)===confirmed.draft&&writes===1&&requests.length===0,"current browser proxy did not save locally exactly once");unmount();`)
		})
	}
}
