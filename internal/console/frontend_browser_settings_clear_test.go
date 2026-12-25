package console

import "testing"

func TestFrontendBrowserSettingsClearCompletesWithoutChangingServerState(t *testing.T) {
	for _, outcome := range []string{"accepted", "canceled", "storage-failed"} {
		t.Run(outcome, func(t *testing.T) {
			vm := frontendAppVM(t)
			if err := vm.Set("clearOutcome", outcome); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
const proxyKey="chatgpt-onboarding.account-proxy-v1", mailKey="chatgpt-onboarding.mail-request-settings-v1", uploadKey="chatgpt-onboarding.sub2api-upload-settings-v1", themeKey="tosub2.console.theme";
storage.set(proxyKey,"http://synthetic.invalid:8123");
storage.set(mailKey,JSON.stringify({method:"POST",body:"synthetic-body",headersText:"X-Synthetic: fixture"}));
storage.set(themeKey,"dark");
storage.set("unrelated-setting","keep");
var page=find(render(),"ConfigurationPage");
assert(!page.props.proxy&&!page.props.mail.url&&!page.props.sub2api.adminApiKey,"loaded obsolete browser credentials");
page.props.onSectionChange("appearance");
var tree=render();
confirmAccepted=clearOutcome!=="canceled";
if(clearOutcome==="storage-failed")window.localStorage.removeItem=()=>{throw new Error("synthetic storage denial");};
var clearErrors=[],cleared=false;
find(tree,"ConfigurationPage").props.onClear().then(()=>{cleared=true;},error=>clearErrors.push(error.message));
`)
			frontendPollingRun(t, vm, `
tree=render();page=find(tree,"ConfigurationPage");
assert(cleared&&clearErrors.length===0,"browser settings clear did not complete: "+clearErrors.join());
assert(requests.length===0,"browser-only cleanup wrote to the service or an upstream endpoint");
assert(storage.get("unrelated-setting")==="keep","cleanup removed unrelated site data");
assert(storage.get(proxyKey)==="http://synthetic.invalid:8123"&&storage.has(mailKey)&&storage.has(uploadKey),"preference reset touched unrelated browser data");
assert(!page.props.proxy&&!page.props.mail.url&&!page.props.sub2api.adminApiKey,"reset applied obsolete browser credentials");
if(clearOutcome==="accepted") {
 assert(!storage.has(themeKey)&&!page.props.clearError&&content(tree).includes("已清除当前浏览器"),"confirmed reset retained the theme or hid success");
} else {
 assert(storage.get(themeKey)==="dark"&&!content(tree).includes("已清除当前浏览器"),"canceled reset discarded the theme or claimed success");
 assert(clearOutcome==="storage-failed"?page.props.clearError.includes("未能全部清除"):!page.props.clearError,"reset did not distinguish cancellation from storage failure");
}
`)
		})
	}
}

func TestFrontendBrowserSettingsClearRechecksScopeAcrossConfirmation(t *testing.T) {
	for _, change := range []string{"stale-button", "changed-section", "round-trip", "session"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendAppVM(t)
			if err := vm.Set("change", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
const proxyKey="chatgpt-onboarding.account-proxy-v1",themeKey="tosub2.console.theme";
storage.set(proxyKey,"http://synthetic.invalid");storage.set(themeKey,"dark");
var acceptClear,clearDone=false,old=find(render(),"ConfigurationPage").props.onClear;
confirmAccepted=new Promise(resolve=>{acceptClear=resolve});
function switchSection(section){find(render(),"ConfigurationPage").props.onSectionChange(section);render();}
if(change==="stale-button")switchSection("appearance");
old().then(()=>{clearDone=true;});
if(change==="session"){appState.setToken("synthetic-other");render();appState.setToken("synthetic-console-token");render();}
if(change==="changed-section"||change==="round-trip")switchSection("appearance");
if(change==="round-trip")switchSection("overview");
acceptClear(true);
`)
			frontendPollingRun(t, vm, `
assert(clearDone&&storage.has(proxyKey)&&storage.has(themeKey),"an old confirmation cleared a new scope");
assert(!content(render()).includes("已清除当前浏览器"),"an obsolete action displayed success");
switchSection("appearance");confirmAccepted=true;
find(render(),"ConfigurationPage").props.onClear();
`)
			frontendPollingRun(t, vm, `
assert(storage.has(proxyKey)&&!storage.has(themeKey),"fresh confirmation did not match the protected scope");
assert(requests.length===0,"local cleanup touched the service");
`)
		})
	}
}

