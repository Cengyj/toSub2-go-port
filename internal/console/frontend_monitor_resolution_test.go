package console

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"tosub2-go-port/internal/jobs"
)

const frontendPipelineWaiting = `
const originalPipeline={available:true,active:false,revision:4,cycleId:"cycle-original",target:"cpa",phase:"repair",state:"attention",needsReview:true,saveBlocked:true,
 children:[{childId:"child-original",jobId:"job-original",purpose:"automatic_relogin",state:"attention",settled:false,persistenceConfirmed:false,needsReview:true}],maintenanceOperationId:"original-maintenance"};
const waitingState={...poolReady,pipeline:originalPipeline};
const endedState={...waitingState,outcome:"waiting_ended",pipeline:{...originalPipeline,revision:5,active:false,saveBlocked:false,resolvedAt:"2026-12-20T00:00:00Z"}};
`

func TestFrontendMonitorResolutionRequiresExactCycleAndRevision(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+frontendPipelineWaiting+`hook.reload();replyPool(0,waitingState);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.resolvePipeline("other-cycle",4);hook.resolvePipeline("cycle-original",3);assert(requests.length===1,"wrong cycle or revision submitted resolution");hook.resolvePipeline("cycle-original",4);hook.resolvePipeline("cycle-original",4);assert(requests.length===2&&requests[1].url==="/api/pool-monitor/resolve","resolution duplicated or misrouted");const body=JSON.parse(requests[1].options.body);assert(Object.keys(body).sort().join()==="action,cycleId,revision"&&body.cycleId==="cycle-original"&&body.revision===4&&body.action==="finish-waiting","resolution omitted its exact receipt scope");replyPool(1,endedState);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&!hook.isSaving()&&hook.status.pipeline.resolvedAt&&hook.status.pipeline.needsReview&&hook.status.pipeline.children[0].childId==="child-original"&&!hook.status.pipeline.children[0].settled&&hook.notice.includes("未记为成功"),"ending waiting erased original uncertainty or invented child success");hook.resolvePipeline("cycle-original",4);assert(requests.length===2,"completed resolution replayed");unmount();`)
}

func TestFrontendMonitorResolutionRejectsMismatchedSuccessReplies(t *testing.T) {
	for name, patch := range map[string]string{
		"different cycle": `response.pipeline.cycleId="other-cycle"`, "same revision": "response.pipeline.revision=4",
		"missing finish": "delete response.pipeline.resolvedAt", "still active": "response.pipeline.active=true",
		"still blocked": "response.pipeline.saveBlocked=true", "wrong outcome": `response.outcome="success"`,
		"unreadable journal": "response.pipeline.available=false", "wrong target": `response.pipeline.target="sub2api"`,
		"invalid finish":                      `response.pipeline.resolvedAt="2026-02-31T00:00:00Z"`,
		"missing child confirmation":          "delete response.pipeline.children[0].persistenceConfirmed",
		"before start":                        `response.pipeline.startedAt="2026-12-22T00:00:00Z"`,
		"after finish":                        `response.pipeline.finishedAt="2026-12-19T23:59:59.999999999Z"`,
		"invalid start":                       `response.pipeline.startedAt="not-a-time"`,
		"invalid finish boundary":             `response.pipeline.finishedAt="not-a-time"`,
		"unrelated failure without archive":   `response.pipeline.saveBlocked=true;response.pipeline.reason="recovery_unconfirmed"`,
		"unrelated failure before resolution": `Object.assign(response.pipeline,{phase:"settled",reason:"recovery_unconfirmed",saveBlocked:true,finishedAt:"2026-12-19T23:59:59Z"})`,
	} {
		t.Run(name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+frontendPipelineWaiting+`hook.reload();replyPool(0,waitingState);`)
			frontendPollingRun(t, vm, `hook=renderPool();hook.resolvePipeline("cycle-original",4);var response=JSON.parse(JSON.stringify(endedState));`+patch+`;replyPool(1,response);`)
			frontendPollingRun(t, vm, `hook=renderPool();assert(hook.uncertain&&hook.status.pipeline.revision===4&&hook.status.pipeline.saveBlocked,"malformed HTTP 200 acknowledged resolution");hook.resolvePipeline("cycle-original",4);hook.check();savePool(hook);assert(requests.length===2,"unknown resolution permitted another write");hook.verify();replyPool(2,endedState);`)
			frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&hook.status.pipeline.resolvedAt&&requests.length===3&&requests.filter(r=>r.options.method==="POST").length===1,"readback replayed resolution");unmount();`)
		})
	}
}

func TestFrontendMonitorResolutionKeepsIndependentRecoveryGate(t *testing.T) {
	f := newPipelineFixture(t, true)
	problem := errors.New("unavailable independent receipt")
	f.p.deps.DispatchRepair = func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
		return jobs.AutomaticChildState{}, problem
	}
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.p.deps.ContinuePendingManual = func(context.Context) error { return problem }
	if err := f.p.Tick(t.Context()); !errors.Is(err, errPoolRecovery) {
		t.Fatal(err)
	}
	before := f.p.Status()
	after, err := f.p.resolve(t.Context(), before.CycleID, before.Revision)
	if err != nil || after.ResolvedAt.IsZero() || !after.SaveBlocked || after.Reason != "recovery_unconfirmed" {
		t.Fatal("expected scoped archive with a separate wait", err, after.Reason)
	}
	statuses, err := json.Marshal([]poolPipelineStatus{before, after, f.p.Status()})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"direct", "readback"} {
		t.Run(step, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
			frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const [waiting,ended,latest]=`+string(statuses)+`;
hook.reload();replyPool(0,{...poolReady,pipeline:waiting});
`)
			frontendPollingRun(t, vm, `
hook=renderPool();hook.resolvePipeline(waiting.cycleId,waiting.revision);
assert(requests.length===2,"parent wait was not independently actionable");
`)
			if step == "direct" {
				frontendPollingRun(t, vm, `replyPool(1,{...poolReady,outcome:"waiting_ended",pipeline:ended});`)
			} else {
				frontendPollingRun(t, vm, `requests[1].reject(new Error("lost resolution reply"));`)
				frontendPollingRun(t, vm, `hook=renderPool();assert(hook.uncertain,"lost receipt acknowledged");hook.verify();replyPool(2,{...poolReady,pipeline:latest});`)
			}
			frontendPollingRun(t, vm, `
hook=renderPool();
assert(!hook.uncertain && hook.status.pipeline.resolvedAt && (hook.notice.includes("本轮等待已结束") || hook.notice.includes("已核实原周期结束等待")),
  "verified archive lost its acknowledgement while unrelated work was blocked");
assert(hook.status.pipeline.saveBlocked && hook.status.pipeline.reason==="recovery_unconfirmed","resolution erased unrelated wait");
hook.resolvePipeline(ended.cycleId,ended.revision);hook.check();savePool(hook);
assert(requests.filter(r=>r.options.method==="POST").length===1,"resolution replayed or enabled another mutation");unmount();
`)
		})
	}
}

