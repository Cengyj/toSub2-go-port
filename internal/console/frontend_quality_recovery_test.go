package console

import "testing"

func TestFrontendQualityValidatedRecoveryOnly(t *testing.T) {
	for _, tc := range []struct {
		name, patch string
		repairable  bool
	}{
		{"readable", `{}`, true},
		{"unreadable", `{canResave:false}`, false},
		{"missing_warning", `{settings:qualityConfig}`, false},
		{"stale", `{settings:{...qualityConfig,revision:1,persistenceWarning:"未确认"}}`, false},
		{"invalid", `{settings:{...qualityConfig,revision:3,enabled:null,persistenceWarning:"未确认"}}`, false},
		{"no_status", `{settingsAvailable:undefined}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountQuality.js")
			frontendPollingRun(t, vm, qualityHookSetup+`
qualityOptions={...qualityOptions,active:false,context:"settings"};
var q=renderQuality(qualityOptions);ok(requests[0],{...qualityConfig,revision:2});`)
			frontendPollingRun(t, vm, `
q=renderQuality(qualityOptions);q.setDraft({...q.draft,beforeUpload:true});q=renderQuality(qualityOptions);q.saveSettings();
requests[1].resolve({ok:false,status:503,json:async()=>({error:"未确认",uncertain:true,outcome:"unknown"})});`)
			frontendPollingRun(t, vm, `
q=renderQuality(qualityOptions);assert(q.settingsVerificationRequired&&q.uncertain,"unknown save did not block");q.reloadSettings();
requests[2].resolve({ok:false,status:503,json:async()=>({error:"持久性未确认",canResave:true,settingsAvailable:false,
 settings:{...qualityConfig,revision:3,beforeUpload:true,persistenceWarning:"未确认"},...`+tc.patch+`})});`)
			if tc.repairable {
				frontendPollingRun(t, vm, `
q=renderQuality(qualityOptions);assert(!q.settingsVerificationRequired&&q.uncertain&&q.settings.revision===3&&q.settings.persistenceWarning&&!q.canSubmit(["one"]),"readable error permanently locked policy or enabled work");
assert(requests.length===3,"readback performed write");q.saveSettings();q.saveSettings();
assert(requests.length===4&&JSON.parse(requests[3].options.body).revision===3,"explicit repair lost revision or repeated");
ok(requests[3],{...qualityConfig,revision:4,beforeUpload:true});`)
				frontendPollingRun(t, vm, `q=renderQuality(qualityOptions);assert(!q.uncertain&&!q.settingsVerificationRequired&&q.settings.revision===4,"explicit save did not clear warning");unmount();`)
			} else {
				frontendPollingRun(t, vm, `q=renderQuality(qualityOptions);q.saveSettings();assert(q.uncertain&&q.settingsVerificationRequired&&q.settings.revision===2&&requests.length===3,"untrusted recovery accepted");unmount();`)
			}
		})
	}
}

func TestFrontendQualitySaveMatchesSubmittedPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, delta string
		ok          bool
	}{
		{"valid", "", true},
		{"prior", "revision:1", false},
		{"newer", "revision:3", false},
		{"changed", "blockFailed:true", false},
		{"cooldown", "cooldownSeconds:60", false},
		{"warning", `persistenceWarning:"待核实"`, false},
		{"contradictory", "uncertain:true", false},
		{"not_available", "settingsAvailable:false", false},
		{"diagnostic", `error:"保存失败"`, false},
		{"failed", `outcome:"failed"`, false},
		{"not_ok", "ok:false", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountQuality.js")
			frontendPollingRun(t, vm, qualityHookSetup+`
qualityOptions={...qualityOptions,active:false,context:"settings"};
var q=renderQuality(qualityOptions),result;ok(requests[0],qualityConfig);`)
			frontendPollingRun(t, vm, `
q=renderQuality(qualityOptions);q.setDraft({...q.draft,blockFailed:false,cooldownSeconds:0});q=renderQuality(qualityOptions);
q.saveSettings().then(x=>result=x);q.setDraft(d=>({...d,model:"later"}));q=renderQuality(qualityOptions);
ok(requests[1],{...qualityConfig,revision:2,blockFailed:false,cooldownSeconds:0,`+tc.delta+`});`)
			if tc.ok {
				frontendPollingRun(t, vm, `q=renderQuality(qualityOptions);assert(result===true&&q.settings.revision===2&&!q.uncertain&&q.dirty&&q.draft.model==="later","successful write discarded newer draft");unmount();`)
			} else {
				frontendPollingRun(t, vm, `q=renderQuality(qualityOptions);q.saveSettings();assert(result===false&&q.uncertain&&q.settingsVerificationRequired&&q.draft.model==="later"&&requests.length===2,"contradictory response became success, draft lost or replayed");unmount();`)
			}
		})
	}
}
