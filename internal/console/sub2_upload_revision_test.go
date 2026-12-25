package console

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/settings"
)

const sub2TestHeader = "X-Sub2API-Revision"

func privateSub2UploadStore(t *testing.T, s *Server) *settings.Repository {
	t.Helper()
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	s.integrationSettings = settings.New(root, protector)
	return settings.New(root, protector)
}

func saveSub2UploadSettings(t *testing.T, store *settings.Repository, revision int64, config map[string]any) {
	t.Helper()
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(t.Context(), settings.Sub2API, revision, raw); err != nil {
		t.Fatal(err)
	}
}

func assertSub2UploadDenied(t *testing.T, w *httptest.ResponseRecorder, code string) {
	t.Helper()
	var receipt map[string]any
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt["uncertain"] != false || receipt["outcome"] != "failed" || receipt["code"] != code || strings.Contains(w.Body.String(), fixtureScopedKey) || strings.Contains(w.Body.String(), rotatedScopedKey) {
		t.Fatalf("expected %s before accepting any account, status=%d", code, w.Code)
	}
}

func TestManualSub2APIUploadBindsProtectedRevision(t *testing.T) {
	s, m := newMonitorTestServer(t)
	peer := privateSub2UploadStore(t, s)
	job := savedManualUploadFixture(t, s, m, "protected-upload")
	var requests atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		writeScopedReceipt(w, "created", 41)
	}))
	defer remote.Close()
	current := map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []int{7}, "priority": "0"}
	post := func(config map[string]any, revision ...string) *httptest.ResponseRecorder {
		return postWithUploadRevision(s, "/api/sub2api/upload", map[string]any{"ids": []string{job.ID}, "config": config}, sub2TestHeader, revision...)
	}
	for _, revision := range [][]string{nil, {"0"}} {
		if got := post(current, revision...); got.Code != http.StatusBadRequest || requests.Load() != 0 {
			t.Fatalf("unverified upload: status=%d requests=%d", got.Code, requests.Load())
		}
	}
	assertSub2UploadDenied(t, post(current, "1"), "SETTINGS_CONFLICT")
	saveSub2UploadSettings(t, peer, 0, current)
	saveSub2UploadSettings(t, peer, 1, current)
	for _, revision := range []string{"1", "3"} {
		t.Run("revision-"+revision, func(t *testing.T) { assertSub2UploadDenied(t, post(current, revision), "SETTINGS_CONFLICT") })
	}
	for key, value := range map[string]any{"baseUrl": remote.URL + "/changed", "adminApiKey": rotatedScopedKey, "groupIds": []int{8}, "priority": nil, "proxyId": 12, "loadFactor": 2, "concurrency": 4, "codexFingerprintMode": "off", "modelWhitelist": []string{"another"}, "openaiRequestTimezone": "Asia/Shanghai"} {
		t.Run(key, func(t *testing.T) {
			changed := maps.Clone(current)
			changed[key] = value
			assertSub2UploadDenied(t, post(changed, "2"), "SETTINGS_CONFLICT")
		})
	}
	for _, invalid := range [][]string{nil, {"0"}, {""}, {"-1"}, {"9007199254740992"}, {"2.0"}, {"2", "2"}, {"2", "3"}, {"9223372036854775808"}} {
		if w := post(current, invalid...); w.Code != http.StatusBadRequest {
			t.Errorf("malformed revision %q returned %d", invalid, w.Code)
		}
	}
	for _, extra := range []string{"payload", "baseUrl", "adminApiKey", "apiKey", "groupIds", "jobIds"} {
		for _, revision := range [][]string{nil, {"2"}} {
			mixed := map[string]any{"ids": []string{job.ID}, "config": current, extra: map[string]any{"accounts": []any{}}}
			if w := postWithUploadRevision(s, "/api/sub2api/upload", mixed, sub2TestHeader, revision...); w.Code != http.StatusBadRequest {
				t.Errorf("unsupported field %q: status=%d", extra, w.Code)
			}
		}
	}
	_, release, err := peer.HoldRevision(t.Context(), settings.Sub2API, 2)
	if err != nil {
		t.Fatal(err)
	}
	blocked := post(current, "2")
	if err := release(); err != nil {
		t.Fatal(err)
	}
	assertSub2UploadDenied(t, blocked, "SETTINGS_BUSY")
	if requests.Load() != 0 {
		t.Fatalf("denied uploads reached the network: %d requests", requests.Load())
	}
	// Manual admission uses saved settings even if the monitor has not yet
	// applied them. Numeric text and an equivalent integer have one meaning.
	equivalent := maps.Clone(current)
	equivalent["priority"] = 0
	if got := post(equivalent, "2"); got.Code != http.StatusOK || requests.Load() != 1 {
		t.Fatalf("saved unapplied revision was rejected: status=%d requests=%d", got.Code, requests.Load())
	}

}

