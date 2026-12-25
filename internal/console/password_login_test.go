package console

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
)

func TestPasswordLoginRejectsLegacyToggleForEveryAuthorizationRoute(t *testing.T) {
	for _, action := range []string{"retry", "relogin", "relogin-batch", "reauthorize-batch", "regenerate"} {
		for _, method := range []string{"chatgpt", ""} {
			for _, legacy := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/legacy-%t", action, method, legacy), func(t *testing.T) {
					s, m := newMonitorTestServer(t)
					m.SetCredentialStore(credentials.NewMemoryStore())
					job, err := m.Submit(jobs.Spec{Email: "primary@example.invalid", ImportOnly: true, Input: map[string]any{"password": "synthetic-primary-password"}})
					if err != nil {
						t.Fatal(err)
					}
					ids := []string{job.ID}
					if strings.HasSuffix(action, "-batch") {
						other, err := m.Submit(jobs.Spec{Email: "second@example.invalid", ImportOnly: true, Input: map[string]any{"password": "synthetic-second-password"}})
						if err != nil {
							t.Fatal(err)
						}
						ids = append(ids, other.ID)
					}
					if action == "regenerate" {
						m.UpdateResult(job.ID, true, "fixture result")
						m.Emit(jobs.JobEvent{JobID: job.ID, Status: jobs.StatusSucceeded})
					}
					body := map[string]any{"requirePasswordLogin": legacy}
					if method != "" {
						body["authorizationMethod"] = method
					}
					path := "/api/jobs/" + job.ID + "/" + action
					if strings.HasSuffix(action, "-batch") {
						path = "/api/jobs/" + action
						body["ids"] = ids
					}
					before := m.List()
					w := currentAccountRequest(s, http.MethodPost, path, body, "test")
					if w.Code != http.StatusBadRequest || !reflect.DeepEqual(before, m.List()) || strings.Contains(w.Body.String(), "synthetic-primary-password") || strings.Contains(w.Body.String(), "synthetic-second-password") {
						t.Fatalf("obsolete toggle was accepted, changed jobs or leaked credentials: status=%d", w.Code)
					}
					delete(body, "requirePasswordLogin")
					w = currentAccountRequest(s, http.MethodPost, path, body, "test")
					if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "synthetic-primary-password") || strings.Contains(w.Body.String(), "synthetic-second-password") {
						t.Fatalf("current command rejected or leaked credentials: status=%d", w.Code)
					}
					for _, id := range ids {
						in, _ := m.InputCopy(id)
						current, _ := m.Get(id)
						if _, exists := in["requirePasswordLogin"]; exists || current.Status != jobs.StatusQueued || current.AuthorizationMethod != jobs.AuthorizationMethodChatGPT {
							t.Fatal("legacy toggle reached a queued login or changed the requested provider")
						}
					}
				})
			}
		}
	}
}

func TestPasswordLoginRejectsAmbiguousOrUnrelatedChoices(t *testing.T) {
	s, m := newMonitorTestServer(t)
	m.SetCredentialStore(credentials.NewMemoryStore())
	j := importTOTPActionFixture(t, m, "choice", true)
	other := importTOTPActionFixture(t, m, "otherchoice", true)
	before, _ := m.Get(j.ID)
	for _, tc := range []struct {
		action string
		values map[string]any
	}{
		{"retry", map[string]any{"requirePasswordLogin": nil}},
		{"relogin", map[string]any{"requirePasswordLogin": "true", "authorizationMethod": "chatgpt"}},
		{"relogin", map[string]any{"require_password_login": true, "authorizationMethod": "chatgpt"}},
		{"setup-2fa", map[string]any{"requirePasswordLogin": "true", "authorizationMethod": "chatgpt", "reloginAfterTotp": true}},
		{"complete-2fa", map[string]any{"requirePasswordLogin": true}},
		{"input", map[string]any{"requirePasswordLogin": true}},
		{"relogin-batch", map[string]any{"ids": []string{j.ID, other.ID}, "requirePasswordLogin": "false", "authorizationMethod": "chatgpt"}},
		{"create", map[string]any{"email": "new@example.invalid", "input": map[string]any{"requirePasswordLogin": true}}},
		{"create", map[string]any{"email": "new@example.invalid", "requirePasswordLogin": true}},
	} {
		path := "/api/jobs/" + j.ID + "/" + tc.action
		if tc.action == "relogin-batch" {
			path = "/api/jobs/relogin-batch"
		} else if tc.action == "create" {
			path = "/api/jobs"
		}
		w := currentAccountRequest(s, http.MethodPost, path, tc.values, "test")
		after, _ := m.Get(j.ID)
		if w.Code != http.StatusBadRequest || !reflect.DeepEqual(before, after) || len(m.List()) != 2 {
			t.Errorf("invalid selection mutated a job: %s status=%d", tc.action, w.Code)
		}
	}
}

