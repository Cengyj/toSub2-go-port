package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
)

type accountInfoReadCounter struct {
	credentials.Store
	reads atomic.Int32
}

func (v *accountInfoReadCounter) Load(id string) (credentials.Credentials, error) {
	v.reads.Add(1)
	return v.Store.Load(id)
}

func TestAccountInfoBindsDirectoryCreationTime(t *testing.T) {
	s, m, _ := trashConsole(t)
	j := submitTrashIdentityFixture(t, m, "stale-details", "details@example.invalid")
	vault := &accountInfoReadCounter{Store: credentials.NewMemoryStore()}
	m.SetCredentialStore(vault)
	created := j.CreatedAt.Format(time.RFC3339Nano)
	for _, tc := range []struct {
		name    string
		values  []string
		version string
		want    int
	}{
		{"no-headers", nil, "", 400},
		{"creation-only", []string{created}, "", 400},
		{"version-only", nil, j.AccountVersion(), 400},
		{"current", []string{created}, j.AccountVersion(), 200},
		{"zero", []string{"0001-01-01T00:00:00Z"}, j.AccountVersion(), 409},
		{"stale-version", []string{created}, "retired-operation", 409},
		{"changed", []string{j.CreatedAt.Add(-time.Nanosecond).Format(time.RFC3339Nano)}, j.AccountVersion(), 409},
		{"invalid", []string{"invalid"}, j.AccountVersion(), 400},
		{"empty", []string{""}, j.AccountVersion(), 400},
		{"ambiguous", []string{created, created}, j.AccountVersion(), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/jobs/"+j.ID+"/account-info", nil)
			req.Host = "127.0.0.1"
			req.Header.Set("X-Console-Token", s.token)
			if tc.version != "" {
				req.Header.Set("X-Account-Version", tc.version)
			}
			for _, v := range tc.values {
				req.Header.Add("X-Account-Created-At", v)
			}
			res := httptest.NewRecorder()
			before := vault.reads.Load()
			s.Handler().ServeHTTP(res, req)
			reads := vault.reads.Load() - before
			var reply map[string]json.RawMessage
			if res.Code != tc.want || res.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(res.Body.Bytes(), &reply) != nil {
				t.Fatalf("unexpected private read status=%d", res.Code)
			}
			if tc.want != 200 {
				if reads != 0 || len(reply) != 1 || reply["error"] == nil {
					t.Fatal("refused request read credentials or returned account fields")
				}
				return
			}
			var when time.Time
			if reads != 1 || json.Unmarshal(reply["createdAt"], &when) != nil || !when.Equal(j.CreatedAt) {
				t.Fatal("confirmed request did not read the selected account once")
			}
		})
	}
}

func TestAccountInfoChecksPresentedVersionWithoutInvalidatingExpiryMetadata(t *testing.T) {
	s, m, _ := trashConsole(t)
	j := submitTrashIdentityFixture(t, m, "details-operation", "identity@example.invalid")
	v := j.AccountVersion()
	date := time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC)
	if _, err := m.SetManualExpiryContext(t.Context(), j.ID, &date); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		values []string
		want   int
	}{
		{[]string{v}, 200}, {[]string{"replaced-operation"}, 409},
		{[]string{""}, 400}, {[]string{" invalid"}, 400}, {[]string{v, v}, 400},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/jobs/"+j.ID+"/account-info", nil)
		req.Host = "127.0.0.1"
		req.Header.Set("X-Console-Token", s.token)
		req.Header.Set("X-Account-Created-At", j.CreatedAt.Format(time.RFC3339Nano))
		for _, version := range tc.values {
			req.Header.Add("X-Account-Version", version)
		}
		res := httptest.NewRecorder()
		s.Handler().ServeHTTP(res, req)
		var reply map[string]any
		if res.Code != tc.want || res.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(res.Body.Bytes(), &reply) != nil {
			t.Errorf("private selection HTTP %d, want %d", res.Code, tc.want)
			continue
		}
		if tc.want == 200 {
			if reply["accountVersion"] != v || reply["manualExpiresAt"] != date.Format(time.RFC3339Nano) {
				t.Error("expiry-only edit changed the version or its value was lost")
			}
		} else if reply["id"] != nil || reply["email"] != nil || reply["password"] != nil || reply["accountVersion"] != nil {
			t.Error("refused read exposed private fields")
		}
	}
}