func TestFrontendBrowserSettingsClearKeepsServiceConfiguration(t *testing.T) {
	for _, result := range []string{"success", "failure"} {
		t.Run(result, func(t *testing.T) {
			vm := frontendAppVM(t)
			loadAppSettings(t, vm, "sub2api")
			if err := vm.Set("optionsResult", result); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
find(render(),"ConfigurationPage").props.onSectionChange("sub2api");
find(render(),"Sub2ApiSettingsDialog").props.loadSub2ApiOptions();
find(render(),"Sub2ApiSettingsDialog").props.setSub2apiSettingsOpen(false);
find(render(),"ConfigurationPage").props.onSectionChange("appearance");
confirmAccepted=true;var clearError="";
find(render(),"ConfigurationPage").props.onClear().catch(error=>{clearError=error.message;});
`)
			frontendPollingRun(t, vm, `
assert(!clearError&&!find(render(),"Sub2ApiSettingsDialog"),"clear did not close the connection editor");
assert(requests.length===1&&requests[0].url==="/api/sub2api/options","clear submitted a configuration write or repeated the pending option read");
if(optionsResult==="success")requests[0].resolve({ok:true,status:200,json:async()=>({groups:[{id:"old-backend-group"}],proxies:[{id:"old-backend-proxy"}]})});
else requests[0].reject(new Error("synthetic disconnected old backend"));
`)
			frontendPollingRun(t, vm, `
find(render(),"ConfigurationPage").props.onSectionChange("sub2api");
var dialog=find(render(),"Sub2ApiSettingsDialog");
assert(dialog&&dialog.props.sub2apiSettingsDraft.baseUrl===fixtureConfig.baseUrl&&dialog.props.sub2apiSettingsDraft.adminApiKey===fixtureConfig.adminApiKey,"browser reset or late option response changed the saved connection");
assert(dialog.props.sub2apiGroups.length===0&&dialog.props.sub2apiProxies.length===0&&!dialog.props.sub2apiSettingsError&&!dialog.props.sub2apiGroupsLoading,"late option result polluted cleared settings or retained a loading state");
assert(requests.length===1&&timers.size===0,"clear or late result repeated requests or leaked its deadline");
`)
		})
	}
}

func TestFrontendBrowserHistoryClosesCurrentEditor(t *testing.T) {
	for _, section := range []string{"sub2api", "mail", "sms"} {
		t.Run(section, func(t *testing.T) {
			vm := frontendAppVM(t)
			if err := vm.Set("section", section); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
// Install the actual App navigation effect with React dependency semantics.
// Other effects remain suspended, as in the ordinary App harness.
const events=new Map();
window.addEventListener=(name,fn)=>{events.set(name,fn);};
window.removeEventListener=(name,fn)=>{if(events.get(name)===fn)events.delete(name);};
React.useEffect=(run,deps)=>{
 if(!String(run).includes("hashchange"))return;
 const id=hookCursor++,before=hookSlots[id];
 if(!before||!deps||deps.some((value,i)=>!Object.is(value,before.deps[i]))){
   before?.cleanup?.();hookSlots[id]={deps,cleanup:run()};
 }
};
function follow(hash){location.hash=hash;events.get("hashchange")();return render();}
const [component,command]={
 sub2api:["Sub2ApiSettingsDialog","saveSub2ApiSettings"],mail:["MailSettingsDialog","saveMailRequestSettings"],sms:["SmsSettingsDialog","saveSmsSettings"]
}[section];
const overview=find(render(),"ConfigurationPage");
overview.props.onSectionChange(section);
let tree=render(),form=find(tree,component);
assert(form&&!find(tree,"ConfigurationPage").props.dirty&&events.has("hashchange"),"missing clean editor");
const oldSave=form.props[command],before=JSON.stringify([...storage]);
tree=follow("#accounts");
assert(find(tree,"AppShell").props.page==="accounts","browser history did not leave settings");
oldSave({preventDefault(){}});
`)
			frontendPollingRun(t, vm, `
assert(requests.length===0&&JSON.stringify([...storage])===before,"old settings editor was able to save after history navigation");
tree=follow("#settings");
assert(find(tree,"ConfigurationPage").props.section==="overview"&&!find(tree,component),"history navigation retained a stale connection editor");
`)
		})
	}
}

func TestFrontendBrowserDiscardRequiresOriginalDecision(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
find(render(), "ConfigurationPage").props.onSectionChange("sub2api");
const edit=baseUrl=>find(render(),"Sub2ApiSettingsDialog").props.setSub2apiSettingsDraft(value=>({...value,baseUrl}));
edit("https://earlier.invalid");
find(render(),"AppShell").props.onNavigate("accounts");
let tree=render();
const former=findButton(tree,"放弃更改并离开");
findButton(tree,"继续编辑").props.onClick();
edit("https://later.invalid");
find(render(),"AppShell").props.onNavigate("monitor");
tree=render();
const active=findButton(tree,"放弃更改并离开");
former.props.onClick();
tree=render();
assert(find(tree,"AppShell").props.page==="settings"&&find(tree,"Sub2ApiSettingsDialog")?.props.sub2apiSettingsDraft.baseUrl==="https://later.invalid"&&findButton(tree,"放弃更改并离开"),"old discarded decision affected the current navigation or draft");
active.props.onClick();
tree=render();
assert(find(tree,"AppShell").props.page==="monitor"&&!find(tree,"DialogFrame")&&requests.length===0,"the current decision did not leave cleanly");
`)
}
