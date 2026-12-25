package console

import (
	"net/http"
	"testing"
)

func TestFrontendTrashPolicyChecksSubmittedRevisionAndDays(t *testing.T) {
	for _, tc := range []struct{ name, patch string }{
		{"stale", "revision:1"}, {"unrelated", "revision:3"}, {"different", "retentionDays:30"},
		{"warning", "persistenceWarning:'未确认'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountTrash.js")
			frontendPollingRun(t, vm, frontendTrashHarness)
			frontendPollingRun(t, vm, `var hook=renderTrash();ok(requests[0],trashSettings);`)
			frontendPollingRun(t, vm, `
hook=renderTrash();hook.setRetentionDraft("7");hook=renderTrash();var saved;
hook.saveSettings({draft:"7",revision:1}).then(result=>saved=result);
ok(requests[1],{...trashSettings,revision:2,retentionDays:7,`+tc.patch+`});
`)
			frontendPollingRun(t, vm, `
hook=renderTrash();assert(saved===false&&hook.uncertain&&hook.retentionDraft==="7","mismatched save response confirmed or discarded the submitted retention policy");
hook.saveSettings();assert(requests.filter(req=>req.options.method==="PUT").length===1,"unverified policy was replayed");
ok(requests[2],trashList([],{...trashSettings,revision:2,retentionDays:30}));
`)
			frontendPollingRun(t, vm, `
hook=renderTrash();assert(hook.uncertain&&hook.retentionDraft==="7","passive refresh cleared the readback requirement");hook.reloadSettings();
ok(requests[3],{...trashSettings,revision:2,retentionDays:30});
`)
			if tc.name == "warning" {
				// The warning explicitly identified revision 2 as seven days.
				// Thirty days cannot become authoritative at that same revision.
				frontendPollingRun(t, vm, `
hook=renderTrash();assert(hook.uncertain&&hook.settingsReadFailed&&hook.settings.retentionDays===7&&hook.retentionDraft==="7","same revision with different days confirmed a disputed policy");
hook.reloadSettings();ok(requests[4],{...trashSettings,revision:3,retentionDays:30});
`)
			}
			frontendPollingRun(t, vm, `hook=renderTrash();assert(!hook.uncertain&&hook.retentionDraft==="30","explicit read did not resolve the policy");unmount();`)
		})
	}
}

func TestFrontendInsightsPolicyChecksSubmittedRevisionAndContents(t *testing.T) {
	for _, tc := range []struct{ name, patch string }{
		{"stale", "revision:1"}, {"unrelated", "revision:3"}, {"different", "intervalMinutes:15"},
		{"disabled", "enabled:false"}, {"lost-exclusion", "excludedAccountIds:[]"}, {"unknown-credits", "includeResetCredits:null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountInsights.js")
			frontendPollingRun(t, vm, `options={...options,active:false};var hook=renderHook(options);`)
			frontendPollingRun(t, vm, `var initial={...config,excludedAccountIds:["a","b"]};ok(requests[0],initial);`)
			frontendPollingRun(t, vm, `
hook=renderHook(options);hook.setDraft({...hook.draft,intervalMinutes:"30"});hook=renderHook(options);var saved;
hook.saveSettings().then(result=>saved=result);
ok(requests[1],{...initial,revision:2,intervalMinutes:30,`+tc.patch+`});
`)
			frontendPollingRun(t, vm, `
hook=renderHook(options);assert(saved===false&&hook.verificationRequired&&hook.draft.intervalMinutes==="30"&&hook.settings.revision===1,"incorrect revision or changed policy confirmed without matching the submitted contents");
hook.saveSettings();assert(requests.length===2,"unverified query settings replayed");hook.reloadSettings();ok(requests[2],initial);
`)
			frontendPollingRun(t, vm, `
hook=renderHook(options);assert(!hook.verificationRequired,"valid readback did not restore explicit save");
hook.saveSettings({...hook.draft,excludedAccountIds:["b","a","a"]}).then(result=>saved=result);
ok(requests[3],{...initial,revision:2});
`)
			frontendPollingRun(t, vm, `hook=renderHook(options);assert(saved===true&&!hook.dirty&&hook.settings.revision===2,"sorted, deduplicated exclusions did not match");unmount();`)
		})
	}
}

