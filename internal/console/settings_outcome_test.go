package console

import (
	"encoding/json"
	"net/http"
	"testing"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/settings"
)

func TestConnectionSettingsRefusalContract(t *testing.T) {
	for _, tc := range []struct{ name, method, endpoint string }{
		{"protected", "PUT", "/api/integration-settings/sub2api"},
		{"apply", "POST", "/api/sub2api/monitor"},
		{"cpa", "POST", "/api/cpa/settings"},
		{"mail", "PUT", "/api/integration-settings/mail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := isolatedPoolPolicyFixture(t)
			protector, err := credentials.NewMemoryStateProtector()
			if err != nil {
				t.Fatal(err)
			}
			s.integrationSettings = settings.New(s.cfg.OutputRoot, protector)
			config := map[string]any{"baseUrl": "https://sub2.synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{3}}
			body := map[string]any{"revision": 0, "config": config}
			switch tc.name {
			case "cpa":
				body = map[string]any{"baseUrl": "https://cpa.synthetic.invalid", "adminApiKey": "synthetic-test-value", "priority": 0, "weight": 0, "revision": 0}
			case "apply":
				resp := frontendRequest(s, "PUT", "/api/integration-settings/sub2api", body, s.token)
				if resp.Code != 200 {
					t.Fatal("fixture seed", resp.Code)
				}
				body = map[string]any{"protectedRevision": 1, "config": config}
			case "mail":
				body["config"] = map[string]any{"method": "GET", "url": "", "headersText": "{}"}
			}

			expectRefusal := func(code string) {
				t.Helper()
				response := frontendRequest(s, tc.method, tc.endpoint, body, s.token)
				var receipt struct {
					Code, Outcome, Error string
					Uncertain            *bool
				}
				if response.Code != http.StatusConflict || json.Unmarshal(response.Body.Bytes(), &receipt) != nil || receipt.Code != code || receipt.Outcome != "failed" || receipt.Uncertain == nil || *receipt.Uncertain || receipt.Error == "" {
					t.Errorf("want explicit %s, got HTTP %d, code %q outcome %q uncertain specified %v", code, response.Code, receipt.Code, receipt.Outcome, receipt.Uncertain != nil)
				}
			}
			identity, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
			if err != nil {
				t.Fatal(err)
			}
			host, key := "https://pool-monitor-interlock.invalid", identity
			if tc.name == "mail" {
				host, key = "https://console-settings.invalid", identity+"/mail"
			}
			release, err := accountlock.Acquire(host, key)
			if err != nil {
				t.Fatal(err)
			}
			expectRefusal("SETTINGS_BUSY")
			if err := release(); err != nil {
				t.Fatal(err)
			}
			response := frontendRequest(s, tc.method, tc.endpoint, body, s.token)
			if response.Code != http.StatusOK {
				t.Fatalf("explicit retry after release failed %d", response.Code)
			}
			if tc.name == "apply" {
				body["protectedRevision"] = 2
			}
			expectRefusal("SETTINGS_CONFLICT")
			if tc.name == "apply" {
				return
			}
			current := frontendRequest(s, "GET", tc.endpoint, nil, s.token)
			var read struct {
				Revision int
				Weight   int
			}
			if current.Code != 200 || json.Unmarshal(current.Body.Bytes(), &read) != nil || read.Revision != 1 || read.Weight != 0 {
				t.Error("refused write changed the accepted revision or explicit zero weight")
			}
		})
	}
}

