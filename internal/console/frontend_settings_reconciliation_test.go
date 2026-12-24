package console

import "testing"

func TestFrontendProtectedSettingsConflictBindsReviewedVersion(t *testing.T) {
	for _, stage := range []string{"before_read", "changed_after_read", "same_content_new_revision"} {
		t.Run(stage, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
			frontendPollingRun(t, vm, protectedSettingsHarness+`
storage.set("legacy-mail","original");renderProtected();ok(requests[0],protectedSnapshot({value:"original"},1));`)
			frontendPollingRun(t, vm, `
renderProtected().save({value:"mine"});
requests[1].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_CONFLICT",outcome:"failed",uncertain:false})});`)
			if stage == "before_read" {
				frontendPollingRun(t, vm, `
const initial=renderProtected();initial.adoptServer();initial.save({value:"mine"});
assert(requests.length===2&&initial.verificationRequired&&!initial.canSave&&storage.has("legacy-mail"),"choice accepted before reading the new revision");unmount();`)
				return
			}
			frontendPollingRun(t, vm, `
renderProtected().confirm();ok(requests[2],protectedSnapshot({value:"reviewed"},2));`)
			changed := "other"
			if stage == "same_content_new_revision" {
				changed = "reviewed"
			}
			frontendPollingRun(t, vm, `
const reviewed=renderProtected(), changed={value:"`+changed+`"};
assert(reviewed.conflict&&reviewed.canSave&&reviewed.snapshot.revision===2,"missing explicit choice");
reviewed.adoptServer();ok(requests[3],protectedSnapshot(changed,3));`)
			frontendPollingRun(t, vm, `
const next=renderProtected();reviewed.adoptServer();reviewed.save({value:"old"});
assert(requests.length===4&&storage.has("legacy-mail")&&next.conflict&&!next.ready&&next.snapshot.revision===3&&next.adopted.config.value==="original","unreviewed newer version was confirmed or old choice still actionable");
assert(next.canSave&&!next.verificationRequired,"newly read revision did not permit a new decision");
next.adoptServer();ok(requests[4],protectedSnapshot(changed,3));`)
			frontendPollingRun(t, vm, `
assert(requests.length===6&&requests[5].url.endsWith("/confirm")&&JSON.parse(requests[5].options.body).revision===3,"new decision lost its exact revision");
ok(requests[5],protectedSnapshot(changed,3,true));`)
			frontendPollingRun(t, vm, `
const done=renderProtected();
assert(done.ready&&done.adopted.config.value===changed.value&&!storage.has("legacy-mail")&&requests.filter(r=>r.options.method==="PUT").length===1,"explicit adoption failed or repeated the write");unmount();`)
		})
	}
}

func TestFrontendProtectedSettingsAdoptionUnknownOutranksPriorConflict(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
	frontendPollingRun(t, vm, protectedSettingsHarness+`
storage.set("legacy-mail","original");renderProtected();ok(requests[0],protectedSnapshot({value:"original"},1));`)
	frontendPollingRun(t, vm, `
renderProtected().save({value:"mine"});
requests[1].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_CONFLICT",outcome:"failed",uncertain:false})});`)
	frontendPollingRun(t, vm, `
const next=protectedSnapshot({value:"other"},2);
renderProtected().confirm();ok(requests[2],next);`)
	frontendPollingRun(t, vm, `renderProtected().adoptServer();ok(requests[3],next);`)
	frontendPollingRun(t, vm, `
requests[4].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_CONFLICT",outcome:"unknown",uncertain:true})});`)
	frontendPollingRun(t, vm, `
const failed=renderProtected();failed.adoptServer();failed.save({value:"mine"});
assert(failed.uncertain&&failed.verificationRequired&&!failed.canSave&&requests.length===5&&storage.has("legacy-mail"),"previous conflict hid an unconfirmed readback or allowed a write");
failed.confirm();ok(requests[5],next);`)
	frontendPollingRun(t, vm, `
const reviewed=renderProtected();
assert(reviewed.conflict&&!reviewed.uncertain&&reviewed.canSave&&requests.length===6&&storage.has("legacy-mail"),"fresh review automatically repeated the adoption or could not restore a choice");unmount();`)
}

