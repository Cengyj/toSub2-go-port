package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestFrontendPoolSubmissionRejectsContradictoryReceipt(t *testing.T) {
	for _, action := range []string{"check", "save"} {
		for _, field := range []string{"unknown", "failed", "error", "okFalse", "uncertain"} {
			t.Run(action+"/"+field, func(t *testing.T) {
				vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
				if err := vm.Set("action", action); err != nil {
					t.Fatal(err)
				}
				if err := vm.Set("field", field); err != nil {
					t.Fatal(err)
				}
				frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
				frontendPollingRun(t, vm, `
hook=renderPool();
if(action==="save"){
  hook.setDraft(prev=>({...prev,cooldownMinutes:"31"}));hook=renderPool();savePool(hook);
}else hook.check();
assert(requests.length===2&&requests[1].options.method==="POST","missing initial request");
const good=action==="save"?poolAck(1,poolReady):poolCheckAck(poolReady);
const patch=({unknown:{outcome:"unknown"},failed:{outcome:"failed"},error:{error:"执行状态未知"},okFalse:{ok:false},uncertain:{uncertain:true}})[field];
replyPool(1,{...good,...patch});`)
				frontendPollingRun(t, vm, `
hook=renderPool();
assert(hook.uncertain&&!hook.notice&&hook.status.revision===1&&hook.status.pipeline.revision===0,
  "confirmed contradictory HTTP 200: "+hook.notice);
if(action==="save")assert(hook.draft.cooldownMinutes==="31"&&hook.activeDirty,"dropped draft");
hook.check();savePool(hook);hook.verify();
assert(requests.length===3&&!requests[2].options.method,"unconfirmed operation was repeated");
replyPool(2,{...good,outcome:"unknown"});`)
				frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.uncertain&&hook.readError&&!hook.notice,"contradictory readback ended verification");
hook.verify();replyPool(3,good);`)
				frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.uncertain&&!hook.activeDirty&&requests.filter(r=>r.options.method==="POST").length===1,
  "readback could not resolve valid receipt without replay");unmount();`)
			})
		}
	}
}

