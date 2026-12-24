package console

import (
	"strings"
	"testing"
)

func TestFrontendSub2SettingsGETSeparatesPublicationFromVerification(t *testing.T) {
	for _, phase := range []string{"ordinary", "pending", "replacement", "missing", "invalid", "conflicting_flags"} {
		t.Run(phase, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
			harness := strings.Replace(sub2GroupSettingsHarness, `storage.delete("chatgpt-onboarding.sub2api-upload-settings-v1");`, `const legacy="chatgpt-onboarding.sub2api-upload-settings-v1";storage.set(legacy,"{}");`, 1)
			harness = strings.Replace(harness, `ok(requests[0],groupSnapshot(stored));`, `
const response={...groupSnapshot(stored),verified:false,applied:phase==="ordinary"};
if(phase==="pending")response.verificationRequired=true;
if(phase==="replacement"||phase==="missing")response.repairRequired=true;
if(phase==="missing"){response.config=null;response.revision=0;}
if(phase==="invalid")response.verificationRequired=null;
if(phase==="conflicting_flags"){response.verificationRequired=true;response.verified=true;}
ok(requests[0],response);`, 1)
			frontendPollingRun(t, vm, `const phase="`+phase+`";`+harness)
			frontendPollingRun(t, vm, `
renderSub2();const first=renderSub2(),protectionState=first.protection;
assert(requests.length===1&&storage.has(legacy),"reading another tab's storage triggered a write");
if(phase==="ordinary")assert(first.ready&&first.applied&&!protectionState.uncertain,"a normal GET was mistaken for a pending save");
else if(phase==="pending"){
 first.editor.applySaved();first.editor.saveSub2ApiSettings({preventDefault(){}});
 assert(!first.ready&&!first.applied&&protectionState.uncertain&&protectionState.verificationRequired&&!protectionState.canSave&&requests.length===1,"a readable pending file allowed application or save");
 first.editor.setSub2apiSettingsDraft(v=>({...v,priority:"7"}));
 renderSub2().protection.confirm();ok(requests[1],response);
}else if(phase==="replacement"||phase==="missing"){
 first.editor.applySaved();protectionState.confirm();
 assert(!first.ready&&!first.applied&&protectionState.repairRequired&&protectionState.canSave&&protectionState.error&&requests.length===1,"rollback allowed use or required an impossible confirmation");
}else assert(!first.ready&&protectionState.readFailed&&!protectionState.canSave,"malformed publication status allowed use");`)
			if phase == "pending" {
				frontendPollingRun(t, vm, `
assert(requests.length===3&&requests[2].url.endsWith("/confirm")&&requests[2].options.body==='{"revision":5}',"explicit verification did not select precisely the saved revision");
ok(requests[2],{...groupSnapshot(stored),applied:true});`)
				frontendPollingRun(t, vm, `
renderSub2();const done=renderSub2();
assert(done.ready&&done.applied&&done.dirty&&done.editor.sub2apiSettingsDraft.priority==="7"&&storage.has(legacy)&&requests.length===3,"confirmation replayed the application or erased this tab's draft or browser copy");`)
			}
			frontendPollingRun(t, vm, `unmount();`)
		})
	}
}

