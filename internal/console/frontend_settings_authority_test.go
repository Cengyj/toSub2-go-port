package console

import "testing"

func TestFrontendSettingsContradictoryCodesNeverConfirm(t *testing.T) {
	vm := frontendInsightsVM(t, "lib/settingsOutcome.js")
	frontendPollingRun(t, vm, `
for(const code of ["SETTINGS_BUSY","SETTINGS_CONFLICT","SETTINGS_UNCERTAIN","SETTINGS_INVALID","SETTINGS_UNAVAILABLE","SETTINGS_POLICY_MOVED","MAINTENANCE_ACTIVE"]){
  for(const response of [{code},{ok:true,outcome:"completed",settings:{code}}]){
    let refused=false;try{Insights.assertSettingsReceipt(response)}catch{refused=true}
    assert(refused,"HTTP success with refusal code "+code+" was treated as confirmed");
  }
}
for(const code of ["SETTINGS_BUSY","SETTINGS_CONFLICT","MAINTENANCE_ACTIVE"]){
  for(const settings of [{uncertain:true},{code:"SETTINGS_UNCERTAIN"},{outcome:"unknown"}]){
    const failure={status:409,data:{code,outcome:"failed",uncertain:false,settings}};
    for(const classify of [Insights.settingsFailure,Insights.revisionedSettingsFailure])
      assert(classify(failure)==="unknown","nested unknown lost priority to "+code);
  }
}
for(const response of [{}, {ok:true}, {outcome:"completed",settings:{uncertain:false}}])
  assert(Insights.assertSettingsReceipt(response)===response,"legitimate receipt rejected");`)
}

func TestFrontendSettingsQueryReadFailureOnlyFencesPolicyWrites(t *testing.T) {
	for _, tc := range []struct{ name, fail string }{
		{"network", `requests[3].reject(new Error("synthetic read failure"))`},
		{"partial", `ok(requests[3],{...config,excludedAccountIds:null})`},
		{"same_revision_changed", `ok(requests[3],{...config,intervalMinutes:28})`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountInsights.js")
			frontendPollingRun(t, vm, `options={...options,selectedIds:["one"]};var hook=renderHook(options);`)
			frontendPollingRun(t, vm, `ok(requests[0],config);ok(requests[1],{snapshots:{one:usageObservation("one")}});ok(requests[2],selectedRefreshStatus("one"));`)
			frontendPollingRun(t, vm, `
hook=renderHook(options);hook.setDraft({...config,intervalMinutes:"30"});hook=renderHook(options);
fire(30000);`)
			frontendPollingRun(t, vm, tc.fail)
			frontendPollingRun(t, vm, `
hook.setAutomatic("one",false);hook.saveSettings();hook=renderHook(options);hook.saveSettings();hook.setAutomatic("one",false);
assert(requests.length===4&&hook.settingsReadFailed&&hook.settingsError&&hook.settings.intervalMinutes===15&&hook.draft.intervalMinutes==="30","failed read authorized a policy change or discarded the draft");
hook.submit(["one"]);assert(requests.length===5&&requests[4].url.endsWith("/refresh"),"policy-only read failure blocked independent manual work");
fire(30000);`)
			frontendPollingRun(t, vm, `ok(requests[5],config);`)
			frontendPollingRun(t, vm, `
hook=renderHook(options);hook.saveSettings();
assert(!hook.settingsReadFailed&&!hook.settingsError&&requests.length===7&&JSON.parse(requests[6].options.body).intervalMinutes===30,"fresh read did not release the valid draft");unmount();`)
		})
	}
}

func TestFrontendSettingsQueryWarningNeedsExplicitRepair(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, `options={...options,active:false};var hook=renderHook(options);`)
	frontendPollingRun(t, vm, `ok(requests[0],config);`)
	frontendPollingRun(t, vm, `hook=renderHook(options);fire(30000);`)
	frontendPollingRun(t, vm, `ok(requests[1],{settings:{...config,persistenceWarning:""},persistenceWarning:"待核实"});`)
	frontendPollingRun(t, vm, `
hook.setAutomatic("one",false);hook=renderHook(options);hook.setAutomatic("one",false);
assert(hook.uncertain&&hook.persistenceWarning&&requests.length===2,"row toggle silently repaired a policy with unresolved durability");
hook.saveSettings();assert(requests.length===3,"explicit repair unavailable");ok(requests[2],{...config,revision:2});`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);hook.setAutomatic("one",false);
assert(!hook.uncertain&&requests.length===4&&JSON.parse(requests[3].options.body).excludedAccountIds.join()==="one","repaired policy did not allow exclusion changes");unmount();`)
}

func TestFrontendSettingsQueryControlsSeparateReadFailureFromUncertainWrite(t *testing.T) {
	vm := frontendInsightsVM(t, "components/account-insights.jsx")
	frontendPollingRun(t, vm, `
