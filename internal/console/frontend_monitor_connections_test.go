package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFrontendMonitorRuntimeAndEditorConnections(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
function connections(version,runtime,editor){
 return {...sub2PoolReady,version,configured:runtime,targets:{...poolReady.targets,sub2api:{...poolReady.targets.sub2api,configured:editor}}};
}
for(const runtime of [true,false]){
 for(const version of [undefined,1,2,4,"3"]){
  for(const editor of [runtime,!runtime]){
   let refused=false;
   try{ Insights.validatePoolMonitor(connections(version,runtime,editor)); }catch{ refused=true; }
   assert(refused,"invalid policy version passed with a v3 editor");
  }
 }
 let refused=false;
 try{ Insights.validatePoolMonitor(connections(3,runtime,!runtime)); }catch{ refused=true; }
 assert(refused,"contradictory v3 runtime and editor were trusted");
}
hook.reload();replyPool(0,sub2PoolReady);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"27"}));hook.refresh();replyPool(1,connections(3,false,true));
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.readError&&hook.status.configured&&hook.draft.cooldownMinutes==="27","inconsistent poll replaced the saved view or draft");
savePool(hook);hook.check();assert(requests.length===2,"invalid poll allowed a mutation");unmount();
`)
}

func TestFrontendMonitorRejectsEarlierVersionsOnReadAndSave(t *testing.T) {
	for _, version := range []int{1, 2} {
		vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
		if err := vm.Set("version", version); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const old={...sub2PoolReady,version};hook.reload();replyPool(0,old);
`)
		frontendPollingRun(t, vm, `
hook=renderPool();hook.check();savePool(hook);
assert(!hook.loaded&&hook.readError&&requests.length===1,"old policy was offered for editing or execution");
hook.verify();replyPool(1,sub2PoolReady);
`)
		frontendPollingRun(t, vm, `
hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"27"}));hook=renderPool();
hook.refresh();replyPool(2,old);
`)
		frontendPollingRun(t, vm, `
hook=renderPool();hook.check();savePool(hook);
assert(hook.loaded&&hook.status.version===3&&hook.readError&&hook.draft.cooldownMinutes==="27"&&requests.length===3,
 "old polling response replaced the current draft or allowed submission");
hook.verify();replyPool(3,sub2PoolReady);
`)
		frontendPollingRun(t, vm, `
hook=renderPool();savePool(hook);const correct=poolAck(4,sub2PoolReady);replyPool(4,{...correct,version});
`)
		frontendPollingRun(t, vm, `
hook=renderPool();hook.check();savePool(hook);
assert(hook.uncertain&&hook.dirty&&hook.status.revision===1&&requests.length===5,
 "old response confirmed a v3 submission or permitted replay");
hook.verify();replyPool(5,correct);
`)
		frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.uncertain&&!hook.dirty&&hook.status.revision===2&&requests.filter(r=>r.options.method==="POST").length===1,
 "exact v3 readback did not resolve the original operation");unmount();
`)
	}
}

func TestFrontendMonitorMemoryOnlyCPARejectsStaleInventoryConnection(t *testing.T) {
	vm := frontendMonitorEditorVM(t)
	frontendPollingRun(t, vm, `
const memory=poolWith(poolReady,"cpa",{inventory:{configRevision:"",enabled:false,cleanupEnabled:false}});
hook.reload();replyPool(0,memory);
`)
	frontendPollingRun(t, vm, `editor();`)
	frontendPollingRun(t, vm, `ok(requests[1],{running:false,policy:poolReady.inventoryPolicies.cpa,connection:{configured:true,revision:"old-inventory"}});`)
	frontendPollingRun(t, vm, `