func TestFrontendAccountMetadataMustMatchBeforeFurtherAction(t *testing.T) {
	for _, change := range []string{"failed", "created", "email", "missing-creation", "missing-date", "invalid-date", "missing-version", "current"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendExpirationComponentVM(t, "account-info-dialog")
			if err := vm.Set("change", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
editorJob={...editorJob,createdAt:"2026-12-24T00:00:00.000000001Z"};
renderInfo();
const meta={...editorJob,...({created:{createdAt:"2026-12-24T00:00:00.000000002Z"},email:{email:"another@example.invalid"},"missing-creation":{createdAt:undefined},"missing-date":{manualExpiresAt:undefined},"invalid-date":{manualExpiresAt:null},"missing-version":{accountVersion:undefined}}[change]||{})};
requests[0].resolve(change==="failed"?{ok:false,status:503,json:async()=>({error:"synthetic failure"})}:{ok:true,status:200,json:async()=>meta});`)
			frontendPollingRun(t, vm, `
var tree=renderInfo(), editor=findMatching(tree,node=>typeof node.type==="function"&&node.type.name==="AccountExpirationEditor");
if(change==="current"){
 assert(!editor.props.refreshing&&requests.length===2&&requests[1].options.headers["X-Account-Created-At"]===editorJob.createdAt&&requests[1].options.headers["X-Account-Version"]===editorJob.accountVersion,"verified details were not bound to this record");
 requests[1].resolve({ok:true,status:200,json:async()=>privateInfo(editorJob,{createdAt:"2026-12-24T00:00:00.000000002Z"})});
}else{
 assert(requests.length===1&&!saved.length&&editor.props.refreshing,"failed or foreign metadata allowed a private read or edit");
 assert(!findButton(tree,"刷新").props.disabled&&content(tree).includes("到期资料未能刷新"),"failed read blocked recovery");
}`)
			frontendPollingRun(t, vm, `
assert(!findMatching(renderInfo(),node=>typeof node.type==="function"&&node.type.name==="AccountCredentialCopyButton"),"private data was published on a different record");
unmount();assert(timers.size===0,"metadata read leaked its deadline");`)
		})
	}
}

func TestFrontendAccountInfoBindsVersionAcrossMetadataAndPrivateReply(t *testing.T) {
	for _, change := range []string{"metadata", "missing", "reply", "expiry"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendExpirationComponentVM(t, "account-info-dialog")
			if err := vm.Set("change", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
editorJob={...editorJob,accountVersion:"operation-A"};
renderInfo();
const current={...editorJob,manualExpiresAt:"",accountVersion:change==="metadata"?"operation-B":"operation-A"};
requests[0].resolve({ok:true,status:200,json:async()=>current});`)
			frontendPollingRun(t, vm, `
var tree=renderInfo();
if(change==="metadata"){
 assert(requests.length===1&&!saved.length&&!findButton(tree,"刷新").props.disabled,"changed metadata permitted a private read or blocked verification");
}else{
 assert(requests.length===2&&requests[1].options.headers["X-Account-Version"]==="operation-A","private read did not echo the confirmed directory operation");
 const version=change==="missing"?undefined:change==="reply"?"operation-B":"operation-A";
 requests[1].resolve({ok:true,status:200,json:async()=>privateInfo(editorJob,{accountVersion:version})});
}`)
			frontendPollingRun(t, vm, `
const copy=findMatching(renderInfo(),node=>typeof node.type==="function"&&node.type.name==="AccountCredentialCopyButton");
assert(Boolean(copy)===(change==="expiry"),"unverified detail was displayed or an expiry-only change blocked it");
unmount();assert(!timers.size,"account information leaked a request timer");`)
		})
	}
}

func TestFrontendAccountExpiryChecksOriginalValueAndReceipt(t *testing.T) {
	for _, change := range []string{"identity", "email", "wrong-value", "missing", "contradiction", "conflict", "cleared"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendExpirationComponentVM(t, "account-expiration")
			if err := vm.Set("change", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
editorJob={...editorJob,createdAt:"2026-12-24T00:00:00.000000001Z"};
const clear=findButton(renderEditor(),"清除手动时间");
clear.props.onClick(); clear.props.onClick();
const body=JSON.parse(requests[0].options.body);
const patch={identity:{createdAt:"2026-12-24T00:00:00.000000002Z"},email:{email:"another@example.invalid"},"wrong-value":{manualExpiresAt:editorJob.manualExpiresAt},missing:{manualExpiresAt:undefined}}[change]||{};
const reply={job:{...editorJob,manualExpiresAt:"",expiresAtSource:"subscription",expiresAt:editorJob.subscriptionExpiresAt,...patch}};
if(change==="contradiction"){reply.outcome="unknown";reply.uncertain=true;}
requests[0].resolve(change==="conflict"?{ok:false,status:409,json:async()=>({code:"ACCOUNT_SELECTION_CHANGED",outcome:"failed",uncertain:false,error:"账号已变化，请刷新"})}:{ok:true,status:200,json:async()=>reply});`)
			frontendPollingRun(t, vm, `
const tree=renderEditor();
if(change==="cleared"){
 assert(saved.length===1&&content(tree).includes("已清除手动时间"),"legitimate clear failed");
}else{
 clear.props.onClick();
 assert(saved.length===0&&!content(tree).includes("已清除手动时间")&&find(tree,"input").props.disabled,"foreign, unverified or conflicted receipt was adopted or replayable");
 assert(!!findButton(tree,"重新读取到期时间")&&(!content(tree).includes("尚未确认")||change!=="conflict"),"conflict and unknown recovery were conflated");
}
assert(requests.length===1&&body.expiresAt===""&&body.account?.id===editorJob.id&&body.account.email===editorJob.email&&body.account.createdAt===editorJob.createdAt&&body.account.manualExpiresAt==="2026-10-18T08:30:00Z","manual edit lacked identity and original value or replayed");
unmount();assert(timers.size===0,"editor timer leaked");`)
		})
	}
}