var insights={settings:config,settingsLoaded:true,canAct:()=>true};
function toggle(){const tree=renderComponent("AccountInsightsDialog",{subject:{id:"one",authorizationMethod:"chatgpt"},token:"synthetic",insights,onClose(){}});return findMatching(tree,n=>n.type==="input"&&n.props.type==="checkbox");}
for(const patch of [{settingsReadFailed:true},{uncertain:true},{persistenceWarning:"待核实"}]){
  insights={settings:config,settingsLoaded:true,canAct:()=>true,...patch};
  assert(toggle().props.disabled,"row toggle permitted an unverified configuration");
}
insights={settings:config,settingsLoaded:true,canAct:()=>true};
assert(!toggle().props.disabled,"verified policy did not restore the row toggle");unmount();`)
	vm = frontendInsightsVM(t, "components/account-insights.jsx")
	frontendPollingRun(t, vm, `
const save=patch=>findButton(renderComponent("AccountInsightsSettings",{insights:{settingsLoaded:true,draft:config,dirty:true,...patch}}),"保存查询配置");
assert(save({settingsReadFailed:true}).props.disabled&&!save({uncertain:true}).props.disabled,"explicit repair and unverified reads were not distinguished");unmount();`)
}

func TestFrontendSettingsQueryFullDraftAndSettledButtons(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, `options={...options,active:false};var hook=renderHook(options);`)
	frontendPollingRun(t, vm, `ok(requests[0],config);`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);
for(const patch of [{schemaVersion:null},{revision:null},{enabled:null},{intervalMinutes:true},{automatic:undefined},{includeResetCredits:null},{excludedAccountIds:null},{excludedAccountIds:[null]}])
  hook.saveSettings({...config,...patch});
assert(requests.length===1,"partial query policy was coerced to a destructive full replacement");
const edited={...config,automatic:false,enabled:false,intervalMinutes:"1",excludedAccountIds:[]};
hook.saveSettings(edited);hook.saveSettings(edited);
assert(requests.length===2&&JSON.parse(requests[1].options.body).intervalMinutes===1,"valid query replacement refused or duplicated");
ok(requests[1],{...edited,intervalMinutes:1,revision:2});`)
	frontendPollingRun(t, vm, `
hook.saveSettings();hook.setAutomatic("one",false);
assert(requests.length===2&&renderHook(options).settings.revision===2,"completed query policy button could be replayed");
renderHook(options).setAutomatic("one",false);assert(requests.length===3,"newly reviewed revision remained blocked");unmount();`)
}

func TestFrontendSettingsQualityRejectsOlderReadsThanObservedList(t *testing.T) {
	for _, order := range []string{"list_before_initial_read", "list_during_reread"} {
		t.Run(order, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountQuality.js")
			frontendPollingRun(t, vm, qualityHookSetup+`var q=renderQuality(qualityOptions);`)
			if order == "list_during_reread" {
				frontendPollingRun(t, vm, `ok(requests[0],qualityConfig);ok(requests[1],qualityList());`)
				frontendPollingRun(t, vm, `q=renderQuality(qualityOptions);q.reloadSettings();q.reload();`)
			}
			frontendPollingRun(t, vm, `ok(requests.at(-1),{...qualityList(),status:{...qualityStatus,revision:20,settingsRevision:3}});`)
			frontendPollingRun(t, vm, `ok(requests.at(-2),qualityConfig);`)
			frontendPollingRun(t, vm, `
q=renderQuality(qualityOptions);q.saveSettings();
assert(q.settingsVerificationRequired&&q.settingsError&&!requests.some(r=>r.options.method==="PUT"),"older settings read reopened writes after list saw newer revision");
q.reloadSettings();ok(requests.at(-1),{...qualityConfig,revision:3});`)
			frontendPollingRun(t, vm, `
q=renderQuality(qualityOptions);q.saveSettings();
assert(!q.settingsVerificationRequired&&JSON.parse(requests.at(-1).options.body).revision===3,"list revision was confused with policy revision, or newer settings did not release writes");unmount();`)
		})
	}
}

