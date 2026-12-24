package console

import "testing"

// All four editors share the protected read/confirm protocol, but each owns
// its draft. Exercise the real setters and save handlers of each one.
const protectedEditorHarness = `
// React keeps setters stable. Replacing a setter on every render would
// cancel the price reader independently of the source change being tested.
const editorState=React.useState;
React.useState=initial=>{
 const id=hookCursor,[value,setter]=editorState(initial),slot=hookSlots[id];
 if(!slot.setter)slot.setter=setter;
 return [value,slot.setter];
};
const forms={
 mail:{key:"mail-request-settings-v1",hook:Insights.useMailSettings,
   value:n=>({method:"GET",url:"",headersText:JSON.stringify({Test:n})}),
   edit:(h,v)=>h.editor.setMailRequestSettingsDraft(v),
   draft:h=>h.editor.mailRequestSettingsDraft,read:v=>JSON.parse(v.headersText).Test,
   save:h=>h.editor.saveMailRequestSettings(event)},
 proxy:{key:"account-proxy-v1",hook:Insights.useProxySettings,
   value:n=>({url:"http://proxy.synthetic.invalid:800"+n}),
   edit:(h,v)=>h.setDraft(v.url),draft:h=>({url:h.draft}),read:v=>v.url.slice(-1),
   save:h=>h.save(h.draft)},
 sms:{key:"sms-provider-settings-v1",hook:Insights.useSmsSettings,
   value:n=>({selectedProviderId:"luban",configs:{luban:{serviceId:n}}}),
   edit:(h,v)=>h.editor.updateSmsProviderConfig("luban",v.configs.luban),
   draft:h=>h.draft,read:v=>v.configs.luban.serviceId,save:h=>h.editor.saveSmsSettings(event)},
 sub2api:{key:"sub2api-upload-settings-v1",hook:Insights.useSub2ApiSettings,
   value:n=>({baseUrl:"https://sub2.synthetic.invalid",adminApiKey:"` + fixtureScopedKey + `",priority:n}),
   edit:(h,v)=>h.editor.setSub2apiSettingsDraft(current=>({...current,priority:v.priority})),
   draft:h=>h.editor.sub2apiSettingsDraft,read:v=>v.priority,save:h=>h.editor.saveSub2ApiSettings(event)}
};
const form=forms[scope],key="chatgpt-onboarding."+form.key,event={preventDefault(){}};
const editorOptions={token:"A",enabled:false,activePage:"settings",settingsTab:scope,protectedStorage:true,
 features:{protectedIntegrationSettings:true,smsProviders:[{id:"luban",fields:[{key:"serviceId"}]}]}};
storage.set(key,scope==="proxy"?form.value("9").url:JSON.stringify(form.value("9")));
function snapshot(config,revision,verified=false){return {scope,config,revision,verified,version:1,credentialPersistence:"plaintext",applied:scope==="mail"};}
function renderEditor(){
  hookCursor=0;const h=form.hook(editorOptions);
  for(const run of effectQueue.splice(0))run();
  return h;
}
function edit(n){form.edit(renderEditor(),form.value(n));}
function checkEditor(saved,draft){
 renderEditor();renderEditor();const h=renderEditor();
 assert(form.read(scope==="proxy"?{url:h.value}:h.settings)===saved,"wrong saved version");
 assert(form.read(form.draft(h))===draft,"an older request overwrote a later edit");
 assert((scope==="proxy"?h.draft!==h.value:h.dirty)===(draft!==saved),"wrong dirty state after readback");
 assert(h.protection.ready&&h.protection.canSave,"confirmed settings cannot be used or edited");
}
renderEditor();
`

func TestFrontendProtectedEditorPreservesInterveningEdits(t *testing.T) {
	for _, scope := range []string{"mail", "proxy", "sms", "sub2api"} {
		for _, scenario := range []string{"initial", "initial_back", "confirmed", "during_put", "before_verify", "during_verify", "adopt", "during_choice", "during_confirmation"} {
			t.Run(scope+"/"+scenario, func(t *testing.T) {
				vm := frontendInsightsVM(t, "hooks/"+scope+"Settings.js")
				frontendPollingRun(t, vm, `const scope="`+scope+`",scenario="`+scenario+`";`+protectedEditorHarness+`
if(scenario==="initial_back"){edit("8");edit("9");}
ok(requests[0],snapshot(form.value("1"),1));`)
				if scenario == "initial" || scenario == "initial_back" {
					frontendPollingRun(t, vm, `
checkEditor("1",scenario==="initial"?"1":"9");
assert(storage.has(key)&&requests.length===1,"initial read removed browser data or wrote a setting");unmount();`)
					return
				}
				frontendPollingRun(t, vm, `
checkEditor("1","1");edit("2");form.save(renderEditor());
const choice=["adopt","during_choice","during_confirmation"].includes(scenario);
const sent=JSON.parse(requests[1].options.body);
assert(sent.revision===1&&form.read(sent.config)==="2","wrong submitted version or content");
if(scenario==="during_put")edit("1");
if(choice)requests[1].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_CONFLICT",outcome:"failed",uncertain:false})});
else requests[1].reject(new Error("lost"));
`)
				frontendPollingRun(t, vm, `
if(scenario==="before_verify")edit("1");
const stored=choice?form.value("4"):sent.config;
renderEditor().protection.confirm();
assert(requests.length===3&&!requests[2].options.method,"missing verification read");
ok(requests[2],snapshot(stored,2));`)
				frontendPollingRun(t, vm, `
if(choice){
 assert(renderEditor().protection.conflict&&storage.has(key),"conflict silently resolved");
 renderEditor().protection.adoptServer();
 if(scenario==="during_choice")edit("3");
 ok(requests[3],snapshot(stored,2));
}`)
				frontendPollingRun(t, vm, `
if(scenario==="during_confirmation")edit("3");
if(scenario==="during_verify")edit("1");
const last=requests.at(-1);
assert(last.url.endsWith("/confirm")&&storage.has(key),"legacy copy removed before server confirmation");
ok(last,snapshot(stored,2,true));`)
				frontendPollingRun(t, vm, `
checkEditor(choice?"4":"2",choice?(scenario==="adopt"?"4":"3"):(scenario==="confirmed"?"2":"1"));
assert(!storage.has(key)&&requests.length===(choice?5:4)&&requests.filter(r=>r.options.method==="PUT").length===1,"unconfirmed migration or automatic replay");
unmount();assert(timers.size===0,"editor deadline leaked");`)
			})
		}
	}
}