func TestFrontendCPASettingsReadbackRequiresConsistentEvidence(t *testing.T) {
	for _, tc := range []struct{ name, patch string }{
		{"unknown", "outcome:'unknown'"}, {"failed", "ok:false"}, {"unavailable", "settingsAvailable:false"},
		{"uncertain", "uncertain:true"}, {"warning", "persistenceWarning:'待核实'"}, {"contradiction", "error:'保存未确认'"},
		{"same_version_address", "revision:1,baseUrl:'https://other.synthetic.invalid'"}, {"same_version_weight", "revision:1,weight:0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendAppVM(t)
			frontendPollingRun(t, vm, frontendCPASetup)
			frontendPollingRun(t, vm, `cpaState().reload();respondCPA(0,cpaReady);`)
			frontendPollingRun(t, vm, `
cpaState().setDraft({baseUrl:cpaReady.baseUrl,adminApiKey:"synthetic",weight:"0"});
cpaState().save();requests[1].reject(new Error("lost"));`)
			frontendPollingRun(t, vm, `
const old=cpaState();old.reload();respondCPA(2,{...cpaReady,revision:2,`+tc.patch+`});`)
			frontendPollingRun(t, vm, `
const blocked=cpaState();old.save();blocked.save();
assert(requests.length===3&&blocked.readFailed&&blocked.uncertain&&!blocked.configured&&blocked.settings.revision===1&&blocked.draft.weight==="0"&&!blocked.draft.adminApiKey,"contradictory CPA read authorized a write or changed the prior state");
blocked.reload();respondCPA(3,{...cpaReady,revision:2,weight:0});`)
			frontendPollingRun(t, vm, `
const current=cpaState();
assert(current.configured&&!current.readFailed&&!current.uncertain&&current.notice.includes("无法")&&requests.length===4,"valid public read did not recover or attested to a private value");
current.save();assert(requests.length===5&&JSON.parse(requests[4].options.body).revision===2,"reviewed version did not allow an explicit new save");`)
		})
	}
}

const sub2AppliedReceipt = `
const appliedReceipt={configured:true,applied:true,protectedRevision:5,enabled:false,baseUrl:stored.baseUrl,groupIds:[3,2],excludedPlanTypes:[],openaiRequestTimezone:"America/Los_Angeles"};`

func TestFrontendSub2SettingsConfirmedApplyRetiresOldButtons(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, sub2AppliedReceipt+`
renderSub2();const apply=renderSub2().editor.applySaved;apply();apply();
assert(requests.length===2,"duplicate application started");ok(requests[1],appliedReceipt);`)
	frontendPollingRun(t, vm, `
apply();const done=renderSub2();done.editor.applySaved();
assert(done.applied&&!done.applyPending&&requests.length===2,"confirmed saved version was applied again");unmount();`)
}

func TestFrontendSub2SettingsSavedAndAppliedSkipsSecondWrite(t *testing.T) {
	for _, tc := range []struct {
		name, patch string
		confirmed   bool
	}{
		{"confirmed", "", true},
		{"different_version", "revision:7", false},
		{"different_content", "config:stored", false},
		{"unverified", "verified:false", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
			frontendPollingRun(t, vm, sub2GroupSettingsHarness)
			frontendPollingRun(t, vm, `
renderSub2();renderSub2().editor.setSub2ApiGroupChecked("3",false);
const prior=renderSub2().editor,event={preventDefault(){}};
prior.saveSub2ApiSettings(event);const submitted=JSON.parse(requests[1].options.body).config;
ok(requests[1],{...groupSnapshot(submitted,6),applied:true,`+tc.patch+`});`)
			frontendPollingRun(t, vm, `
prior.applySaved();prior.saveSub2ApiSettings(event);renderSub2();const committed=renderSub2();
assert(requests.length===2&&requests[1].options.method==="PUT","commit receipt triggered another application or left a stale button active");`)
			if tc.confirmed {
				frontendPollingRun(t, vm, `
assert(committed.applied&&!committed.applyPending&&!committed.saving&&!committed.dirty&&committed.settings.groupIds.join()==="2"&&!committed.editor.sub2apiSettingsError,"confirmed application did not settle");unmount();`)
			} else {
				frontendPollingRun(t, vm, `
assert(committed.protection.uncertain&&!committed.applied&&!committed.applyPending&&committed.dirty,"an unverified generation was treated as applied");unmount();`)
			}
		})
	}
}