func TestFrontendSettingsQualityUnavailableRetiresConcurrentRead(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountQuality.js")
	frontendPollingRun(t, vm, qualityHookSetup+`var q=renderQuality(qualityOptions);`)
	frontendPollingRun(t, vm, `ok(requests[1],{...qualityList(),status:{...qualityStatus,settingsAvailable:false}});`)
	frontendPollingRun(t, vm, `ok(requests[0],qualityConfig);`)
	frontendPollingRun(t, vm, `
q=renderQuality(qualityOptions);q.saveSettings();
assert(q.settingsVerificationRequired&&requests.length===2,"a concurrent read revived a policy after storage became unavailable");
q.reloadSettings();ok(requests[2],qualityConfig);`)
	frontendPollingRun(t, vm, `
q=renderQuality(qualityOptions);q.saveSettings();
assert(requests.length===4&&!q.settingsVerificationRequired&&!q.canSubmit(["one"]),"explicit read did not restore policy changes independently of list eligibility");unmount();`)
}

func TestFrontendSettingsQualityFullDraftAndSettledButtons(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountQuality.js")
	frontendPollingRun(t, vm, qualityHookSetup+`qualityOptions={...qualityOptions,active:false};var q=renderQuality(qualityOptions);ok(requests[0],qualityConfig);`)
	frontendPollingRun(t, vm, `
q=renderQuality(qualityOptions);
for(const patch of [{schemaVersion:null},{revision:null},{enabled:null},{blockFailed:null},{blockDegraded:undefined},{cooldownSeconds:null},{cooldownSeconds:""},{resultTTLSeconds:true},{enabled:false,model:null}]){
  q.setDraft({...qualityConfig,...patch});q=renderQuality(qualityOptions);q.saveSettings();
}
assert(requests.length===1,"partial probe policy became false or zero");
const edited={...qualityConfig,blockFailed:false,cooldownSeconds:"0"};
q.setDraft(edited);q=renderQuality(qualityOptions);q.saveSettings();q.saveSettings();
assert(requests.length===2&&JSON.parse(requests[1].options.body).cooldownSeconds===0,"valid zero cooldown rejected or write duplicated");
ok(requests[1],{...edited,cooldownSeconds:0,revision:2});`)
	frontendPollingRun(t, vm, `
q.saveSettings();assert(requests.length===2&&renderQuality(qualityOptions).settings.revision===2,"completed probe policy button replayed a write");
q=renderQuality(qualityOptions);q.saveSettings();ok(requests[2],{settings:{...qualityConfig,blockFailed:false,cooldownSeconds:0,revision:3},persistenceWarning:"待核实"});`)
	frontendPollingRun(t, vm, `
q=renderQuality(qualityOptions);q.saveSettings();
assert(q.settingsVerificationRequired&&q.uncertain&&requests.length===3,"outer persistence warning was lost or allowed a replay");unmount();`)
}

func TestFrontendSettingsPolicyButtonsAndReadbacksBelongToTheirEdit(t *testing.T) {
	for _, tc := range []struct{ name, entry, setup, field string }{
		{"query", "accountInsights", `const paintPolicy=()=>renderHook({...options,active:false}),base=config;`, "intervalMinutes"},
		{"probe", "accountQuality", qualityHookSetup + `const paintPolicy=()=>renderQuality({...qualityOptions,active:false}),base=qualityConfig;`, "cooldownSeconds"},
	} {
		for _, phase := range []string{"button", "readback", "receipt"} {
			t.Run(tc.name+"/"+phase, func(t *testing.T) {
				vm := frontendInsightsVM(t, "hooks/"+tc.entry+".js")
				frontendPollingRun(t, vm, tc.setup+`const key="`+tc.field+`";paintPolicy();`)
				frontendPollingRun(t, vm, `ok(requests[0],base);`)
				frontendPollingRun(t, vm, `const start=paintPolicy();start.setDraft({...base,[key]:"30"});const current=paintPolicy();`)
				switch phase {
				case "button":
					frontendPollingRun(t, vm, `
current.setDraft({...base,[key]:"31"});current.setDraft(current.draft);
current.saveSettings();current.reloadSettings();
assert(requests.length===1,"an old button committed or discarded a newer A-B-A edit");
paintPolicy().saveSettings();assert(requests.length===2&&JSON.parse(requests[1].options.body)[key]===30,"freshly confirmed draft did not submit");unmount();`)
				case "readback":
					frontendPollingRun(t, vm, `
current.reloadSettings();current.setDraft({...base,[key]:"31"});current.setDraft(current.draft);
ok(requests[1],{...base,revision:2,[key]:19});`)
					frontendPollingRun(t, vm, `
const fresh=paintPolicy();
assert(requests.length===2&&fresh.settings.revision===2&&fresh.draft.revision===1&&fresh.draft[key]==="30"&&fresh.dirty,"late read discarded or silently rebased an edit made during verification");unmount();`)
				case "receipt":
					frontendPollingRun(t, vm, `
current.saveSettings();current.setDraft({...base,[key]:"31"});current.setDraft(current.draft);
ok(requests[1],{...base,revision:2,[key]:30});`)
					frontendPollingRun(t, vm, `
const fresh=paintPolicy();current.saveSettings();
assert(requests.length===2&&fresh.settings.revision===2&&fresh.draft.revision===2&&fresh.draft[key]==="30","late acknowledgement normalized newer input, lost its own version or allowed replay");unmount();`)
				}
			})
		}
	}
}