func TestFrontendProtectedSettingsRefusalOutcomes(t *testing.T) {
	for _, tc := range []struct{ name, status, response, want string }{
		{"busy", "409", `{code:"SETTINGS_BUSY",error:"号池任务未结案，原配置未改变",outcome:"failed",uncertain:false}`, "retry"},
		{"conflict", "409", `{code:"SETTINGS_CONFLICT",error:"配置已变化",outcome:"failed",uncertain:false}`, "conflict"},
		{"precommit_error", "503", `{code:"SETTINGS_UNAVAILABLE",error:"配置未保存",outcome:"failed",uncertain:false}`, "retry"},
		{"ambiguous_busy", "409", `{code:"SETTINGS_BUSY",error:"配置待核实",outcome:"unknown",uncertain:true}`, "unknown"},
		{"ambiguous_conflict", "409", `{code:"SETTINGS_CONFLICT",error:"配置待核实",outcome:"unknown",uncertain:true}`, "unknown"},
		{"missing_outcome", "409", `{code:"SETTINGS_BUSY",error:"配置待核实"}`, "unknown"},
		{"bad_response", "503", `{error:"故障"}`, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
			frontendPollingRun(t, vm, protectedSettingsHarness+`
protectedOptions.scope="sub2api";storage.set("legacy-mail","retained");renderProtected();ok(requests[0],protectedSnapshot({prior:true},3));
`)
			frontendPollingRun(t, vm, `
var draft={enabled:false,weight:0,groupIds:[]},old=renderProtected();old.save(draft);old.save(draft);
assert(requests.length===2,"duplicate save dispatched");
requests[1].resolve({ok:false,status:`+tc.status+`,json:async()=> (`+tc.response+`)});
`)
			frontendPollingRun(t, vm, `
var view=renderProtected(),want="`+tc.want+`";
assert(view.snapshot.revision===3&&view.snapshot.config.prior&&storage.has("legacy-mail")&&requests.length===2,"refusal lost prior state or automatically wrote");
assert(Boolean(view.conflict)===(want==="conflict"),"wrong version-conflict classification");
assert(view.canSave===(want==="retry"),"wrong explicit retry gate");
if(want==="retry"){
 assert(view.ready&&!view.uncertain&&view.error&&!view.error.includes("配置已变化"),"known refusal hid usable version or invented uncertainty");
 view.save(draft);assert(requests.length===3&&JSON.parse(requests[2].options.body).revision===3,"retry did not retain version");
 ok(requests[2],protectedSnapshot(draft,4,true));
}else{
 old.save(draft);view.save(draft);assert(requests.length===2&&!view.ready,"replayed before readback");
}
`)
			frontendPollingRun(t, vm, `if(want==="retry")assert(renderProtected().snapshot.revision===4&&!storage.has("legacy-mail"),"confirmed retry not applied");unmount();`)
		})
	}
}

func TestFrontendProtectedSettingsLostResponseBindsNextRevisionAndContent(t *testing.T) {
	for _, tc := range []struct {
		name, revision, content string
		matches                 bool
	}{
		{"confirmed", "8", "candidate", true},
		{"unchanged", "7", "candidate", false},
		{"different_content", "8", "{value:2}", false},
		{"later_identical", "9", "candidate", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
			frontendPollingRun(t, vm, protectedSettingsHarness+`
var candidate={value:1};storage.set("legacy-mail","retained");renderProtected();ok(requests[0],protectedSnapshot(candidate,7));`)
			frontendPollingRun(t, vm, `var original=renderProtected();original.save(candidate);requests[1].reject(new Error("lost response"));`)
			frontendPollingRun(t, vm, `
var view=renderProtected();assert(view.uncertain&&!view.conflict&&!view.canSave,"lost response must be checked");
view.save(candidate);original.save(candidate);view.confirm();view.confirm();assert(requests.length===3&&!requests[2].options.method,"recovery did not start with one read");
ok(requests[2],protectedSnapshot(`+tc.content+`,`+tc.revision+`));`)
			if tc.matches {
				frontendPollingRun(t, vm, `assert(requests.length===4&&requests[3].url.endsWith("/confirm")&&JSON.parse(requests[3].options.body).revision===8,"missing local confirmation");
ok(requests[3],protectedSnapshot(candidate,8,true));`)
				frontendPollingRun(t, vm, `view=renderProtected();assert(view.ready&&view.canSave&&!storage.has("legacy-mail"),"valid readback failed");`)
			} else {
				frontendPollingRun(t, vm, `view=renderProtected();assert(requests.length===3&&view.error&&view.canSave&&storage.has("legacy-mail"),"a different write or no write was confirmed as ours");`)
			}
			frontendPollingRun(t, vm, `assert(requests.filter(r=>r.options.method==="PUT").length===1,"unknown save replayed");unmount();`)
		})
	}
}