func TestFrontendMonitorUnknownResolutionNeedsExplicitReadAndPreservesOriginalEvidence(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+frontendPipelineWaiting+`hook.reload();replyPool(0,waitingState);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.resolvePipeline("cycle-original",4);requests[1].reject(new Error("synthetic resolution reply lost"));`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.uncertain&&hook.error.includes("不会自动重试"),"lost resolution claimed completion");hook.browse("sub2api");hook=renderPool();hook.resolvePipeline("cycle-original",4);hook.refresh();replyPool(2,endedState);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.uncertain,"passive polling acknowledged resolution");hook.verify();replyPool(3,endedState);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&hook.target==="sub2api"&&hook.status.pipeline.cycleId==="cycle-original"&&hook.status.pipeline.maintenanceOperationId==="original-maintenance"&&hook.status.pipeline.children[0].needsReview&&requests.filter(r=>r.options.method==="POST").length===1,"resolution recovery changed browsing, lost original evidence, or replayed");unmount();`)
}

func TestFrontendMonitorResolutionOldTargetAndSessionCallbacksCannotAct(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+frontendPipelineWaiting+`hook.reload();replyPool(0,waitingState);`)
	frontendPollingRun(t, vm, `hook=renderPool();var oldCpa=hook;hook.browse("sub2api");hook=renderPool();hook.browse("cpa");hook=renderPool();oldCpa.resolvePipeline("cycle-original",4);assert(requests.length===1,"A-B-A revived old resolution callback");var oldSession=hook;poolOptions={...poolOptions,token:"replacement-session"};hook=renderPool();hook.reload();replyPool(1,{...waitingState,pipeline:{...originalPipeline,cycleId:"replacement-cycle",revision:9}});`)
	frontendPollingRun(t, vm, `hook=renderPool();oldSession.resolvePipeline("cycle-original",4);hook.resolvePipeline("cycle-original",4);assert(requests.length===2&&hook.status.pipeline.cycleId==="replacement-cycle","old token or cycle acted on replacement");unmount();`)
}

func TestFrontendMonitorUnreadablePipelineDoesNotInventIdleTarget(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+`const status={...poolReady,pipeline:{available:false,active:false,revision:0,state:"attention",needsReview:true,saveBlocked:true}};const tree=monitorPresentation(RepairUI.MonitorPage({target:"cpa",status,available:true,policy:{loaded:true,draft:{enabled:true}},onCheck(){}}));const runtime=findMatching(tree,node=>node.props?.["aria-label"]==="自动巡检运行状态");assert(content(runtime).includes("运行状态待核实")&&content(runtime).includes("新的自动任务与策略应用已暂停")&&!content(runtime).includes("等待下一轮")&&!content(runtime).includes("Sub2API")&&findMatching(runtime,node=>node.props?.className==="monitor-live-state warning"),"unreadable journal invented idle or default target");assert(findButton(tree,"执行已保存巡检").props.disabled&&!findButton(tree,"结束本轮等待")&&!findButton(runtime,"查看原目标状态"),"unreadable journal offered an unscoped mutation");`)
}

func TestFrontendMonitorResolutionRequiresReadableOriginalIDAndTarget(t *testing.T) {
	for _, patch := range []string{`{available:false}`, `{cycleId:""}`, `{cycleId:" "}`, `{target:"sub2api"}`} {
		component := frontendAutoRepairComponentVM(t, "shell")
		setup := frontendPoolReady + frontendPipelineWaiting + `
