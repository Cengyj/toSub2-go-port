package console

import "testing"

// The pipeline owns both the inspection counts and their completion state.
// The retired independent schedulers cannot introduce a second set of results.
func TestMonitorPresentationUsesOnlyCurrentCycleEvidence(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendPoolReady+`
for(const target of ["sub2api","cpa"]){
 const current={...poolReady,target,targets:{...poolReady.targets,[target]:{
   configured:true,hasError:true,lastResult:{checked:12345,updated:70},lastError:"obsolete error"}}};
 const state=poolCheckAck(current,{...repairSummary,checked:93,started:7});
 function view(pipeline){
  hookCursor=0;
  const props={target,status:{...state,pipeline},available:true,policy:{loaded:true,draft:{}},onCheck(){},onRefresh(){}};
  return monitorPresentation(RepairUI.MonitorPage(props));
 }
 const settled=view({...state.pipeline,children:[{state:"settled",settled:true,persistenceConfirmed:true,loginFailed:true}]});
 assert(content(settled).includes("已检查 93 项")&&content(settled).includes("已排队 7 项")&&content(settled).includes("重登失败，未上传"),
   "the current cycle lost repair counts or treated a failed login as an upload");
 assert(!content(settled).includes("12345")&&!content(settled).includes("obsolete error")&&!content(settled).includes("已更新账号"),
   "an obsolete outcome changed the current inspection");
 const running=view({...state.pipeline,active:true,state:"running",saveBlocked:true,phase:"repair",children:[]});
 assert(content(running).includes("本轮结案后计时")&&findButton(running,"执行已保存巡检").props.disabled,
   "running inspection exposed another check");
 const unconfirmed=view({...state.pipeline,state:"attention",phase:"repair",needsReview:true,saveBlocked:true,children:[]});
 assert(content(unconfirmed).includes("尚未确认")&&findButton(unconfirmed,"执行已保存巡检").props.disabled,
   "an unresolved result looked complete");
 const other=view({...state.pipeline,children:[],target:target==="cpa"?"sub2api":"cpa"});
 assert(!content(other).includes("已检查 93 项"),"the other target's counters leaked into this view");
}
`)
}
