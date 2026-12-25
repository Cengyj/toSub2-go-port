package console

import (
	"embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Capture the actual check submitted by the production hook. A stale page
// must not silently start another cycle or inspect a different connection.
func poolCheckFromPage(t *testing.T, s *Server) (json.RawMessage, func(*httptest.ResponseRecorder)) {
	t.Helper()
	view := frontendRequest(s, http.MethodGet, "/api/pool-monitor", nil, s.token)
	if view.Code != http.StatusOK {
		t.Fatal("monitor view unavailable", view.Code)
	}
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	if err := vm.Set("monitorResponse", view.Body.String()); err != nil {
		t.Fatal(err)
	}
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0, JSON.parse(monitorResponse));`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.check();hook.check();
assert(requests.length===2 && requests[1].url==="/api/pool-monitor/check" && requests[1].options.method==="POST","expected one explicit check");
var checkBody=requests[1].options.body;
`)
	return json.RawMessage(vm.Get("checkBody").String()), func(w *httptest.ResponseRecorder) {
		t.Helper()
		if err := vm.Set("checkResponse", w.Body.String()); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, `replyPool(1,JSON.parse(checkResponse));`)
		frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.uncertain&&hook.notice.includes("已提交")&&hook.status.pipeline.cycleId,"server receipt failed verification");