// The inventory form closes over the rendered replenishment body. The master
// and automation fields live in the parent hook and can change separately.
func TestFrontendPoolSubmissionRequiresDisplayedDraft(t *testing.T) {
	for _, edit := range []string{"inventory", "automation", "both", "roundTrip", "discard"} {
		t.Run(edit, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			if err := vm.Set("edit", edit); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
			frontendPollingRun(t, vm, `
hook=renderPool();hook.setInventoryDraft("cpa",{...hook.currentTargetPolicy,targetCount:42});
hook=renderPool();const old=hook,captured=hook.inventoryDrafts.cpa;
if(edit==="automation"||edit==="both")hook.setDraft(prev=>({...prev,enabled:false}));
if(edit!=="automation")hook.setInventoryDraft("cpa",{...captured,targetCount:74});
if(edit==="roundTrip")hook.setInventoryDraft("cpa",captured);
hook=renderPool();
if(edit==="discard")old.reload();else savePool(old,captured);
assert(requests.length===1,"a retained form submitted or discarded a different draft");
savePool(hook);
assert(requests.length===2,"latest save did not proceed");
const current=JSON.parse(requests[1].options.body);
assert(current.inventoryPolicy.targetCount===(edit==="automation"||edit==="roundTrip"?42:74)&&
  current.enabled===(edit!=="automation"&&edit!=="both"),"latest save mixed edits");
replyPool(1,poolAck(1,poolReady));`)
			frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.dirty&&!hook.uncertain,"latest save did not settle");unmount();`)
		})
	}
}

func TestFrontendPoolSubmissionBindsOriginalAuthority(t *testing.T) {
	for _, change := range []string{"target", "memory", "unrelated"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			if err := vm.Set("change", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const initial=poolWith(poolReady,"cpa",{inventory:{configRevision:""}});
hook.reload();replyPool(0,initial);`)
			frontendPollingRun(t, vm, `
hook=renderPool();const old=hook;
const next=change==="target"?{...initial,revision:2,target:"sub2api"}:
  change==="memory"?{...initial,cpaRevision:2}:poolWith(initial,"sub2api",{inventory:{configRevision:"different"}});
hook.refresh();replyPool(1,next);`)
			frontendPollingRun(t, vm, `
hook=renderPool();savePool(old);
if(change!=="unrelated"){
  assert(requests.length===2,"retained form silently adopted a replacement target or connection");
  savePool(hook);
}
assert(requests.length===3,"unrelated update or refreshed editor blocked a valid save");
const body=JSON.parse(requests[2].options.body);
assert(body.revision===next.revision&&body.cpaRevision===next.cpaRevision,"fresh save used another authority");
replyPool(2,poolAck(2,next));`)
			frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.dirty&&!hook.uncertain,"save confirmation lost");unmount();`)
		})
	}
}

func TestFrontendPoolSubmissionRefusalAndUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name              string
		status            int
		fields            string
		unknown, conflict bool
	}{
		{"busy", 409, `code:"busy",outcome:"failed",uncertain:false`, false, false},
		{"conflict", 409, `code:"conflict",outcome:"failed",uncertain:false`, false, true},
		{"maintenance", 503, `code:"MAINTENANCE_ACTIVE",outcome:"not_accepted"`, false, false},
		{"storage", 503, `code:"save_failed",outcome:"failed",uncertain:false`, false, false},
		{"busy-unknown", 409, `code:"busy",outcome:"unknown",uncertain:false`, true, false},
		{"conflict-unknown", 409, `code:"conflict",outcome:"failed",uncertain:true`, true, false},
		{"maintenance-unknown", 503, `code:"MAINTENANCE_ACTIVE",outcome:"not_accepted",uncertain:true`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			for key, value := range map[string]any{"statusCode": tc.status, "unknown": tc.unknown, "conflict": tc.conflict} {
				if err := vm.Set(key, value); err != nil {
					t.Fatal(err)
				}
			}
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
			frontendPollingRun(t, vm, `
hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"31"}));hook=renderPool();savePool(hook);
replyPool(1,{error:"本次未受理",`+tc.fields+`},statusCode);`)
			frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.dirty&&hook.draft.cooldownMinutes==="31"&&!hook.notice&&hook.status.revision===1,"refusal lost draft or advanced revision");
assert(hook.uncertain===unknown&&hook.conflict===conflict,"refusal used the wrong recovery path");
if(unknown||conflict){
  savePool(hook);hook.check();hook.verify();
  assert(requests.length===3&&!requests[2].options.method,"readback barrier allowed a write");
  replyPool(2,poolReady);
}`)
			frontendPollingRun(t, vm, `
hook=renderPool();savePool(hook);
const posts=requests.filter(r=>r.options.method==="POST");
assert(posts.length===2&&posts[0].options.body===posts[1].options.body,"explicit retry changed the draft or was blocked");
replyPool(requests.length-1,poolAck(requests.length-1));`)
			frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&!hook.dirty,"verified retry failed");unmount();`)
		})
	}
}

// Exercise one live hook against the HTTP handler. The user has a draft on
// the other service while a timer advances only the persisted cycle revision.
func TestFrontendPoolSubmissionAcrossTimerAndHiddenDraft(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	var reads atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v8/management/credentials" {
			t.Error("unexpected operation")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"page": 1, "page_size": 100, "has_more": false, "total": 0,
			"observed_at": time.Now().UTC(), "files": []any{},
		})
	}))
	defer remote.Close()
	connectSharedMonitors(t, s, remote.URL, remote.URL)
	before := applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	reply := func(want int) {
		t.Helper()
		frontendPollingRun(t, vm, `var request=requests.at(-1),url=request.url,method=request.options.method||"GET",payload=request.options.body||"null";`)
		res := frontendRequest(s, vm.Get("method").String(), vm.Get("url").String(), json.RawMessage(vm.Get("payload").String()), s.token)
		if res.Code != want {
			t.Fatalf("monitor HTTP %d, want %d", res.Code, want)
		}
		if err := vm.Set("responseText", res.Body.String()); err != nil {
			t.Fatal(err)
		}
		if err := vm.Set("responseStatus", res.Code); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, `replyPool(requests.length-1,JSON.parse(responseText),responseStatus);`)
	}
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();`)
	reply(http.StatusOK)
	frontendPollingRun(t, vm, `
hook=renderPool();const old=hook;
hook.browse("sub2api");hook=renderPool();
hook.setDraft(prev=>({...prev,cooldownMinutes:"33"}));
hook.setInventoryDraft("sub2api",{...hook.currentTargetPolicy,targetCount:77});
hook=renderPool();assert(requests.length===1,"browsing submitted work");`)
	if err := s.poolPipeline.Tick(t.Context()); err != nil || reads.Load() != 1 || s.poolPipeline.Status().SaveBlocked {
		t.Fatal("timer did not complete exactly one observation", err, reads.Load())
	}
	revision := s.poolPipeline.Status().Revision
	if err := vm.Set("latestRevision", revision); err != nil {
		t.Fatal(err)
	}
	frontendPollingRun(t, vm, `
old.check();hook.check();hook.browse("cpa");hook=renderPool();old.check();
assert(!hook.activeDirty&&hook.dirty&&requests.length===1,"old handler revived or draft leaked across services");
hook.check();hook.check();
assert(requests.length===2&&JSON.parse(requests[1].options.body).pipelineRevision===0,"stale request changed or repeated");`)
	reply(http.StatusConflict)
	if reads.Load() != 1 || s.poolPipeline.Status().Revision != revision {
		t.Fatal("stale check repeated observation or changed the journal")
	}
	frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.conflict&&!hook.uncertain,"stale check was not refused");
hook.verify();assert(requests.length===3&&!requests[2].options.method,"verification replayed work");`)
	reply(http.StatusOK)
	frontendPollingRun(t, vm, `
hook=renderPool();old.check();hook.check();hook.check();
assert(requests.length===4&&JSON.parse(requests[3].options.body).pipelineRevision===latestRevision,
  "hidden draft blocked the fresh request or a retained handler was revived");`)
	reply(http.StatusOK)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.uncertain&&hook.notice.includes("已提交")&&!hook.activeDirty,"fresh manual check was not acknowledged");
hook.browse("sub2api");hook=renderPool();
assert(hook.draft.cooldownMinutes==="33"&&hook.inventoryDrafts.sub2api.targetCount===77&&requests.length===4,
  "timer or manual inspection discarded another target's edits");unmount();`)
	if reads.Load() != 2 || s.poolMonitor.Revision != before.Revision || s.poolMonitor.Target != "cpa" {
		t.Fatal("verification or browsing modified policy or repeated an observation", reads.Load())
	}
}