func TestFrontendSMSPricesBelongToOneSource(t *testing.T) {
	for _, scenario := range []string{"key", "service", "address", "provider", "endpoint", "reopen", "connection", "mislabelled", "late", "late_endpoint", "unrelated"} {
		t.Run(scenario, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/smsSettings.js")
			frontendPollingRun(t, vm, `const scope="sms",scenario="`+scenario+`";`+protectedEditorHarness+`
const source={id:"smsbower",optionsEndpoint:"/synthetic/options",fields:[{key:"apiKey"},{key:"service"}]};
editorOptions.features.smsProviders.push(source);
const initial={selectedProviderId:source.id,configs:{smsbower:{apiKey:"fixture-one",service:"test",baseUrl:"https://test.invalid",country:"3",maxPrice:"1"},luban:{serviceId:"original"}}};
ok(requests[0],snapshot(initial,1));`)
			frontendPollingRun(t, vm, `
renderEditor(); renderEditor().open();
const refresh=renderEditor().editor.loadSmsNumberOptions;
refresh();`)
			frontendPollingRun(t, vm, `
const prices={providerId:scenario==="mislabelled"?"other":source.id,options:[{country:"1",price:0.1,title:"First"},{country:"2",price:0.2,title:"Second"}]};
assert(requests.length===2&&requests[1].url===source.optionsEndpoint,"wrong number of price lookups");
function changeProvider(id){renderEditor().editor.setSmsSettingsDraft(v=>({...v,selectedProviderId:id}));}
function change(values){renderEditor().editor.updateSmsProviderConfig(source.id,values);}
if(scenario==="late")change({apiKey:"fixture-two"});
if(scenario==="late_endpoint")source.optionsEndpoint="/synthetic/replaced";
if(scenario.startsWith("late"))renderEditor();
ok(requests[1],prices);`)
			frontendPollingRun(t, vm, `
const first=renderEditor().editor;
if(scenario==="mislabelled"||scenario.startsWith("late")){
 assert(!first.smsNumberOptions.length&&first.draftSmsProvider.config.country==="3","invalid prices replaced the selected country");
 if(scenario.startsWith("late"))assert(requests[1].options.signal.aborted,"obsolete options lookup remained live");
}else{
 assert(first.smsNumberOptions.length===2&&first.draftSmsProvider.config.country==="1","valid price response lost");
 change({country:"2",countryLabel:"Second",maxPrice:"0.2"});
 assert(renderEditor().editor.smsNumberOptions.length===2,"choosing a country discarded the current options");
 switch(scenario){
 case "key":change({apiKey:"fixture-two"});renderEditor();change({apiKey:"fixture-one"});break;
 case "service":change({service:"another"});break;
 case "address":change({baseUrl:"https://another.invalid"});break;
 case "provider":changeProvider("luban");renderEditor();changeProvider(source.id);break;
 case "endpoint":source.optionsEndpoint="/synthetic/replaced";break;
 case "reopen":renderEditor().close();renderEditor().open();break;
 case "connection":editorOptions.token="B";break;
 case "unrelated":renderEditor().editor.updateSmsProviderConfig("luban",{serviceId:"other"});break;
 }
 const next=renderEditor().editor;
 assert(next.smsNumberOptions.length===(scenario==="unrelated"?2:0),"price list survived a changed source or disappeared on an independent edit");
 if(!["reopen","connection"].includes(scenario))assert(next.draftSmsProvider.config.country==="2"&&next.draftSmsProvider.config.maxPrice==="0.2","invalidating options cleared the independent selection");
}
assert(requests.length===(scenario==="connection"?3:2)&&requests.filter(r=>r.options.method).length===1,"source change triggered a second price read or a save");
if(scenario==="key")renderEditor().editor.loadSmsNumberOptions();`)
			frontendPollingRun(t, vm, `
if(scenario==="key"){
 assert(requests.length===3&&requests[2].url===source.optionsEndpoint,"explicit price lookup did not resume");
 ok(requests[2],{options:[{country:"2",price:0.3,title:"Updated"}]});
}`)
			frontendPollingRun(t, vm, `
if(scenario==="key"){
 const latest=renderEditor().editor;
 assert(latest.smsNumberOptions.length===1&&latest.draftSmsProvider.config.maxPrice==="0.3","fresh compatible response did not replace obsolete prices");
}
unmount();`)
		})
	}
}