unmount();`)
	}
}

func TestPoolCheckUsesObservedConnectionAndCycle(t *testing.T) {
	for _, change := range []string{"connection", "reconnect", "previous-check", "timer", "peer-after-restart"} {
		t.Run(change, func(t *testing.T) {
			s, _ := sharedMonitorFixture(t)
			var reads atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/v8/management/credentials" {
					t.Error("unexpected upstream operation")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"page": 1, "page_size": 100, "has_more": false, "total": 0,
					"observed_at": time.Now().UTC(), "files": []any{},
				})
			}))
			defer remote.Close()
			connectSharedMonitors(t, s, remote.URL, remote.URL)
			view := applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
			stale, _ := poolCheckFromPage(t, s)
			switch change {
			case "connection", "reconnect":
				if change == "reconnect" {
					clear := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
						"baseUrl": "", "revision": s.publicCPASettings()["revision"],
					}, s.token)
					if clear.Code != http.StatusOK || s.inventoryConnection("cpa").Configured {
						t.Fatal("could not clear connection", clear.Code)
					}
				}
				update := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
					"baseUrl": remote.URL, "revision": s.publicCPASettings()["revision"], "adminApiKey": "shared-cpa-test-key",
				}, s.token)
				if update.Code != http.StatusOK || s.inventoryConnection("cpa").Revision == view.InventoryPolicies["cpa"].ConfigRevision {
					t.Fatal("connection fixture did not change", update.Code)
				}
			case "previous-check":
				if w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", stale, s.token); w.Code != http.StatusOK || reads.Load() == 0 {
					t.Fatal("initial user check did not complete", w.Code, reads.Load())
				}
			case "timer", "peer-after-restart":
				scheduler := s
				if change == "peer-after-restart" {
					scheduler = NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
					defer scheduler.Close()
				}
				if err := scheduler.poolPipeline.Tick(t.Context()); err != nil || scheduler.poolPipeline.Status().SaveBlocked || reads.Load() != 1 {
					t.Fatal("timer did not finish an independent cycle", err)
				}
			}
			if s.poolMonitor.Revision != view.Revision {
				t.Fatal("fixture changed the policy version")
			}
			before, err := s.poolPipeline.readDocument(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			count := reads.Load()
			w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", stale, s.token)
			var receipt struct{ Code, Outcome string }
			if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &receipt) != nil ||
				receipt.Code != "conflict" || receipt.Outcome != "failed" || reads.Load() != count || s.poolPipeline.Status().Revision != before.Revision {
				t.Fatalf("stale page started work or lost its explicit refusal, HTTP %d, additional upstream calls %d, journal revision %d -> %d",
					w.Code, reads.Load()-count, before.Revision, s.poolPipeline.Status().Revision)
			}
			fresh, confirm := poolCheckFromPage(t, s)
			w = frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", fresh, s.token)
			if w.Code != http.StatusOK || reads.Load() != count+1 {
				t.Fatal("newly authorized check could not proceed", w.Code)
			}
			confirm(w)
		})
	}
}

func TestPoolCheckRequiresCompleteV3Scope(t *testing.T) {
	for _, name := range []string{"cpa", "sub2api", "memory-cpa"} {
		t.Run(name, func(t *testing.T) {
			s, _ := sharedMonitorFixture(t)
			var reads atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				if r.Method != http.MethodGet {
					t.Error("unexpected write in observation-only check")
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer remote.Close()
			target := name
			if name == "memory-cpa" {
				target = "cpa"
				s.monitorVault = nil
				if w := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
					"baseUrl": remote.URL, "adminApiKey": "local-fixture", "revision": 0,
				}, s.token); w.Code != http.StatusOK {
					t.Fatal("memory-only fixture failed", w.Code)
				}
			} else {
				connectSharedMonitors(t, s, remote.URL, remote.URL)
			}
			view := applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, target, true))
			body, confirm := poolCheckFromPage(t, s)
			required := []string{"revision", "target", "configRevision", "pipelineRevision"}
			if name == "memory-cpa" {
				required = append(required, "cpaRevision")
			}
			checkRefused := func(label string, body any) {
				t.Helper()
				w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", body, s.token)
				var result struct{ Error, Code, Outcome string }
				if json.Unmarshal(w.Body.Bytes(), &result) != nil || w.Code != http.StatusConflict ||
					result.Code != "conflict" || result.Outcome != "failed" || reads.Load() != 0 || s.poolPipeline.Status().Revision != 0 {
					t.Fatalf("%s permitted a check or failed to confirm refusal, HTTP %d, upstream requests %d", label, w.Code, reads.Load())
				}
				if label == "legacy" && !strings.Contains(result.Error, "刷新") {
					t.Fatal("old page did not receive upgrade guidance")
				}
			}
			checkRefused("legacy", map[string]any{"revision": view.Revision})
			if name == "memory-cpa" {
				cfg, err := s.pipelineConfiguration(t.Context())
				if err != nil {
					t.Fatal("memory-only configuration unavailable", err)
				}
				// The digest seen in an old history row cannot replace the
				// explicitly observed generation of a runtime-only connection.
				checkRefused("wrong connection type", map[string]any{"revision": view.Revision,
					"target": target, "configRevision": cfg.ConfigRevision, "pipelineRevision": 0})
			}
			for _, field := range required {
				var request map[string]any
				if json.Unmarshal(body, &request) != nil || request[field] == nil {
					t.Fatal("hook omitted", field)
				}
				delete(request, field)
				checkRefused(field+" omitted", request)
				request[field] = nil
				checkRefused(field+" null", request)
				request[field] = 999
				switch field {
				case "target":
					request[field] = map[string]string{"cpa": "sub2api", "sub2api": "cpa"}[target]
				case "configRevision":
					request[field] = "different-connection"
				}
				checkRefused(field+" changed", request)
			}
			w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", body, s.token)
			if w.Code != http.StatusOK || reads.Load() != 1 {
				t.Fatal("valid initial zero journal revision did not allow a single inspection", w.Code, reads.Load())
			}
			confirm(w)
		})
	}
}

func TestPoolCheckCannotFallBackToLegacyAfterDowngrade(t *testing.T) {
	for _, version := range []int{1, 2} {
		f := newPoolV3Fixture(t, "cpa")
		s := f.server
		view := applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
		changed := s.poolMonitor.clone()
		changed.Version = version
		data := writeSafetyDocument(t, s.poolMonitorFile(), changed)
		s.initializePoolMonitor()
		w := frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", map[string]any{
			"revision": view.Revision, "target": "cpa", "configRevision": view.InventoryPolicies["cpa"].ConfigRevision, "pipelineRevision": 0,
		}, s.token)
		if w.Code != http.StatusConflict || f.remoteRequests.Load() != 0 || s.poolPipeline.Status().Revision != 0 {
			t.Fatal("v3 request reached legacy runtime", version, w.Code)
		}
		if string(data) != string(poolV3FileBytes(t, s.poolMonitorFile())) {
			t.Fatal("obsolete policy was rewritten")
		}
	}
}

func TestFrontendPoolCheckCanRecoverMissingExecutionScope(t *testing.T) {
	for _, missing := range []string{
		"{...poolReady,pipeline:null}",
		"poolWith(sub2PoolReady,'sub2api',{inventory:{configRevision:''}})",
		"poolWith(poolReady,'cpa',{cpaRevision:undefined,inventory:{configRevision:''}})",
	} {
		vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
		frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`const missing=`+missing+`;