func TestFrontendProtectedSettingsStaleSuccessCannotClearSource(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
	frontendPollingRun(t, vm, protectedSettingsHarness+`storage.set("legacy-mail","keep");renderProtected();ok(requests[0],protectedSnapshot({value:1},5));`)
	frontendPollingRun(t, vm, `renderProtected().save({value:2});ok(requests[1],protectedSnapshot({value:2},5,true));`)
	frontendPollingRun(t, vm, `var v=renderProtected();assert(v.uncertain&&!v.canSave&&storage.has("legacy-mail"),"non-advancing success accepted");unmount();`)
}

func TestFrontendCPARefusalPreservesDraft(t *testing.T) {
	for _, code := range []string{"SETTINGS_BUSY", "SETTINGS_CONFLICT"} {
		t.Run(code, func(t *testing.T) {
			vm := frontendAppVM(t)
			frontendPollingRun(t, vm, frontendCPASetup)
			frontendPollingRun(t, vm, `cpaState().reload();respondCPA(0,cpaReady);`)
			frontendPollingRun(t, vm, `
var code="`+code+`", busy=code==="SETTINGS_BUSY";
cpaState().setDraft({baseUrl:cpaReady.baseUrl,adminApiKey:"draft-only",priority:"5",weight:"0"});cpaState().save();cpaState().save();assert(requests.length===2,"duplicate write");
respondCPA(1,{code,error:busy?"号池任务尚未结案":"配置已变化",outcome:"failed",uncertain:false},409);`)
			frontendPollingRun(t, vm, `
var reviewed=cpaState();assert(reviewed.draft.adminApiKey==="draft-only"&&reviewed.draft.weight==="0"&&!JSON.stringify([...storage]).includes("draft-only"),"rejected save lost or exposed draft");
assert(reviewed.configured===busy&&Boolean(reviewed.conflict)===!busy&&!reviewed.uncertain,"wrong CPA refusal handling");
reviewed.save();
if(busy){assert(requests.length===3&&JSON.parse(requests[2].options.body).revision===1,"busy refused manual retry");respondCPA(2,{...cpaReady,revision:2,weight:0,priority:5});}
else{assert(requests.length===2,"stale retry");reviewed.reload();respondCPA(2,{...cpaReady,revision:2,weight:9});}`)
			frontendPollingRun(t, vm, `
reviewed=cpaState();assert(requests.length===3&&!reviewed.conflict&&!reviewed.uncertain&&reviewed.configured,"readback auto-wrote or blocked new explicit submission");
if(busy){assert(!reviewed.dirty&&reviewed.draft.adminApiKey==="","saved key retained");}
else{assert(reviewed.dirty&&reviewed.settings.weight===9&&reviewed.draft.weight==="0"&&reviewed.draft.adminApiKey==="draft-only","readback overrode rejected draft");
reviewed.save();assert(JSON.parse(requests[3].options.body).revision===2,"did not use new revision");}`)
		})
	}
}

func TestFrontendCPAWrongSuccessCannotBecomeCurrent(t *testing.T) {
	for _, tc := range []struct{ name, delta string }{
		{"stale", "revision:1"},
		{"later", "revision:3"},
		{"other_address", `baseUrl:"https://other.synthetic.invalid"`},
		{"default_weight", "weight:1"},
		{"wrong_priority", "priority:7"},
		{"not_configured", "configured:false"},
		{"diagnostic", `error:"持久性待核实"`},
		{"unknown", `outcome:"unknown"`},
		{"not_ok", "ok:false"},
		{"uncertain", "uncertain:true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendAppVM(t)
			frontendPollingRun(t, vm, frontendCPASetup)
			frontendPollingRun(t, vm, `cpaState().reload();respondCPA(0,cpaReady);`)
			frontendPollingRun(t, vm, `
cpaState().setDraft({baseUrl:cpaReady.baseUrl,adminApiKey:"draft-only",priority:"5",weight:"0"});cpaState().save();
respondCPA(1,{...cpaReady,revision:2,priority:5,weight:0,`+tc.delta+`});`)
			frontendPollingRun(t, vm, `
var v=cpaState();assert(v.uncertain&&!v.configured&&!v.notice&&v.draft.adminApiKey===""&&v.draft.weight==="0"&&v.settings.revision===1,"inconsistent receipt accepted or draft lost");v.save();assert(requests.length===2,"unknown write repeated");`)
		})
	}
}

