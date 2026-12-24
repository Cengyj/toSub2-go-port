package console

import (
	"strings"
	"testing"
)

func TestFrontendSub2ApiKeyFollowsOnlyItsDestination(t *testing.T) {
	setup, _, _ := strings.Cut(sub2GroupSettingsHarness, "renderSub2();ok(requests[0]")
	for _, mode := range []string{"protected", "legacy"} {
		for _, action := range []string{"read", "save"} {
			t.Run(mode+"/"+action, func(t *testing.T) {
				vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
				frontendPollingRun(t, vm, setup+`
const secure=settingsOptions.protectedStorage="`+mode+`"==="protected";
const legacy="chatgpt-onboarding.sub2api-upload-settings-v1";
stored={...stored,apiKey:stored.adminApiKey,extension:{auto:false,quota:0}};
if(!secure)storage.set(legacy,JSON.stringify(stored));
renderSub2();
if(secure)ok(requests[0],{...groupSnapshot(stored),applied:true});`)
				frontendPollingRun(t, vm, `
renderSub2(); renderSub2().open();
const editor=()=>renderSub2().editor, previous=editor(), count=requests.length, before=storage.get(legacy);
const edit=patch=>editor().setSub2apiSettingsDraft(d=>({...d,...patch}));
const read="`+action+`"==="read", submit={preventDefault(){}};
function dispatch(form){if(read)form.loadSub2ApiOptions();else form.saveSub2ApiSettings(submit);}
const next="https://replacement.synthetic.invalid", replacement="`+rotatedScopedKey+`";`)
				for _, destination := range []string{"next", `""`, `stored.baseUrl+"/other"`, `"http://synthetic.invalid"`, `stored.baseUrl+":444"`, "next"} {
					frontendPollingRun(t, vm, `
edit({baseUrl:`+destination+`});edit({priority:"3"});
dispatch(previous);dispatch(editor());`)
					frontendPollingRun(t, vm, `
assert(requests.length===count&&storage.get(legacy)===before,"address-only edit reused a previous destination's key");
assert(!editor().sub2apiSettingsDraft.adminApiKey&&editor().sub2apiKeyNotice,"misleading prefilled key or missing explanation after a destination change");`)
				}
				frontendPollingRun(t, vm, `
edit({baseUrl:"  HTTPS://synthetic.invalid///#  "});
assert(editor().sub2apiSettingsDraft.adminApiKey===stored.adminApiKey&&!editor().sub2apiKeyNotice,"return to the equivalent destination lost its original key");
edit({baseUrl:next});edit({adminApiKey:replacement});
const current=editor();dispatch(current);`)
				frontendPollingRun(t, vm, `
assert(requests.length===count+1,"explicit replacement key did not release the current destination");
const request=requests.at(-1),sent=JSON.parse(request.options.body).config;
assert(request.url===(read?"/api/sub2api/options":secure?"/api/integration-settings/sub2api":"/api/sub2api/monitor")&&sent.baseUrl===next&&sent.adminApiKey===replacement,"request did not bind the newly entered key to its address");
assert(!request.options.body.includes(stored.adminApiKey)&&current.sub2apiSettingsDraft.groupIds.join()==="3,2","request retained a stale key or lost the selected groups");
if(!read){
 assert(sent.extension.auto===false&&sent.extension.quota===0,"key replacement discarded unrelated extensions");
 ok(request,secure?{...groupSnapshot(sent,6),applied:true}:{configured:true});
}`)
				frontendPollingRun(t, vm, `
if(!read){
 const saved=renderSub2().settings;
 assert(saved.baseUrl===next&&saved.adminApiKey===replacement&&!saved.apiKey,"accepted connection retained the previous key alias");
 const local=storage.get(legacy)||"";
 assert(!local.includes(stored.adminApiKey)&&!local.includes(replacement),"legacy storage retained a key");
}
unmount();`)
			})
		}
	}
}