hook.reload();replyPool(0,missing);`)
		frontendPollingRun(t, vm, `
hook=renderPool();hook.check();
assert((missing.cpaRevision===undefined?!hook.loaded&&hook.readError:hook.loaded&&hook.checkUnavailable)&&requests.length===1,"incomplete view authorized a check or hid the reason");
const complete=missing.target==="cpa"?poolReady:sub2PoolReady;
hook.refresh();replyPool(1,complete);`)
		frontendPollingRun(t, vm, `
hook=renderPool();hook.check();
assert(!hook.checkUnavailable&&requests.length===3&&requests[2].options.method==="POST","fresh scope did not allow a check");
replyPool(2,poolCheckAck(complete));unmount();`)
	}
}

func TestFrontendPoolCheckStaleCallbacksAndIndependentConnectionEdits(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `
hook=renderPool();var stale=hook;
const changed=poolWith(poolReady,"cpa",{inventory:{configRevision:"next-connection"},cpaRevision:2});
hook.refresh();replyPool(1,changed);`)
	frontendPollingRun(t, vm, `
stale.check();assert(requests.length===2,"a retained event silently switched to the new destination");
hook=renderPool();var latest=hook;hook.refresh();
const other=poolWith(changed,"sub2api",{inventory:{configRevision:"other-connection"}});
replyPool(2,other);`)
	frontendPollingRun(t, vm, `
latest.check();assert(requests.length===4&&JSON.parse(requests[3].options.body).configRevision==="next-connection","independent connection edit invalidated current check");
replyPool(3,poolCheckAck(other));`)
	frontendPollingRun(t, vm, `
latest.check();assert(requests.length===4,"a stale button repeated a completed inspection");
hook=renderPool();assert(!hook.uncertain&&hook.notice.includes("已提交"),"valid acknowledgment was rejected");unmount();`)
}

func TestFrontendPoolCheckRequiresValidReceiptAndReadback(t *testing.T) {
	for _, patch := range []string{
		"ack.target='sub2api'", "ack.revision++", "ack.inventoryPolicies.cpa.configRevision='other'",
		"ack.pipeline.revision=0", "ack.pipeline.cycleId=''", "ack.pipeline.target='sub2api'", "ack.pipeline.available=false",
		"ack.pipeline.cycleId='previous-cycle'", "ack.pipeline.cycleId=' '", "ack.pipeline.state='idle'", "ack.pipeline.phase=''",
	} {
		t.Run(patch, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const initial={...poolReady,pipeline:{revision:2,available:true,active:false,saveBlocked:false,cycleId:"previous-cycle",state:"settled",phase:"settled",target:"cpa"}};
const next={...initial,pipeline:{...initial.pipeline,revision:4,cycleId:"check-cycle",target:"cpa",state:"settled",phase:"settled"}};
hook.reload();replyPool(0,initial);`)
			frontendPollingRun(t, vm, `hook=renderPool();hook.check();var ack=JSON.parse(JSON.stringify(next));`+patch+`;replyPool(1,ack);`)
			frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.uncertain&&!hook.notice&&hook.status.pipeline.revision===2,"inconsistent 200 confirmed an unrelated inspection");
hook.check();hook.verify();assert(requests.length===3&&!requests[2].options.method,"unconfirmed request repeated");
replyPool(2,{...next,pipeline:{...next.pipeline,available:false}});`)
			frontendPollingRun(t, vm, `hook=renderPool();assert(hook.uncertain,"unavailable journal was treated as proof");hook.verify();replyPool(3,{...next,pipeline:{...next.pipeline,revision:1}});`)
			frontendPollingRun(t, vm, `hook=renderPool();assert(hook.uncertain,"stale journal was treated as proof");hook.verify();replyPool(4,next);`)
			frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.uncertain&&hook.status.pipeline.revision===4&&requests.filter(r=>r.options.method==="POST").length===1,"explicit verification replayed work");
hook.check();assert(JSON.parse(requests[5].options.body).pipelineRevision===4,"legitimate new request used the old cycle");unmount();`)
		})
	}
}