func TestFrontendSub2SettingsUnknownApplyRequiresValidRead(t *testing.T) {
	for _, tc := range []struct{ name, patch string }{
		{"failed", "ok:false"}, {"unavailable", "settingsAvailable:false"}, {"unknown", "outcome:'unknown'"},
		{"warning", "persistenceWarning:'待核实'"}, {"contradiction", "uncertain:true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
			frontendPollingRun(t, vm, sub2GroupSettingsHarness)
			frontendPollingRun(t, vm, sub2AppliedReceipt+`
renderSub2();const old=renderSub2().editor;old.applySaved();requests[1].reject(new Error("lost"));`)
			frontendPollingRun(t, vm, `
const check=renderSub2().editor.verifySub2ApiSettings;check();check();`)
			frontendPollingRun(t, vm, `
const {applied,protectedRevision,...observed}=appliedReceipt;
ok(requests[2],{...observed,`+tc.patch+`});`)
			frontendPollingRun(t, vm, `
const blocked=renderSub2();old.applySaved();blocked.editor.applySaved();blocked.editor.saveSub2ApiSettings({preventDefault(){}});
assert(blocked.verificationRequired&&!blocked.applied&&!blocked.applyPending&&requests.length===3,"unverified runtime observation allowed another application");
blocked.editor.verifySub2ApiSettings();`)
			frontendPollingRun(t, vm, `ok(requests[3],observed);`)
			frontendPollingRun(t, vm, `
const reviewed=renderSub2();old.applySaved();check();
assert(!reviewed.verificationRequired&&!reviewed.applied&&reviewed.applyPending&&requests.length===4,"valid public observation proved application or restored the old buttons");
reviewed.editor.applySaved();assert(requests.length===5&&JSON.stringify(JSON.parse(requests[4].options.body))==='{"protectedRevision":5}',"retry rewrote the saved connection");
ok(requests[4],appliedReceipt);`)
			frontendPollingRun(t, vm, `assert(renderSub2().applied&&requests.length===5,"manual application did not settle");unmount();`)
		})
	}
}

func TestFrontendSub2SettingsRuntimeRepairAfterUncertainPersistence(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, sub2AppliedReceipt+`
renderSub2();renderSub2().editor.applySaved();requests[1].reject(new Error("lost"));`)
	frontendPollingRun(t, vm, `renderSub2().editor.verifySub2ApiSettings();`)
	frontendPollingRun(t, vm, `
ok(requests[2],{enabled:false,baseUrl:stored.baseUrl,groupIds:[3,2],excludedPlanTypes:[],openaiRequestTimezone:"America/Los_Angeles",configured:false,uncertain:true,configurationError:"连接未确认"});`)
	frontendPollingRun(t, vm, `
const runtime=renderSub2();assert(!runtime.applied&&runtime.applyPending&&!runtime.verificationRequired&&runtime.editor.sub2apiSettingsError,"runtime persistence warning either looked healthy or prevented repair");
runtime.editor.applySaved();assert(requests.length===4&&JSON.parse(requests[3].options.body).protectedRevision===5,"explicit repair was blocked or rewrote storage");unmount();`)
}

