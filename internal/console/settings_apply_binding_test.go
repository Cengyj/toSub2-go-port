package console

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/settings"
)

// Use the real storage and application endpoints. No external connection is
// required for a local settings commit or for rejecting mismatched input.
func TestProtectedRevisionNullCannotSelectLegacyApplication(t *testing.T) {
	for _, path := range []string{"/api/mail-request-config", "/api/sub2api/monitor"} {
		t.Run(path, func(t *testing.T) {
			for _, value := range []any{nil, 0, -1, true, "1", 1.5} {
				s := isolatedPoolPolicyFixture(t)
				cfg := map[string]any{"method": "POST", "url": "https://synthetic.invalid/mail"}
				if path == "/api/sub2api/monitor" {
					cfg = map[string]any{"baseUrl": "https://synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{2}}
				}
				got := frontendRequest(s, http.MethodPost, path, map[string]any{"config": cfg, "protectedRevision": value}, s.token)
				if got.Code != 400 || s.mail.URL != "" || s.monitorConfig.BaseURL == "https://synthetic.invalid" {
					t.Fatalf("invalid revision %v applied as a legacy configuration, HTTP %d", value, got.Code)
				}
			}
		})
	}
}

func TestProtectedSub2ApplyUsesOnlyLeasedSettings(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	setSub2FixtureConnection(t, s, 11)
	p, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	s.integrationSettings = settings.New(s.cfg.OutputRoot, p)
	const endpoint = "/api/sub2api/monitor"
	base := "https://saved.synthetic.invalid"
	config := map[string]any{"baseUrl": base, "adminApiKey": fixtureScopedKey, "groupIds": []string{"2", "3"}, "concurrency": "0", "priority": "0", "openaiRequestTimezone": "UTC", "modelWhitelist": "one,two"}
	saved := frontendRequest(s, http.MethodPut, "/api/integration-settings/sub2api", map[string]any{"revision": 0, "config": config}, s.token)
	if saved.Code != 200 {
		t.Fatal("seed", saved.Code)
	}
	before, err := os.ReadFile(s.monitorFile())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		field string
		value any
	}{
		{"baseUrl", "https://different.synthetic.invalid"},
		{"adminApiKey", rotatedScopedKey},
		{"groupIds", []int{}},
		{"groupIds", []int{2}},
		{"priority", ""},
		{"concurrency", "9"},
		{"modelWhitelist", "other"},
		{"openaiRequestTimezone", "Asia/Shanghai"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			request := maps.Clone(config)
			request[tc.field] = tc.value
			response := frontendRequest(s, http.MethodPost, endpoint, map[string]any{"protectedRevision": 1, "config": request}, s.token)
			if response.Code != 409 || !bytes.Contains(response.Body.Bytes(), []byte("SETTINGS_CONFLICT")) || bytes.Contains(response.Body.Bytes(), []byte("adm_sc_")) {
				t.Fatalf("wrong connection accepted or unsafe error: HTTP %d", response.Code)
			}
			if after, err := os.ReadFile(s.monitorFile()); err != nil || !bytes.Equal(before, after) {
				t.Error("refused apply changed runtime file")
			}
		})
	}
	for _, tc := range []struct {
		name string
		body any
	}{
		{"revision only", map[string]any{"protectedRevision": 1}},
		{"compatible explicit config", map[string]any{"protectedRevision": 1, "config": config}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := frontendRequest(s, http.MethodPost, endpoint, tc.body, s.token)
			var actual struct {
				ProtectedRevision   int
				Configured, Applied bool
				BaseURL             string
				GroupIDs            []int
			}
			if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &actual) != nil || actual.ProtectedRevision != 1 || !actual.Configured || !actual.Applied || actual.BaseURL != base || len(actual.GroupIDs) != 2 || actual.GroupIDs[0] != 2 || actual.GroupIDs[1] != 3 || bytes.Contains(response.Body.Bytes(), []byte(fixtureScopedKey)) {
				t.Fatalf("unbound or mismatched receipt: HTTP %d, applied %v revision %d", response.Code, actual.Applied, actual.ProtectedRevision)
			}
			if cfg, err := s.integrationSettings.Load(t.Context(), settings.Sub2API); err != nil || cfg.Revision != 1 || !s.sub2SettingsApplied(cfg) {
				t.Fatal("stored and active generations disagree", err)
			}
		})
	}
}