func TestFrontendPoolSubmissionFormKeepsLatestEdits(t *testing.T) {
	vm := frontendMonitorEditorVM(t)
	frontendPollingRun(t, vm, `
function submit(tree){findMatching(tree,n=>n.type==="form"&&n.props.className==="policy-editor-form").props.onSubmit({preventDefault(){}});}
function editCount(tree,value){findMatching(tree,n=>n.type?.name==="PolicyFields").props.onChange("targetCount",value);}
const targetState={running:false,policy:poolReady.inventoryPolicies.cpa,connection:{configured:true,revision:"synthetic-connection"}};
hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `editor();`)
	frontendPollingRun(t, vm, `ok(requests[1],targetState);`)
	frontendPollingRun(t, vm, `
editCount(editor(),"42");editCount(editor(),"22");
const restored=editor();
assert(!hook.activeDirty&&!hook.inventoryDrafts.cpa&&findButton(restored,"保存并应用").props.disabled,
  "restored numeric field retained an unsaved policy");
editCount(editor(),"42");const earlier=editor();
editCount(earlier,"74");hook.setDraft(prev=>({...prev,enabled:false}));
editor();submit(earlier);`)
	frontendPollingRun(t, vm, `
editor();assert(!requests.some(r=>r.options.method==="POST")&&hook.inventoryDrafts.cpa.targetCount==="74"&&!hook.draft.enabled,
  "an old form mixed a previous count and current switch");
`)
	frontendPollingRun(t, vm, `
if(requests.length===3){assert(requests[2].url==="/api/inventory/targets/cpa","stale form started work");ok(requests[2],targetState);}`)
	frontendPollingRun(t, vm, `
const current=editor();assert(!findButton(current,"保存并应用").props.disabled,"current form stayed blocked");
submit(current);submit(current);
const posts=requests.filter(r=>r.options.method==="POST");
assert(posts.length===1,"current form did not save exactly once");
const body=JSON.parse(posts[0].options.body);
assert(!body.enabled&&body.inventoryPolicy.targetCount===74,"current form lost edits");
replyPool(requests.length-1,poolAck(requests.length-1));`)
	frontendPollingRun(t, vm, `editor();assert(!hook.uncertain&&!hook.dirty,"current form did not settle");unmount();`)
}

func TestFrontendPoolSubmissionCheckBindsSavedRules(t *testing.T) {
	for _, tc := range []struct{ name, patch string }{
		{"automation", `ack.automationPolicies.cpa.cooldownMinutes++`},
		{"inventory", `ack.inventoryPolicies.cpa.targetCount++`},
		{"settled-during-repair", `ack.pipeline.phase="repair"`},
		{"waiting-without-owner", `Object.assign(ack.pipeline,{phase:"repair",state:"waiting_input",saveBlocked:false})`},
		{"waiting-child", `ack.pipeline.children=[{childId:"old-child",jobId:"job-1",state:"waiting_input",settled:false,persistenceConfirmed:false}]`},
		{"mixed-children", `ack.pipeline.children=[child,{...child,childId:"other-child",jobId:"job-2",state:"finalizing"}]`},
		{"child-open", `ack.pipeline.children=[{...child,settled:false}]`},
		{"child-unconfirmed", `ack.pipeline.children=[{...child,persistenceConfirmed:false}]`},
		{"child-review", `ack.pipeline.children=[{...child,needsReview:true}]`},
		{"child-unknown", `ack.pipeline.children=[{...child,needsReview:null}]`},
		{"parent-review", `ack.pipeline.needsReview=true`},
		{"parent-unknown", `ack.pipeline.needsReview=null`},
		{"resolved-as-settled", `ack.pipeline.resolvedAt="2026-12-20T00:00:00Z"`},
		{"unresolved-attention", `Object.assign(ack.pipeline,{phase:"repair",state:"attention",needsReview:true})`},
		{"recovery-without-owner", `ack.pipeline.reason="recovery_unconfirmed"`},
		{"busy", `ack.code="busy"`},
		{"save-unknown", `ack.code="save_unknown"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
			frontendPollingRun(t, vm, `
hook=renderPool();hook.check();const ack=JSON.parse(JSON.stringify(poolCheckAck(poolReady)));
const child={childId:"old-child",jobId:"job-1",state:"settled",settled:true,persistenceConfirmed:true,needsReview:false};
`+tc.patch+`;replyPool(1,ack);`)
			frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.uncertain&&!hook.notice&&hook.status.pipeline.revision===0,"non-matching inspection acknowledged");
hook.check();hook.verify();assert(requests.length===3&&!requests[2].options.method,"unknown check was repeated");
const valid=poolCheckAck(poolReady);
Object.assign(valid.pipeline,{phase:"repair",state:"waiting_input",saveBlocked:true});
replyPool(2,valid);`)
			frontendPollingRun(t, vm, `
hook=renderPool();hook.check();savePool(hook);
assert(!hook.uncertain&&hook.status.pipeline.state==="waiting_input"&&requests.length===3,"verified open cycle allowed another write");unmount();`)
		})
	}
}

func TestFrontendPoolSubmissionDistinguishesSettlementResolutionAndRecovery(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const child={childId:"original-child",jobId:"job-1",purpose:"repair401",state:"settled",settled:true,persistenceConfirmed:true,needsReview:false,code:"not_admitted"};
const settled=poolCheckAck(poolReady);
settled.pipeline.children=[child];
const blocked=base=>({...base,pipeline:{...base.pipeline,reason:"recovery_unconfirmed",saveBlocked:true}});
function noWrite(count){hook.check();savePool(hook);assert(requests.length===count,"open or uncertain cycle allowed another write");}
hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.check();replyPool(1,blocked(settled));`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.uncertain&&hook.status.pipeline.children[0].settled&&hook.notice.includes("已提交"),"independent recovery erased settlement");
noWrite(2);hook.refresh();replyPool(2,{...settled,pipeline:{...settled.pipeline,children:[{...child,persistenceConfirmed:false}]}});`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.readError&&hook.status.pipeline.saveBlocked,"malformed readback lifted recovery");
noWrite(3);hook.verify();replyPool(3,settled);`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.check();
const attention={...settled,pipeline:{...settled.pipeline,revision:7,cycleId:"second-cycle",state:"attention",phase:"repair",needsReview:true,saveBlocked:true,
  children:[{...child,state:"attention",settled:false,persistenceConfirmed:false,needsReview:true,code:"child_unconfirmed"}]}};