const stale=editor(),execute=findButton(stale,"执行补充");
assert(execute.props.disabled,"a stale inventory poll authorized work after the CPA key became memory-only");
execute.props.onClick();assert(requests.length===2,"a stale manual handler started inventory work");unmount();
`)
}

func TestFrontendMonitorSub2DraftConnectionRequiresExplicitReview(t *testing.T) {
	for _, first := range []string{"inventory", "monitor"} {
		t.Run(first, func(t *testing.T) {
			vm := frontendMonitorEditorVM(t)
			if err := vm.Set("first", first); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
const initial={...sub2PoolReady,enabled:false}, current=poolWith(initial,"sub2api",{inventory:{configRevision:"replacement"}});
function sub2Editor(){
 hookCursor=0;hook=Insights.usePoolMonitor(poolOptions);
 const view=MonitorEditor.MonitorInventorySettings({token:"synthetic",target:"sub2api",policy:hook,recovery});
 const pane=findMatching(view,node=>node.type?.name==="InventoryPolicy");
 const tree=pane.type(pane.props);
 for(const fn of effectQueue.splice(0))fn();
 return tree;
}
function submit(tree){findMatching(tree,n=>n.type==="form"&&n.props.className==="policy-editor-form").props.onSubmit({preventDefault(){}});}
function requestNext(source){
 if(source==="monitor")hook.refresh();
 else {findMatching(sub2Editor(),n=>n.props?.["aria-label"]==="读取本地状态").props.onClick();sub2Editor();}
}
function replyNext(source,monitor=current){
 const req=requests.at(-1), revision=monitor.inventoryPolicies.sub2api.configRevision;
 assert(req.url===(source==="monitor"?"/api/pool-monitor":"/api/inventory/targets/sub2api"),"wrong polling order");
 // The last stored policy fingerprint may predate the current connection.
 ok(req,source==="monitor"?monitor:{running:false,policy:initial.inventoryPolicies.sub2api,connection:{configured:true,revision}});
}
const second=first==="monitor"?"inventory":"monitor";
hook.reload();replyPool(0,initial);
`)
			frontendPollingRun(t, vm, `sub2Editor();`)
			frontendPollingRun(t, vm, `replyNext("inventory",initial);`)
			frontendPollingRun(t, vm, `
sub2Editor();hook.setDraft(prev=>first==="monitor"?{...prev,cooldownMinutes:"27"}:{...prev,enabled:true});
assert(!findButton(sub2Editor(),"保存并应用").props.disabled,"matching initial connection blocked edits");requestNext(first);
`)
			frontendPollingRun(t, vm, `replyNext(first);`)
			frontendPollingRun(t, vm, `
let tree=sub2Editor();
assert(findButton(tree,"保存并应用").props.disabled&&!findButton(tree,"已核对当前连接"),"mismatched GETs authorized a save or acknowledgement");
submit(tree);savePool(hook,current.inventoryPolicies.sub2api);
assert(requests.length===3&&hook.dirty,"draft rebound to a different connection");requestNext(second);
`)
			frontendPollingRun(t, vm, `replyNext(second);`)
			frontendPollingRun(t, vm, `
tree=sub2Editor();submit(tree);savePool(hook,current.inventoryPolicies.sub2api);
assert(findButton(tree,"保存并应用").props.disabled&&hook.conflict&&requests.length===4,"two new polls silently rebased an old draft");
hook.verify();replyPool(4,current);
`)
			frontendPollingRun(t, vm, `
tree=sub2Editor();assert(hook.conflict&&!hook.inventoryDrafts.sub2api,"verification forged an inventory edit or discarded connection conflict");
const review=findButton(tree,"已核对当前连接");assert(review&&!review.props.disabled,"automation-only draft lost connection review");
review.props.onClick();tree=sub2Editor();
assert(!hook.conflict&&!hook.inventoryDrafts.sub2api&&hook.dirty&&!findButton(tree,"保存并应用").props.disabled&&requests.length===5,
 "explicit review wrote, lost the edit, or fabricated a new inventory draft");
savePool(hook,initial.inventoryPolicies.sub2api);assert(requests.length===5,"stale form bypassed acknowledged connection");
submit(tree);
const body=JSON.parse(requests[5].options.body);
assert(body.inventoryPolicy.configRevision==="replacement"&&body.enabled===(first==="inventory")&&
 body.automationPolicy.cooldownMinutes===(first==="monitor"?27:10)&&!Object.hasOwn(body.inventoryPolicy,"editorConnection"),
 "confirmed save lost original automation or exposed client metadata");
replyPool(5,poolAck(5,current));
`)
			frontendPollingRun(t, vm, `sub2Editor();assert(!hook.uncertain&&!hook.dirty,"acknowledged draft did not settle");unmount();`)
		})
	}
}

func TestFrontendMonitorSub2DraftCannotAdoptConnectionWithChangedRules(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"27"}));hook.refresh();
replyPool(1,poolWith(sub2PoolReady,"sub2api",{inventory:{configRevision:"replacement",targetCount:29},revision:2}));
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.acknowledgeInventoryConnection("sub2api","replacement"),"connection review accepted competing policy");
hook=renderPool();savePool(hook);assert(hook.conflict&&hook.draft.cooldownMinutes==="27"&&requests.length===2,"competing rules discarded draft or wrote");unmount();
`)
}

func TestFrontendMonitorSub2DraftDriftDoesNotBlockMemoryOnlyCPA(t *testing.T) {
	vm := frontendMonitorEditorVM(t)
	frontendPollingRun(t, vm, `