func TestProtectedMailApplyBindsContentAndReleasesLeaseBeforeResponse(t *testing.T) {
	s := isolatedPoolPolicyFixture(t)
	p, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	s.integrationSettings = settings.New(s.cfg.OutputRoot, p)
	_, err = s.integrationSettings.Save(t.Context(), settings.Mail, 0, json.RawMessage(`{"method":"POST","url":"https://mail.synthetic.invalid/one","headersText":"{}"}`))
	if err != nil {
		t.Fatal(err)
	}
	apply := func(url string) int {
		body, err := json.Marshal(map[string]any{"protectedRevision": 1, "config": map[string]any{"method": "POST", "url": url}})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/mail-request-config", bytes.NewReader(body))
		req.Host = "127.0.0.1"
		req.Header.Set("X-Console-Token", s.token)
		checked := false
		w := &poolPolicyResponseProbe{ResponseRecorder: httptest.NewRecorder(), onHeader: func() {
			_, release, err := s.integrationSettings.HoldRevision(t.Context(), settings.Mail, 1)
			if err != nil {
				t.Fatal("response blocked local settings access", err)
			}
			_ = release()
			checked = true
		}}
		s.Handler().ServeHTTP(w, req)
		if !checked {
			t.Fatal("missing mail configuration receipt")
		}
		return w.Code
	}
	if status := apply("https://mail.synthetic.invalid/two"); status != 409 || s.mail.URL != "" {
		t.Errorf("wrong mail endpoint entered process state: HTTP %d", status)
	}
	if status := apply("https://mail.synthetic.invalid/one"); status != 200 || s.mail.URL != "https://mail.synthetic.invalid/one" {
		t.Fatal("current endpoint rejected", status)
	}
}