func TestFrontendInsightsPartialSettingsCannotClearExclusions(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, `options={...options,active:false};var hook=renderHook(options);`)
	frontendPollingRun(t, vm, `ok(requests[0],{...config,excludedAccountIds:["a"]});`)
	frontendPollingRun(t, vm, `hook=renderHook(options);fire(30000);`)
	frontendPollingRun(t, vm, `var broken={...config,revision:2};delete broken.excludedAccountIds;ok(requests[1],broken);`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);assert(hook.settingsError&&hook.settings.excludedAccountIds.join()==="a"&&hook.settings.revision===1,"incomplete read cleared authoritative exclusions");
hook.reloadSettings();ok(requests[2],{...config,revision:2,excludedAccountIds:[]});
`)
	frontendPollingRun(t, vm, `hook=renderHook(options);assert(!hook.settingsError&&hook.settings.excludedAccountIds.length===0,"explicit empty list was not applied");unmount();`)
}

func TestFrontendPolicyRejectsContradictorySuccess(t *testing.T) {
	for _, policy := range []struct{ name, file, start, initial, edit, render, value, blocked string }{
		{"queries", "hooks/accountInsights.js", `options={...options,active:false};var hook=renderHook(options);`, "config",
			`hook.setDraft({...config,intervalMinutes:30});`, `renderHook(options)`, `{...config,revision:2,intervalMinutes:30}`, `hook.verificationRequired`},
		{"retention", "hooks/accountTrash.js", frontendTrashHarness + `var hook=renderTrash();`, "trashSettings",
			`hook.setRetentionDraft("7");`, `renderTrash()`, `{...trashSettings,revision:2,retentionDays:7}`, `hook.uncertain`},
	} {
		for _, tc := range []struct{ name, patch string }{
			{"uncertain", "uncertain:true"}, {"failed", "outcome:'failed'"}, {"unknown", "outcome:'unknown'"},
			{"not-ok", "ok:false"}, {"unavailable", "settingsAvailable:false"}, {"error", "error:'synthetic fault'"},
		} {
			t.Run(policy.name+"/"+tc.name, func(t *testing.T) {
				vm := frontendInsightsVM(t, policy.file)
				frontendPollingRun(t, vm, policy.start)
				frontendPollingRun(t, vm, `ok(requests[0],`+policy.initial+`);`)
				frontendPollingRun(t, vm, `
const renderCurrent=()=>`+policy.render+`, value=`+policy.value+`, problem={`+tc.patch+`};
hook=renderCurrent();`+policy.edit+`hook=renderCurrent();var saved;hook.saveSettings().then(result=>saved=result);
ok(requests[1],{settings:value,...problem});
`)
				frontendPollingRun(t, vm, `
hook=renderCurrent();assert(saved===false&&`+policy.blocked+`&&hook.settings.revision===1&&hook.dirty,"contradictory HTTP success confirmed or discarded the draft");
hook.saveSettings();assert(requests.filter(req=>req.options.method==="PUT").length===1,"unknown response replayed a write");
hook.reloadSettings();ok(requests.at(-1),{settings:{...value,...problem}});
`)
				frontendPollingRun(t, vm, `
hook=renderCurrent();assert(`+policy.blocked+`&&hook.settings.revision===1&&hook.dirty,"contradictory nested readback released verification");
hook.reloadSettings();ok(requests.at(-1),{ok:true,settings:value});
`)
				frontendPollingRun(t, vm, `hook=renderCurrent();assert(!(`+policy.blocked+`)&&hook.settings.revision===2&&!hook.dirty,"verified readback did not restore editing");unmount();`)
			})
		}
	}
}

func TestFrontendPolicyMaintenanceRefusalPreservesDraftAndRetry(t *testing.T) {
	s, _, _ := trashConsole(t)
	if err := s.maintenance.Change(t.Context(), true, 0); err != nil {
		t.Fatal(err)
	}
	s.applyMaintenance()
	for _, tc := range []struct{ name, file, endpoint, start, save, check string }{
		{"queries", "hooks/accountInsights.js", "/api/account-insights/settings",
			`options={...options,active:false};var hook=renderHook(options);`, `ok(requests[0],config);`,
			`hook=renderHook(options);hook.setDraft({...hook.draft,intervalMinutes:30});hook=renderHook(options);`},
		{"retention", "hooks/accountTrash.js", "/api/account-trash/settings",
			frontendTrashHarness + `var hook=renderTrash();`, `ok(requests[0],trashSettings);`,
			`hook=renderTrash();hook.setRetentionDraft("7");hook=renderTrash();`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := trashRequest(s, http.MethodPut, tc.endpoint, "{}")
			if w.Code != http.StatusServiceUnavailable {
				t.Fatal("maintenance did not refuse the request")
			}
			vm := frontendInsightsVM(t, tc.file)
			if err := vm.Set("refusal", w.Body.String()); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, tc.start)
			frontendPollingRun(t, vm, tc.save)
			frontendPollingRun(t, vm, tc.check+`