func TestManualSub2APIUploadReleasesSettingsAtAdmission(t *testing.T) {
	s, m := newMonitorTestServer(t)
	peer := privateSub2UploadStore(t, s)
	job := savedManualUploadFixture(t, s, m, "admitted-upload")
	var writes atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		replacement := json.RawMessage(`{"baseUrl":"https://next.example.invalid","adminApiKey":"` + rotatedScopedKey + `"}`)
		if _, err := peer.Save(r.Context(), settings.Sub2API, 1, replacement); err != nil {
			t.Error("admitted upload retained settings lease", err)
		}
		writeScopedReceipt(w, "created", 42)
	}))
	defer remote.Close()
	current := map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []int{7}}
	saveSub2UploadSettings(t, s.integrationSettings, 0, current)
	body := map[string]any{"ids": []string{job.ID}, "config": current}
	first := postWithUploadRevision(s, "/api/sub2api/upload", body, sub2TestHeader, "1")
	if first.Code != http.StatusOK || writes.Load() != 1 {
		t.Fatalf("accepted upload status=%d writes=%d", first.Code, writes.Load())
	}
	assertSub2UploadDenied(t, postWithUploadRevision(s, "/api/sub2api/upload", body, sub2TestHeader, "1"), "SETTINGS_CONFLICT")
	if writes.Load() != 1 {
		t.Fatal("stale upload repeated a write")
	}
}

func TestManualSub2APIUploadMissingOrUnreadableSettingsFailClosed(t *testing.T) {
	s, m := newMonitorTestServer(t)
	root := t.TempDir()
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	store := settings.New(root, protector)
	s.integrationSettings = store
	job := savedManualUploadFixture(t, s, m, "unreadable-upload")
	var writes atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		writeScopedReceipt(w, "created", 43)
	}))
	defer remote.Close()
	config := map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey}
	body := map[string]any{"config": config, "ids": []string{job.ID}}
	post := func(version string) *httptest.ResponseRecorder {
		return postWithUploadRevision(s, "/api/sub2api/upload", body, sub2TestHeader, version)
	}
	saveSub2UploadSettings(t, store, 0, config)
	s.integrationSettings = settings.New(root, nil)
	denied := func(w *httptest.ResponseRecorder, code string) {
		t.Helper()
		var receipt map[string]any
		if w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt["code"] != code || receipt["outcome"] != "failed" || receipt["uncertain"] != false || writes.Load() != 0 {
			t.Fatalf("configuration %s should prevent all uploads, status=%d writes=%d", code, w.Code, writes.Load())
		}
	}
	denied(post("1"), "SETTINGS_UNAVAILABLE")
	if got := post("0"); got.Code != http.StatusBadRequest || writes.Load() != 0 {
		t.Fatalf("zero version accepted: status=%d", got.Code)
	}
	s.integrationSettings = store
	file := filepath.Join(root, "console-settings", "sub2api.json")
	if err := os.Rename(file, file+".hold"); err != nil {
		t.Fatal(err)
	}
	assertSub2UploadDenied(t, post("1"), "SETTINGS_CONFLICT")
	if writes.Load() != 0 {
		t.Fatal("missing connection sent an upload")
	}
	if err := os.Rename(file+".hold", file); err != nil {
		t.Fatal(err)
	}
	if got := post("1"); got.Code != http.StatusOK || writes.Load() != 1 {
		t.Fatalf("valid connection did not recover: status=%d writes=%d", got.Code, writes.Load())
	}
}

