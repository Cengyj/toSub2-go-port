package console

import "testing"

const frontendClosedWaitingData = frontendPipelineHistoryData + `
const closed=copyHistory();
delete closed.maintenanceRun;
closed.finishedAt=historyFinished;
Object.assign(closed.pipeline,{closedWaiting:true,phase:"resolved",resolution:"finish-waiting",resolvedAt:historyFinished,
 finishedAt:historyFinished,maintenanceOperationId:"",maintenanceCode:"",needsReview:true,state:"attention"});
const child={...closed.pipeline.children[0],settled:true,persistenceConfirmed:true,needsReview:false,state:"settled",code:""};
closed.pipeline.children=[{...child,loginFailed:true,code:"recovery_pending"},{...child,jobId:"job-sync",childId:"child-sync",syncFailed:true},
 {...child,jobId:"job-planned",childId:"child-planned",state:"queued",settled:false,persistenceConfirmed:false}];
Object.assign(closed.pipeline.repairSummary,{checked:2,started:2});
const live={...closed.pipeline,available:true,active:false,phase:"settled",reason:"waiting_explicitly_ended",revision:7,saveBlocked:false};
`

func TestFrontendMonitorClosedWaitingLive(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/poolMonitor.js")
	frontendPollingRun(t, vm, frontendClosedWaitingData+`
const snapshot=Insights.validatePoolMonitor({...poolReady,pipeline:live}).pipeline;
assert(snapshot.closedWaiting===true&&snapshot.children[0].loginFailed===true&&snapshot.children[1].syncFailed===true,"live projection discarded explicit closure or failure evidence");
assert(snapshot.state==="attention"&&snapshot.phase==="settled"&&snapshot.reason===live.reason&&snapshot.needsReview&&!snapshot.saveBlocked,"presentation changed the service gate");
`)
	vm = frontendAutoRepairComponentVM(t, "shell")
	frontendPollingRun(t, vm, frontendClosedWaitingData+`
function card(pipeline){
 hookCursor=0;
 const tree=monitorPresentation(RepairUI.MonitorPage({target:"cpa",status:{...poolReady,pipeline},available:true,policy:{loaded:true,draft:{enabled:true}}}));
 return findMatching(tree,n=>n.props?.["aria-label"]==="自动巡检运行状态");
}
const current=card(live), text=content(current);
assert(text.includes("等待已结束")&&text.includes("不会补跑")&&text.includes("账号管理")&&!text.includes("结果待核实")&&!findButton(current,"结束本轮等待"),"closed live parent shown as unresolved: "+text);
assert(text.includes("2 项已完整结案")&&text.includes("1 项重登失败")&&text.includes("1 项回传失败或未执行"),"live summary mixed settlement with failure: "+text);
assert(text.includes("1 项未执行")&&!text.includes("1 项等待完成"),"unstarted plan remained queued after closure");
const legacy=card({...live,closedWaiting:undefined});
assert(content(legacy).includes("结果待核实")&&!content(legacy).includes("不会补跑")&&requests.length===0,"old review promoted to closure or sent work");
`)
}

func TestFrontendMonitorClosedWaitingHistory(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "inventory/runExpanded")
	frontendPollingRun(t, vm, frontendClosedWaitingData+`
function render(run){
 const detail=RepairUI.RunExpandedBody({run,id:"detail",headingId:"heading",clockText:()=>"00:01"});
 const parent=detail.type(detail.props);
 const repair=findMatching(parent,n=>n.type?.name==="PipelineRepair");
 return {parent,rows:repair.type(repair.props)};
}
const {parent,rows}=render(closed), summary=content(parent);
assert(summary.includes("等待已结束")&&summary.includes("不会补跑")&&summary.includes("账号管理")&&!summary.includes("待核实"),"closed wait presented as an unknown parent: "+summary);
const login=content(findMatching(rows,n=>n.props?.["data-child-id"]==="child-original"));
const sync=content(findMatching(rows,n=>n.props?.["data-child-id"]==="child-sync"));
assert(login.includes("重登失败")&&login.includes("未上传")&&!login.includes("回传失败"),"login refusal implied upload: "+login);
assert(login.includes("该账号仍受保护，请在账号管理中核对原任务。"),"local hold lost its follow-up");
const plan=content(findMatching(rows,n=>n.props?.["data-child-id"]==="child-planned"));
assert(plan.includes("未执行")&&!plan.includes("待核实")&&!plan.includes("已排队"),"closed plan labeled as active: "+plan);
assert(sync.includes("回传失败或未执行")&&!sync.includes("重登失败")&&!sync.includes("上传成功"),"post-login failure counted as failed login: "+sync);
const unknown=copyHistory(closed);
delete unknown.pipeline.closedWaiting;
Object.assign(unknown.pipeline.children[0],{state:"attention",needsReview:true,settled:false});
const old=render(unknown);
assert(content(old.parent).includes("原结果待核实")&&!content(old.rows).includes("重登失败")&&requests.length===0,"unknown evidence promoted to failure or dispatched work");
`)
}

func TestFrontendMonitorClosedWaitingSummary(t *testing.T) {
	vm := frontendBrowserVM(t, "poolPipeline")
	frontendPollingRun(t, vm, frontendClosedWaitingData+`
const summary=Browser.pipelineChildSummary([...closed.pipeline.children,child]);
assert(summary.settled===3&&summary.loginFailed===1&&summary.syncFailed===1,"failed workflows not included exactly once in the settled total");
for(const change of [{needsReview:true},{state:"attention"},{settled:false},{persistenceConfirmed:false},{code:"not_admitted"},{syncFailed:true}]) {
 const row={...child,loginFailed:true,...change};
 const counts=Browser.pipelineChildSummary([row]);
 assert(!counts.loginFailed&&!counts.syncFailed&&!Browser.pipelineChildOutcome(row).label.includes("重登失败"),"contradictory child flags produced a definite failure");
}
assert(Browser.pipelineOutcome(closed).tone!=="good","ending a wait implied all stages succeeded");
for(const changed of [{state:"attention",needsReview:true},{state:"finalizing",settled:false},{persistenceConfirmed:false}]) {
 const conflict=copyHistory(closed);
 Object.assign(conflict.pipeline.children[0],changed);
 assert(Browser.pipelineOutcome(conflict).label.includes("待核实"),"closure flag concealed an unresolved child");
}
`)
}