var renderCurrent=()=>typeof renderTrash==="function"?renderTrash():renderHook(options);
hook.saveSettings();requests[1].resolve({ok:false,status:503,json:async()=>JSON.parse(refusal)});
`)
			frontendPollingRun(t, vm, `
hook=renderCurrent();assert(hook.dirty&&!hook.uncertain&&!hook.verificationRequired&&hook.settingsError.includes("维护"),"explicit maintenance refusal became an unknown commit or removed the draft");
const writes=()=>requests.filter(r=>r.options.method==="PUT");
assert(writes().length===1,"refused save replayed");hook.saveSettings();
assert(writes().length===2&&writes()[1].options.body===writes()[0].options.body,"explicit retry lost the saved generation or draft");unmount();
`)
		})
	}
}

func TestFrontendPolicySaveKeepsLaterEdits(t *testing.T) {
	t.Run("retention", func(t *testing.T) {
		vm := frontendInsightsVM(t, "hooks/accountTrash.js")
		frontendPollingRun(t, vm, frontendTrashHarness+`var hook=renderTrash();ok(requests[0],trashSettings);`)
		frontendPollingRun(t, vm, `
hook=renderTrash();hook.setRetentionDraft("7");hook=renderTrash();hook.saveSettings();
hook.setRetentionDraft("0");hook=renderTrash();ok(requests[1],{...trashSettings,revision:2,retentionDays:7});
`)
		frontendPollingRun(t, vm, `
hook=renderTrash();assert(hook.settings.revision===2&&hook.retentionDraft==="0"&&hook.dirty,"later zero-day edit was silently overwritten");
ok(requests[2],trashList([],{...trashSettings,revision:2,retentionDays:7}));
`)
		frontendPollingRun(t, vm, `
hook=renderTrash();assert(hook.retentionDraft==="0"&&hook.dirty,"list read discarded later edit");
hook.resetDraft();hook=renderTrash();var saved;hook.saveSettings().then(value=>saved=value);
ok(requests[3],{...trashSettings,revision:2,retentionDays:7});
`)
		frontendPollingRun(t, vm, `assert(saved===true&&!renderTrash().uncertain,"an unchanged retention policy must accept its original revision");unmount();`)
	})
	t.Run("queries", func(t *testing.T) {
		vm := frontendInsightsVM(t, "hooks/accountInsights.js")
		frontendPollingRun(t, vm, `options={...options,active:false};var hook=renderHook(options);`)
		frontendPollingRun(t, vm, `ok(requests[0],config);`)
		frontendPollingRun(t, vm, `
hook=renderHook(options);hook.setDraft({...config,intervalMinutes:30});hook=renderHook(options);hook.saveSettings();
hook.setDraft({...config,intervalMinutes:15,enabled:false});hook=renderHook(options);ok(requests[1],{...config,intervalMinutes:30,revision:2});
`)
		frontendPollingRun(t, vm, `
hook=renderHook(options);assert(hook.settings.revision===2&&hook.settings.enabled&&!hook.draft.enabled&&hook.draft.intervalMinutes===15&&hook.dirty,"a later edit was replaced by the earlier response");
hook.saveSettings();const next=JSON.parse(requests[2].options.body);assert(next.revision===2&&!next.enabled,"explicit follow-up did not use the acknowledged revision");unmount();
`)
	})
	t.Run("query-poll-observed-commit-before-receipt", func(t *testing.T) {
		vm := frontendInsightsVM(t, "hooks/accountInsights.js")
		frontendPollingRun(t, vm, `options={...options,active:false};var hook=renderHook(options);`)
		frontendPollingRun(t, vm, `ok(requests[0],config);`)
		frontendPollingRun(t, vm, `
hook=renderHook(options);hook.setDraft({...config,intervalMinutes:30});hook=renderHook(options);hook.saveSettings();
hook.setDraft({...config,intervalMinutes:45});hook=renderHook(options);fire(30000);
`)
		frontendPollingRun(t, vm, `var committed={...config,intervalMinutes:30,revision:2};ok(requests[2],committed);`)
		frontendPollingRun(t, vm, `hook=renderHook(options);ok(requests[1],committed);`)
		frontendPollingRun(t, vm, `