func TestFrontendSettingsQueryWarningInvalidatesRetainedActions(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, `options={...options,selectedIds:["one"]};renderHook(options);`)
	frontendPollingRun(t, vm, `ok(requests[0],config);ok(requests[1],{snapshots:{one:usageObservation("one")}});ok(requests[2],selectedRefreshStatus("one"));`)
	frontendPollingRun(t, vm, `
const before=renderHook(options);
assert(!before.selectedRefreshControl.disabled,"no eligible manual query before warning");
fire(30000);`)
	frontendPollingRun(t, vm, `ok(requests[3],{...config,persistenceWarning:"待核实"});`)
	frontendPollingRun(t, vm, `
before.submit(["one"]).catch(()=>{});before.setAutomatic("one",false);
assert(requests.length===4&&renderHook(options).selectedRefreshControl.disabled,"retained query ignored newly unconfirmed persistence");
before.cancel("one",{id:"one",lastAttempt:{queryId:"existing"}});
assert(requests.length===5&&requests[4].url.endsWith("/cancel"),"uncertain policy prevented cancellation of existing work");unmount();`)
}

func TestFrontendSettingsQueryRollbackDistinguishesLateAndFreshPolls(t *testing.T) {
	for _, phase := range []string{"fresh", "before_put", "during_put"} {
		t.Run(phase, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountInsights.js")
			frontendPollingRun(t, vm, `
options={...options,active:false};renderHook(options);
const phase="`+phase+`", old={...config,revision:2}, latest={...config,revision:4,intervalMinutes:22};`)
			frontendPollingRun(t, vm, `ok(requests[0],phase==="fresh"?latest:{...config,revision:3});`)
			frontendPollingRun(t, vm, `
const first=renderHook(options);first.setDraft({...first.draft,intervalMinutes:phase==="fresh"?"44":"22"});
const edited=renderHook(options);
if(phase!=="during_put")fire(30000);`)
			if phase != "fresh" {
				frontendPollingRun(t, vm, `edited.saveSettings();if(phase==="during_put")fire(30000);`)
				frontendPollingRun(t, vm, `ok(requests.find(r=>r.options.method==="PUT"),latest);`)
			}
			frontendPollingRun(t, vm, `ok(requests.slice(1).find(r=>!r.options.method),old);`)
			if phase == "fresh" {
				frontendPollingRun(t, vm, `
edited.saveSettings();const blocked=renderHook(options);blocked.setAutomatic("one",false);
assert(blocked.settingsReadFailed&&blocked.settingsError&&blocked.settings.revision===4&&blocked.draft.intervalMinutes==="44"&&requests.length===2,"fresh rollback left an obsolete policy writable");
fire(30000);`)
				frontendPollingRun(t, vm, `ok(requests[2],latest);`)
				frontendPollingRun(t, vm, `
const recovered=renderHook(options);recovered.saveSettings();
assert(requests.length===4&&!recovered.settingsReadFailed&&JSON.parse(requests[3].options.body).revision===4,"confirmed current revision did not release the policy");unmount();`)
			} else {
				frontendPollingRun(t, vm, `
const recovered=renderHook(options);recovered.setAutomatic("one",false);
assert(!recovered.settingsReadFailed&&!recovered.settingsError&&recovered.settings.revision===4&&requests.length===4,"late poll invalidated the newer confirmed policy");unmount();`)
			}
		})
	}
}