func TestFrontendSub2ApiFirstTypedKeyBindsBeforeTheFirstRequest(t *testing.T) {
	setup, _, _ := strings.Cut(sub2GroupSettingsHarness, "renderSub2();ok(requests[0]")
	for _, action := range []string{"read", "save"} {
		t.Run(action, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
			frontendPollingRun(t, vm, setup+`
settingsOptions.protectedStorage=false;
renderSub2().open();
const editor=()=>renderSub2().editor;
const edit=patch=>editor().setSub2apiSettingsDraft(d=>({...d,...patch}));
const read="`+action+`"==="read", submit={preventDefault(){}};
edit({adminApiKey:stored.adminApiKey});
for(const baseUrl of ["h","https://","https://synthetic",stored.baseUrl])edit({baseUrl});
if(read)editor().loadSub2ApiOptions();else editor().saveSub2ApiSettings(submit);`)
			frontendPollingRun(t, vm, `
const sent=JSON.parse(requests[0].options.body).config;
assert(requests.length===1&&sent.baseUrl===stored.baseUrl&&sent.adminApiKey===stored.adminApiKey,"typing the address after the first key prevented explicit use");
const next="https://new.synthetic.invalid";edit({baseUrl:next});
assert(editor().sub2apiKeyNotice&&!editor().sub2apiSettingsDraft.adminApiKey,"in-flight first use left the key available after switching");
requests[0].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_BUSY",outcome:"failed",uncertain:false})});`)
			frontendPollingRun(t, vm, `
editor().loadSub2ApiOptions();editor().saveSub2ApiSettings(submit);`)
			frontendPollingRun(t, vm, `
assert(requests.length===1,"a previous refusal released the key to a new destination");
// A deliberate paste into the now-empty input can even use the same value.
edit({adminApiKey:stored.adminApiKey});editor().loadSub2ApiOptions();`)
			frontendPollingRun(t, vm, `
assert(requests.length===2&&JSON.parse(requests[1].options.body).config.baseUrl===next&&!editor().sub2apiKeyNotice,"explicit re-entry did not enable the selected destination");
unmount();`)
		})
	}
}

func TestFrontendSub2ApiApplySavedDoesNotRebindDraftKey(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, `
renderSub2();renderSub2().open();
const editor=()=>renderSub2().editor;
editor().setSub2apiSettingsDraft(d=>({...d,baseUrl:"https://other.synthetic.invalid"}));
editor().applySaved();
assert(requests.length===2&&requests[1].options.body==='{"protectedRevision":5}',"pending application read the edited connection");
ok(requests[1],{protectedRevision:5,applied:true,configured:true,enabled:false,baseUrl:stored.baseUrl,groupIds:[3,2],excludedPlanTypes:[],openaiRequestTimezone:"America/Los_Angeles"});`)
	frontendPollingRun(t, vm, `
renderSub2();assert(renderSub2().applied&&editor().sub2apiKeyNotice,"applying the protected version overwrote the draft key guard");
editor().loadSub2ApiOptions();editor().saveSub2ApiSettings({preventDefault(){}});`)
	frontendPollingRun(t, vm, `
assert(requests.length===2&&renderSub2().dirty,"saved application let a draft inherit the confirmed key");
editor().setSub2apiSettingsDraft(d=>({...d,baseUrl:stored.baseUrl}));
assert(!renderSub2().dirty&&editor().sub2apiSettingsDraft.adminApiKey===stored.adminApiKey,"return to the saved destination did not restore the original form");
unmount();`)
}

func TestFrontendSub2ApiKeyNoticeOnlyBlocksDraftActions(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "SettingsDialogs")
	frontendPollingRun(t, vm, `
const draft={baseUrl:"https://new.synthetic.invalid",adminApiKey:"",groupIds:[]};
function view(sub2apiKeyNotice){
 return RepairUI.Sub2ApiSettingsDialog({inline:true,token:"synthetic",features:{},sub2apiSettingsDraft:draft,sub2apiGroups:[],sub2apiProxies:[],sub2apiKeyNotice});
}
const message="请重新填写此地址的受限管理员 API Key",blocked=view(message),ready=view("");
assert(content(blocked).includes(message)&&!findButton(blocked,"取消").props.disabled,"destination change gave no explanation or blocked cancellation");
for(const label of ["读取配置","保存配置"])assert(findButton(blocked,label).props.disabled&&!findButton(ready,label).props.disabled,"key notice did not control both draft actions");
`)
}