const pipeline={...originalPipeline,...` + patch + `},status={...poolReady,pipeline};
`
		frontendPollingRun(t, component, setup+`
const tree=monitorPresentation(RepairUI.MonitorPage({target:"cpa",status,available:true,policy:{loaded:true}}));
assert(!findButton(tree,"结束本轮等待")&&findButton(tree,"执行已保存巡检").props.disabled,"offered to end an unreadable or unrelated cycle");
`)
		vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
		frontendPollingRun(t, vm, setup+frontendPoolHook+`hook.reload();replyPool(0,status);`)
		frontendPollingRun(t, vm, `
hook=renderPool();hook.resolvePipeline(pipeline.cycleId,pipeline.revision);
assert(requests.length===1,"submitted a resolution without a readable matching cycle");unmount();
`)
	}
}

func TestFrontendMonitorIdleConfigurationFailureAllowsRepairOnly(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`
const idle={available:true,active:false,revision:2,target:"cpa",state:"idle",saveBlocked:false,reason:"configuration_unconfirmed"};
hook.reload();replyPool(0,{...poolReady,pipeline:idle});
`)
	frontendPollingRun(t, vm, `
hook=renderPool();assert(hook.repairRequired&&!hook.status.pipeline.saveBlocked,"configuration problem locked out idle repair");
hook.check();assert(requests.length===1,"unconfirmed configuration allowed a new inspection");
hook.setDraft(prev=>({...prev,cooldownMinutes:"32"}));hook=renderPool();savePool(hook);
assert(requests.length===2&&requests[1].url==="/api/pool-monitor","idle configuration repair was not submitted");
replyPool(1,{...poolAck(1),pipeline:{...idle,reason:""}});
`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.repairRequired&&!hook.uncertain&&!hook.dirty,"idle repair failed");unmount();`)
}

func TestFrontendMonitorReceiptReasonsExplainRecoveryScope(t *testing.T) {
	frontendPollingRun(t, frontendBrowserVM(t, "inventory"), `
for(const [code,part] of Object.entries({account_prepare_unconfirmed:"核实",account_preparation_mismatch:"不一致",
  account_upload_unknown:"待核实",account_preparation_review:"核实",account_recovery_complete:"逐项"}))
  assert(Browser.knownInventoryReason(code)&&Browser.reasonText(code).includes(part),"missing local explanation for "+code);
`)
	frontendPollingRun(t, frontendBrowserVM(t, "poolPipeline"), `
for(const [code,part] of Object.entries({configuration_changed:"配置",configuration_unconfirmed:"核实",interrupted_check_receipts:"回执"}))
  assert(Browser.pipelineReasonText(code).includes(part),"missing local pipeline explanation for "+code);
`)
}