const initial=poolWith(poolReady,"cpa",{inventory:{configRevision:"",enabled:false,cleanupEnabled:false}});
const changed=poolWith(initial,"sub2api",{inventory:{configRevision:"replacement"}});
hook.reload();replyPool(0,initial);
`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.browse("sub2api");hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"27"}));
hook.browse("cpa");hook=renderPool();hook.setDraft(prev=>({...prev,autoReloginEnabled:true}));
hook.refresh();replyPool(1,changed);
`)
	frontendPollingRun(t, vm, `editor();`)
	frontendPollingRun(t, vm, `ok(requests[2],{running:false,policy:initial.inventoryPolicies.cpa,connection:{configured:false}});`)
	frontendPollingRun(t, vm, `
const tree=editor();assert(!hook.conflict&&hook.targetDrafts.sub2api&&!findButton(tree,"保存并应用").props.disabled,"hidden Sub2 connection blocked independent CPA repair");
findMatching(tree,n=>n.type==="form"&&n.props.className==="policy-editor-form").props.onSubmit({preventDefault(){}});
const body=JSON.parse(requests[3].options.body);
assert(body.target==="cpa"&&body.cpaRevision===initial.cpaRevision&&body.inventoryPolicy.configRevision===""&&body.automationPolicy.autoReloginEnabled,
 "CPA lost memory-only repair binding during independent connection drift");
replyPool(3,poolAck(3,changed));
`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.browse("sub2api");hook=renderPool();
assert(hook.targetConflict&&hook.draft.cooldownMinutes==="27"&&requests.length===4,"CPA save rebound hidden Sub2 draft");unmount();
`)
}

// Round-trip the production monitor and inventory GETs and the editor's
// actual POST. A memory-only CPA key never grants an inventory connection.
func TestFrontendMonitorMemoryOnlyCPAEditor(t *testing.T) {
	for _, relogin := range []bool{false, true} {
		s, _ := sharedMonitorFixture(t)
		remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			t.Error("configuration or disabled manual controls called upstream")
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer remote.Close()
		s.monitorVault = nil
		r := frontendRequest(s, http.MethodPost, "/api/cpa/settings", map[string]any{
			"baseUrl": remote.URL, "adminApiKey": "synthetic-memory-only", "revision": s.publicCPASettings()["revision"],
		}, s.token)
		if r.Code != http.StatusOK || s.inventoryConnection("cpa").Configured {
			t.Fatal("could not seed memory-only CPA")
		}
		vm := frontendMonitorEditorVM(t)
		if err := vm.Set("relogin", relogin); err != nil {
			t.Fatal(err)
		}
		reply := func(method, path string, body any) {
			t.Helper()
			w := frontendRequest(s, method, path, body, s.token)
			if w.Code != http.StatusOK {
				t.Fatalf("%s %s returned HTTP %d", method, path, w.Code)
			}
			if err := vm.Set("responseText", w.Body.String()); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `ok(requests.at(-1),JSON.parse(responseText));`)
		}
		frontendPollingRun(t, vm, `hook.reload();`)
		reply(http.MethodGet, "/api/pool-monitor", nil)
		frontendPollingRun(t, vm, `hook=renderPool();hook.browse("cpa");editor();`)
		reply(http.MethodGet, "/api/inventory/targets/cpa", nil)
		frontendPollingRun(t, vm, `
function submit(tree){findMatching(tree,n=>n.type==="form"&&n.props.className==="policy-editor-form").props.onSubmit({preventDefault(){}});}
editor();assert(hook.status.targets.cpa.configured&&hook.currentTargetPolicy.configRevision==="","memory-only CPA projection missing");
hook.setDraft(prev=>({...prev,enabled:true,autoReloginEnabled:relogin}));
let tree=editor();assert(!findButton(tree,"保存并应用").props.disabled,"memory-only CPA could not save observation or repair");
for(const key of ["enabled","cleanupEnabled"]){
 const changed={...hook.currentTargetPolicy,[key]:true,countEnabled:true,editorConnection:JSON.parse(responseText).connection.revision};
 hook.setInventoryDraft("cpa",changed);tree=editor();
 assert(findButton(tree,"保存并应用").props.disabled,"memory-only editor enabled "+key);
 submit(tree);savePool(hook,changed);assert(requests.length===2,"manual form or callback bypassed inventory connection for "+key);
}
hook.setInventoryDraft("cpa",null);tree=editor();submit(tree);
assert(requests.length===3&&requests[2].url==="/api/pool-monitor"&&requests[2].options.method==="POST","repair-only editor did not use a single v3 POST");
const submitted=requests[2].options.body,body=JSON.parse(submitted);
assert(body.enabled&&body.automationPolicy.autoReloginEnabled===relogin&&!body.inventoryPolicy.enabled&&!body.inventoryPolicy.cleanupEnabled&&
 body.inventoryPolicy.configRevision===""&&body.inventoryPolicy.revision===hook.currentTargetPolicy.revision&&
 body.revision===hook.status.revision&&body.cpaRevision===hook.status.cpaRevision&&Number.isSafeInteger(body.cpaRevision),"repair-only policy lost switches or version binding");
`)
		reply(http.MethodPost, "/api/pool-monitor", json.RawMessage(vm.Get("submitted").String()))
		frontendPollingRun(t, vm, `editor();`)
		reply(http.MethodGet, "/api/inventory/targets/cpa", nil)
		frontendPollingRun(t, vm, `
tree=editor();assert(hook.status.enabled&&hook.status.configured&&!hook.uncertain&&!hook.activeDirty,"memory-only save not confirmed");
for(const label of ["执行补充","预览补充计划","执行清理"]){
 const button=findButton(tree,label);
 assert(button?.props.disabled,"memory-only CPA enabled "+label);button.props.onClick();
}
assert(requests.length===4,"disabled controls submitted inventory work");unmount();
`)
	}
}