hook=renderHook(options);assert(hook.settings.revision===2&&hook.draft.revision===2&&hook.draft.intervalMinutes===45&&hook.dirty,"poll and PUT acknowledgement discarded the later edit");
hook.saveSettings();const next=JSON.parse(requests[3].options.body);assert(next.revision===2&&next.intervalMinutes===45,"follow-up discarded the draft or used an obsolete revision");unmount();
`)
	})
}

func TestFrontendInsightExclusionsRequireCurrentSubject(t *testing.T) {
	vm := frontendCredentialObservationVM(t, "hooks/accountInsights.js")
	frontendPollingRun(t, vm, credentialObservationFixture+`
var current=true;options={...options,active:false,subjects:observationSubjects,isCurrent:()=>current};
var hook=renderHook(options);
`)
	frontendPollingRun(t, vm, `ok(requests[0],config);`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);const stale=hook.setAutomatic;current=false;stale(observationCredential,false);
assert(requests.length===1,"unverified directory authorized an exclusion update");
current=true; options={...options,subjects:[observationSubjects[0],{...observationSubjects[1],authorizationRevision:"new-generation"}]};
hook=renderHook(options);stale(observationCredential,false);
assert(requests.length===1,"old subject generation authorized an exclusion update");
hook.setAutomatic(observationCredential,false);
assert(requests.length===2&&JSON.parse(requests[1].options.body).excludedAccountIds.join()===observationCredential,"verified exclusion lost the credential identity");unmount();
`)
}

func TestFrontendInsightExclusionDoesNotSubmitOrDiscardPolicyDraft(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		name := "current-draft"
		if parallel {
			name = "stale-draft-after-other-save"
		}
		t.Run(name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountInsights.js")
			frontendPollingRun(t, vm, `options={...options,active:false};var hook=renderHook(options);`)
			frontendPollingRun(t, vm, `ok(requests[0],config);`)
			frontendPollingRun(t, vm, `hook=renderHook(options);hook.setDraft({...hook.draft,enabled:false,intervalMinutes:"45"});hook=renderHook(options);var base=config;`)
			if parallel {
				frontendPollingRun(t, vm, `fire(30000);`)
				frontendPollingRun(t, vm, `base={...config,revision:2,intervalMinutes:8};ok(requests[1],base);`)
			}
			frontendPollingRun(t, vm, `
hook=renderHook(options);hook.setAutomatic("one",false);const write=requests.at(-1),body=JSON.parse(write.options.body);
assert(body.revision===base.revision&&body.enabled&&body.intervalMinutes===base.intervalMinutes&&body.excludedAccountIds.join()==="one","exclusion submitted an unsaved change or overwrote a newer setting");
ok(write,{...base,revision:base.revision+1,excludedAccountIds:["one"]});
`)
			frontendPollingRun(t, vm, `
hook=renderHook(options);assert(hook.settings.excludedAccountIds.join()==="one"&&!hook.draft.enabled&&hook.draft.intervalMinutes==="45"&&hook.dirty,"exclusion discarded independent unsaved policy edits");
hook.saveSettings();const next=JSON.parse(requests.at(-1).options.body);
if(base.revision===1)assert(next.revision===2&&next.excludedAccountIds.join()==="one","follow-up save lost the exclusion or submitted an obsolete version");
else assert(next.revision===1,"a stale unrelated draft was rebased over another session's settings");unmount();
`)
		})
	}
}

func TestFrontendInsightExclusionControlFollowsDirectoryAuthority(t *testing.T) {
	vm := frontendInsightsVM(t, "components/account-insights.jsx")
	frontendPollingRun(t, vm, `
var current=false,insights={settings:config,settingsLoaded:true,canAct:()=>current};
function toggle(){const tree=renderComponent("AccountInsightsDialog",{subject:{id:"one",authorizationMethod:"chatgpt"},token:"synthetic",insights,onClose(){}});return findMatching(tree,n=>n.type==="input"&&n.props.type==="checkbox");}
assert(toggle().props.disabled,"automatic query control remained enabled on an unverified directory");
current=true;assert(!toggle().props.disabled,"restored directory did not restore the exclusion control");unmount();
`)
}