func TestSettingsFailureClassification(t *testing.T) {
	vm := frontendInsightsVM(t, "lib/settingsOutcome.js")
	frontendPollingRun(t, vm, `
const active={code:"MAINTENANCE_ACTIVE",outcome:"not_accepted"};
for (const [status,data,connection,policy] of [
  [409,{code:"SETTINGS_BUSY",outcome:"failed",uncertain:false},"refused","refused"],
  [409,{code:"SETTINGS_CONFLICT",outcome:"failed",uncertain:false},"conflict","conflict"],
  [409,{},"unknown","conflict"],[409,{outcome:"failed"},"unknown","conflict"],
  [503,{outcome:"failed"},"unknown","refused"],[503,{outcome:"failed",uncertain:false},"refused","refused"],
  [503,active,"refused","refused"],[503,{},"unknown","unknown"],
  [400,{error:"invalid"},"refused","refused"],
  [409,{outcome:"unknown"},"unknown","unknown"],[409,{uncertain:true},"unknown","unknown"],
  [503,{outcome:"failed",uncertain:true},"unknown","unknown"],
  [503,{...active,uncertain:true},"unknown","unknown"]
]){
 const e={status,data};
 assert(Insights.settingsFailure(e)===connection,"wrong connection outcome for "+status);
 assert(Insights.revisionedSettingsFailure(e)===policy,"wrong policy outcome for "+status);
 for (const check of [Insights.settingsFailure,Insights.revisionedSettingsFailure])
   assert(check({...e,outcome:"unknown"})==="unknown","malformed response must remain unconfirmed");
}`)
}

func TestFrontendProtectedSettingsContradictorySuccessRetainsLocalCopy(t *testing.T) {
	for _, delta := range []string{"uncertain:true", "settingsAvailable:false", "ok:false", `error:"failed"`, `outcome:"unknown"`, `outcome:"failed"`, `persistenceWarning:"未确认"`} {
		t.Run(delta, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
			frontendPollingRun(t, vm, protectedSettingsHarness+`
storage.set("legacy-mail","retained");renderProtected();ok(requests[0],protectedSnapshot({enabled:false},5));`)
			frontendPollingRun(t, vm, `
renderProtected().save({enabled:true});ok(requests[1],{...protectedSnapshot({enabled:true},6,true),`+delta+`});`)
			frontendPollingRun(t, vm, `
var v=renderProtected();v.save({enabled:true});assert(v.uncertain&&!v.canSave&&v.snapshot.revision===5&&storage.has("legacy-mail")&&requests.length===2,"contradictory response removed local source or replayed save");unmount();`)
		})
	}
}

func TestFrontendProtectedSettingsOldConfirmationCannotReplaceNewerDraft(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/protectedIntegrationSettings.js")
	frontendPollingRun(t, vm, protectedSettingsHarness+`
renderProtected();ok(requests[0],protectedSnapshot({value:"before"},2));`)
	frontendPollingRun(t, vm, `
renderProtected().save({value:"candidate"});requests[1].reject(new Error("lost"));`)
	frontendPollingRun(t, vm, `
var stale=renderProtected();stale.confirm();ok(requests[2],protectedSnapshot({value:"candidate"},3));`)
	frontendPollingRun(t, vm, `ok(requests[3],protectedSnapshot({value:"candidate"},3,true));`)
	frontendPollingRun(t, vm, `stale.confirm();stale.adoptServer();assert(requests.length===4&&renderProtected().ready,"retained recovery button reopened a settled verification");unmount();`)
}