replyPool(4,attention);`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.uncertain&&hook.status.pipeline.needsReview&&hook.notice.includes("已提交"),"admission lost while waiting for review");
noWrite(5);hook.resolvePipeline("second-cycle",7);
const end="2026-12-20T00:00:00Z";
const resolved={...attention,pipeline:{...attention.pipeline,revision:8,phase:"settled",finishedAt:end,resolvedAt:end,reason:"waiting_explicitly_ended",saveBlocked:false}};
replyPool(5,{...blocked(resolved),outcome:"waiting_ended"});`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.uncertain&&hook.notice.includes("未记为成功")&&hook.status.pipeline.saveBlocked,"resolution promoted the child or cleared independent recovery");
noWrite(6);hook.verify();replyPool(6,resolved);`)
	frontendPollingRun(t, vm, `
hook=renderPool();hook.check();hook.check();
assert(hook.status.pipeline.children[0].needsReview&&requests.length===8&&JSON.parse(requests[7].options.body).pipelineRevision===8,
  "ending the wait erased the child evidence or permanently blocked new inspections");unmount();`)
}

func TestFrontendPoolSubmissionNeverRegressesAfterCheck(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();const old=hook;hook.check();const confirmed=poolCheckAck(poolReady);replyPool(1,confirmed);`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.status.pipeline.revision===4,"check did not settle");hook.refresh();replyPool(2,poolReady);`)
	frontendPollingRun(t, vm, `
hook=renderPool();old.check();hook.check();savePool(hook);
assert(hook.readError&&hook.status.pipeline.revision===4&&requests.length===3,"older journal revived an old handler");
hook.verify();replyPool(3,{...poolReady,pipeline:{...poolReady.pipeline,available:false}});`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(!hook.status.pipeline.available&&hook.status.pipeline.saveBlocked,"unavailable journal was hidden");
hook.verify();replyPool(4,poolReady);`)
	frontendPollingRun(t, vm, `
hook=renderPool();old.check();assert(hook.readError&&requests.length===5,"unavailable journal reset the last confirmed revision");
hook.verify();replyPool(5,confirmed);`)
	frontendPollingRun(t, vm, `
hook=renderPool();old.check();hook.check();
assert(!hook.readError&&requests.length===7&&JSON.parse(requests[6].options.body).pipelineRevision===4,
  "a valid read did not allow a fresh inspection against the current revision");unmount();`)
}

