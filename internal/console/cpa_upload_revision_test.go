package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/protocol"
)

func postWithCPARevision(s *Server, path string, body any, revisions ...string) *httptest.ResponseRecorder {
	return postWithUploadRevision(s, path, body, "X-CPA-Revision", revisions...)
}

func postWithUploadRevision(s *Server, path string, body any, header string, revisions ...string) *httptest.ResponseRecorder {
	r := currentAccountCommand(s, http.MethodPost, path, body, "test")
	for _, revision := range revisions {
		r.Header.Add(header, revision)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func assertCPAUploadConflict(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var receipt map[string]any
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt["uncertain"] != false || receipt["outcome"] != "failed" || receipt["code"] != "CPA_UPLOAD_CONFIG_CHANGED" || strings.Contains(w.Body.String(), "canary") {
		t.Fatalf("expected a definite refusal before any upload, status=%d", w.Code)
	}
}

func TestCPAUploadRequiresConfirmedDestination(t *testing.T) {
	for _, change := range []string{"new destination", "new key", "peer write", "uncertain"} {
		t.Run(change, func(t *testing.T) {
			s, m := newMonitorTestServer(t)
			var reads, writes atomic.Int32
			serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					reads.Add(1)
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"file not found"}`))
					return
				}
				writes.Add(1)
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			})
			remote := httptest.NewServer(serve)
			defer remote.Close()
			saveCPAFixture(t, s, remote.URL)
			job := cpaAccountFixture(t, s, m, "revision", protocol.DefaultCodexClientID)
			body := map[string]any{"ids": []string{job.ID}}
			writer, base := s, remote.URL
			if change == "new destination" {
				next := httptest.NewServer(serve)
				defer next.Close()
				base = next.URL
			}
			if change == "peer write" {
				writer = &Server{cfg: s.cfg, monitorVault: s.monitorVault}
				writer.initializeCPA()
			}
			if change == "uncertain" {
				s.cpaMonitor.uncertain = true
			} else if _, err := writer.commitCPASettings(t.Context(), cpaSettingsRequest{BaseURL: base, AdminAPIKey: "revision-key-canary", Revision: 1}); err != nil {
				t.Fatal(err)
			}
			receipt := postWithCPARevision(s, "/api/cpa/upload", body, "1")
			if reads.Load() != 0 || writes.Load() != 0 {
				t.Fatalf("unconfirmed destination reached remote: %d reads, %d writes", reads.Load(), writes.Load())
			}
			assertCPAUploadConflict(t, receipt)
			// A confirmed reread or an explicit repair permits the next new command.
			if change == "uncertain" {
				if _, err := s.commitCPASettings(t.Context(), cpaSettingsRequest{BaseURL: base, Revision: 1}); err != nil {
					t.Fatal(err)
				}
			} else if writer != s {
				s.initializeCPA()
			}
			got := postWithCPARevision(s, "/api/cpa/upload", body, "2")
			if got.Code != http.StatusOK || reads.Load() != 1 || writes.Load() != 1 {
				t.Fatalf("fresh command status=%d, %d reads, %d writes", got.Code, reads.Load(), writes.Load())
			}
		})
	}
}

func TestCPAUploadRequiresOnePositiveRevision(t *testing.T) {
	s, m := newMonitorTestServer(t)
	var requests atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer remote.Close()
	saveCPAFixture(t, s, remote.URL)
	job := cpaAccountFixture(t, s, m, "revision", protocol.DefaultCodexClientID)
	for _, revisions := range [][]string{nil, {""}, {"0"}, {"-1"}, {"1.0"}, {"true"}, {"1", "1"}, {"1", "2"}, {"1, 2"}, {"9007199254740992"}, {"9223372036854775808"}} {
		w := postWithCPARevision(s, "/api/cpa/upload", map[string]any{"ids": []string{job.ID}}, revisions...)
		if w.Code != http.StatusBadRequest || requests.Load() != 0 {
			t.Errorf("revision %q status=%d, remote requests=%d", revisions, w.Code, requests.Load())
		}
	}
}

func TestCPAAutomaticUploadRequiresConfirmedDestination(t *testing.T) {
	for _, route := range []string{"relogin", "setup-2fa", "relogin-batch", "setup-2fa-batch"} {
		t.Run(route, func(t *testing.T) {
			s, m := newMonitorTestServer(t)
			m.SetCredentialStore(credentials.NewMemoryStore())
			saveCPAFixture(t, s, "https://cpa.example.invalid")
			job := importTOTPActionFixture(t, m, "revision", true)
			body := map[string]any{"uploadTarget": "cpa", "authorizationMethod": "chatgpt", "uploadAfterRelogin": true}
			if strings.HasPrefix(route, "setup-2fa") {
				delete(body, "uploadAfterRelogin")
				body["resetTotp"], body["reloginAfterTotp"], body["uploadAfterTotp"] = true, true, true
			}
			path := "/api/jobs/" + job.ID + "/" + route
			if strings.HasSuffix(route, "-batch") {
				path, body["ids"] = "/api/jobs/"+route, []string{job.ID}
			}
			for _, revisions := range [][]string{nil, {"0"}, {"1", "1"}} {
				if w := postWithCPARevision(s, path, body, revisions...); w.Code != http.StatusBadRequest {
					t.Fatalf("invalid revision %q status=%d", revisions, w.Code)
				}
			}
			assertCPAUploadConflict(t, postWithCPARevision(s, path, body, "2"))
			s.cpaMonitor.uncertain = true
			assertCPAUploadConflict(t, postWithCPARevision(s, path, body, "1"))
			s.cpaMonitor.uncertain = false
			body["cpaConfig"] = map[string]any{"baseUrl": "https://other.example.invalid", "adminApiKey": "other-canary"}
			for _, revisions := range [][]string{nil, {"1"}} {
				if w := postWithCPARevision(s, path, body, revisions...); w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "other-canary") {
					t.Fatalf("explicit destination status=%d", w.Code)
				}
			}
			delete(body, "cpaConfig")
			if current, _ := m.Get(job.ID); current.Status != job.Status || !current.LastOperationAt.Equal(job.LastOperationAt) {
				t.Fatal("rejected destination still admitted a job")
			}
			if w := postWithCPARevision(s, path, body, "1"); w.Code != http.StatusOK {
				t.Fatalf("confirmed destination status=%d", w.Code)
			}
		})
	}
}

func TestFrontendCPAUploadInvalidationPreservesNewerSettingsAndDraft(t *testing.T) {
	vm := frontendAppVM(t)
	frontendPollingRun(t, vm, frontendCPASetup)
	frontendPollingRun(t, vm, `cpaState().reload();respondCPA(0,cpaReady);`)
	frontendPollingRun(t, vm, `
const first=cpaState();
const draft={...first.draft,baseUrl:"https://replacement.example.invalid",adminApiKey:"synthetic-draft"};
first.setDraft(draft);first.invalidateRevision(1);
assert(cpaState().conflict&&!cpaState().configured&&cpaState().draft.adminApiKey===draft.adminApiKey&&cpaState().settings.baseUrl===cpaReady.baseUrl,"refusal discarded the draft or replaced the verified destination");
cpaState().reload();respondCPA(1,cpaReady);
`)
	frontendPollingRun(t, vm, `
assert(cpaState().configured&&cpaState().draft.adminApiKey===draft.adminApiKey,"reread lost unsaved draft");
cpaState().save();first.invalidateRevision(1);
assert(cpaState().saving&&!cpaState().conflict,"late refusal overrode a save");
respondCPA(2,{...cpaReady,baseUrl:draft.baseUrl,revision:2});
`)
	frontendPollingRun(t, vm, `
first.invalidateRevision(1);
assert(cpaState().configured&&!cpaState().conflict&&cpaState().settings.revision===2&&requests.length===3,"late refusal invalidated newer saved configuration or replayed an edit");
`)
}

func TestFrontendCPAUploadBindsConfirmedRevision(t *testing.T) {
	for _, route := range []string{"manual", "relogin", "setup-2fa"} {
		t.Run(route, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			if err := vm.Set("route", route); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendCPASetup)
			frontendPollingRun(t, vm, `cpaState().reload();respondCPA(0,{...cpaReady,revision:7});`)
			frontendPollingRun(t, vm, `
find(render(),"AppShell").props.onNavigate("accounts");
const job={id:"confirmed",accountVersion:"confirmed-version",email:"confirmed@example.invalid",createdAt:"2026-12-18T10:00:00Z",lastOperationAt:"2026-12-19T10:00:00Z",status:"completed",canDownload:true,canForceRelogin:true,canResetTotp:true,authorizationMethod:"chatgpt"};
appState.setJobs([job]);appState.setJobSelectionIndex([job]);appState.setSelectedJobIds(new Set([job.id]));
appState.setUploadTarget("cpa");
if(route==="relogin")find(render(),"JobRow").props.onRelogin();
else if(route==="setup-2fa")find(render(),"JobRow").props.onSetupTotp(true,false);
else findMatching(render(),node=>node.type==="button"&&node.props["aria-label"]==="选择上传目标").props.onClick();
function submit(){
 const dialog=find(render(),route==="manual"?"ManualUploadDialog":route==="relogin"?"ReloginActionDialog":"TotpActionDialog");
 const value=dialog.props.onSubmit({uploadTarget:"cpa",authorizationMethod:"chatgpt",uploadAfterRelogin:true,uploadAfterTotp:true,reloginAfterTotp:true});
 value?.catch(()=>{});
}
submit();
assert(requests.length===2&&requests[1].options.headers["X-CPA-Revision"]==="7","CPA request was not bound to the confirmed revision");
respondCPA(1,{code:"CPA_UPLOAD_CONFIG_CHANGED",error:"配置已变化，本次未提交。",outcome:"failed",uncertain:false},409);
`)
			frontendPollingRun(t, vm, `
assert(requests.filter(x=>x.options.method==="POST").length===1,"revision refusal replayed the upload");
assert(find(render(),"JobRow").props.selected,"revision refusal erased the selection");
find(render(),"AppShell").props.onNavigate("settings");
assert(!cpaState().configured,"denied configuration remained available for new requests");
cpaState().reload();respondCPA(requests.length-1,{...cpaReady,revision:8});
`)
			frontendPollingRun(t, vm, `assert(cpaState().configured&&requests.filter(x=>x.options.method==="POST").length===1,"reading latest configuration replayed an upload or kept the target blocked");`)
		})
	}
}