func TestTaskSub2APIUploadBindsProtectedRevision(t *testing.T) {
	for _, route := range []string{"relogin", "setup-2fa", "relogin-batch", "setup-2fa-batch"} {
		t.Run(route, func(t *testing.T) {
			s, m := newMonitorTestServer(t)
			m.SetCredentialStore(credentials.NewMemoryStore())
			peer := privateSub2UploadStore(t, s)
			job := importTOTPActionFixture(t, m, "sub2-version", true)
			first := map[string]any{"baseUrl": "https://first.example.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{7}}
			second := maps.Clone(first)
			second["baseUrl"] = "https://second.example.invalid"
			saveSub2UploadSettings(t, peer, 0, first)
			saveSub2UploadSettings(t, peer, 1, second)
			body := map[string]any{"sub2apiConfig": first, "authorizationMethod": "chatgpt", "uploadAfterRelogin": true}
			if strings.HasPrefix(route, "setup-2fa") {
				delete(body, "uploadAfterRelogin")
				body["resetTotp"], body["reloginAfterTotp"], body["uploadAfterTotp"] = true, true, true
			}
			path := "/api/jobs/" + job.ID + "/" + route
			if strings.HasSuffix(route, "-batch") {
				path, body["ids"] = "/api/jobs/"+route, []string{job.ID}
			}
			post := func(revision string) *httptest.ResponseRecorder {
				return postWithUploadRevision(s, path, body, sub2TestHeader, revision)
			}
			assertSub2UploadDenied(t, post("1"), "SETTINGS_CONFLICT")
			assertSub2UploadDenied(t, post("2"), "SETTINGS_CONFLICT")
			wrongGroup := maps.Clone(second)
			wrongGroup["groupIds"] = []int{8}
			body["sub2apiConfig"] = wrongGroup
			assertSub2UploadDenied(t, post("2"), "SETTINGS_CONFLICT")
			if current, _ := m.Get(job.ID); current.Status != job.Status || !current.LastOperationAt.Equal(job.LastOperationAt) {
				t.Fatal("rejected destination still admitted a job")
			}
			body["sub2apiConfig"] = second
			if got := post("2"); got.Code != http.StatusOK {
				t.Fatalf("confirmed task status=%d", got.Code)
			}
			saveSub2UploadSettings(t, peer, 2, first)
			values, _ := m.InputCopy(job.ID)
			frozen, _ := values["sub2apiConfig"].(map[string]any)
			if frozen["baseUrl"] != second["baseUrl"] || frozen["adminApiKey"] != fixtureScopedKey {
				t.Fatal("later edit redirected the queued task")
			}
		})
	}
}

func TestFrontendAccountSub2ProtectedUploadRevision(t *testing.T) {
	for _, route := range []string{"manual", "relogin", "totp"} {
		for _, variation := range []string{"conflict", "busy", "newer", "unsaved", "unverified", "missing", "saving", "no-upload"} {
			if route == "manual" && variation == "no-upload" {
				continue
			}
			t.Run(route+"/"+variation, func(t *testing.T) {
				vm := frontendInsightsVM(t, "hooks/accountCommands.js")
				if err := vm.Set("route", route); err != nil {
					t.Fatal(err)
				}
				if err := vm.Set("variation", variation); err != nil {
					t.Fatal(err)
				}
				frontendPollingRun(t, vm, `
var dismissed=0;
{
const account={id:"approved",accountVersion:"approved-version",email:"approved@example.invalid",createdAt:"2026-12-18T10:00:00Z",lastOperationAt:"2026-12-19T10:00:00Z",status:"completed",authorizationMethod:"chatgpt",canDownload:true,canForceRelogin:true,canSetupTotp:true};
const selected={available:true,configured:true,ready:true};
const revision=variation==="unsaved"?0:["unverified","no-upload"].includes(variation)?null:5;
let ready=true;
const protection=variation==="missing"?undefined:{snapshot:{revision},invalidateRevision:()=>dismissed++,isReady:()=>ready};
const props={token:"test",accounts:{jobs:[account],jobSelectionIndex:[account],selectedJobIds:new Set([account.id]),refresh(){ }},
 features:{cpaUpload:true,sub2apiUpload:true,reloginAutoUpload:true,forceRelogin:true,totpSetup:true},
 settings:{proxy:{commandOptions:{}},uploadTarget:"sub2api",selectUploadTarget:()=>true,uploadTargets:{sub2api:selected,cpa:selected},
 sub2api:{settings:{baseUrl:"https://saved.example.invalid",monitorEnabled:true,excludedPlanTypes:["free"]},protection}},feedback:{showNotice(){},setError(){}},headingRef:{current:null},trash:{},navigation:{}};
function commands(){hookCursor=0;const value=Insights.useAccountCommands(props);for(const run of effectQueue.splice(0))run();return value}
const first=commands();
if(route==="manual")first.requestManualUpload([account.id]);
else if(route==="relogin")first.forceReloginAccount(account);else first.setupTotpAccount(account,false,false);
const view=commands();
const input={uploadTarget:"sub2api",authorizationMethod:"chatgpt",uploadAfterRelogin:variation!=="no-upload",uploadAfterTotp:variation!=="no-upload",reloginAfterTotp:true};
(route==="manual"?view.submitManualUpload():route==="relogin"?view.submitReloginAction(input):view.submitTotpAction(input))?.catch(()=>{});
assert(requests.length===(["unverified","unsaved","missing"].includes(variation)?0:1),"missing version sent an unbound write or a verified upload was blocked");
if(requests.length){
 const headers=requests[0].options.headers, body=JSON.parse(requests[0].options.body);
 const connection=body.config||body.sub2apiConfig;
 if(variation==="no-upload")assert(!connection,"non-upload included private connection options");
 else assert(connection?.baseUrl==="https://saved.example.invalid"&&!Object.hasOwn(connection,"monitorEnabled")&&!Object.hasOwn(connection,"excludedPlanTypes"),"upload mixed monitor policy and connection settings");
 assert(!Object.hasOwn(headers,"X-CPA-Revision")&&headers["X-Sub2API-Revision"]===(variation==="no-upload"?undefined:String(revision)),"version did not belong only to the chosen saved connection");
 if(variation==="saving")ready=false;
 if(variation==="newer"){
   props.settings={...props.settings,sub2api:{...props.settings.sub2api,protection:{...protection,snapshot:{revision:6}}}};
   commands();
 }
 requests[0].resolve({ok:false,status:409,json:async()=>({code:variation==="busy"?"SETTINGS_BUSY":"SETTINGS_CONFLICT",outcome:"failed",uncertain:false,error:"本次未提交"})});
}
}
`)
				frontendPollingRun(t, vm, `
assert(dismissed===(variation==="conflict"?1:0),"conflict misclassified or stale refusal invalidated a newer scope");
assert(requests.length<2,"configuration refusal replayed the upload");unmount();
`)
			})
		}
	}
}