func TestFrontendPoolSubmissionCheckRequiresCurrentView(t *testing.T) {
	for _, change := range []string{"roundTrip", "inventory", "rules", "unrelated"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			if err := vm.Set("change", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
			frontendPollingRun(t, vm, `
hook=renderPool();const earlier=hook;
const latest=change==="rules"?poolWith(poolReady,"cpa",{automation:{cooldownMinutes:25}}):
  change==="unrelated"?{...poolReady,cpaRevision:2}:poolReady;
if(change==="roundTrip"){
  hook.setDraft(prev=>({...prev,enabled:false}));hook.setDraft(prev=>({...prev,enabled:true}));
}else if(change==="inventory"){
  hook.setInventoryDraft("cpa",{...hook.currentTargetPolicy,cleanupEnabled:true});
  hook=renderPool();hook.check();assert(hook.activeDirty&&requests.length===1,"modified cleanup policy allowed execution");
  hook.setInventoryDraft("cpa",{...hook.currentTargetPolicy});
}else{
  hook.refresh();replyPool(1,latest);
}`)
			frontendPollingRun(t, vm, `
hook=renderPool();earlier.check();
if(change!=="unrelated"){
  assert(!hook.activeDirty&&!requests.some(r=>r.options.method==="POST"),"old check revived after change");
  hook.check();
}
assert(requests.filter(r=>r.options.method==="POST").length===1,"current check blocked");
replyPool(requests.length-1,poolCheckAck(latest));`)
			frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&hook.notice.includes("已提交"),"fresh inspection not acknowledged");unmount();`)
		})
	}
}

func TestFrontendPoolSubmissionOnlyCompleteInventoryRestoresTheSavedPolicy(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `
hook=renderPool();const saved=hook.currentTargetPolicy;
const restored={...saved,editorConnection:"synthetic-connection",targetCount:"11",cooldownMinutes:"0",
  preUploadReview:{enabled:false,count:"1",intervalSeconds:"10"}};
for(const change of [
  {sourceScope:"project"},{sourcePreference:"accounts_first"},{sourcePreference:""},{configRevision:"old"},
  {editorConnection:"old"},{revision:2},{revision:"1"},{advanceVersion:"1"},{refreshEnabled:null},
  {preUploadReview:null},{preUploadReview:{enabled:false,count:"1"}},{preUploadReview:{...restored.preUploadReview,enabled:true}},
  ...[""," ",false,null,undefined,"0e0","-1"].map(cooldownMinutes=>({cooldownMinutes}))
]){
  hook.setInventoryDraft("sub2api",{...restored,...change});hook=renderPool();hook.check();
  assert(hook.activeDirty&&hook.inventoryDrafts.sub2api&&requests.length===1,"different or incomplete draft treated as restored: "+JSON.stringify(change));
}
const previous=hook;
hook.setDraft(prev=>({...prev,enabled:false}));hook.setInventoryDraft("sub2api",restored);
hook=renderPool();hook.check();
assert(!hook.inventoryDrafts.sub2api&&hook.activeDirty&&!hook.draft.enabled&&requests.length===1,"restoring inventory changed the master draft");
hook.setDraft(prev=>({...prev,enabled:true}));hook=renderPool();previous.check();hook.check();
assert(!hook.dirty&&requests.length===2&&requests[1].url==="/api/pool-monitor/check","full restoration blocked the fresh check or replayed stale work");
replyPool(1,poolCheckAck(sub2PoolReady));`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&!hook.activeDirty,"restored policy was not confirmed");unmount();`)
}