func TestFrontendProtectedApplyBindsReceiptAndAvoidsRepeatingPrivateConfig(t *testing.T) {
	for _, tc := range []struct {
		name, delta string
		ok          bool
	}{
		{"confirmed", "", true},
		{"stale", "protectedRevision:4", false},
		{"wrong_target", `baseUrl:"https://other.synthetic.invalid"`, false},
		{"other_groups", "groupIds:[3]", false},
		{"not_configured", "configured:false", false},
		{"not_applied", "applied:false", false},
		{"unconfirmed", "uncertain:true", false},
		{"missing_revision", "protectedRevision:undefined", false},
		{"wrong_timezone", `openaiRequestTimezone:"Asia/Shanghai"`, false},
		{"invalid_switch", "enabled:null", false},
		{"unknown_outcome", `outcome:"unknown"`, false},
		{"write_warning", `persistenceWarning:"待确认"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
			frontendPollingRun(t, vm, sub2GroupSettingsHarness)
			frontendPollingRun(t, vm, `
renderSub2();var hook=renderSub2();hook.editor.applySaved();hook.editor.applySaved();
assert(requests.length===2&&requests[1].url==="/api/sub2api/monitor","duplicate apply or wrong path");
var sent=JSON.parse(requests[1].options.body);
ok(requests[1],{configured:true,applied:true,protectedRevision:5,enabled:false,baseUrl:stored.baseUrl,groupIds:[3,2],excludedPlanTypes:[],openaiRequestTimezone:"America/Los_Angeles",`+tc.delta+`});`)
			if tc.ok {
				frontendPollingRun(t, vm, `hook=renderSub2();assert(hook.applied&&!hook.verificationRequired&&sent.protectedRevision===5&&Object.keys(sent).length===1,"valid apply repeated a private config or failed");unmount();`)
			} else {
				frontendPollingRun(t, vm, `hook=renderSub2();hook.editor.applySaved();assert(!hook.applied&&hook.verificationRequired&&requests.length===2,"wrong acknowledgement treated as applied or replayed");unmount();`)
			}
		})
	}
}

func TestFrontendProtectedSub2ApplicationDeadlineRequiresReadback(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, `
renderSub2();var hook=renderSub2();hook.editor.applySaved();fire(15000);`)
	frontendPollingRun(t, vm, `
hook=renderSub2();hook.editor.applySaved();
assert(requests[1].options.signal.aborted&&hook.verificationRequired&&!hook.saving&&!hook.applied&&requests.length===2,"expired application blocked the editor or retried a write");
ok(requests[1],{applied:true,protectedRevision:5,configured:true,enabled:false,baseUrl:stored.baseUrl,groupIds:[3,2],excludedPlanTypes:[],openaiRequestTimezone:"America/Los_Angeles"});`)
	frontendPollingRun(t, vm, `
hook=renderSub2();assert(hook.verificationRequired&&!hook.applied,"late receipt replaced pending verification");
hook.editor.verifySub2ApiSettings();`)
	frontendPollingRun(t, vm, `
assert(requests.length===3&&!requests[2].options.method,"verification sent another write");
ok(requests[2],{configured:true,enabled:false,baseUrl:stored.baseUrl,groupIds:[3,2],excludedPlanTypes:[],openaiRequestTimezone:"America/Los_Angeles"});`)
	frontendPollingRun(t, vm, `
hook=renderSub2();assert(!hook.verificationRequired&&!hook.applied&&!hook.saving&&requests.length===3,"GET attested to a private setting or triggered replay");
unmount();assert(timers.size===0,"application timer leak");`)
}

func TestFrontendProtectedSub2ApplyBusyRetriesOnlyApplication(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, `
renderSub2();var hook=renderSub2(),before=hook.editor.applySaved;
hook.editor.setSub2ApiGroupChecked("3",false);hook=renderSub2();
hook.editor.saveSub2ApiSettings({preventDefault(){}});
var submitted=JSON.parse(requests[1].options.body).config;
ok(requests[1],groupSnapshot(submitted,6));`)
	frontendPollingRun(t, vm, `
assert(requests.length===3&&requests[2].options.method==="POST","missing activation");
requests[2].resolve({ok:false,status:409,json:async()=>({code:"SETTINGS_BUSY",error:"号池任务未结案",outcome:"failed",uncertain:false})});`)
	frontendPollingRun(t, vm, `
hook=renderSub2();assert(!hook.applied&&!hook.verificationRequired&&!hook.protection.conflict&&hook.protection.snapshot.revision===6&&hook.editor.sub2apiSettingsError.includes("未结案"),"busy lost the confirmed storage or invented a version change");
before();assert(requests.length===3,"old button retried an obsolete generation");
hook.editor.applySaved();hook.editor.applySaved();
assert(requests.length===4&&requests[3].options.method==="POST"&&JSON.stringify(JSON.parse(requests[3].options.body))==='{"protectedRevision":6}',"application retry repeated private storage or used the wrong revision");
ok(requests[3],{applied:true,protectedRevision:6,configured:true,enabled:false,baseUrl:stored.baseUrl,groupIds:[2],excludedPlanTypes:[],openaiRequestTimezone:"America/Los_Angeles"});`)
	frontendPollingRun(t, vm, `hook=renderSub2();assert(hook.applied&&!hook.editor.sub2apiSettingsError&&requests.length===4,"explicit retry did not settle");unmount();`)
}

func TestFrontendProtectedSub2RuntimeReadDoesNotMixTargets(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, `
renderSub2();var hook=renderSub2();hook.editor.applySaved();requests[1].reject(new Error("lost"));`)
	frontendPollingRun(t, vm, `
hook=renderSub2();hook.editor.setSub2apiSettingsDraft(d=>({...d,priority:"7"}));hook=renderSub2();hook.editor.verifySub2ApiSettings();`)
	frontendPollingRun(t, vm, `ok(requests[2],{configured:true,enabled:false,baseUrl:"https://other.synthetic.invalid",groupIds:[42],excludedPlanTypes:[],openaiRequestTimezone:"UTC"});`)
	frontendPollingRun(t, vm, `
hook=renderSub2();const draft=hook.editor.sub2apiSettingsDraft;
assert(!hook.verificationRequired&&!hook.applied&&draft.priority==="7"&&draft.baseUrl===stored.baseUrl&&draft.adminApiKey===stored.adminApiKey&&draft.groupIds.join()==="3,2"&&draft.openaiRequestTimezone==="America/Los_Angeles"&&hook.dirty,"runtime read replaced protected configuration or later edits");assert(requests.length===3,"unexpected retry");unmount();`)
}

func TestFrontendProtectedSub2PassiveStatusCannotReplaceSavedTimezone(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/sub2apiSettings.js")
	frontendPollingRun(t, vm, sub2GroupSettingsHarness)
	frontendPollingRun(t, vm, `
renderSub2();settingsOptions.enabled=true;var hook=renderSub2();`)
	frontendPollingRun(t, vm, `ok(requests[1],{configured:true,enabled:true,baseUrl:"https://other.synthetic.invalid",groupIds:[42],excludedPlanTypes:["team"],openaiRequestTimezone:"UTC"});`)
	frontendPollingRun(t, vm, `
hook=renderSub2();hook.open();hook=renderSub2();
assert(hook.settings.openaiRequestTimezone==="America/Los_Angeles"&&hook.editor.sub2apiSettingsDraft.openaiRequestTimezone==="America/Los_Angeles"&&hook.settings.baseUrl===stored.baseUrl&&!hook.dirty,"passive status spliced live timezone into saved preferences");
assert(hook.settings.monitorEnabled&&hook.settings.excludedPlanTypes.join()==="team","independent live policy status stopped updating");unmount();`)
}