func TestFrontendSub2SettingsRefusedUploadChecksOnlyOriginalSnapshot(t *testing.T) {
	for _, phase := range []string{"current", "newer", "reread", "local", "unavailable"} {
		t.Run(phase, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			frontendPollingRun(t, vm, `
render();appState.setFeatures({protectedIntegrationSettings:true,cpaUpload:true,sub2apiUpload:true});
const phase="`+phase+`",key="chatgpt-onboarding.sub2api-upload-settings-v1",config=JSON.parse(storage.get(key));
const connection=()=>find(render(),"ConfigurationPage").props.connections.sub2api;
const respond=(index,data,status=200)=>requests[index].resolve({ok:status<400,status,json:async()=>data});
const saved={scope:"sub2api",version:1,revision:5,config,credentialPersistence:"plaintext",verified:false,applied:true};
connection().reload();respond(0,phase==="local"?{...saved,revision:0,config:null,applied:false}:saved);`)
			frontendPollingRun(t, vm, `
const before=connection();assert(before.ready,"missing initial proof");
find(render(),"AppShell").props.onNavigate("accounts");
const job={id:"one",email:"one@example.invalid",status:"completed",createdAt:"2026-12-18T10:00:00Z",lastOperationAt:"2026-12-19T10:00:00Z",authorizationMethod:"chatgpt",canDownload:true};
appState.setJobs([job]);appState.setJobSelectionIndex([job]);appState.setUploadTarget("sub2api");
const open=()=>find(render(),"JobRow").props.onUpload();open();
const submit=find(render(),"ManualUploadDialog").props.onSubmit;submit();submit();
assert(requests.length===2&&requests[1].url==="/api/sub2api/upload"&&requests[1].options.headers["X-Sub2API-Revision"]===(phase==="local"?"0":"5"),"initial command duplicated or unbound");
if(phase==="newer"||phase==="reread"){before.reload();respond(2,{...saved,revision:phase==="newer"?6:5});}`)
			frontendPollingRun(t, vm, `
render();
respond(1,{code:phase==="unavailable"?"SETTINGS_UNAVAILABLE":"SETTINGS_UNCERTAIN",outcome:"failed",uncertain:false,verified:false,applied:false,error:"连接待核实，本次未提交"},503);`)
			frontendPollingRun(t, vm, `
const previousRead=phase==="newer"||phase==="reread";
const feedback=content(render());submit();
assert(feedback.includes("本次未提交")&&!feedback.includes("同步结果待核实")&&requests.filter(r=>r.url.endsWith("/upload")).length===1,"a refused operation became an unknown upload or replayed");
open();const next=find(render(),"ManualUploadDialog");
assert(next.props.targets.sub2api.ready===previousRead,"a stale refusal invalidated the current version or the pending version remained usable");
next.props.onClose();find(render(),"AppShell").props.onNavigate("settings");
const rejected=connection();
if(previousRead)assert(rejected.ready&&!rejected.verificationRequired&&!rejected.readFailed,"stale refusal overwrote a later read");
else if(phase==="unavailable")assert(!rejected.ready&&rejected.readFailed&&!rejected.uncertain,"unavailable storage confused with pending confirmation");
else{
 assert(!rejected.ready&&rejected.verificationRequired&&rejected.uncertain&&!rejected.canSave,"authorization of the original storage snapshot survived rejection");
 rejected.confirm();rejected.confirm();
 assert(requests.length===3&&requests[2].url.endsWith("/integration-settings/sub2api")&&!requests[2].options.method,"recovery did not start with a single read");
 respond(2,phase==="local"?{...saved,revision:0,config:null,applied:false,repairRequired:true}:{...saved,applied:false,verificationRequired:true});
}`)
			frontendPollingRun(t, vm, `
if(phase==="current"){
 assert(requests.length===4&&requests[3].url.endsWith("/confirm")&&requests[3].options.body==='{"revision":5}',"failed admission confirmed the wrong generation");
 respond(3,{...saved,verified:true});
}else if(phase==="local")assert(requests.length===3&&connection().repairRequired&&connection().canSave&&!connection().ready,"the missing original allowed legacy fallback or a confirmation of revision zero");`)
			frontendPollingRun(t, vm, `
if(phase==="current")assert(connection().ready&&storage.has(key)&&requests.length===4,"confirmed storage still blocked or removed this tab's copy");
assert(requests.filter(r=>r.url.endsWith("/upload")).length===1&&!requests.some(r=>r.options.method==="PUT"||r.url==="/api/sub2api/monitor"),"checking storage repeated an unrelated operation");`)
		})
	}
}

func TestFrontendSub2SettingsUnavailableApplicationRechecksSavedVersion(t *testing.T) {
	for _, outcome := range []string{"failed", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
			frontendPollingRun(t, vm, sub2StoredRead)
			frontendPollingRun(t, vm, `
renderSub2();const outcome="`+outcome+`",first=renderSub2();
first.editor.applySaved();
requests[1].resolve({ok:false,status:503,json:async()=>({code:"SETTINGS_UNAVAILABLE",outcome,uncertain:outcome==="unknown",verified:false,applied:false,error:"存储不可用"})});`)
			frontendPollingRun(t, vm, `
const blocked=renderSub2();
first.editor.applySaved();blocked.editor.applySaved();blocked.editor.saveSub2ApiSettings({preventDefault(){}});
assert(!blocked.ready&&!blocked.applied&&requests.length===2,"a failed application authorized a new write");
if(outcome==="unknown")assert(blocked.verificationRequired&&!blocked.protection.readFailed,"ambiguous runtime outcome became a mere storage read failure");
else{
 assert(blocked.protection.readFailed&&!blocked.protection.uncertain&&!blocked.verificationRequired,"known storage failure lost its readback path");
 blocked.protection.reload();ok(requests[2],{...groupSnapshot(stored),verified:false});
}`)
			frontendPollingRun(t, vm, `
if(outcome==="failed"){
 const fresh=renderSub2();assert(fresh.ready&&fresh.applyPending&&fresh.editor.applyOnly&&requests.length===3,"private readback replayed a write or did not release the reviewed version");
 fresh.editor.applySaved();assert(requests.length===4&&requests[3].options.body==='{"protectedRevision":5}',"explicit retry did not bind the reviewed version");
}
unmount();`)
		})
	}
}