func TestFrontendProtectedSettingsNormalizedEditRoundTrip(t *testing.T) {
	for _, scope := range []string{"proxy", "mail", "sub2api"} {
		for _, repeat := range []bool{false, true} {
			name := "untouched"
			if repeat {
				name = "A_B_A"
			}
			t.Run(scope+"/"+name, func(t *testing.T) {
				vm := frontendInsightsVM(t, "hooks/"+scope+"Settings.js")
				if err := vm.Set("repeat", repeat); err != nil {
					t.Fatal(err)
				}
				frontendPollingRun(t, vm, `const scope="`+scope+`";`+protectedEditorHarness+`
ok(requests[0],snapshot(form.value("1"),1));`)
				frontendPollingRun(t, vm, `
renderEditor();
const value = h => scope==="proxy" ? h.draft : scope==="mail" ? h.editor.mailRequestSettingsDraft.headersText : h.editor.sub2apiSettingsDraft.baseUrl;
function change(v) {
 const h=renderEditor();
 if(scope==="proxy")h.setDraft(v);
 else if(scope==="mail")h.editor.setMailRequestSettingsDraft(d=>({...d,headersText:v}));
 else h.editor.setSub2apiSettingsDraft(d=>({...d,baseUrl:v}));
}
const canonical=scope==="mail"?'{"X":"fixture"}':"https://other.synthetic.invalid";
const input=scope==="sub2api"?canonical+"/":" "+canonical+" ";
change(input);
if(scope==="sub2api")renderEditor().editor.setSub2apiSettingsDraft(d=>({...d,adminApiKey:"`+rotatedScopedKey+`"}));
const original=renderEditor();
if(scope==="proxy")original.save(input.trim());else form.save(original);
const submitted=JSON.parse(requests[1].options.body).config;
if(repeat){change("later");change(input);}
ok(requests[1],snapshot(submitted,2,true));`)
				frontendPollingRun(t, vm, `
if(scope==="sub2api"){
 assert(requests[2].url==="/api/sub2api/monitor"&&JSON.parse(requests[2].options.body).protectedRevision===2,"missing bound application");
 ok(requests[2],{configured:true,applied:true,protectedRevision:2,enabled:false,baseUrl:canonical,groupIds:[],excludedPlanTypes:[],openaiRequestTimezone:submitted.openaiRequestTimezone});
}`)
				frontendPollingRun(t, vm, `
renderEditor();const current=renderEditor();
const saved=scope==="proxy"?current.value:scope==="mail"?current.settings.headersText:current.settings.baseUrl;
assert(saved===canonical,"submitted normalized value was not committed");
assert(value(current)===(repeat?input:canonical),"success either erased A-B-A or left a pristine value dirty");
assert((scope==="proxy"?current.value!==current.draft:current.dirty)===repeat,"navigation guard lost the later edit or protected unchanged input");
assert(requests.length===(scope==="sub2api"?3:2),"edit triggered a new write");unmount();`)
			})
		}
	}
}

func TestFrontendLegacyMailSettingsSuccessDoesNotCloseReeditedDraft(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, `
find(render(),"ConfigurationPage").props.onSectionChange("mail");
function dialog(){return find(render(),"MailSettingsDialog");}
const first=dialog().props, a={...first.mailRequestSettingsDraft,headersText:' {"X":"fixture"} '};
first.setMailRequestSettingsDraft(a);
dialog().props.saveMailRequestSettings({preventDefault(){}});
first.setMailRequestSettingsDraft({...a,headersText:"{}"});first.setMailRequestSettingsDraft(a);
requests[0].resolve({ok:true,status:200,json:async()=>({configured:true})});`)
	frontendPollingRun(t, vm, `
const latest=dialog();
assert(latest&&latest.props.mailRequestSettingsDraft.headersText===a.headersText&&find(render(),"ConfigurationPage").props.dirty&&requests.length===1,"legacy success closed an editor changed while saving");`)
}

func TestFrontendSub2SettingsBusyApplyDoesNotRewriteIdenticalSave(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, `
renderSub2();const event={preventDefault(){}};renderSub2().editor.setSub2ApiGroupChecked("3",false);
renderSub2().editor.saveSub2ApiSettings(event);
const submitted=JSON.parse(requests[1].options.body).config;ok(requests[1],groupSnapshot(submitted,6));`)
	frontendPollingRun(t, vm, `
requests[2].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_BUSY",error:"任务占用",outcome:"failed",uncertain:false})});`)
	frontendPollingRun(t, vm, `
const busy=renderSub2();busy.editor.saveSub2ApiSettings(event);
assert(requests.length===3&&busy.applyPending&&!busy.applied,"busy application left an identical PUT actionable");
busy.editor.setSub2ApiGroupChecked("3",true);const changed=renderSub2();changed.editor.saveSub2ApiSettings(event);
assert(requests.length===4&&requests[3].options.method==="PUT"&&JSON.parse(requests[3].options.body).revision===6,"an independent edit could no longer be saved");
unmount();`)
}

