package console

import (
	"fmt"
	"testing"
)

func TestFrontendMonitorRuntimeSeparatesSavedTargetFromBrowsedAndUnknownState(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+`
function renderState(overrides){
  hookCursor=0;
  const page=monitorPresentation(RepairUI.MonitorPage({target:"sub2api",available:true,status:poolReady,
    policy:{loaded:true,activeDirty:true},...overrides}));
  return findMatching(page,node=>node.props?.["aria-label"]==="自动巡检运行状态");
}
const browsing=content(renderState({}));
assert(browsing.includes("当前目标未应用")&&browsing.includes("已应用：CPA")&&browsing.includes("总开关开启")&&!browsing.includes("已暂停"),"browsing another service misrepresented the active service as paused");
const paused=content(renderState({target:"cpa",status:{...poolReady,enabled:false}}));
assert(paused.includes("自动巡检已暂停")&&!paused.includes("当前目标未应用"),"a saved disabled policy looked like a target change");
const initial=content(renderState({loading:true,status:null,policy:{loaded:false}}));
assert(initial.includes("正在读取")&&!initial.includes("已应用")&&!initial.includes("未安排")&&!initial.includes("已暂停"),"initial read presented a definitive runtime state");
for (const flag of [{readError:"合成读取失败"},{uncertain:true}]){
  const stale=content(renderState({target:"cpa",policy:{loaded:true,...flag}}));
  assert(stale.includes("运行状态待核实")&&stale.includes("上次读取：CPA")&&!stale.includes("等待下一轮")&&!stale.includes("已应用"),"unverified runtime presented a live schedule");
}
assert(requests.length===0,"rendering monitor status performed an operation");
`)
}

func TestFrontendMonitorNativeTargetChoicesShareBusyState(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+`
for (const busy of ["saving","resolving","inventoryBusy",""]){
  hookCursor=0;
  const tree=RepairUI.MonitorPage({target:"cpa",available:true,status:poolReady,policy:{loaded:true,[busy]:true}});
  const group=findMatching(tree,node=>node.props?.role==="radiogroup"&&node.props["aria-label"]==="目标服务");
  for (const target of ["sub2api","cpa"]){
    const input=findMatching(group,node=>node.type==="input"&&node.props.name==="pool-monitor-target"&&node.props.value===target);
    assert(input?.props.type==="radio"&&input.props.checked===(target==="cpa")&&Boolean(input.props.disabled)===Boolean(busy),"target control lost checked or busy state");
  }
}
assert(requests.length===0,"target choice render submitted a policy");
`)
}

func TestFrontendMonitorWorkingPipelineKeepsNeutralProgressBetweenTicks(t *testing.T) {
	for _, state := range []string{"queued", "running", "waiting_input", "finalizing"} {
		for _, active := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/active=%t", state, active), func(t *testing.T) {
				vm := frontendAutoRepairComponentVM(t, "shell")
				for name, value := range map[string]any{"pipelineState": state, "pipelineActive": active} {
					if err := vm.Set(name, value); err != nil {
						t.Fatal(err)
					}
				}
				frontendPollingRun(t, vm, frontendPoolReady+`
const pipeline={available:true,active:pipelineActive,revision:4,cycleId:"cycle-current",target:"cpa",phase:"repair",state:pipelineState,needsReview:false,saveBlocked:true,children:[]};
const props={target:"cpa",status:{...poolReady,pipeline},available:true,policy:{loaded:true,draft:{enabled:true,autoReloginEnabled:false,reloginFirst:false,excludedPlanTypes:[],cooldownMinutes:"5"},setDraft(){}},inventorySettings:{type:"synthetic-policy",props:{}}};
let tree=RepairUI.MonitorPage(props);const fields=monitorControls(tree);tree=monitorPresentation(tree);
const runtime=findMatching(tree,node=>node.props?.["aria-label"]==="自动巡检运行状态"),indicator=findMatching(runtime,node=>node.props?.className?.startsWith("monitor-live-state"));
assert(indicator&&!indicator.props.className.includes("warning")&&!indicator.props.className.includes("enabled")&&!content(runtime).includes("结果待核实"),"normal queued/executing/finalizing work became warning or idle success");
assert(content(runtime).includes("本轮结案后计时")&&!content(runtime).includes("等待下一轮")&&!content(runtime).includes("等待调度"),"between-tick inactive flag scheduled a new round before settlement");
assert(findButton(tree,"执行已保存巡检").props.disabled&&!findButton(tree,"结束本轮等待"),"normal unfinished work offered another check or unnecessary manual resolution");
assert(!findMatching(fields,node=>node.props?.name==="pool-monitor-cooldown").props.disabled&&requests.length===0,"ordinary pipeline progress blocked draft editing or dispatched a mutation");
`)
			})
		}
	}
}

func TestFrontendMonitorPipelineReviewKeepsWarningAndScopedResolution(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+`
const pipeline={available:true,active:false,revision:7,cycleId:"cycle-review",target:"cpa",phase:"repair",state:"attention",needsReview:true,saveBlocked:true,
 children:[{childId:"child-review",jobId:"job-review",purpose:"repair401",state:"attention",settled:false,persistenceConfirmed:false,needsReview:true}]};
const tree=monitorPresentation(RepairUI.MonitorPage({target:"cpa",status:{...poolReady,pipeline},available:true,policy:{loaded:true,draft:{enabled:true}}}));
const runtime=findMatching(tree,node=>node.props?.["aria-label"]==="自动巡检运行状态"),indicator=findMatching(runtime,node=>node.props?.className?.startsWith("monitor-live-state"));
assert(indicator.props.className.includes("warning")&&content(runtime).includes("1 项仍待核实")&&content(runtime).includes("新任务与策略应用已暂停"),"unconfirmed child became routine progress or disappeared");
assert(findButton(tree,"执行已保存巡检").props.disabled&&findButton(tree,"结束本轮等待")&&!findButton(tree,"结束本轮等待").props.disabled&&requests.length===0,"review state lost its explicit scoped recovery action");
`)
}
