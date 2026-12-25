package console

import "testing"

func TestFrontendSub2ApiGroupPickerShowsEverySelectedID(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "sub2api-group-picker")
	frontendPollingRun(t, vm, `
var selected=["3","2"], changes=0, toggles=[];
function picker(groups=[{id:2,name:"codex"}],loaded=true){
  return RepairUI.Sub2ApiGroupPicker({groups,selected,loaded,
    onToggle(id,checked){toggles.push({id,checked});selected=checked?[...new Set([...selected,id])]:selected.filter(value=>value!==id);},
    onChange(value){changes++;selected=value;}});
}
function boxes(tree){const rows=[];function visit(node){if(!node||typeof node!=="object")return;if(node.type==="input"&&node.props.type==="checkbox")rows.push(node);for(const child of Array.isArray(node)?node:node.props?.children||[])visit(child);}visit(tree);return rows;}
var tree=picker();
assert(boxes(tree).length===2&&boxes(tree).every(node=>node.props.checked),"missing remote option hid a selected group");
assert(content(tree).includes("codex")&&content(tree).includes("号池 #3")&&content(tree).includes("当前列表未返回"),"unlisted group had no visible identity or honest source status");
assert(content(tree).includes("已选 2 个")&&changes===0&&toggles.length===0&&requests.length===0,"render changed selection or disagreed with visible count");
findMatching(tree,node=>node.type==="input"&&node.props["aria-label"]==="号池 #3").props.onChange({target:{checked:false}});
tree=picker();assert(selected.join() === "2"&&boxes(tree).length===1&&content(tree).includes("已选 1 个"),"explicit uncheck did not remove the missing selected ID");
assert(toggles.length===1&&toggles[0].id==="3"&&!toggles[0].checked,"uncheck used the wrong group identity");
selected=["3"];tree=picker();findButton(tree,"全选").props.onClick();
assert(selected.join() === "3,2","select all silently removed an unavailable selected group");
tree=picker();assert(findButton(tree,"全选").props.disabled,"all available options already selected but select-all remained active");
findButton(tree,"清空").props.onClick();tree=picker();
assert(selected.length===0&&boxes(tree).every(node=>!node.props.checked)&&findButton(tree,"清空").props.disabled,"explicit clear did not clear every selection");
selected=["3","2"];tree=picker([],false);
assert(boxes(tree).length===2&&content(tree).includes("名称待读取")&&!content(tree).includes("当前列表未返回"),"unread options hid saved groups or falsely asserted they were absent");
tree=picker([],true);assert(boxes(tree).length===2&&content(tree).includes("当前列表未返回"),"empty option list concealed saved selection");
selected=["2","2"];tree=picker([{id:2,name:"codex"},{id:2,name:"codex"}]);
assert(boxes(tree).length===1&&content(tree).includes("已选 1 个"),"duplicate identities inflated the displayed count");
`)
}

const sub2GroupSettingsSetup = `
// React preserves setter identity across renders. The generic component stub
// does not, so stabilize it here to exercise an in-flight read across edits.
React.useState=function(initial){const id=hookCursor++;if(!hookSlots[id])hookSlots[id]={value:typeof initial==="function"?initial():initial};const slot=hookSlots[id];if(!slot.setter)slot.setter=value=>{slot.value=typeof value==="function"?value(slot.value):value;};return [slot.value,slot.setter];};
storage.delete("chatgpt-onboarding.sub2api-upload-settings-v1");
var settingsOptions={token:"A",enabled:false,activePage:"settings",settingsTab:"sub2api"};
function renderSub2(){hookCursor=0;const value=Insights.useSub2ApiSettings(settingsOptions);for(const run of effectQueue.splice(0))run();return value;}
function groupSnapshot(config,revision=5){return {version:1,scope:"sub2api",revision,config,credentialPersistence:"plaintext",verified:true,applied:false};}
var stored={baseUrl:"https://synthetic.invalid",adminApiKey:"` + fixtureScopedKey + `",groupIds:["3","2"],concurrency:"6",priority:"0"};
`

const sub2GroupSettingsHarness = sub2GroupSettingsSetup + `renderSub2();ok(requests[0],groupSnapshot(stored));`