func TestFrontendMonitorIdenticalConcurrentEditStillRequiresExplicitDiscard(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.setDraft(prev=>({...prev,cooldownMinutes:"10"}));hook.refresh();var concurrent=poolWith(poolReady,"cpa",{revision:2,automation:{cooldownMinutes:10}});replyPool(1,concurrent);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.conflict,"concurrent edit silently accepted");hook.verify();replyPool(2,concurrent);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(hook.targetConflict&&!hook.automationDirty&&hook.conflict&&hook.draft.cooldownMinutes==="10","equal values erased concurrent ownership conflict");savePool(hook);assert(requests.length===3,"equal-value conflict silently re-saved");hook.reload();replyPool(3,concurrent);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.targetConflict&&!hook.conflict&&!hook.dirty&&hook.draft.cooldownMinutes==="10","explicit current-target discard failed");unmount();`)
}

func TestFrontendMonitorUnknownSaveCannotConfirmAfterAnotherTargetWasApplied(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,sub2PoolReady);`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.setInventoryDraft("sub2api",{...credentialPolicy,targetCount:17});hook=renderPool();savePool(hook);var firstCommit=poolAck(1,sub2PoolReady);requests[1].reject(new Error("synthetic save reply lost"));`)
	frontendPollingRun(t, vm, `hook=renderPool();hook.verify();var otherCommit={...firstCommit,revision:3,target:"cpa"};replyPool(2,otherCommit);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.uncertain&&hook.target==="sub2api"&&hook.status.target==="cpa"&&hook.inventoryDrafts.sub2api.targetCount===17&&hook.targetConflict&&!hook.notice.includes("已核实保存"),"matching inventory alone confirmed a superseded full transaction");savePool(hook);assert(requests.length===3,"superseded unknown transaction reapplied itself");hook.reload();replyPool(3,otherCommit);`)
	frontendPollingRun(t, vm, `hook=renderPool();assert(!hook.targetConflict&&!hook.inventoryDrafts.sub2api&&hook.selectionDirty&&requests.filter(r=>r.options.method==="POST").length===1,"explicit adoption replayed or applied the browser target");unmount();`)
}

func TestFrontendMonitorConnectionAcknowledgementCannotRebaseConcurrentRules(t *testing.T) {
	for _, concurrentPolicy := range []bool{false, true} {
		vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
		if err := vm.Set("concurrentPolicy", concurrentPolicy); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, frontendPoolReady+frontendPoolHook+`hook.reload();replyPool(0,poolReady);`)
		frontendPollingRun(t, vm, `hook=renderPool();hook.setInventoryDraft("cpa",{...hook.currentTargetPolicy,targetCount:44});hook.browse("sub2api");hook=renderPool();hook.setInventoryDraft("sub2api",{...credentialPolicy,targetCount:33});hook.browse("cpa");hook=renderPool();hook.refresh();var changed=poolWith(poolReady,"cpa",{revision:2,inventory:{configRevision:"new-connection",...(concurrentPolicy?{targetCount:99}:{})}});replyPool(1,changed);`)
		frontendPollingRun(t, vm, `hook=renderPool();assert(hook.conflict,"connection drift was silently accepted");assert(!hook.acknowledgeInventoryConnection("cpa","different-connection"),"unseen connection acknowledged");const accepted=hook.acknowledgeInventoryConnection("cpa","new-connection");hook=renderPool();assert(accepted===!concurrentPolicy&&hook.inventoryDrafts.cpa.targetCount===44&&hook.inventoryDrafts.sub2api.targetCount===33&&requests.length===2,"connection acknowledgement lost drafts, wrote, or rebased concurrent policy");assert(concurrentPolicy?hook.conflict:!hook.conflict&&hook.inventoryDrafts.cpa.editorConnection==="new-connection","connection-only acknowledgement failed to preserve its narrow scope");unmount();`)
	}
}

func TestFrontendMonitorRecoveryKeepsReadableParentScope(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+frontendPipelineWaiting+`
function renderRecovery(pipeline) {
  const page=monitorPresentation(RepairUI.MonitorPage({target:"cpa",status:{...poolReady,pipeline},available:true,policy:{loaded:true,draft:{enabled:true}},onCheck(){}}));
  return findMatching(page,node=>node.props?.["aria-label"]==="自动巡检运行状态");
}
const review={...originalPipeline,reason:"recovery_unconfirmed"};
const current=renderRecovery(review);
assert(content(current).includes("补号或调度回执")&&findButton(current,"结束本轮等待")&&findButton(current,"查看本轮巡检记录")&&findButton(current,"执行已保存巡检").props.disabled,
  "unrelated recovery erased current parent or enabled new work");
const previous=renderRecovery({...review,finishedAt:"2026-12-20T00:00:00Z"});
assert(!findButton(previous,"结束本轮等待"),"a completed parent acquired a resolution from an unrelated recovery");
const legacy=renderRecovery({available:true,active:false,target:"cpa",revision:0,saveBlocked:false,state:"idle",children:[],reason:"legacy_check_failed"});
assert(content(legacy).includes("旧版巡检未完成")&&!content(legacy).includes("运行记录无法核实")&&!findButton(legacy,"结束本轮等待"),"legacy observation error blocked the journal");
`)
}