func TestFrontendCPASettingsButtonsBindOriginalDraftAndRead(t *testing.T) {
	for _, phase := range []string{"before_render", "clear", "roundtrip", "reset", "reread"} {
		t.Run(phase, func(t *testing.T) {
			vm := frontendAppVM(t)
			frontendPollingRun(t, vm, frontendCPASetup)
			frontendPollingRun(t, vm, `cpaState().reload();respondCPA(0,cpaReady);`)
			if phase == "reset" || phase == "reread" {
				frontendPollingRun(t, vm, `
cpaState().setDraft(d=>({...d,weight:"0"}));cpaState().reload();respondCPA(1,{...cpaReady,revision:2,weight:5});`)
				frontendPollingRun(t, vm, `
const old=cpaState();assert(old.review&&old.dirty,"missing server choice");
if("`+phase+`"==="reset")old.setDraft(d=>({...d,priority:"8"}));
else {old.reload();respondCPA(2,{...cpaReady,revision:3,weight:7});}`)
				frontendPollingRun(t, vm, `
const fresh=cpaState();old.resetDraft();
assert(cpaState().dirty&&cpaState().draft===fresh.draft&&fresh.draft.weight==="0","old server choice discarded an unreviewed edit or picked a newer read");
fresh.resetDraft();assert(!cpaState().dirty&&cpaState().draft.weight===String(fresh.settings.weight)&&requests.every(r=>!r.options.method),"explicit current choice did not discard the draft locally");`)
				return
			}
			frontendPollingRun(t, vm, `
const old=cpaState(), phase="`+phase+`";
old.setDraft(d=>({...d,baseUrl:""}));
if(phase==="roundtrip")cpaState().setDraft(old.draft);
if(phase!=="before_render")cpaState();
old.save();
assert(requests.length===1,"an earlier form submitted the replacement draft");
const current=cpaState();current.save();current.save();
const sent=JSON.parse(requests[1].options.body);
assert(requests.length===2&&sent.revision===1&&sent.baseUrl===(phase==="roundtrip"?cpaReady.baseUrl:"")&&sent.adminApiKey==="","reviewed form was not sent exactly once");
respondCPA(1,{code:"SETTINGS_BUSY",outcome:"failed",uncertain:false},409);`)
			frontendPollingRun(t, vm, `
const retry=cpaState();retry.save();retry.save();
assert(requests.length===3&&requests[1].options.body===requests[2].options.body,"explicit retry after busy lost the draft or duplicated the request");`)
		})
	}
}

func TestFrontendCPASettingsPublicReadSeparatesDisconnectedAndContradictory(t *testing.T) {
	for _, tc := range []struct {
		name, patch string
		repairable  bool
	}{
		{"no_destination", `baseUrl:"",hasApiKey:true`, false},
		{"whitespace_destination", `baseUrl:"  ",hasApiKey:true`, false},
		{"no_destination_diagnostic", `baseUrl:"",hasApiKey:true,error:"待处理"`, false},
		{"key_without_diagnostic", `hasApiKey:true`, false},
		{"memory_restart", `hasApiKey:false,credentialPersistence:"memory_only"`, true},
		{"missing_key_diagnostic", `hasApiKey:false,error:"无法读取"`, true},
		{"retained_key_diagnostic", `hasApiKey:true,error:"持久化未确认"`, true},
		{"cleared", `baseUrl:"",hasApiKey:false`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendAppVM(t)
			frontendPollingRun(t, vm, frontendCPASetup)
			frontendPollingRun(t, vm, `cpaState().reload();respondCPA(0,cpaReady);`)
			frontendPollingRun(t, vm, `
cpaState().setDraft(d=>({...d,weight:"0"}));cpaState().reload();
respondCPA(1,{...cpaReady,revision:2,configured:false,`+tc.patch+`});`)
			if !tc.repairable {
				frontendPollingRun(t, vm, `
const blocked=cpaState();blocked.save();
assert(blocked.readFailed&&blocked.settings.revision===1&&blocked.draft.weight==="0"&&!blocked.configured&&requests.length===2,"contradictory address/key read authorized a write or erased the old view");
blocked.reload();respondCPA(2,{...cpaReady,revision:2});`)
				frontendPollingRun(t, vm, `
const reviewed=cpaState();reviewed.save();assert(!reviewed.readFailed&&requests.length===4&&JSON.parse(requests[3].options.body).revision===2,"a fresh read did not restore the reviewed draft");`)
			} else {
				frontendPollingRun(t, vm, `
const reviewed=cpaState();assert(!reviewed.configured&&!reviewed.readFailed&&reviewed.settings.revision===2,"repairable disconnected state rejected");
reviewed.setDraft(d=>({...d,baseUrl:cpaReady.baseUrl,adminApiKey:"synthetic-repair"}));cpaState().save();
assert(requests.length===3&&JSON.parse(requests[2].options.body).revision===2,"explicit repair did not use the displayed revision");`)
			}
		})
	}
}