func TestFrontendSub2ApiOptionsPreserveMissingGroupsUntilExplicitSave(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, `renderSub2();var sub2=renderSub2();assert(sub2.editor.sub2apiSettingsDraft.groupIds.join()==="3,2","protected selection did not load");sub2.editor.loadSub2ApiOptions();`)
	frontendPollingRun(t, vm, `assert(requests.length===2&&requests[1].url==="/api/sub2api/options","options read submitted a configuration write");ok(requests[1],{groups:[{id:2,name:"codex"}],proxies:[]});`)
	frontendPollingRun(t, vm, `
sub2=renderSub2();assert(sub2.editor.sub2apiGroupsLoaded&&sub2.editor.sub2apiGroups.length===1,"successful options response did not settle");
assert(sub2.editor.sub2apiSettingsDraft.groupIds.join()==="3,2"&&sub2.settings.groupIds.join()==="3,2"&&!sub2.dirty&&requests.length===2,"options read silently pruned or saved a selected group");
sub2.editor.setSub2ApiGroupChecked("3",false);sub2=renderSub2();assert(sub2.dirty&&sub2.editor.sub2apiSettingsDraft.groupIds.join()==="2"&&sub2.settings.groupIds.join()==="3,2","uncheck bypassed the explicit save boundary");
sub2.editor.saveSub2ApiSettings({preventDefault(){}});
assert(requests.length===3&&requests[2].options.method==="PUT"&&requests[2].url==="/api/integration-settings/sub2api","group removal did not use protected save");
var candidate=JSON.parse(requests[2].options.body);assert(candidate.revision===5&&candidate.config.groupIds.join()==="2"&&candidate.config.concurrency==="6"&&candidate.config.priority==="0","save lost revision, explicit groups, or unrelated connection fields");
ok(requests[2],groupSnapshot(candidate.config,6));
`)
	frontendPollingRun(t, vm, `
assert(requests.length===4&&requests[3].url==="/api/sub2api/monitor"&&requests[3].options.method==="POST","protected commit did not precede connection apply");
var applied=JSON.parse(requests[3].options.body);assert(applied.protectedRevision===6&&Object.keys(applied).length===1,"active connection retained the removed hidden group");
ok(requests[3],{protectedRevision:6,applied:true,configured:true,enabled:false,baseUrl:stored.baseUrl,groupIds:[2],excludedPlanTypes:[],openaiRequestTimezone:"America/Los_Angeles"});
`)
	frontendPollingRun(t, vm, `
sub2=renderSub2();assert(sub2.applied&&!sub2.dirty&&sub2.settings.groupIds.join()==="2"&&sub2.editor.sub2apiSettingsDraft.groupIds.join()==="2","saved and active group selection did not settle consistently");
assert(requests.length===4&&!storage.has("chatgpt-onboarding.sub2api-upload-settings-v1"),"selection write replayed or stored the protected key in the browser");unmount();
`)
}

func TestFrontendSub2ApiOptionsFailuresAndLateResultsPreserveSelection(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, `renderSub2();var sub2=renderSub2();sub2.editor.loadSub2ApiOptions();`)
	frontendPollingRun(t, vm, `requests[1].reject(new Error("synthetic unavailable options"));`)
	frontendPollingRun(t, vm, `
sub2=renderSub2();assert(!sub2.editor.sub2apiGroupsLoaded&&sub2.editor.sub2apiSettingsDraft.groupIds.join()==="3,2"&&sub2.editor.sub2apiSettingsError.includes("无法读取"),"failed option read changed selection or claimed a complete list");
sub2.editor.loadSub2ApiOptions();
`)
	frontendPollingRun(t, vm, `
var pending=requests[2];
sub2.editor.setSub2apiSettingsDraft({...sub2.editor.sub2apiSettingsDraft,baseUrl:"https://new-target.synthetic.invalid"});sub2=renderSub2();
assert(pending.options.signal.aborted&&!sub2.editor.sub2apiGroupsLoaded,"target change retained an in-flight options source");
ok(pending,{groups:[{id:3,name:"old target group"}],proxies:[]});
`)
	frontendPollingRun(t, vm, `
sub2=renderSub2();assert(sub2.editor.sub2apiGroups.length===0&&!sub2.editor.sub2apiGroupsLoaded&&sub2.editor.sub2apiSettingsDraft.groupIds.join()==="3,2","late old-target options replaced the current draft or pruned its selection");
assert(requests.length===3&&requests.slice(1).every(request=>request.url==="/api/sub2api/options"),"read failure or target change automatically saved settings");unmount();
`)
}

func TestFrontendSub2ApiOptionsKeepConcurrentSelectionAndHonestWarnings(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, `renderSub2();var sub2=renderSub2();sub2.editor.loadSub2ApiOptions();`)
	frontendPollingRun(t, vm, `sub2.editor.setSub2ApiGroupChecked("3",false);sub2=renderSub2();ok(requests[1],{groups:[{id:2,name:"codex"}],proxies:[]});`)
	frontendPollingRun(t, vm, `
sub2=renderSub2();assert(sub2.editor.sub2apiGroupsLoaded&&sub2.editor.sub2apiGroups.length===1&&sub2.editor.sub2apiSettingsDraft.groupIds.join()==="2"&&sub2.settings.groupIds.join()==="3,2","options result was lost or replaced a selection edited during the read");
sub2.editor.loadSub2ApiOptions();
`)
	frontendPollingRun(t, vm, `ok(requests[2],{groups:[],proxies:[],groupWarning:"合成：号池读取权限不足"});`)
	frontendPollingRun(t, vm, `
sub2=renderSub2();assert(!sub2.editor.sub2apiGroupsLoaded&&sub2.editor.sub2apiOptionsWarning.includes("读取权限不足")&&sub2.editor.sub2apiSettingsDraft.groupIds.join()==="2","group read warning claimed a complete empty list or changed selection");
assert(requests.length===3&&!requests.some(request=>request.options.method==="PUT"||request.url==="/api/sub2api/monitor"),"reading options with concurrent edits or warnings applied the draft");unmount();
`)
}
