package console

import (
	"encoding/json"
	"strings"
	"testing"

	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/sub2api"
)

func TestFrontendConnectionEquivalenceCPA(t *testing.T) {
	const input = "HtTpS://cpa.synthetic.invalid:8443/Prefix/v0/management/"
	const base = "https://cpa.synthetic.invalid:8443/Prefix"
	if got, err := cpa.ValidateBaseURL(input); err != nil || got != base {
		t.Fatal("unexpected CPA destination normalization")
	}
	for _, tc := range []struct {
		name, receipt string
	}{
		{"same", base},
		{"scheme", "http://cpa.synthetic.invalid:8443/Prefix"},
		{"host", "https://CPA.synthetic.invalid:8443/Prefix"},
		{"port", "https://cpa.synthetic.invalid:8444/Prefix"},
		{"path", "https://cpa.synthetic.invalid:8443/prefix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendAppVM(t)
			frontendPollingRun(t, vm, frontendCPASetup)
			frontendPollingRun(t, vm, `cpaState().reload();respondCPA(0,cpaReady);`)
			frontendPollingRun(t, vm, `
cpaState().setDraft({baseUrl:"`+input+`",adminApiKey:"synthetic"});
const old=cpaState();old.save();old.save();
assert(requests.length===2&&requests[1].options.method==="POST","missing or repeated CPA save");
respondCPA(1,{...cpaReady,baseUrl:"`+tc.receipt+`",revision:2});`)
			frontendPollingRun(t, vm, `
old.save();const current=cpaState(),same="`+tc.name+`"==="same";
assert(current.configured===same&&current.uncertain===!same&&current.settings.revision===(same?2:1),"CPA address misclassified");
assert(requests.length===2&&!current.draft.adminApiKey,"replayed save or retained key");`)
		})
	}
}

func TestFrontendConnectionEquivalenceSub2(t *testing.T) {
	cfg, _, err := sub2api.ParseUploadSettings(map[string]any{
		"baseUrl": "HTTPS://synthetic.invalid/Prefix/", "adminApiKey": fixtureScopedKey,
		"groupIds": []string{"003", "+2", "3", "02"},
	})
	if err != nil || cfg.BaseURL != "https://synthetic.invalid/Prefix" || len(cfg.GroupIDs) != 2 || cfg.GroupIDs[0] != 3 || cfg.GroupIDs[1] != 2 {
		t.Fatal("unexpected Sub2API destination normalization")
	}
	for _, tc := range []struct {
		name, delta string
	}{
		{"same", ""},
		{"scheme", `baseUrl:"http://synthetic.invalid/Prefix"`},
		{"path", `baseUrl:"https://synthetic.invalid/prefix"`},
		{"order", "groupIds:[2,3]"},
		{"duplicate", "groupIds:[3,2,2]"},
		{"missing", "groupIds:[3]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
			frontendPollingRun(t, vm, strings.Replace(sub2StoredRead, "renderSub2();ok(requests[0]", `
Object.assign(stored,{baseUrl:"HTTPS://synthetic.invalid/Prefix/",groupIds:["003","+2","3","02"]});
renderSub2();ok(requests[0]`, 1))
			frontendPollingRun(t, vm, `
renderSub2();const old=renderSub2().editor;old.applySaved();old.applySaved();
assert(requests.length===2&&requests[1].options.body==='{"protectedRevision":5}',"application wrote the settings or changed the revision");
ok(requests[1],{configured:true,applied:true,protectedRevision:5,enabled:false,baseUrl:"https://synthetic.invalid/Prefix",
 groupIds:[3,2],excludedPlanTypes:[],openaiRequestTimezone:"America/Los_Angeles",`+tc.delta+`});`)
			frontendPollingRun(t, vm, `
old.applySaved();const current=renderSub2(),same="`+tc.name+`"==="same";
assert(current.applied===same&&current.verificationRequired===!same&&requests.length===2,"Sub2API scope misclassified or application repeated");unmount();`)
		})
	}
}

func TestFrontendConnectionEquivalencePendingDraft(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2StoredRead)
	frontendPollingRun(t, vm, `
renderSub2();const initial=renderSub2().editor.sub2apiSettingsDraft;
function edit(patch){renderSub2().editor.setSub2apiSettingsDraft({...initial,...patch});return renderSub2().editor;}
for(const groupIds of [["03","+2","3"],[3,2],["3","0002"]]){
 const same=edit({baseUrl:"HTTPS://synthetic.invalid",groupIds});same.saveSub2ApiSettings({preventDefault(){}});
 assert(same.applyOnly&&requests.length===1,"an equivalent pending connection repeated PUT");
}
for(const id of ["-3","0","3.0","3e0","0x3","9007199254740992","03x"]){
 assert(!edit({groupIds:[id,"2"]}).applyOnly,"invalid textual group matched an existing scope");
}
for(const patch of [{baseUrl:"https://SYNTHETIC.invalid"},{baseUrl:"https://synthetic.invalid:443"},{groupIds:["02","03"]},{adminApiKey:"changed"}]){
 assert(!edit(patch).applyOnly,"a different destination, group order or key was ignored");
}
unmount();`)
}