func TestFrontendAuthorizationNeverRequiresPasswordToggle(t *testing.T) {
	for _, entry := range []string{"row", "batch-one", "batch-off-page", "batch-off-page-without-password", "retry", "without-password", "local", "unsupported", "explicit-off", "batch-many"} {
		t.Run(entry, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			vm.Set("entry", entry)
			frontendPollingRun(t, vm, `
prepareBatch();
const index={id:"test-login",email:"demo@synthetic.invalid",accountVersion:"seen-login",accountRecordVersion:"record-login",
  createdAt:"2026-12-10T00:00:00Z",lastOperationAt:"2026-12-11T00:00:00Z",attempt:1,
  status:entry==="local"?"resume_available":"canceled",canResume:entry==="local",operationStatus:"canceled",
  authorizationMethod:entry==="unsupported"?"unsupported":"chatgpt",canRetry:entry!=="unsupported",canForceRelogin:true};
const withoutPassword=entry.includes("without-password"),offPage=entry.startsWith("batch-off-page");
const row={...index,loginMode:withoutPassword?"email_otp":"password"};
if(offPage)index.loginMode=row.loginMode;
const multiple=entry==="batch-many";
const other={...row,id:"other",email:"other@synthetic.invalid",accountVersion:"seen-other",accountRecordVersion:"record-other"};
appState.setJobs(offPage?[other]:[row]);appState.setJobSelectionIndex(multiple||offPage?[index,other]:[index]);
appState.setSelectedJobIds(new Set(multiple?["test-login","other"]:["test-login"]));
const tree=render(),single=find(tree,"JobRow");
if(entry==="retry"||entry==="local")single.props.onAuthorize("retry");
else if(entry.startsWith("batch"))findButton(tree,"重登授权").props.onClick();
else single.props.onRelogin();
const dialog=find(render(),"ReloginActionDialog");
assert(dialog&&requests.length===0,"account selection submitted early");
assert(!("passwordLogin" in dialog.props.action),"authorization still exposed a password choice");
dialog.props.onSubmit(entry==="explicit-off"?{requirePasswordLogin:false}:{});
assert(requests.length===1,"missing or repeated confirmation");
const body=JSON.parse(requests[0].options.body);
if(entry.startsWith("batch")){
  assert(body.accountVersions?.["test-login"]==="seen-login"&&Object.keys(body.accountVersions).length===(multiple?2:1)
    &&(!multiple||body.accountVersions.other==="seen-other"),"batch lost the confirmed account versions");
}else assert(requests[0].options.headers["X-Account-Version"]==="seen-login","row lost the confirmed account version");
assert(!("authorizationMethod" in body),"obsolete method selector submitted");
assert(!("requirePasswordLogin" in body),"authorization sent a password toggle for "+entry);
assert(!("password" in body)&&!("totpSecret" in body)&&!("email_otp" in body),"UI sent credentials with a mode choice");
`)
		})
	}
}

func TestFrontendPasswordLoginUnavailableIsTerminal(t *testing.T) {
	vm := frontendBrowserVM(t, "jobPresentation")
	frontendPollingRun(t, vm, `
const job={loginMode:"password",lastOperationType:"relogin",stage:"login",status:"failed",operationStatus:"failed",operationError:"PASSWORD_LOGIN_UNAVAILABLE: 登录服务先返回邮箱验证页，未提交密码",canDownload:true};
const view=Browser.describeJob(job);
assert(view.terminal&&view.status.code==="operation_failed"&&view.summary.includes("未进入密码登录")&&view.summary.includes("仍可下载"),"stopped login hid the existing grant or appeared successful");
assert(!view.notices.some(n=>n.key==="email-verification")&&view.notices.some(n=>n.text.includes("未提交密码")),"stopped login appeared to be waiting for code");
assert(!Browser.describeJob({...job,operationStatus:"succeeded",status:"completed"}).summary.includes("已停止"),"history overrode a successful operation");
`)
}