func TestFrontendConnectionEquivalenceSub2AddressBeforeSave(t *testing.T) {
	invalid := []string{
		"", "http://", "https:///path", "ftp://synthetic.invalid",
		"https://@synthetic.invalid", "https://user:pass@synthetic.invalid/prefix",
		"https://synthetic.invalid?", "https://synthetic.invalid/prefix?view=1",
		"https://synthetic.invalid/prefix#fragment", "https://synthetic.invalid/##",
		"https://invalid host", "https://synthetic.invalid:bad/path", "https://[::1",
		"https://synthetic%40invalid/path", "https://bad\\host/path",
		"https://synthetic.invalid/invalid%2", "https://synthetic.invalid/prefix\nnext",
	}
	valid := []string{
		"https://synthetic.invalid", "http://127.0.0.1:8080/Prefix/",
		"https://synthetic.invalid/path/@user/%3F/%23", "https://synthetic.invalid/Prefix/#",
		"http://[::1]:8080/Prefix", "https://[fe80::1%25en0]/prefix", "https://[fe80::2%25Eth%201]/",
	}
	for _, urls := range []struct {
		values []string
		valid  bool
	}{{invalid, false}, {valid, true}} {
		for _, address := range urls.values {
			_, _, err := sub2api.ParseUploadSettings(map[string]any{"baseUrl": address, "adminApiKey": fixtureScopedKey})
			if (err == nil) != urls.valid {
				t.Fatalf("unexpected server validation for %q", address)
			}
		}
	}
	for _, mode := range []string{"protected", "browser"} {
		t.Run(mode, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
			if err := vm.Set("invalidAddresses", invalid); err != nil {
				t.Fatal(err)
			}
			setup, _, _ := strings.Cut(sub2GroupSettingsHarness, "renderSub2();ok(requests[0]")
			frontendPollingRun(t, vm, setup+`
const protectedStorage="`+mode+`"==="protected", legacyKey="chatgpt-onboarding.sub2api-upload-settings-v1";
settingsOptions.protectedStorage=protectedStorage;
storage.set(legacyKey,"{}");renderSub2();
if(protectedStorage)ok(requests[0],{...groupSnapshot(stored),applied:true,verified:false});`)
			frontendPollingRun(t, vm, `
renderSub2();renderSub2().open();
const before=renderSub2().settings;
function saveAddress(baseUrl){
 renderSub2().editor.setSub2apiSettingsDraft(d=>({...d,baseUrl}));
 // Enter the key for this destination explicitly. The address parser must
 // decide admission, independently of the cross-destination key guard.
 renderSub2().editor.setSub2apiSettingsDraft({...stored,baseUrl});
 const form=renderSub2().editor, event={preventDefault(){}};
 form.saveSub2ApiSettings(event);form.saveSub2ApiSettings(event);
}
for(const address of invalidAddresses){
 saveAddress(address);const rejected=renderSub2();
 assert(requests.length===(protectedStorage?1:0)&&!rejected.saving&&rejected.editor.sub2apiSettingsError,"invalid address reached storage or application");
 assert(rejected.settings===before&&rejected.editor.sub2apiSettingsDraft.baseUrl===address&&storage.get(legacyKey)==="{}","rejection dropped the draft or a saved copy");
}`)
			for _, address := range valid {
				encoded, _ := json.Marshal(address)
				frontendPollingRun(t, vm, `{
 const address=`+string(encoded)+`,count=requests.length;
 saveAddress(address);const req=requests.at(-1);
 assert(requests.length===count+1&&req.options.method===(protectedStorage?"PUT":"POST"),"valid address rejected or submitted twice");
 const submitted=JSON.parse(req.options.body).config.baseUrl;
 assert(submitted===address.replace(/#$/,"").replace(/\/+$/,""),"valid prefix changed or empty fragment retained");
 req.resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_BUSY",outcome:"failed",uncertain:false})});
}`)
			}
			frontendPollingRun(t, vm, `unmount();`)
		})
	}
}

func TestFrontendConnectionEquivalenceCPAClearAndRetain(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		submit      bool
	}{
		{"root_path_only", "/", false},
		{"multiple_slashes", "  ///  ", false},
		{"explicit_disconnect", "", true},
		{"same_scheme", "HTTPS://cpa.synthetic.invalid/", true},
		{"same_management_root", "https://cpa.synthetic.invalid/v0/management/", true},
		{"different_port", "https://cpa.synthetic.invalid:443", false},
		{"different_path", "https://cpa.synthetic.invalid/Prefix/v0/management", false},
		{"different_scheme", "http://cpa.synthetic.invalid", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.input != "" {
				normalized, err := cpa.ValidateBaseURL(tc.input)
				if (err == nil && normalized == "https://cpa.synthetic.invalid") != tc.submit {
					t.Fatal("fixture disagrees with CPA destination validation")
				}
			}
			vm := frontendAppVM(t)
			if err := vm.Set("requestedAddress", tc.input); err != nil {
				t.Fatal(err)
			}
			if err := vm.Set("shouldSubmit", tc.submit); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendCPASetup)
			frontendPollingRun(t, vm, `cpaState().reload();respondCPA(0,cpaReady);`)
			frontendPollingRun(t, vm, `
cpaState().setDraft({baseUrl:requestedAddress,adminApiKey:"",weight:"0"});
const submit=cpaState().save;submit();submit();
assert(requests.length===(shouldSubmit?2:1),"CPA cleared on an invalid address or refused the original destination");
if(shouldSubmit){
  const sent=JSON.parse(requests[1].options.body);
  assert((sent.baseUrl==="")===(requestedAddress==="")&&sent.adminApiKey===""&&sent.revision===1,"incorrect clear or secret reuse");
  respondCPA(1,{...cpaReady,revision:2,baseUrl:requestedAddress?cpaReady.baseUrl:"",hasApiKey:!!requestedAddress,configured:!!requestedAddress,weight:requestedAddress?0:1});
}
`)
			frontendPollingRun(t, vm, `
const next=cpaState();
if(shouldSubmit)assert(next.settings.revision===2&&!next.uncertain&&next.configured===!!requestedAddress,"definitive CPA receipt was not accepted");
else assert(next.error&&next.draft.baseUrl===requestedAddress&&next.settings.revision===1,"refused destination overwrote draft or current revision");
`)
		})
	}
}
